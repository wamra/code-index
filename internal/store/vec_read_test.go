package store

import (
	"context"
	"testing"
)

func TestCountReadAndScannedVectors(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	if n, err := CountVectors(ctx, st.DB(), ChunkVecTable); n != 0 || err != nil {
		t.Fatalf("no table: %d %v", n, err)
	}
	if err := st.EnsureVec(ctx, 3); err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 4; id++ {
		if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding, kind, lang) VALUES (?,?,?,?)`, id, f32bytes([]float32{float32(id), 0, 1}), "function", "go"); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := CountVectors(ctx, st.DB(), ChunkVecTable); n != 4 || err != nil {
		t.Fatalf("count %d %v", n, err)
	}
	v, ok := ReadVector(ctx, st.DB(), ChunkVecTable, 3)
	if !ok || len(v) != 3 || v[0] != 3 || v[2] != 1 {
		t.Fatalf("read %v %v", v, ok)
	}
	if _, ok := ReadVector(ctx, st.DB(), ChunkVecTable, 99); ok {
		t.Error("read a vector that is not there")
	}
	near, scanned, err := NearestScanned(ctx, st.DB(), ChunkVecTable, []float32{1, 0, 1}, 2, VecFilter{})
	if err != nil || scanned != 4 || len(near) != 2 || near[0].ID != 1 {
		t.Fatalf("nearest scanned: %v %d %v", near, scanned, err)
	}
	if _, scanned, _ := NearestScanned(ctx, st.DB(), ChunkVecTable, []float32{1, 0, 1}, 2, VecFilter{Kind: "class"}); scanned != 0 {
		t.Errorf("a filter that selects nothing scanned %d rows", scanned)
	}
}
