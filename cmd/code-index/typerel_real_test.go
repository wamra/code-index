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
	"github.com/wamra/code-index/internal/store"
)

const realShapeGo = `package shape

// Shape is implemented by Rect and Circle.
type Shape interface {
	Area() float64
	Name() string
}

// Base supplies Name to the types that embed it.
type Base struct{}

func (Base) Name() string { return "base" }

type Rect struct {
	Base
	W, H float64
}

func (r Rect) Area() float64 { return r.W * r.H }

type Circle struct{ R float64 }

func (c Circle) Area() float64 { return 3 * c.R * c.R }

func (c Circle) Name() string { return "circle" }
`

const realAnimalGo = `package shape

// Walker is implemented by every animal that walks.
type Walker interface {
	Walk() int
}

// Runner embeds Walker.
type Runner interface {
	Walker
	Run() int
}

type Dog struct{}

func (*Dog) Walk() int { return 4 }

type Bird struct{ Base }

func (Bird) Walk() int { return 2 }

type Cat struct{}

func (Cat) Walk() int { return 4 }

func (Cat) Run() int { return 9 }

type Fish struct{}

// Total calls through the interface.
func Total(w Walker, s Shape) int { return w.Walk() + int(s.Area()) }
`

// TestRealGoplsImplementsMatchesGoplsOwnAnswer indexes a Go module with a real gopls
// (skipped unless CODE_INDEX_REAL_LSP is set, as in internal/extract) and compares five
// questions of `graph --kinds implements` with gopls's own textDocument/implementation
// answer for the same declaration.
func TestRealGoplsImplementsMatchesGoplsOwnAnswer(t *testing.T) {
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
	for n, b := range map[string]string{"go.mod": "module example.com/shape\n\ngo 1.21\n", "shape.go": realShapeGo, "animal.go": realAnimalGo} {
		if err := os.WriteFile(filepath.Join(root, n), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	goEnv := map[string]string{} // the Go caches stay where they are; HOME moves to the temp folder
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
	for _, f := range []string{"shape.go", "animal.go"} {
		b, _ := os.ReadFile(filepath.Join(root, f))
		cl.DidOpen(lsp.PathToURI(filepath.Join(root, f)), "go", 1, string(b))
	}

	// where is the name of a declaration: the line holding decl, the column of name in it
	at := func(file, decl, name string) (line1, col0 int) {
		for i, l := range strings.Split(map[string]string{"shape.go": realShapeGo, "animal.go": realAnimalGo}[file], "\n") {
			if strings.Contains(l, decl) {
				return i + 1, strings.Index(l, name)
			}
		}
		t.Fatalf("%s not in %s", decl, file)
		return
	}
	cases := []struct{ what, file, decl, name string }{
		{"interface Shape", "shape.go", "type Shape interface", "Shape"},
		{"method Shape.Area", "shape.go", "\tArea() float64", "Area"},
		{"method Shape.Name (Base.Name is promoted into Rect)", "shape.go", "\tName() string", "Name"},
		{"interface Walker (and Runner, which embeds it)", "animal.go", "type Walker interface", "Walker"},
		{"method Walker.Walk", "animal.go", "\tWalk() int", "Walk"},
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			line, col := at(c.file, c.decl, c.name)
			locs, err := cl.Implementation(ctx, lsp.PathToURI(filepath.Join(root, c.file)), lsp.Position{Line: line - 1, Character: col})
			if err != nil {
				t.Fatal(err)
			}
			var truth []string
			for _, l := range locs {
				p, _ := lsp.URIToPath(l.URI)
				rel, _ := filepath.Rel(root, p)
				truth = append(truth, filepath.ToSlash(rel)+":"+strconv.Itoa(l.Range.Start.Line+1))
			}
			sort.Strings(truth)
			if len(truth) == 0 {
				t.Fatalf("gopls has no implementation of %s: the case proves nothing", c.what)
			}
			var j struct {
				Nodes []struct {
					Path  string `json:"path"`
					Line  int    `json:"line"`
					Depth int    `json:"depth"`
				} `json:"nodes"`
			}
			out := mustOK(t, "graph", c.file+":"+strconv.Itoa(line), "--kinds", "implements", "--dir", "in", "--depth", "1", "--json")
			if err := json.Unmarshal([]byte(out), &j); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, n := range j.Nodes {
				if n.Depth == 1 {
					got = append(got, n.Path+":"+strconv.Itoa(n.Line))
				}
			}
			sort.Strings(got)
			t.Logf("gopls: %v; graph: %v", truth, got)
			if strings.Join(got, " ") != strings.Join(truth, " ") {
				t.Errorf("graph --kinds implements: %v\ngopls implementation:        %v", got, truth)
			}
		})
	}

	// call answers on the real Go fixture are the same with and without the type relations
	ans := func() map[string]string {
		got := map[string]string{}
		for _, a := range [][]string{
			{"callers", "shape.go:5"}, {"callers", "shape.go:19"}, {"callers", "animal.go:24"}, {"callees", "animal.go:31"},
			{"impact", "shape.go:5"}, {"impact", "animal.go:24", "--json"}, {"path", "animal.go:31", "shape.go:19"}, {"map"},
			{"callers", "animal.go:24", "--json"}, {"graph", "animal.go:31", "--kinds", "calls"},
		} {
			code, out, errw := cli(t, a...)
			got[strings.Join(a, " ")] = strconv.Itoa(code) + "|" + out + "|" + errw
		}
		return got
	}
	with := ans()
	if !strings.Contains(with["callers shape.go:5"], "animal.go:31") {
		t.Fatalf("the fixture has no call through the interface: %q", with["callers shape.go:5"])
	}
	st, err := store.Open(filepath.Join(root, ".index", "code.db"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.DB().Exec(`DELETE FROM edges WHERE kind IN ('implements','extends')`)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t.Fatal("no type relations to remove")
	}
	st.Close()
	without := ans()
	for k, v := range with {
		if without[k] != v {
			t.Errorf("%s differs with and without type relations:\nwith:    %q\nwithout: %q", k, v, without[k])
		}
	}
}
