package lsp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/lsp"
)

// The client launches a server process, talks to it, keeps the tail of its
// stderr and shuts it down.
func TestStartTalksToAServerProcess(t *testing.T) {
	root := t.TempDir()
	src := "# Says hello.\nfunction Hello {\n}\n"
	file := filepath.Join(root, "a.ps1")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cl := givenServerProcess(t, "junk,refs", root)
	if cl.ServerName != "fake-lsp" || cl.ServerVersion != "0" {
		t.Errorf("server info = %q %q", cl.ServerName, cl.ServerVersion)
	}
	if c := cl.Capabilities(); !c.DocumentSymbol || !c.Hover || !c.References || c.CallHierarchy {
		t.Errorf("capabilities = %+v", c)
	}
	uri := lsp.PathToURI(file)
	if err := cl.DidOpen(uri, "powershell", 1, src); err != nil {
		t.Fatal(err)
	}
	syms, err := cl.DocumentSymbols(ctx, uri)
	if err != nil || len(syms) != 1 || syms[0].Name != "Hello" {
		t.Fatalf("symbols = %+v, %v", syms, err)
	}
	if err := cl.DidClose(uri); err != nil {
		t.Fatal(err)
	}
	var re *lsp.RPCError
	if _, err := cl.DocumentSymbols(ctx, uri); !errors.As(err, &re) || re.Code != -32602 {
		t.Errorf("documentSymbol after didClose: %v", err)
	}
	if got := cl.Stderr(); got != firstWords+"\n"+lastWords {
		t.Errorf("stderr tail = %q", got)
	}
	cl.Close()
	cl.Close() // closing twice is harmless
	if err := cl.Call(ctx, "textDocument/documentSymbol", nil, nil); err == nil {
		t.Error("a request after Close succeeded")
	}
}

// givenDyingServer is a server process that exits when asked for the symbols
// of the file it returns the URI of.
func givenDyingServer(t *testing.T, env ...string) (*lsp.Client, string) {
	t.Helper()
	root := t.TempDir()
	file := filepath.Join(root, "boom.ps1")
	if err := os.WriteFile(file, []byte("function F {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cl := givenServerProcess(t, "diepath=boom", root, env...)
	uri := lsp.PathToURI(file)
	cl.DidOpen(uri, "powershell", 1, "function F {\n}\n")
	return cl, uri
}

// A server that exits in the middle of a request fails it with ErrClosed, and
// the error carries the last line the server wrote to stderr, not the first.
func TestServerProcessDyingNamesItsLastWords(t *testing.T) {
	cl, uri := givenDyingServer(t)
	_, err := cl.DocumentSymbols(context.Background(), uri)
	if !errors.Is(err, lsp.ErrClosed) {
		t.Fatalf("err = %v, want ErrClosed", err)
	}
	if !strings.HasSuffix(err.Error(), "(stderr: "+lastWords+")") || !strings.HasPrefix(err.Error(), "textDocument/documentSymbol: ") {
		t.Errorf("error = %q, want the request and the last stderr line", err)
	}
	if strings.Contains(err.Error(), firstWords) {
		t.Errorf("error = %q carries the first stderr line", err)
	}
	if got := cl.Stderr(); got != firstWords+"\n"+lastWords {
		t.Errorf("stderr = %q, want both lines", got)
	}
}

// Only the last 4 KiB of what a server writes to stderr are kept.
func TestStderrKeepsOnlyTheLastFourKiB(t *testing.T) {
	const lines = 1000 // 17 bytes each: far more than 4 KiB
	cl, uri := givenDyingServer(t, envNoise+"="+strconv.Itoa(lines))
	_, err := cl.DocumentSymbols(context.Background(), uri)
	if !errors.Is(err, lsp.ErrClosed) || !strings.HasSuffix(err.Error(), "(stderr: "+lastWords+")") {
		t.Fatalf("err = %v, want ErrClosed with the last stderr line", err)
	}
	got := cl.Stderr()
	// everything written, as the server wrote it
	var all strings.Builder
	all.WriteString(firstWords + "\n")
	for i := 1; i <= lines; i++ {
		all.WriteString(noiseLine(i) + "\n")
	}
	all.WriteString(lastWords + "\n")
	whole := all.String()
	if want := strings.TrimSpace(whole[len(whole)-4096:]); got != want {
		t.Errorf("stderr holds %d bytes ending in %q, want the last 4096 bytes written (%d after trimming)", len(got), got[max(0, len(got)-40):], len(want))
	}
	if len(got) > 4096 || len(got) < 4000 {
		t.Errorf("stderr holds %d bytes, want just under 4096", len(got))
	}
	if strings.Contains(got, firstWords) || strings.Contains(got, noiseLine(1)) || !strings.Contains(got, noiseLine(lines)) {
		t.Errorf("stderr must hold the end of the output, not its start")
	}
}

// "The server is starting" is recognized by the error code alone
// (ServerNotInitialized, ContentModified) and by the message alone; the
// request is sent again and its answer returned.
func TestCallRetriesByCodeAloneAndByMessageAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		msg  string
	}{
		{"ServerNotInitialized", -32002, "x"},
		{"ContentModified", -32801, "x"},
		{"message", -32000, "the workspace is still starting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &script{answers: func(method string, n int) answer {
				if n == 1 {
					return answer{code: tc.code, msg: tc.msg}
				}
				return answer{result: `{"ok":true}`}
			}}
			cl := givenScriptedServer(t, s, 5*time.Second)
			var got struct {
				OK bool `json:"ok"`
			}
			if err := cl.Call(context.Background(), "workspace/symbol", nil, &got); err != nil || !got.OK {
				t.Fatalf("Call = %v, result %+v; want success on the second attempt", err, got)
			}
			if r := s.received(); len(r) != 2 || r[0] != "workspace/symbol" || r[1] != "workspace/symbol" {
				t.Errorf("the server received %v, want the request twice", r)
			}
		})
	}
	// neighbouring codes with a message that says nothing are not retried
	for _, code := range []int{-32003, -32001, -32800, -32802} {
		s := &script{answers: func(string, int) answer { return answer{code: code, msg: "x"} }}
		cl := givenScriptedServer(t, s, 5*time.Second)
		err := cl.Call(context.Background(), "workspace/symbol", nil, nil)
		var re *lsp.RPCError
		if !errors.As(err, &re) || re.Code != code || len(s.received()) != 1 {
			t.Errorf("code %d: err = %v after %d request(s), want the error after one", code, err, len(s.received()))
		}
	}
}

