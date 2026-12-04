package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/embedtest"
)

func TestProbeOllama(t *testing.T) {
	srv := embedtest.New(8, "embeddinggemma:latest", "other")
	defer srv.Close()
	if st, err := ProbeOllama(context.Background(), srv.URL+"/", "embeddinggemma"); st != ProbeOK || err != nil {
		t.Errorf("model present: %s %v", st, err)
	}
	st, err := ProbeOllama(context.Background(), srv.URL, "nomic-embed-text")
	if st != ProbeNoModel || !errors.Is(err, ErrModelMissing) {
		t.Errorf("model missing: %s %v", st, err)
	}

	gone := httptest.NewServer(nil)
	url := gone.URL
	gone.Close()
	if st, err := ProbeOllama(context.Background(), url, "embeddinggemma"); st != ProbeNoServer || err == nil {
		t.Errorf("no server: %s %v", st, err)
	}

	// a server that answers something else (a 404 page, not JSON) is no server
	web := httptest.NewServer(http.NotFoundHandler())
	defer web.Close()
	if st, _ := ProbeOllama(context.Background(), web.URL, "embeddinggemma"); st != ProbeNoServer {
		t.Errorf("not Ollama: %s", st)
	}
}

func TestProbeOllamaIsBounded(t *testing.T) {
	stall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer stall.Close()
	old := ProbeTimeout
	ProbeTimeout = 100 * time.Millisecond
	defer func() { ProbeTimeout = old }()
	start := time.Now()
	st, err := ProbeOllama(context.Background(), stall.URL, "embeddinggemma")
	if st != ProbeNoServer || err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("a stalled server: %s %v after %s", st, err, time.Since(start))
	}
}
