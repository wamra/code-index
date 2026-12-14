package lsp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/lsp"
	"github.com/wamra/code-index/internal/lsptest"
)

// Reusable steps of the client tests: a scripted server on pipes, whose
// answer to every request a test decides, and the fake server as a process.

const (
	envServe = "CODE_INDEX_LSP_TEST_SERVE"
	// envNoise is the number of numbered lines the server writes to stderr
	// between its first and its last line.
	envNoise = "CODE_INDEX_LSP_TEST_NOISE"
)

const (
	firstWords = "fake server: starting"
	lastWords  = "fake server: reading requests"
)

func noiseLine(i int) string { return fmt.Sprintf("noise line %05d", i) }

// TestMain turns the test binary into the fake language server when asked, so
// that Start has a real process to launch. The server writes to stderr first,
// as real servers do: a first line, the noise asked for, and a last line.
func TestMain(m *testing.M) {
	if os.Getenv(envServe) == "1" {
		fmt.Fprintln(os.Stderr, firstWords)
		n, _ := strconv.Atoi(os.Getenv(envNoise))
		for i := 1; i <= n; i++ {
			fmt.Fprintln(os.Stderr, noiseLine(i))
		}
		fmt.Fprintln(os.Stderr, lastWords)
		lsptest.Main()
		return
	}
	os.Exit(m.Run())
}

// answer is what the scripted server does with one request.
type answer struct {
	result string // JSON of the result ("" means null)
	code   int    // not 0: answer an error with this code
	msg    string
	silent bool // never answer
	die    bool // close the connection instead of answering
}

// script is a scripted server: answers decides the answer to the n-th request
// (from 1) of a method. initialize and shutdown are answered by the server
// itself; caps is the capabilities object it advertises.
type script struct {
	caps    string
	answers func(method string, n int) answer

	mu       sync.Mutex
	requests []string // methods of the requests received, initialize and shutdown left out
	notes    []string // methods of the notifications received
	// cancelled is closed when the first $/cancelRequest arrives.
	cancelled  chan struct{}
	cancelOnce sync.Once
}

func (s *script) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func (s *script) notified() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.notes...)
}

const allCaps = `{"documentSymbolProvider":true,"hoverProvider":true,"referencesProvider":true,"callHierarchyProvider":true}`

func frame(body string) string {
	return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
}

// serve answers the client's messages until its input ends or an answer says die.
func (s *script) serve(in io.ReadCloser, out io.WriteCloser) {
	defer out.Close()
	defer in.Close()
	br := bufio.NewReader(in)
	seen := map[string]int{}
	for {
		n := 0
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if v, ok := strings.CutPrefix(line, "Content-Length:"); ok {
				n, _ = strconv.Atoi(strings.TrimSpace(v))
			}
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(br, body); err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(body, &m) != nil {
			continue
		}
		if len(m.ID) == 0 {
			s.mu.Lock()
			s.notes = append(s.notes, m.Method)
			s.mu.Unlock()
			if m.Method == "$/cancelRequest" {
				s.cancelOnce.Do(func() { close(s.cancelled) })
			}
			if m.Method == "exit" {
				return
			}
			continue
		}
		var a answer
		switch m.Method {
		case "initialize":
			a.result = `{"capabilities":` + s.caps + `,"serverInfo":{"name":"scripted","version":"1.2"}}`
		case "shutdown":
		default:
			seen[m.Method]++
			s.mu.Lock()
			s.requests = append(s.requests, m.Method)
			s.mu.Unlock()
			if s.answers != nil {
				a = s.answers(m.Method, seen[m.Method])
			}
		}
		switch {
		case a.die:
			return
		case a.silent:
		case a.code != 0:
			fmt.Fprint(out, frame(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q}}`, m.ID, a.code, a.msg)))
		default:
			if a.result == "" {
				a.result = "null"
			}
			fmt.Fprint(out, frame(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, m.ID, a.result)))
		}
	}
}

// givenScriptedServer starts s on pipes and returns an initialized client
// whose requests time out after timeout.
func givenScriptedServer(t *testing.T, s *script, timeout time.Duration) *lsp.Client {
	t.Helper()
	if s.caps == "" {
		s.caps = allCaps
	}
	s.cancelled = make(chan struct{})
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	go s.serve(sr, sw)
	cl := lsp.NewClient(cr, cw, lsp.Spec{RequestTimeout: timeout, StartupTimeout: 10 * time.Second})
	t.Cleanup(cl.Close)
	if err := cl.Initialize(context.Background(), t.TempDir()); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	return cl
}

// givenServerProcess launches the fake language server as a process of its
// own, with the given CODE_INDEX_FAKE_LSP options and any further environment
// entries, initialized for root.
func givenServerProcess(t *testing.T, options, root string, env ...string) *lsp.Client {
	t.Helper()
	cl, err := lsp.Start(lsp.Spec{
		Command: os.Args[0], Dir: root,
		Env:            append([]string{envServe + "=1", "CODE_INDEX_FAKE_LSP=" + options}, env...),
		RequestTimeout: 10 * time.Second, StartupTimeout: 20 * time.Second,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(cl.Close)
	if err := cl.Initialize(context.Background(), root); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	return cl
}