func TestStartReportsACommandThatIsNotThere(t *testing.T) {
	_, err := lsp.Start(lsp.Spec{Command: "no-such-language-server-anywhere"})
	if err == nil || !strings.Contains(err.Error(), `"no-such-language-server-anywhere" not found on PATH`) {
		t.Fatalf("err = %v", err)
	}
	// found, but not something that can run
	dir := t.TempDir()
	name := "broken-server"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("not a program"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if cl, err := lsp.Start(lsp.Spec{Command: "broken-server"}); err == nil {
		cl.Close()
		t.Fatal("started a file that is no program")
	} else if !strings.Contains(err.Error(), "start broken-server") {
		t.Errorf("err = %v", err)
	}
}

func TestRangeContains(t *testing.T) {
	r := lsp.Range{Start: lsp.Position{Line: 2, Character: 4}, End: lsp.Position{Line: 5, Character: 1}}
	for _, c := range []struct {
		p    lsp.Position
		want bool
	}{
		{lsp.Position{Line: 2, Character: 4}, true},  // the first position
		{lsp.Position{Line: 5, Character: 1}, true},  // the last position
		{lsp.Position{Line: 3, Character: 99}, true}, // any column of an inner line
		{lsp.Position{Line: 2, Character: 3}, false}, // before the start on its line
		{lsp.Position{Line: 5, Character: 2}, false}, // after the end on its line
		{lsp.Position{Line: 1, Character: 9}, false},
		{lsp.Position{Line: 6, Character: 0}, false},
	} {
		if got := r.Contains(c.p); got != c.want {
			t.Errorf("Contains(%+v) = %v", c.p, got)
		}
	}
	inner := lsp.Range{Start: lsp.Position{Line: 3}, End: lsp.Position{Line: 4, Character: 7}}
	overlap := lsp.Range{Start: lsp.Position{Line: 4}, End: lsp.Position{Line: 6}}
	if !r.ContainsRange(inner) || !r.ContainsRange(r) || r.ContainsRange(overlap) || inner.ContainsRange(r) {
		t.Error("ContainsRange: an inner range and the range itself are inside, an overlapping or outer one is not")
	}
}

func TestKindNameAndSameFile(t *testing.T) {
	for k, want := range map[int]string{1: "file", 5: "class", 12: "function", 26: "typeparameter", 0: "unknown", 27: "unknown", -1: "unknown"} {
		if got := lsp.KindName(k); got != want {
			t.Errorf("KindName(%d) = %q, want %q", k, got, want)
		}
	}
	p := filepath.Join(t.TempDir(), "a b.sh")
	uri := lsp.PathToURI(p)
	if !lsp.SameFile(uri, strings.ReplaceAll(uri, "%20", " ")) {
		t.Error("an encoded and a plain space name the same file")
	}
	if lsp.SameFile(uri, uri+"x") {
		t.Error("different paths are the same file")
	}
	// URIs that do not parse as file URIs are compared as text
	if !lsp.SameFile("untitled:Untitled-1", "untitled:Untitled-1") || lsp.SameFile("untitled:Untitled-1", "untitled:Untitled-2") {
		t.Error("non-file URIs must compare as text")
	}
	if _, err := lsp.URIToPath("file://%zz"); err == nil {
		t.Error("an unparsable URI was converted")
	}
}

func TestParseDocumentSymbolsAndHoverShapes(t *testing.T) {
	for _, raw := range []string{"", "null"} {
		if syms, err := lsp.ParseDocumentSymbols(json.RawMessage(raw)); err != nil || syms != nil {
			t.Errorf("ParseDocumentSymbols(%q) = %v, %v", raw, syms, err)
		}
	}
	if _, err := lsp.ParseDocumentSymbols(json.RawMessage(`{"name":"not an array"}`)); err == nil {
		t.Error("an object was accepted as a symbol list")
	}
	// a hierarchical symbol without a selection range selects its whole range;
	// a symbol with neither range nor location still has its name and kind
	syms, err := lsp.ParseDocumentSymbols(json.RawMessage(`[
		{"name":"A","detail":"d","kind":5,"range":{"start":{"line":1,"character":0},"end":{"line":2,"character":0}}},
		{"name":"B","kind":99}]`))
	if err != nil || len(syms) != 2 {
		t.Fatalf("symbols = %+v, %v", syms, err)
	}
	if syms[0].SelectionRange != syms[0].Range || syms[0].Range.End.Line != 2 || syms[0].Detail != "d" || syms[0].Kind != "class" {
		t.Errorf("symbol A = %+v", syms[0])
	}
	if syms[1].Name != "B" || syms[1].Kind != "unknown" || syms[1].Range != (lsp.Range{}) {
		t.Errorf("symbol B = %+v", syms[1])
	}

	for raw, want := range map[string]string{
		``:                         "",
		`{"contents":null}`:        "",
		`{"contents":""}`:          "",
		`{"contents":17}`:          "",
		`[1,2]`:                    "",
		`{"contents":[" a ","b"]}`: "a \n\nb",
		`{"contents":{"language":"go","value":"func F()"}}`: "```go\nfunc F()\n```",
		`{"contents":{"kind":"plaintext","value":"plain"}}`: "plain",
		`{"contents":[{"value":7}, "kept"]}`:                "kept",
	} {
		if got := lsp.HoverText(json.RawMessage(raw)); got != want {
			t.Errorf("HoverText(%s) = %q, want %q", raw, got, want)
		}
	}
	for text, want := range map[string][2]string{
		"":                            {"", ""},
		"\n\nfirst line\nrest":        {"first line", "rest"},
		"```\nsig\n```\n---\n\n\ndoc": {"sig", "doc"},
		"```\na\n```\n```\nb\n```\nc": {"a", "```\nb\n```\nc"},
	} {
		if sig, doc := lsp.ParseHover(text); sig != want[0] || doc != want[1] {
			t.Errorf("ParseHover(%q) = %q, %q; want %q, %q", text, sig, doc, want[0], want[1])
		}
	}
}

// Servers that answer references with LocationLink entries are understood,
// and null means no references.
func TestReferencesLocationLinksAndNull(t *testing.T) {
	s := &script{answers: func(method string, n int) answer {
		if n == 1 {
			return answer{result: `[{"targetUri":"file:///ws/c.ps1","targetRange":{"start":{"line":1,"character":0},"end":{"line":9,"character":0}},"targetSelectionRange":{"start":{"line":3,"character":2},"end":{"line":3,"character":5}}},
				{"uri":"file:///ws/d.ps1","range":{"start":{"line":8,"character":1},"end":{"line":8,"character":4}}}]`}
		}
		return answer{}
	}}
	cl := givenScriptedServer(t, s, 5*time.Second)
	ctx := context.Background()
	locs, err := cl.References(ctx, "file:///ws/a.ps1", lsp.Position{})
	if err != nil || len(locs) != 2 {
		t.Fatalf("locations = %+v, %v", locs, err)
	}
	if locs[0].URI != "file:///ws/c.ps1" || locs[0].Range.Start != (lsp.Position{Line: 3, Character: 2}) {
		t.Errorf("location link = %+v, want the target's selection range", locs[0])
	}
	if locs[1].URI != "file:///ws/d.ps1" || locs[1].Range.Start.Line != 8 {
		t.Errorf("plain location = %+v", locs[1])
	}
	if locs, err := cl.References(ctx, "file:///ws/a.ps1", lsp.Position{}); err != nil || locs != nil {
		t.Errorf("null result = %+v, %v", locs, err)
	}
}

// The reader skips what is not a message and survives a notification and a
// stray response; a frame with an impossible length ends the connection.
func TestReaderSkipsStrayOutputAndStopsOnABadFrame(t *testing.T) {
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	// every message the client writes arrives as one read; asked reports each
	asked := make(chan string, 16)
	go func() {
		buf := make([]byte, 1<<16)
		for {
			n, err := sr.Read(buf)
			if err != nil {
				return
			}
			asked <- string(buf[:n])
		}
	}()
	cl := lsp.NewClient(cr, cw, lsp.Spec{RequestTimeout: 5 * time.Second})
	done := make(chan error, 1)
	go func() { done <- cl.Call(context.Background(), "first", nil, nil) }()
	if req := <-asked; !strings.Contains(req, `"method":"first"`) {
		t.Fatalf("the client wrote %q", req)
	}
	go func() {
		io.WriteString(sw, "log line on stdout\r\n")
		io.WriteString(sw, frame(`this body is not JSON`))
		io.WriteString(sw, frame(`{"jsonrpc":"2.0","method":"window/logMessage","params":{"message":"hi"}}`))
		io.WriteString(sw, frame(`{"jsonrpc":"2.0","id":4242,"result":"nobody asked"}`))
		io.WriteString(sw, "Content-Length: 12\r\nContent-Type: application/vscode-jsonrpc\r\n\r\n")
		io.WriteString(sw, `{"jsonrpc":0`) // twelve bytes, not valid JSON
		io.WriteString(sw, frame(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	}()
	if err := <-done; err != nil {
		t.Fatalf("the request after the stray output failed: %v", err)
	}
	go func() { done <- cl.Call(context.Background(), "second", nil, nil) }()
	if req := <-asked; !strings.Contains(req, `"method":"second"`) {
		t.Fatalf("the client wrote %q", req)
	}
	go io.WriteString(sw, "Content-Length: 99999999999999999999\r\n\r\n")
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "bad Content-Length") || errors.Is(err, lsp.ErrClosed) {
		t.Fatalf("err = %v, want a bad Content-Length error", err)
	}
	// the connection stays failed
	if err := cl.Call(context.Background(), "third", nil, nil); err == nil || !strings.Contains(err.Error(), "bad Content-Length") {
		t.Errorf("a later request: %v", err)
	}
	sw.Close()
}

// A caller that gives up while the server is still starting gets its own
// context's error, not a timeout. The caller gives up as soon as the server
// has the first request, well inside the wait before the second.
func TestCallStopsRetryingWhenTheCallerGivesUp(t *testing.T) {
	arrived := make(chan struct{})
	var once sync.Once
	s := &script{answers: func(string, int) answer {
		once.Do(func() { close(arrived) })
		return answer{code: -32002, msg: "not ready"}
	}}
	cl := givenScriptedServer(t, s, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-arrived
		cancel()
	}()
	err := cl.Call(ctx, "workspace/symbol", nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the caller's cancellation", err)
	}
	if n := len(s.received()); n < 1 || n > 2 {
		t.Errorf("the server saw %d requests", n)
	}
}
