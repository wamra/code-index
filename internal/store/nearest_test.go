package store

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand"
	"reflect"
	"testing"
)

func f32bytes(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
	}
	return b
}

func ids(n []Neighbor) []int64 {
	var out []int64
	for _, x := range n {
		out = append(out, x.ID)
	}
	return out
}

// The expected ids and distances below were produced by the v3.1.1 build, with
// the sqlite-vec vec0 KNN, on exactly these vectors (inserted in this order).
// Exact ties (rows 10..15 hold the same vector) came out the row written last
// first; Nearest gives the higher id first, which is the same for rows
// added in id order.
func TestNearestMatchesVec0OnTiesAndDistances(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	const dims = 8
	if err := st.EnsureVec(ctx, dims); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(1))
	mk := func() []float32 {
		v := make([]float32, dims)
		for i := range v {
			v[i] = float32(r.NormFloat64())
		}
		return v
	}
	dup := mk()
	for _, id := range []int64{3, 10, 11, 40, 12, 13, 7, 14, 15} {
		v := dup
		if id < 10 || id > 15 {
			v = mk()
		}
		if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, id, f32bytes(v), "function", "go"); err != nil {
			t.Fatal(err)
		}
	}
	for k, want := range map[int][]int64{
		3:  {15, 14, 13},
		5:  {15, 14, 13, 12, 11},
		9:  {15, 14, 13, 12, 11, 10, 3, 40, 7},
		20: {15, 14, 13, 12, 11, 10, 3, 40, 7},
	} {
		got, err := Nearest(ctx, st.DB(), ChunkVecTable, dup, k, VecFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ids(got), want) {
			t.Errorf("k=%d: %v, want %v", k, ids(got), want)
		}
	}
	got, _ := Nearest(ctx, st.DB(), ChunkVecTable, dup, 9, VecFilter{})
	for i, want := range map[int]float64{6: 3.6033692359924316, 7: 5.271586894989014, 8: 5.284101963043213} {
		if math.Abs(got[i].Distance-want) > 1e-6 {
			t.Errorf("distance[%d] = %v, want %v", i, got[i].Distance, want)
		}
	}
	if got[0].Distance != 0 {
		t.Errorf("distance of the same vector = %v", got[0].Distance)
	}
}

// 5,000 unit vectors of 768 dimensions (the size of embeddinggemma), as the
// v3.1.1 build ranked them: its top ten for the first of twenty queries.
func TestNearestMatchesVec0OnLargeData(t *testing.T) {
	if testing.Short() {
		t.Skip("5,000 x 768 vectors")
	}
	st := open(t)
	ctx := context.Background()
	const dims, n = 768, 5000
	if err := st.EnsureVec(ctx, dims); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(7))
	mk := func() []float32 {
		v := make([]float32, dims)
		var s float64
		for i := range v {
			v[i] = float32(r.NormFloat64())
			s += float64(v[i] * v[i])
		}
		for i := range v {
			v[i] /= float32(math.Sqrt(s))
		}
		return v
	}
	tx, err := st.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{"function", "method", "struct", "file"}
	for i := 1; i <= n; i++ {
		if _, err := tx.Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, i, f32bytes(mk()), kinds[i%4], "go"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	q := mk() // the first query: the twenty queries follow the data in the generator
	got, err := Nearest(ctx, st.DB(), ChunkVecTable, q, 10, VecFilter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{4887, 3271, 3566, 1609, 117, 4584, 1306, 3409, 1014, 2975}
	if !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("top ten %v, want %v (v3.1.1)", ids(got), want)
	}
	// a metadata filter ranks only the rows it selects, still in distance order
	got, _ = Nearest(ctx, st.DB(), ChunkVecTable, q, 10, VecFilter{Kind: "method"})
	for _, g := range got {
		if g.ID%4 != 1 {
			t.Fatalf("kind filter let %d through", g.ID)
		}
	}
	all, _ := Nearest(ctx, st.DB(), ChunkVecTable, q, 0, VecFilter{})
	if len(all) != n {
		t.Fatalf("k=0 returned %d rows, want %d", len(all), n)
	}
}

func TestNearestSizeCheckAndMissingTable(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	if _, err := Nearest(ctx, st.DB(), ChunkVecTable, []float32{1, 2}, 3, VecFilter{}); err == nil {
		t.Fatal("no table, no error")
	}
	if err := st.EnsureVec(ctx, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding) VALUES (1, ?)`, make([]byte, 20)); err == nil {
		t.Fatal("a 5-dimension vector went into a 4-dimension table")
	}
	if _, err := st.DB().Exec(`INSERT INTO summary_vec(rowid, embedding) VALUES (1, ?)`, make([]byte, 20)); err == nil {
		t.Fatal("a 5-dimension vector went into a 4-dimension summary_vec")
	}
	if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (1, ?, 'function', 'go')`, f32bytes([]float32{1, 0, 0, 0})); err != nil {
		t.Fatal(err)
	}
	got, err := Nearest(ctx, st.DB(), ChunkVecTable, []float32{1, 0, 0, 0}, 5, VecFilter{})
	if err != nil || len(got) != 1 || got[0].ID != 1 || got[0].Distance != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	// a query of another size matches nothing
	if got, _ := Nearest(ctx, st.DB(), ChunkVecTable, []float32{1, 0}, 5, VecFilter{}); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func BenchmarkNearest(b *testing.B) {
	const dims, n = 768, 20000
	path := b.TempDir() + "/bench.db"
	st, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.EnsureVec(ctx, dims); err != nil {
		b.Fatal(err)
	}
	r := rand.New(rand.NewSource(3))
	mk := func() []float32 {
		v := make([]float32, dims)
		for i := range v {
			v[i] = float32(r.NormFloat64())
		}
		return v
	}
	tx, _ := st.DB().Begin()
	for i := 1; i <= n; i++ {
		tx.Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, i, f32bytes(mk()), "function", "go")
	}
	tx.Commit()
	q := mk()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Nearest(ctx, st.DB(), ChunkVecTable, q, 50, VecFilter{}); err != nil {
			b.Fatal(err)
		}
	}
}
