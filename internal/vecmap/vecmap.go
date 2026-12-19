// Package vecmap reduces stored embedding vectors to a few dimensions with a
// principal component analysis (power iteration, pure Go), for the map that
// `code-index vectors` exports and the positions `search --explain` reports.
// The basis (mean and up to MaxDims components) is fitted once on a fixed-size
// sample, whatever --limit and --dims are, and cached in a file beside the
// index database, so a query and its hits are projected into the same space as
// the exported points. It is kept while the vector count stays within
// Tolerance of the count it was fitted at.
package vecmap

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// BasisFile is the cache file name, kept in the folder of the index database.
const BasisFile = "vectors-basis.json"

// BasisSchema is the schema string of the cache file.
const BasisSchema = "vectors-basis/2"

// MaxDims is the most output dimensions a basis holds.
const MaxDims = 32

// Basis is a fitted projection: x -> Components * (x - Mean).
type Basis struct {
	Schema      string      `json:"schema"`
	Fingerprint string      `json:"fingerprint"` // embedder fingerprint of the vectors it was fitted on
	Dims        int         `json:"dims"`        // input size
	Total       int         `json:"total"`       // vectors in the index when fitted
	OutDims     int         `json:"out_dims"`    // number of components
	Mean        []float32   `json:"mean"`
	Components  [][]float32 `json:"components"`
	// Variance is the explained variance ratio of each component.
	Variance []float64 `json:"variance"`
}

// Tolerance is how far the vector count may drift from the count a basis was
// fitted at (as a fraction of it) before the basis is fitted again.
const Tolerance = 0.10

// Fresh reports whether b is a basis of this embedder that still serves total
// vectors: fitted at a count within Tolerance of total. `vectors` reuses it.
func (b *Basis) Fresh(fingerprint string, total int) bool {
	return b != nil && b.Fingerprint == fingerprint && b.Total > 0 && math.Abs(float64(total-b.Total)) <= Tolerance*float64(b.Total)
}

// Project returns the first n coordinates of v in the basis (n is capped at
// OutDims), rounded to four decimals. nil when v has the wrong size or holds a
// NaN or infinite value.
func (b *Basis) Project(v []float32, n int) []float64 {
	if b == nil || len(v) != b.Dims || n <= 0 {
		return nil
	}
	n = min(n, len(b.Components))
	out := make([]float64, n)
	for j := 0; j < n; j++ {
		var s float64
		c := b.Components[j]
		for i, x := range v {
			s += float64(x-b.Mean[i]) * float64(c[i])
		}
		if math.IsNaN(s) || math.IsInf(s, 0) {
			return nil
		}
		out[j] = Round4(s)
	}
	return out
}

// Round4 rounds x to four decimals.
func Round4(x float64) float64 { return math.Round(x*1e4) / 1e4 }

