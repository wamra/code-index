package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/lsp"
)

const realUsageTypesGo = `package usage

type Mode int

const MaxSize = 10

var DefaultName = "x"

type Rect struct {
	W, H float64
	Tag  string
}

type Counter struct{ N int }

func (c *Counter) Inc() { c.N++ }

func Make(w, h float64) Rect { return Rect{W: w, H: h, Tag: DefaultName} }

func Total(rs []Rect) float64 {
	t := 0.0
	for _, r := range rs {
		t += r.W * r.H
	}
	if len(rs) > MaxSize {
		t = 0
	}
	return t
}
`

const realUsageUseGo = `package usage

func Use() {
	var c Counter
	c.N = 5
	c.Inc()
	r := Make(1, 2)
	r.W = 3
	_ = Total([]Rect{r, {W: 1}})
	var m Mode = MaxSize
	_ = m
	DefaultName = "y"
}
`

// TestRealGoplsUsagesMatchGoplsOwnReferences indexes a Go module with a real gopls (skipped
// unless CODE_INDEX_REAL_LSP is set) and, for eight symbols (two fields, a variable, a
// constant, two types, two functions), compares the sites of `usages --json` with the
// answer of textDocument/references of gopls itself, and every read and write with
// textDocument/documentHighlight at the site.
func TestRealGoplsUsagesMatchGoplsOwnReferences(t *testing.T) {
	bin := os.Getenv("CODE_INDEX_REAL_LSP")
	if bin == "" {
		t.Skip("set CODE_INDEX_REAL_LSP=gopls to run against a real gopls")
	}
	if p, err := exec.LookPath(bin); err == nil {
		bin = p
	} else if h, _ := os.UserHomeDir(); h != "" {
		bin = filepath.Join(h, ".local", "bin", "gopls")
	}
	tmp := t.TempDir()
	root, _ := filepath.EvalSymlinks(tmp)
	root = filepath.Join(root, "ws")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	src := map[string]string{"go.mod": "module example.com/usage\n\ngo 1.21\n", "types.go": realUsageTypesGo, "use.go": realUsageUseGo}
	for n, b := range src {
		if err := os.WriteFile(filepath.Join(root, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	goEnv := map[string]string{}
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOROOT"} {
		if b, err := exec.Command("go", "env", k).Output(); err == nil {
			goEnv[k] = strings.TrimSpace(string(b))
		}
	}
	cfg, _ := json.Marshal(map[string]any{"languages": map[string]any{"go": map[string]any{
		"command": bin, "extensions": []string{".go"}, "language_id": "go", "env": goEnv,
		"startup_timeout_s": 120, "request_timeout_s": 60,
	}}})
	cfgPath := filepath.Join(tmp, "config.json")
	os.WriteFile(cfgPath, cfg, 0o644)
	t.Setenv("CODE_INDEX_CONFIG", cfgPath)
	t.Setenv("CODE_INDEX_DB", "")
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tmp, "claude"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "cache"))
	t.Chdir(root)
	mustOK(t, "index", root, "--quiet")

	cl, err := lsp.Start(lsp.Spec{Command: bin, Dir: root, StartupTimeout: 120 * time.Second, RequestTimeout: 60 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx := context.Background()
	if err := cl.Initialize(ctx, root); err != nil {
		t.Fatal(err)
	}
	uriOf := func(f string) string { return lsp.PathToURI(filepath.Join(root, f)) }
	for _, f := range []string{"types.go", "use.go"} {
		cl.DidOpen(uriOf(f), "go", 1, src[f])
	}
	rel := func(uri string) string {
		p, _ := lsp.URIToPath(uri)
		r, _ := filepath.Rel(root, p)
		return filepath.ToSlash(r)
	}
	// the line of a declaration and the column of the name in it (zero-based)
	at := func(decl, name string) (line, col int) {
		for i, l := range strings.Split(src["types.go"], "\n") {
			if strings.Contains(l, decl) {
				return i, strings.Index(l, decl) + strings.Index(decl, name)
			}
		}
		t.Fatalf("%q not in types.go", decl)
		return
	}
	cases := []struct{ sym, decl, name string }{
		{"Rect.W", "W, H float64", "W"},
		{"Counter.N", "struct{ N int }", "N"},
		{"DefaultName", "var DefaultName", "DefaultName"},
		{"MaxSize", "const MaxSize", "MaxSize"},
		{"Rect", "type Rect struct", "Rect"},
		{"Mode", "type Mode int", "Mode"},
		{"Make", "func Make", "Make"},
		{"Total", "func Total", "Total"},
	}
	kinds := map[string]map[string]bool{}
	for _, c := range cases {
		t.Run(c.sym, func(t *testing.T) {
			line, col := at(c.decl, c.name)
			locs, err := cl.References(ctx, uriOf("types.go"), lsp.Position{Line: line, Character: col})
			if err != nil {
				t.Fatal(err)
			}
			truth := map[string]bool{}
			for _, l := range locs {
				p := l.Range.Start
				if rel(l.URI) == "types.go" && p.Line == line && p.Character == col {
					continue
				}
				truth[rel(l.URI)+":"+strconv.Itoa(p.Line+1)+":"+strconv.Itoa(p.Character+1)] = true
			}
			if len(truth) == 0 {
				t.Fatalf("gopls has no reference of %s: the case proves nothing", c.sym)
			}
			var j struct {
				Sites []struct {
					Kind string `json:"kind"`
					Path string `json:"path"`
					Line int    `json:"line"`
					Col  int    `json:"col"`
				} `json:"sites"`
			}
			if err := json.Unmarshal([]byte(mustOK(t, "usages", c.sym, "--json")), &j); err != nil {
				t.Fatal(err)
			}
			got := map[string]bool{}
			kinds[c.sym] = map[string]bool{}
			for _, s := range j.Sites {
				key := s.Path + ":" + strconv.Itoa(s.Line) + ":" + strconv.Itoa(s.Col)
				if got[key] {
					t.Errorf("site %s listed twice", key)
				}
				got[key] = true
				kinds[c.sym][s.Kind] = true
				// read and write agree with documentHighlight at the site
				if s.Kind == "read" || s.Kind == "write" || s.Kind == "other" {
					hs, err := cl.DocumentHighlight(ctx, uriOf(s.Path), lsp.Position{Line: s.Line - 1, Character: s.Col - 1})
					if err != nil {
						t.Fatal(err)
					}
					hk := 0
					for _, h := range hs {
						if h.Range.Start.Line == s.Line-1 && h.Range.Start.Character == s.Col-1 {
							hk = h.Kind
						}
					}
					want := map[int]string{lsp.HighlightRead: "read", lsp.HighlightWrite: "write"}[hk]
					if want == "" {
						want = "other"
					}
					if s.Kind != want {
						t.Errorf("%s: usages says %s, documentHighlight says %s (kind %d)", key, s.Kind, want, hk)
					}
				}
			}
			var missing, extra []string
			for k := range truth {
				if !got[k] {
					missing = append(missing, k)
				}
			}
			for k := range got {
				if !truth[k] {
					extra = append(extra, k)
				}
			}
			sort.Strings(missing)
			sort.Strings(extra)
			t.Logf("%s: gopls %d sites, usages %d; kinds %v", c.sym, len(truth), len(got), kinds[c.sym])
			if len(missing) > 0 || len(extra) > 0 {
				t.Errorf("sites differ from gopls references:\nmissing from usages: %v\nnot in gopls:       %v", missing, extra)
			}
		})
	}
	// the kinds the fixture is built to show
	for sym, want := range map[string][]string{"Rect.W": {"read", "write"}, "Counter.N": {"write"}, "Rect": {"type"}, "Total": {"call"}, "DefaultName": {"read", "write"}} {
		for _, k := range want {
			if !kinds[sym][k] {
				t.Errorf("%s has no %s site: %v", sym, k, kinds[sym])
			}
		}
	}
}
