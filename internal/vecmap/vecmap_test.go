package vecmap

import (
	"math"
	"math/rand"
	"testing"
)

// data lies mostly along two known axes in 16 dimensions.
func data(n int) [][]float32 {
	r := rand.New(rand.NewSource(1))
	rows := make([][]float32, n)
	for i := range rows {
		v := make([]float32, 16)
		for j := range v {
			v[j] = float32(r.NormFloat64() * 0.05)
		}
		v[3] += float32(r.NormFloat64() * 5)
		v[7] += float32(r.NormFloat64() * 2)
		rows[i] = v
	}
	return rows
}

func TestFitFindsTheDominantAxes(t *testing.T) {
	b, err := Fit(data(400), 2, "fp", 400)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Components) != 2 || len(b.Variance) != 2 {
		t.Fatalf("basis %+v", b)
	}
	if math.Abs(float64(b.Components[0][3])) < 0.99 || math.Abs(float64(b.Components[1][7])) < 0.99 {
		t.Errorf("components are not the axes: %v %v", b.Components[0], b.Components[1])
	}
	if b.Components[0][3] < 0 || b.Components[1][7] < 0 {
		t.Errorf("sign is not fixed")
	}
	if b.Variance[0] < 0.8 || b.Variance[1] > b.Variance[0] || b.Variance[0]+b.Variance[1] > 1.0001 {
		t.Errorf("variance %v", b.Variance)
	}
}

func TestFitIsDeterministic(t *testing.T) {
	a, _ := Fit(data(200), 3, "fp", 200)
	b, _ := Fit(data(200), 3, "fp", 200)
	for j := range a.Components {
		for i := range a.Components[j] {
			if a.Components[j][i] != b.Components[j][i] {
				t.Fatalf("component %d differs at %d", j, i)
			}
		}
	}
}

func TestProjectAndCache(t *testing.T) {
	rows := data(100)
	b, err := Fit(rows, 2, "fp|1", 100)
	if err != nil {
		t.Fatal(err)
	}
	if p := b.Project(rows[0], 2); len(p) != 2 {
		t.Fatalf("project: %v", p)
	}
	if b.Project(rows[0][:5], 2) != nil {
		t.Error("a vector of the wrong size was projected")
	}
	dir := t.TempDir()
	if err := b.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, ok := Load(dir, "fp|1")
	if !ok || !got.Fresh("fp|1", 100) || !got.Fresh("fp|1", 110) || !got.Fresh("fp|1", 90) || got.Fresh("fp|1", 111) || got.Fresh("fp|1", 89) || got.Fresh("other", 100) {
		t.Fatalf("load: %v %+v", ok, got)
	}
	if _, ok := Load(dir, "other"); ok {
		t.Error("a basis of another embedder was loaded")
	}
	p1, p2 := b.Project(rows[5], 2), got.Project(rows[5], 2)
	if p1[0] != p2[0] || p1[1] != p2[1] {
		t.Errorf("cached basis projects differently: %v %v", p1, p2)
	}
}

func TestPickIsEvenAndExact(t *testing.T) {
	for _, c := range [][2]int{{10, 3}, {100, 7}, {5, 5}, {5, 9}, {20000, 20000}, {91234, 20000}} {
		n, m := c[0], c[1]
		got := 0
		for i := 0; i < n; i++ {
			if Pick(i, n, m) {
				got++
			}
		}
		if want := min(n, m); got != want {
			t.Errorf("Pick n=%d m=%d picked %d, want %d", n, m, got, want)
		}
	}
}
