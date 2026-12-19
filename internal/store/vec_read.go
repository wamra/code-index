package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"math"
)

// CountVectors is how many rows table ("chunk_vec" or "summary_vec") holds; 0
// when it does not exist. It is read-only.
func CountVectors(ctx context.Context, q Querier, table string) (int, error) {
	l, _, err := vecLayout(ctx, q, table)
	if err != nil || l == VecNone {
		return 0, err
	}
	if l == VecTable {
		rows, err := q.QueryContext(ctx, `SELECT count(*) FROM `+table)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		n := 0
		if rows.Next() {
			err = rows.Scan(&n)
		}
		if err != nil {
			return 0, err
		}
		return n, rows.Err()
	}
	n := 0
	err = ScanVectors(ctx, q, table, VecFilter{}, func(*VecRow) error { n++; return nil })
	return n, err
}

// ReadVector returns the vector stored under id in a plain table, as float32
// values. ok is false when there is no such row, or the table is not a plain
// table.
func ReadVector(ctx context.Context, db *sql.DB, table string, id int64) (v []float32, ok bool) {
	var b []byte
	if err := db.QueryRowContext(ctx, `SELECT embedding FROM `+table+` WHERE id = ?`, id).Scan(&b); err != nil {
		return nil, false
	}
	return DecodeVector(b), true
}

// DecodeVector reads a little-endian float32 vector.
func DecodeVector(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}
