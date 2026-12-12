package store

import (
	"container/heap"
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
)

// Querier is the part of *sql.DB, *sql.Conn and *sql.Tx the vector readers use.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Execer is the part of *sql.DB, *sql.Conn and *sql.Tx the vector writers use.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// The two vector tables. Both are plain tables of little-endian float32
// vectors keyed by id (the rowid): chunk_vec by chunks.id with the metadata
// columns kind and lang, summary_vec by summaries.id with none. Indexes written
// by v3.1.1 and earlier hold them as sqlite-vec vec0 virtual tables, which
// this build converts (vec_legacy.go).
const (
	ChunkVecTable   = "chunk_vec"
	SummaryVecTable = "summary_vec"
)

// VecRow is one vector row. Embedding holds the little-endian float32 vector
// and is only valid during the callback that receives it. Kind and Lang are
// set for chunk_vec only.
type VecRow struct {
	ID        int64
	Embedding []byte
	Kind      string
	Lang      string
}

// VecFilter selects rows by their metadata (equality; "" matches all). The
// values are compared as stored, that is already fitted by MetaText.
type VecFilter struct {
	Kind, Lang string
	// Meta asks for the metadata columns even when no filter needs them.
	Meta bool
}

func (f VecFilter) wantMeta() bool { return f.Meta || f.Kind != "" || f.Lang != "" }

func (f VecFilter) match(r *VecRow) bool {
	return (f.Kind == "" || r.Kind == f.Kind) && (f.Lang == "" || r.Lang == f.Lang)
}

// ScanVectors calls fn for every row of table ("chunk_vec" or "summary_vec")
// that f selects, from the plain table or, in an index not converted yet, from
// the shadow tables of its vec0 table. q should be one transaction (or a
// connection that is not written meanwhile) so all rows come from one
// snapshot. A table that does not exist has no rows.
func ScanVectors(ctx context.Context, q Querier, table string, f VecFilter, fn func(*VecRow) error) error {
	l, ddl, err := vecLayout(ctx, q, table)
	if err != nil {
		return err
	}
	switch l {
	case VecLegacy:
		return scanLegacy(ctx, q, table, ddl, f, fn)
	case VecTable:
		return scanTable(ctx, q, table, f, fn)
	}
	return nil
}

func scanTable(ctx context.Context, q Querier, table string, f VecFilter, fn func(*VecRow) error) error {
	cols := `id, embedding`
	if table == ChunkVecTable {
		cols += `, kind, lang`
	}
	query := `SELECT ` + cols + ` FROM ` + table
	var args []any
	sep := ` WHERE `
	if table == ChunkVecTable {
		if f.Kind != "" {
			query += sep + `kind = ?`
			args, sep = append(args, f.Kind), ` AND `
		}
		if f.Lang != "" {
			query += sep + `lang = ?`
			args = append(args, f.Lang)
		}
	}
	row := &VecRow{}
	return eachRow(ctx, q, query, args, func(r *sql.Rows) error {
		var emb sql.RawBytes
		var kind, lang sql.NullString
		var err error
		if table == ChunkVecTable {
			err = r.Scan(&row.ID, &emb, &kind, &lang)
		} else {
			err = r.Scan(&row.ID, &emb)
		}
		if err != nil {
			return err
		}
		row.Embedding, row.Kind, row.Lang = emb, kind.String, lang.String
		return fn(row)
	})
}

// Neighbor is one result of Nearest.
type Neighbor struct {
	ID int64
	// Distance is the Euclidean (L2) distance to the query vector, as sqlite-vec
	// computed it in float32.
	Distance float64
}

// Nearest returns the k rows of table nearest to v by Euclidean (L2)
// distance, nearest first, that f selects. The ranking is exact: every
// selected vector is compared, as the vec0 KNN did. Rows of another size than
// v are skipped. k <= 0 returns every row. Equal distances come out the
// higher id first, which is what vec0 gave for vectors added in id order
// (it returned the slot written last first). The rows are read in one read
// transaction.
func Nearest(ctx context.Context, db *sql.DB, table string, v []float32, k int, f VecFilter) ([]Neighbor, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	l, _, err := vecLayout(ctx, tx, table)
	if err != nil {
		return nil, err
	}
	if l == VecNone {
		return nil, fmt.Errorf("no %s table", table)
	}
	h := &nbrHeap{}
	err = ScanVectors(ctx, tx, table, f, func(r *VecRow) error {
		if len(r.Embedding) != 4*len(v) {
			return nil
		}
		n := Neighbor{r.ID, l2(r.Embedding, v)}
		switch {
		case k <= 0 || h.Len() < k:
			heap.Push(h, n)
		case closer(n, (*h)[0]):
			(*h)[0] = n
			heap.Fix(h, 0)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := []Neighbor(*h)
	sort.Slice(out, func(i, j int) bool { return closer(out[i], out[j]) })
	return out, nil
}

// closer orders neighbours: smaller distance first, then the higher id.
func closer(a, b Neighbor) bool {
	if a.Distance != b.Distance {
		return a.Distance < b.Distance
	}
	return a.ID > b.ID
}

// l2 is the Euclidean distance between the little-endian float32 vector b and
// v (len(b) == 4*len(v)), summed in four float32 lanes like sqlite-vec.
func l2(b []byte, v []float32) float64 {
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+3 < len(v); i += 4 {
		x0 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])) - v[i]
		x1 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4+4:])) - v[i+1]
		x2 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4+8:])) - v[i+2]
		x3 := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4+12:])) - v[i+3]
		s0 += x0 * x0
		s1 += x1 * x1
		s2 += x2 * x2
		s3 += x3 * x3
	}
	for ; i < len(v); i++ {
		x := math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])) - v[i]
		s0 += x * x
	}
	return float64(float32(math.Sqrt(float64((s0 + s1) + (s2 + s3)))))
}

// nbrHeap is a max-heap: the root is the worst kept neighbour.
type nbrHeap []Neighbor

func (h nbrHeap) Len() int           { return len(h) }
func (h nbrHeap) Less(i, j int) bool { return closer(h[j], h[i]) }
func (h nbrHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *nbrHeap) Push(x any)        { *h = append(*h, x.(Neighbor)) }
func (h *nbrHeap) Pop() any {
	o := *h
	x := o[len(o)-1]
	*h = o[:len(o)-1]
	return x
}