// Fit computes a basis of outDims components from the sample rows (all of the
// same size), by power iteration with deflation. It is deterministic: the start
// vectors come from a fixed generator and each component's sign is fixed.
// fingerprint and total (the vector count of the index) are only recorded.
func Fit(rows [][]float32, outDims int, fingerprint string, total int) (*Basis, error) {
	n := len(rows)
	if n < 2 {
		return nil, errors.New("need at least 2 vectors for a projection")
	}
	d := len(rows[0])
	outDims = max(1, min(outDims, MaxDims, d))
	mean := make([]float64, d)
	for _, r := range rows {
		if len(r) != d {
			return nil, errors.New("vectors of different sizes")
		}
		for i, x := range r {
			mean[i] += float64(x)
		}
	}
	for i := range mean {
		mean[i] /= float64(n)
	}
	// centered data, row major
	x := make([]float32, n*d)
	var totalVar float64
	for k, r := range rows {
		for i, v := range r {
			c := float32(float64(v) - mean[i])
			x[k*d+i] = c
			totalVar += float64(c) * float64(c)
		}
	}
	totalVar /= float64(n)
	b := &Basis{Schema: BasisSchema, Fingerprint: fingerprint, Dims: d, Total: total, OutDims: outDims, Mean: make([]float32, d)}
	for i, m := range mean {
		b.Mean[i] = float32(m)
	}
	var comps [][]float64
	seed := uint64(0x9E3779B97F4A7C15)
	t := make([]float64, n)
	for j := 0; j < outDims; j++ {
		v := make([]float64, d)
		for i := range v {
			seed = seed*6364136223846793005 + 1442695040888963407
			v[i] = float64(int64(seed>>11)) / float64(1<<52)
		}
		orthonormalize(v, comps)
		lambda := 0.0
		for it := 0; it < 60; it++ {
			mulX(x, n, d, v, t) // t = X v
			w := make([]float64, d)
			mulXT(x, n, d, t, w) // w = X^T t
			if !orthonormalize(w, comps) {
				v = nil
				break
			}
			dot := 0.0
			for i := range v {
				dot += v[i] * w[i]
			}
			v = w
			if 1-math.Abs(dot) < 1e-7 {
				break
			}
		}
		if v == nil {
			break // the sample has no more variance to describe
		}
		mulX(x, n, d, v, t)
		for _, s := range t {
			lambda += s * s
		}
		lambda /= float64(n)
		// fix the sign: the largest coordinate is positive
		big := 0
		for i := range v {
			if math.Abs(v[i]) > math.Abs(v[big]) {
				big = i
			}
		}
		if v[big] < 0 {
			for i := range v {
				v[i] = -v[i]
			}
		}
		comps = append(comps, v)
		ratio := 0.0
		if totalVar > 0 {
			ratio = lambda / totalVar
		}
		b.Variance = append(b.Variance, Round4(ratio))
	}
	if len(comps) == 0 {
		return nil, errors.New("the vectors have no variance")
	}
	b.OutDims = len(comps)
	for _, c := range comps {
		f := make([]float32, d)
		for i, v := range c {
			f[i] = float32(v)
		}
		b.Components = append(b.Components, f)
	}
	return b, nil
}

// orthonormalize removes from w its parts along comps (unit vectors) and scales
// it to length 1. It reports false when nothing is left.
func orthonormalize(w []float64, comps [][]float64) bool {
	for _, c := range comps {
		dot := 0.0
		for i := range w {
			dot += w[i] * c[i]
		}
		for i := range w {
			w[i] -= dot * c[i]
		}
	}
	norm := 0.0
	for _, x := range w {
		norm += x * x
	}
	norm = math.Sqrt(norm)
	if norm < 1e-12 || math.IsNaN(norm) {
		return false
	}
	for i := range w {
		w[i] /= norm
	}
	return true
}

// mulX sets t = X v for the n x d matrix x.
func mulX(x []float32, n, d int, v, t []float64) {
	for k := 0; k < n; k++ {
		row := x[k*d : (k+1)*d]
		var s float64
		for i, c := range row {
			s += float64(c) * v[i]
		}
		t[k] = s
	}
}

// mulXT sets w = X^T t.
func mulXT(x []float32, n, d int, t, w []float64) {
	for i := range w {
		w[i] = 0
	}
	for k := 0; k < n; k++ {
		row := x[k*d : (k+1)*d]
		tk := t[k]
		for i, c := range row {
			w[i] += float64(c) * tk
		}
	}
}

// Load reads the cached basis in dir. ok is false when there is none, it cannot
// be read, or it was fitted on vectors of another embedder.
func Load(dir, fingerprint string) (*Basis, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, BasisFile))
	if err != nil {
		return nil, false
	}
	var b Basis
	if json.Unmarshal(raw, &b) != nil || b.Schema != BasisSchema || b.Fingerprint != fingerprint || b.Dims == 0 || len(b.Mean) != b.Dims || len(b.Components) == 0 {
		return nil, false
	}
	for _, c := range b.Components {
		if len(c) != b.Dims {
			return nil, false
		}
	}
	return &b, true
}

// Save writes the basis to dir, replacing the file in one rename.
func (b *Basis) Save(dir string) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, BasisFile)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Pick says whether the position i of n items is one of the m evenly spread
// ones: exactly min(m, n) positions of 0..n-1 are picked, the same for the same
// n and m.
func Pick(i, n, m int) bool {
	if m >= n {
		return true
	}
	return int64(i+1)*int64(m)/int64(n) > int64(i)*int64(m)/int64(n)
}
