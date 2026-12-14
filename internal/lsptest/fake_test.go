package lsptest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/lsp"
	"github.com/wamra/code-index/internal/lsptest"
)

const widgets = `# Returns a widget.
# Second line.
function Get-Widget {
    Open
}

class Box {
    function Open {
    }
}
build_all() {
    Get-Widget
}
`

// workspace writes the files (relative path to text) under a new root.
func workspace(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, text := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// serve starts the fake on pipes and returns an initialized client for root.
func serve(t *testing.T, o lsptest.Options, root string) *lsp.Client {
	t.Helper()
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	go func() {
		lsptest.Serve(sr, sw, o)
		sw.Close() // the server is gone: its stdout ends
		sr.Close() // and nothing reads its stdin any more
	}()
	cl := lsp.NewClient(cr, cw, lsp.Spec{RequestTimeout: 5 * time.Second, StartupTimeout: 10 * time.Second})
	t.Cleanup(cl.Close)
	if err := cl.Initialize(context.Background(), root); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	return cl
}

// open sends didOpen for a file of the workspace and returns its URI.
func open(t *testing.T, cl *lsp.Client, root, rel string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	uri := lsp.PathToURI(p)
	if err := cl.DidOpen(uri, "powershell", 1, string(b)); err != nil {
		t.Fatal(err)
	}
	return uri
}

func rpcCode(err error) int {
	var re *lsp.RPCError
	if errors.As(err, &re) {
		return re.Code
	}
	return 0
}

func TestParseOptions(t *testing.T) {
	cases := map[string]lsptest.Options{
		"":                                      {},
		"flat":                                  {Flat: true},
		"junk":                                  {Junk: "fake language server banner: not an LSP message\n"},
		"emptyfirst=2":                          {EmptyFirst: 2},
		"starting=3":                            {Starting: 3},
		"nohover,nodocsymbol":                   {NoHover: true, NoDocSymbol: true},
		"refs":                                  {Refs: true},
		"refsfail":                              {Refs: true, RefsFail: true},
		"callhier":                              {CallHier: true},
		"callhierfail":                          {CallHier: true, CallHierFail: true},
		"diepath=boom":                          {DiePath: "boom"},
		"failpath=bad.ps1":                      {FailPath: "bad.ps1"},
		"config=4":                              {AskConfig: 4},
		"initdelay=25":                          {InitDelayMS: 25},
		" flat , refs ,starting=1, unknown=9, ": {Flat: true, Refs: true, Starting: 1},
	}
	for in, want := range cases {
		if got := lsptest.ParseOptions(in); !reflect.DeepEqual(got, want) {
			t.Errorf("ParseOptions(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestSymbolsHierarchicalAndFlat(t *testing.T) {
	root := workspace(t, map[string]string{"a.ps1": widgets})
	ctx := context.Background()

	cl := serve(t, lsptest.Options{}, root)
	if cl.ServerName != "fake-lsp" {
		t.Errorf("server name = %q", cl.ServerName)
	}
	if c := cl.Capabilities(); !c.DocumentSymbol || !c.Hover || c.References || c.CallHierarchy {
		t.Errorf("default capabilities = %+v", c)
	}
	uri := open(t, cl, root, "a.ps1")
	syms, err := cl.DocumentSymbols(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	if len(syms) != 3 || syms[0].Name != "Get-Widget" || syms[1].Name != "Box" || syms[2].Name != "build_all" {
		t.Fatalf("top level = %+v", syms)
	}
	if syms[0].Kind != "function" || syms[1].Kind != "class" || syms[2].Kind != "function" {
		t.Errorf("kinds = %s %s %s", syms[0].Kind, syms[1].Kind, syms[2].Kind)
	}
	if len(syms[1].Children) != 1 || syms[1].Children[0].Name != "Open" {
		t.Errorf("Box children = %+v", syms[1].Children)
	}
	// the range runs from the declaration to its closing brace, the selection covers the name
	if got, want := syms[0].Range, (lsp.Range{Start: lsp.Position{Line: 2}, End: lsp.Position{Line: 4, Character: 1}}); got != want {
		t.Errorf("Get-Widget range = %+v, want %+v", got, want)
	}
	if got, want := syms[0].SelectionRange, (lsp.Range{Start: lsp.Position{Line: 2, Character: 9}, End: lsp.Position{Line: 2, Character: 19}}); got != want {
		t.Errorf("Get-Widget selection = %+v, want %+v", got, want)
	}

	flat := serve(t, lsptest.Options{Flat: true}, root)
	uri = open(t, flat, root, "a.ps1")
	syms, err = flat.DocumentSymbols(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range syms {
		names = append(names, s.ContainerName+"/"+s.Name)
		if len(s.Children) != 0 {
			t.Errorf("flat symbol %s has children", s.Name)
		}
	}
	if got := strings.Join(names, " "); got != "/Get-Widget /Box Box/Open /build_all" {
		t.Errorf("flat symbols = %s", got)
	}
}

func TestHover(t *testing.T) {
	root := workspace(t, map[string]string{"a.ps1": widgets})
	ctx := context.Background()
	cl := serve(t, lsptest.Options{}, root)
	uri := open(t, cl, root, "a.ps1")
	h, err := cl.Hover(ctx, uri, lsp.Position{Line: 2, Character: 9})
	if err != nil {
		t.Fatal(err)
	}
	if sig, doc := lsp.ParseHover(h); sig != "function Get-Widget" || doc != "Returns a widget. Second line." {
		t.Errorf("documented symbol: sig %q doc %q", sig, doc)
	}
	h, err = cl.Hover(ctx, uri, lsp.Position{Line: 6, Character: 6}) // Box: no comment above
	if sig, doc := lsp.ParseHover(h); err != nil || sig != "function Box" || doc != "" {
		t.Errorf("undocumented symbol: sig %q doc %q err %v", sig, doc, err)
	}
	if h, err := cl.Hover(ctx, uri, lsp.Position{Line: 3, Character: 4}); err != nil || h != "" {
		t.Errorf("hover off a declaration = %q, %v; want empty", h, err)
	}
}

func TestDocumentsMustBeOpen(t *testing.T) {
	root := workspace(t, map[string]string{"a.ps1": widgets})
	ctx := context.Background()
	var opened []string
	cl := serve(t, lsptest.Options{Refs: true, CallHier: true, OpenCalls: &opened}, root)
	uri := lsp.PathToURI(filepath.Join(root, "a.ps1"))
	at := lsp.Position{Line: 2, Character: 9}
	notOpen := func(what string, err error) {
		t.Helper()
		if rpcCode(err) != -32602 || !strings.Contains(err.Error(), "document not open") {
			t.Errorf("%s on a document that is not open: %v", what, err)
		}
	}
	_, err := cl.DocumentSymbols(ctx, uri)
	notOpen("documentSymbol", err)
	_, err = cl.Hover(ctx, uri, at)
	notOpen("hover", err)
	_, err = cl.References(ctx, uri, at)
	notOpen("references", err)
	_, err = cl.PrepareCallHierarchy(ctx, uri, at)
	notOpen("prepareCallHierarchy", err)

	open(t, cl, root, "a.ps1")
	if syms, err := cl.DocumentSymbols(ctx, uri); err != nil || len(syms) != 3 {
		t.Fatalf("after didOpen: %+v, %v", syms, err)
	}
	if len(opened) != 1 || opened[0] != uri {
		t.Errorf("OpenCalls = %v", opened)
	}
	if err := cl.DidClose(uri); err != nil {
		t.Fatal(err)
	}
	_, err = cl.DocumentSymbols(ctx, uri)
	notOpen("documentSymbol after didClose", err)
}

func TestCapabilityOptions(t *testing.T) {
	root := workspace(t, nil)
	cases := []struct {
		o    lsptest.Options
		want lsp.Capabilities
	}{
		{lsptest.Options{NoHover: true}, lsp.Capabilities{DocumentSymbol: true}},
		{lsptest.Options{NoDocSymbol: true}, lsp.Capabilities{Hover: true}},
		{lsptest.Options{Refs: true}, lsp.Capabilities{DocumentSymbol: true, Hover: true, References: true}},
		{lsptest.Options{CallHier: true}, lsp.Capabilities{DocumentSymbol: true, Hover: true, CallHierarchy: true}},
	}
	for _, c := range cases {
		if got := serve(t, c.o, root).Capabilities(); got != c.want {
			t.Errorf("%+v: capabilities %+v, want %+v", c.o, got, c.want)
		}
	}
}

func TestStartingEmptyFirstAndFailPath(t *testing.T) {
	root := workspace(t, map[string]string{"a.ps1": widgets, "bad.ps1": widgets})
	ctx := context.Background()

	// one "server is starting" answer, which the client retries
	cl := serve(t, lsptest.Options{Starting: 1}, root)
	uri := open(t, cl, root, "a.ps1")
	var raw json.RawMessage
	if syms, err := cl.DocumentSymbols(ctx, uri); err != nil || len(syms) != 3 {
		t.Errorf("after one starting answer: %+v, %v", syms, err)
	}

	// the first two answers are empty, the third has the symbols
	cl = serve(t, lsptest.Options{EmptyFirst: 2}, root)
	uri = open(t, cl, root, "a.ps1")
	var counts []int
	for i := 0; i < 3; i++ {
		syms, err := cl.DocumentSymbols(ctx, uri)
		if err != nil {
			t.Fatal(err)
		}
		counts = append(counts, len(syms))
	}
	if fmt.Sprint(counts) != "[0 0 3]" {
		t.Errorf("symbol counts with EmptyFirst 2 = %v", counts)
	}

	// documentSymbol fails for the marked path only; hover still answers there
	cl = serve(t, lsptest.Options{FailPath: "bad"}, root)
	good, bad := open(t, cl, root, "a.ps1"), open(t, cl, root, "bad.ps1")
	if _, err := cl.DocumentSymbols(ctx, bad); rpcCode(err) != -32603 {
		t.Errorf("FailPath: %v", err)
	}
	if syms, err := cl.DocumentSymbols(ctx, good); err != nil || len(syms) != 3 {
		t.Errorf("other path with FailPath: %+v, %v", syms, err)
	}
	if h, err := cl.Hover(ctx, bad, lsp.Position{Line: 2, Character: 9}); err != nil || h == "" {
		t.Errorf("hover on the FailPath document: %q, %v", h, err)
	}

	// a method the fake does not know answers null
	if err := cl.Call(ctx, "workspace/symbol", map[string]any{"query": "x"}, &raw); err != nil || string(raw) != "null" {
		t.Errorf("unknown method: %s, %v", raw, err)
	}
}

func TestReferencesScanTheWorkspace(t *testing.T) {
	root := workspace(t, map[string]string{
		"a.ps1":            "function Alpha {\n  Beta\n}\nfunction Beta {\n}\n",
		"sub/b.ps1":        "# Beta is called here\nBeta; Beta-Gamma\nfunction Beta {\n}\n",
		".git/c.ps1":       "Beta\n",
		".index/d.ps1":     "Beta\n",
		"sub/.Wammy/e.ps1": "Beta\n",
	})
	ctx := context.Background()
	cl := serve(t, lsptest.Options{Refs: true}, root)
	uri := open(t, cl, root, "a.ps1")
	locs, err := cl.References(ctx, uri, lsp.Position{Line: 3, Character: 9})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range locs {
		p, _ := lsp.URIToPath(l.URI)
		rel, _ := filepath.Rel(root, p)
		got = append(got, fmt.Sprintf("%s:%d:%d-%d", filepath.ToSlash(rel), l.Range.Start.Line, l.Range.Start.Character, l.Range.End.Character))
	}
	// whole words only (not Beta-Gamma), no declaration, nothing under .git, .index or .Wammy
	want := "a.ps1:1:2-6 sub/b.ps1:0:2-6 sub/b.ps1:1:0-4"
	if strings.Join(got, " ") != want {
		t.Errorf("references = %v, want %s", got, want)
	}
	// no identifier at the position, or a line past the end: no references
	for _, at := range []lsp.Position{{Line: 0, Character: 15}, {Line: 99}} {
		if locs, err := cl.References(ctx, uri, at); err != nil || len(locs) != 0 {
			t.Errorf("references at %+v = %+v, %v", at, locs, err)
		}
	}

	fail := serve(t, lsptest.Options{RefsFail: true, Refs: true}, root)
	uri = open(t, fail, root, "a.ps1")
	if _, err := fail.References(ctx, uri, lsp.Position{Line: 3, Character: 9}); rpcCode(err) != -32603 {
		t.Errorf("RefsFail: %v", err)
	}
}

func TestCallHierarchyGroupsCallsByCaller(t *testing.T) {
	root := workspace(t, map[string]string{
		"a.ps1": "function Alpha {\n  Beta\n  Beta\n}\nfunction Beta {\n}\n",
		"b.ps1": "Beta\nfunction Gamma {\n  Beta\n}\n",
	})
	ctx := context.Background()
	cl := serve(t, lsptest.Options{CallHier: true}, root)
	uri := open(t, cl, root, "a.ps1")
	items, err := cl.PrepareCallHierarchy(ctx, uri, lsp.Position{Line: 4, Character: 9})
	if err != nil || len(items) != 1 || items[0].Name != "Beta" || items[0].Kind != 12 || string(items[0].Data) != `{"fake":"Beta"}` {
		t.Fatalf("prepare = %+v, %v", items, err)
	}
	if items, err := cl.PrepareCallHierarchy(ctx, uri, lsp.Position{Line: 1, Character: 2}); err != nil || len(items) != 0 {
		t.Errorf("prepare at a call site = %+v, %v", items, err)
	}
	calls, err := cl.IncomingCalls(ctx, items[0])
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range calls {
		p, _ := lsp.URIToPath(c.From.URI)
		var lines []string
		for _, r := range c.FromRanges {
			lines = append(lines, strconv.Itoa(r.Start.Line))
		}
		got = append(got, fmt.Sprintf("%s#%s@%s", filepath.Base(p), c.From.Name, strings.Join(lines, ",")))
	}
	// Alpha calls twice (one caller, two ranges); the call outside any function
	// in b.ps1 is attributed to the file; Gamma calls once
	want := "a.ps1#Alpha@1,2 b.ps1#b.ps1@0 b.ps1#Gamma@2"
	if strings.Join(got, " ") != want {
		t.Errorf("incoming calls = %v, want %s", got, want)
	}
	if calls[1].From.Kind != 1 {
		t.Errorf("file-level caller kind = %d, want 1 (file)", calls[1].From.Kind)
	}

	fail := serve(t, lsptest.Options{CallHier: true, CallHierFail: true}, root)
	uri = open(t, fail, root, "a.ps1")
	items, err = fail.PrepareCallHierarchy(ctx, uri, lsp.Position{Line: 4, Character: 9})
	if err != nil || len(items) != 1 {
		t.Fatalf("prepare with CallHierFail = %+v, %v", items, err)
	}
	if _, err := fail.IncomingCalls(ctx, items[0]); rpcCode(err) != -32603 {
		t.Errorf("CallHierFail: %v", err)
	}
}

// The server exits when a request for the marked path arrives; the client
// sees the connection close.
func TestDiePath(t *testing.T) {
	root := workspace(t, map[string]string{"a.ps1": widgets, "boom.ps1": widgets})
	ctx := context.Background()
	at := lsp.Position{Line: 2, Character: 9}
	requests := map[string]func(cl *lsp.Client, uri string) error{
		"documentSymbol": func(cl *lsp.Client, uri string) error { _, err := cl.DocumentSymbols(ctx, uri); return err },
		"references":     func(cl *lsp.Client, uri string) error { _, err := cl.References(ctx, uri, at); return err },
		"prepareCallHierarchy": func(cl *lsp.Client, uri string) error {
			_, err := cl.PrepareCallHierarchy(ctx, uri, at)
			return err
		},
	}
	for name, request := range requests {
		cl := serve(t, lsptest.Options{DiePath: "boom", Refs: true, CallHier: true}, root)
		good, boom := open(t, cl, root, "a.ps1"), open(t, cl, root, "boom.ps1")
		if err := request(cl, good); err != nil {
			t.Errorf("%s on another path: %v", name, err)
		}
		if err := request(cl, boom); !errors.Is(err, lsp.ErrClosed) {
			t.Errorf("%s on the DiePath document: %v, want the connection closed", name, err)
		}
	}
}

func TestConfigurationRequestAndInitDelay(t *testing.T) {
	root := workspace(t, nil)
	got := make(chan json.RawMessage, 1)
	start := time.Now()
	serve(t, lsptest.Options{AskConfig: 2, InitDelayMS: 60, ConfigReply: func(raw json.RawMessage) { got <- raw }}, root)
	if d := time.Since(start); d < 60*time.Millisecond {
		t.Errorf("initialize answered after %v, InitDelayMS is 60", d)
	}
	select {
	case raw := <-got:
		if string(raw) != "[null,null]" {
			t.Errorf("configuration reply = %s", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the client's answer to workspace/configuration never reached ConfigReply")
	}
}

// frame is one message with its header, as a client writes it.
func frame(body string) string {
	return fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
}

// A raw exchange: the banner comes first, a body that is not JSON is skipped,
// a notification of an unknown method gets no answer, exit ends the server.
func TestServeRawFrames(t *testing.T) {
	in := frame(`this is not json`) +
		frame(`{"jsonrpc":"2.0","method":"$/unknownNotification"}`) +
		frame(`{"jsonrpc":"2.0","id":7,"method":"shutdown"}`) +
		frame(`{"jsonrpc":"2.0","method":"exit"}`) +
		frame(`{"jsonrpc":"2.0","id":8,"method":"shutdown"}`)
	var out strings.Builder
	lsptest.Serve(strings.NewReader(in), &out, lsptest.Options{Junk: "banner\n"})
	got := out.String()
	if !strings.HasPrefix(got, "banner\nContent-Length: ") {
		t.Fatalf("output does not start with the banner and a header: %q", got)
	}
	br := bufio.NewReader(strings.NewReader(strings.TrimPrefix(got, "banner\n")))
	var bodies []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			break
		}
		n, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Content-Length:")))
		br.ReadString('\n')
		body := make([]byte, n)
		if _, err := io.ReadFull(br, body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(body))
	}
	if len(bodies) != 1 || bodies[0] != `{"id":7,"jsonrpc":"2.0","result":null}` {
		t.Errorf("answers = %q, want only the shutdown answer of id 7", bodies)
	}

	// input that ends inside a body ends the server without an answer
	out.Reset()
	lsptest.Serve(strings.NewReader("Content-Length: 50\r\n\r\n{\"id\":1"), &out, lsptest.Options{})
	if out.Len() != 0 {
		t.Errorf("truncated input answered %q", out.String())
	}
}
