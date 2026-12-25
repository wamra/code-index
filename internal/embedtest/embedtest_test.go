package embedtest

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

func norm(v []float32) float64 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	return math.Sqrt(n)
}

func dist(a, b []float32) float64 {
	var n float64
	for i := range a {
		d := float64(a[i] - b[i])
		n += d * d
	}
	return math.Sqrt(n)
}

func TestVectorIsUnitLengthAndWordBased(t *testing.T) {
	const dims = 64
	a := Vector("alpha widget", dims)
	if len(a) != dims || math.Abs(norm(a)-1) > 1e-5 {
		t.Fatalf("len %d, norm %v; want %d and 1", len(a), norm(a), dims)
	}
	// case, order and punctuation do not matter: the same bag of words
	if d := dist(a, Vector("Widget, ALPHA!", dims)); d > 1e-6 {
		t.Errorf("same words in another order are %v apart", d)
	}
	// texts that share a word are nearer than texts that share none
	near, far := dist(a, Vector("alpha gizmo", dims)), dist(a, Vector("beta gadget", dims))
	if !(near < far) {
		t.Errorf("shared word distance %v, no shared word %v", near, far)
	}
	// no words at all: a fixed unit vector, not a zero vector
	empty := Vector("?!", dims)
	if empty[0] != 1 || math.Abs(norm(empty)-1) > 1e-6 {
		t.Errorf("text without words = %v...", empty[:3])
	}
}

func post(t *testing.T, ctx context.Context, url, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestServerEmbedsCountsAndFails(t *testing.T) {
	srv := New(8, "m1", "m2")
	defer srv.Close()
	ctx := context.Background()

	resp := post(t, ctx, srv.URL+"/api/embed", `{"model":"m1","input":["alpha widget","beta"]}`)
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Embeddings) != 2 || len(out.Embeddings[0]) != 8 {
		t.Fatalf("embeddings = %v", out.Embeddings)
	}
	want := Vector("alpha widget", 8)
	for i := range want {
		if out.Embeddings[0][i] != want[i] {
			t.Fatalf("served vector %v, Vector gives %v", out.Embeddings[0], want)
		}
	}
	if srv.Requests.Load() != 1 || srv.Texts.Load() != 2 {
		t.Errorf("requests %d texts %d, want 1 and 2", srv.Requests.Load(), srv.Texts.Load())
	}

	if r := post(t, ctx, srv.URL+"/api/embed", `not json`); r.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed body: status %d", r.StatusCode)
	}
	if srv.Requests.Load() != 1 {
		t.Errorf("a malformed request was counted")
	}

	srv.Down.Store(true)
	if r := post(t, ctx, srv.URL+"/api/embed", `{"input":["x"]}`); r.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("down: status %d", r.StatusCode)
	}
	if srv.Texts.Load() != 2 {
		t.Errorf("a refused request embedded texts")
	}
	srv.Down.Store(false)

	tags, err := http.Get(srv.URL + "/api/tags")
	if err != nil {
		t.Fatal(err)
	}
	defer tags.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(tags.Body)
	var tg struct {
		Models []struct{ Name, Model string } `json:"models"`
	}
	if err := json.Unmarshal(buf.Bytes(), &tg); err != nil || len(tg.Models) != 2 || tg.Models[0].Name != "m1" || tg.Models[1].Model != "m2" {
		t.Errorf("tags = %s (%v)", buf.String(), err)
	}
}

// A delayed answer is abandoned when the caller gives up; the texts of that
// request are not counted as embedded.
func TestServerDelayIsCutShortByTheCaller(t *testing.T) {
	srv := New(8)
	defer srv.Close()
	srv.Delay.Store(int64(time.Minute))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/embed", strings.NewReader(`{"input":["x"]}`))
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("the delayed request answered")
	}
	if ctx.Err() == nil {
		t.Fatalf("failed for another reason than the deadline: %v", err)
	}
	if srv.Texts.Load() != 0 {
		t.Errorf("texts = %d after an abandoned request", srv.Texts.Load())
	}
}

func TestServerReportsWhatIsLoaded(t *testing.T) {
	srv := New(8, "m1", "m2")
	defer srv.Close()
	names := func() []string {
		resp, err := http.Get(srv.URL + "/api/ps")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Models []struct{ Name string } `json:"models"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, m := range out.Models {
			n = append(n, m.Name)
		}
		return n
	}
	if got := names(); len(got) != 2 {
		t.Fatalf("by default every listed model is loaded: %v", got)
	}
	srv.SetLoaded("m2")
	if got := names(); len(got) != 1 || got[0] != "m2" {
		t.Fatalf("SetLoaded: %v", got)
	}
	if srv.Ps.Load() != 2 {
		t.Errorf("ps requests %d, want 2", srv.Ps.Load())
	}
}
