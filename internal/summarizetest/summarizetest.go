// Package summarizetest is a fake Ollama /api/chat server for tests: it answers
// every chat request with a summary built from the request, records the
// requests, and can be told to fail.
package summarizetest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server is a running fake Ollama.
type Server struct {
	*httptest.Server
	// Calls counts /api/chat requests.
	Calls atomic.Int64
	// Down makes every chat request fail with HTTP 503.
	Down atomic.Bool
	// Reply, when set, produces the reply for a request (system and user
	// message); status other than 0 and 200 is sent as the HTTP status instead.
	Reply func(system, user string) (text string, status int)
	// OnCall, when set, runs for every chat request before it is answered.
	OnCall func()
	// Warms counts the warm-up requests (/api/chat with an empty messages array),
	// which are not Calls; Ps counts /api/ps requests (what is loaded).
	Warms, Ps atomic.Int64
	// WarmDelay makes a warm-up request take this long (nanoseconds) before the
	// model counts as loaded; the caller giving up cuts it short.
	WarmDelay atomic.Int64

	mu     sync.Mutex
	users  []string
	loaded []string
	set    bool
}

// Users returns the user messages received so far.
func (s *Server) Users() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.users...)
}

// SetLoaded sets the models /api/ps reports as loaded (none when called without
// names). Until it is called every model that /api/tags lists counts as loaded. A
// warm-up request adds its model.
func (s *Server) SetLoaded(models ...string) {
	s.mu.Lock()
	s.loaded, s.set = append([]string(nil), models...), true
	s.mu.Unlock()
}

// New starts a fake Ollama; models lists the names /api/tags reports.
func New(models ...string) *Server {
	s := &Server{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/chat", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string                            `json:"model"`
			Messages *[]struct{ Role, Content string } `json:"messages"`
		}
		bad := json.NewDecoder(r.Body).Decode(&req) != nil
		if !bad && req.Messages != nil && len(*req.Messages) == 0 {
			// a warm-up request: it loads the model and is no call
			if s.Down.Load() {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			s.Warms.Add(1)
			if d := s.WarmDelay.Load(); d > 0 {
				select {
				case <-time.After(time.Duration(d)):
				case <-r.Context().Done():
					return
				}
			}
			s.mu.Lock()
			s.loaded = append(s.loaded, req.Model)
			s.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": ""}, "done": true})
			return
		}
		s.Calls.Add(1)
		if s.OnCall != nil {
			s.OnCall()
		}
		if s.Down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if bad {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var msgs []struct{ Role, Content string }
		if req.Messages != nil {
			msgs = *req.Messages
		}
		var system, user string
		for _, m := range msgs {
			switch m.Role {
			case "system":
				system = m.Content
			case "user":
				user = m.Content
			}
		}
		s.mu.Lock()
		s.users = append(s.users, user)
		s.mu.Unlock()
		text := "Does the thing described by " + firstLine(user, "Name: ", "File: ") + "."
		if s.Reply != nil {
			var status int
			text, status = s.Reply(system, user)
			if status != 0 && status != http.StatusOK {
				http.Error(w, "refused", status)
				return
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": text}})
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
		names = append([]string(nil), names...)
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

// firstLine returns the value after the first of the prefixes that a line of
// text starts with.
func firstLine(text string, prefixes ...string) string {
	for _, p := range prefixes {
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, p) {
				return strings.TrimPrefix(l, p)
			}
		}
	}
	return "the code"
}
