// Package embedtest is a fake Ollama /api/embed server for tests: texts become
// hashed bag-of-words vectors, so texts that share words are close.
package embedtest

import (
	"encoding/json"
	"hash/fnv"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var wordRe = regexp.MustCompile(`[a-z0-9]+`)

// Vector returns the unit-length hashed bag-of-words vector of text.
func Vector(text string, dims int) []float32 {
	v := make([]float32, dims)
	for _, w := range wordRe.FindAllString(strings.ToLower(text), -1) {
		h := fnv.New32a()
		h.Write([]byte(w))
		v[int(h.Sum32())%dims]++
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	if n == 0 {
		v[0] = 1
		return v
	}
	n = math.Sqrt(n)
	for i := range v {
		v[i] = float32(float64(v[i]) / n)
	}
	return v
}

// Server is a running fake Ollama.
type Server struct {
	*httptest.Server
	// Requests counts /api/embed calls, Texts the texts embedded.
	Requests, Texts atomic.Int64
	// Down makes every request fail with HTTP 503.
	Down atomic.Bool
	// Delay makes every /api/embed answer wait this long (nanoseconds) first.
	Delay atomic.Int64
	// Ps counts /api/ps requests (what is loaded).
	Ps atomic.Int64

	mu     sync.Mutex
	loaded []string
	set    bool
}

// SetLoaded sets the models /api/ps reports as loaded (none when called without
// names). Until it is called every model that /api/tags lists counts as loaded.
func (s *Server) SetLoaded(models ...string) {
	s.mu.Lock()
	s.loaded, s.set = append([]string(nil), models...), true
	s.mu.Unlock()
}

// New starts a fake Ollama producing vectors of the given size; models lists
// the names /api/tags reports.
func New(dims int, models ...string) *Server {
	s := &Server{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/embed", func(w http.ResponseWriter, r *http.Request) {
		if s.Down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Input []string `json:"input"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		s.Requests.Add(1)
		if d := s.Delay.Load(); d > 0 {
			select {
			case <-time.After(time.Duration(d)):
			case <-r.Context().Done():
				return
			}
		}
		s.Texts.Add(int64(len(req.Input)))
		out := make([][]float32, len(req.Input))
		for i, t := range req.Input {
			out[i] = Vector(t, dims)
		}
		json.NewEncoder(w).Encode(map[string]any{"embeddings": out})
	})
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, r *http.Request) {
		var ms []map[string]string
		for _, m := range models {
			ms = append(ms, map[string]string{"name": m, "model": m})
		}
		json.NewEncoder(w).Encode(map[string]any{"models": ms})
	})
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, r *http.Request) {
		s.Ps.Add(1)
		s.mu.Lock()
		names := models
		if s.set {
			names = s.loaded
		}
		s.mu.Unlock()
		var ms []map[string]string
		for _, m := range names {
			ms = append(ms, map[string]string{"name": m, "model": m})
		}
		json.NewEncoder(w).Encode(map[string]any{"models": ms})
	})
	s.Server = httptest.NewServer(mux)
	return s
}
