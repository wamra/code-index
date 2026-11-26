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

	mu    sync.Mutex
	users []string
}

// Users returns the user messages received so far.
func (s *Server) Users() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.users...)
}

// New starts a fake Ollama; models lists the names /api/tags reports.
func New(models ...string) *Server {
	s := &Server{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/chat", func(w http.ResponseWriter, r *http.Request) {
		s.Calls.Add(1)
		if s.OnCall != nil {
			s.OnCall()
		}
		if s.Down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		var system, user string
		for _, m := range req.Messages {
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
