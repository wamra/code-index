package imports

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/lsp"
)

// The recorded outputs use the POSIX root /fixture-root. On Windows that is not an
// absolute path (no drive), so the fixtures are rewritten to a drive path and its
// file URI (file:///C:/fixture-root).
var (
	root      = rootPath()
	rootSlash = filepath.ToSlash(root)
	rootURI   = lsp.PathToURI(root)
)

func rootPath() string {
	if runtime.GOOS == "windows" {
		return `C:\fixture-root`
	}
	return "/fixture-root"
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		return b
	}
	return []byte(strings.NewReplacer("file:///fixture-root", rootURI, "/fixture-root", rootSlash).Replace(string(b)))
}

func lines(in []Import) []string {
	var out []string
	for _, i := range in {
		x := ""
		if i.External {
			x = " external"
		}
		out = append(out, fmt.Sprintf("%s:%d -> %s%s", i.File, i.Line, i.Target, x))
	}
	sort.Strings(out)
	return out
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestParseGoListReadsRecordedOutput(t *testing.T) {
	pk := ParseGoList(fixture(t, "golist.json"), root)
	same(t, func() []string {
		var o []string
		for p, d := range pk {
			o = append(o, p+"="+d)
		}
		sort.Strings(o)
		return o
	}(), "example.com/fx/a=a", "example.com/fx/b=b", "example.com/fx/c=c")
}

func TestParseGoListToleratesATruncatedTailAndUnknownFields(t *testing.T) {
	out := `{"Dir":"` + rootSlash + `/x","ImportPath":"m/x","Weird":{"a":1}}` + "\n" + `{"Dir":"` + rootSlash + `/y","Import`
	pk := ParseGoList([]byte(out), root)
	if len(pk) != 1 || pk["m/x"] != "x" {
		t.Errorf("got %v", pk)
	}
	if len(ParseGoList([]byte("not json at all"), root)) != 0 || len(ParseGoList(nil, root)) != 0 {
		t.Error("garbage must give nothing")
	}
}

func TestGoImportsMarkWorkspaceAndExternalPackages(t *testing.T) {
	pk := ParseGoList(fixture(t, "golist.json"), root)
	// links as gopls reports them: one per import statement, target https://pkg.go.dev/<path>
	links := []Link{
		{Line: 4, Target: "https://pkg.go.dev/fmt"},
		{Line: 6, Target: "https://pkg.go.dev/example.com/fx/b"},
		{Line: 7, Target: "https://pkg.go.dev/golang.org/x/text@v0.3.0/language"},
		{Line: 9, Target: "https://example.com/not-a-package"},
	}
	same(t, lines(pk.GoImports("a/a.go", links)),
		"a/a.go:4 -> fmt external",
		"a/a.go:6 -> b",
		"a/a.go:7 -> golang.org/x/text external")
	// the root package is the directory "."
	pk["m"] = "."
	if got, ext := pk.Classify("m"); got != "." || ext {
		t.Errorf("root package: %q %v", got, ext)
	}
}

func TestCImportsMarkWorkspaceHeadersAndSystemHeaders(t *testing.T) {
	links := []Link{
		{Line: 1, Text: "<stdio.h>", Target: "file:///Applications/Xcode.app/usr/include/stdio.h"},
		{Line: 2, Text: `"b.h"`, Target: rootURI + "/b.h"},
		{Line: 3, Text: `"x.h"`, Target: "https://not-a-file"},
	}
	same(t, lines(CImports(root, "a.c", links)), "a.c:1 -> stdio.h external", "a.c:2 -> b.h")
}

func TestParseTscExplainReadsRecordedOutput(t *testing.T) {
	got := ParseTscExplain(fixture(t, "tsc.txt"), root)
	same(t, lines(got),
		"src/server.ts:0 -> src/store.ts",
		"src/server.ts:0 -> foo external",
		"src/server.ts:0 -> bar external",
		"src/server.ts:4 -> missing-pkg external")
}

func TestParseTscExplainIgnoresWhatItDoesNotKnow(t *testing.T) {
	out := "weird header\n   Imported via oops from file\n   Something new via 'x' from file 'y'\n" +
		"src/a.ts(1,1): error TS1005: ';' expected.\n" +
		"node_modules/pkg/index.d.ts\n   Imported via './other' from file 'node_modules/pkg/x.d.ts'\n" + // an import by a dependency
		"src/b.ts\n   Imported via \"./c\" from file 'src/a.ts'\n   Referenced via 'b.ts' from file 'src/a.ts'\n"
	same(t, lines(ParseTscExplain([]byte(out), root)), "src/a.ts:0 -> src/b.ts")
	if got := ParseTscExplain(nil, root); len(got) != 0 {
		t.Errorf("empty output: %v", got)
	}
}

func TestPackageOf(t *testing.T) {
	for in, want := range map[string]string{"lodash/fp": "lodash", "@scope/name/sub": "@scope/name", "ws": "ws", "node:fs": "node:fs", "@only": "@only"} {
		if got := packageOf(in); got != want {
			t.Errorf("packageOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePyrightReadsRecordedOutput(t *testing.T) {
	got := ParsePyright(fixture(t, "pyright.txt"), root)
	same(t, lines(got),
		"pkg/a.py:0 -> pkg/b.py",
		"pkg/a.py:0 -> pkg/__init__.py",
		"pkg/a.py:5 -> requests external",
		"pkg/b.py:2 -> numpy external")
}

func TestParsePyrightToleratesGarbage(t *testing.T) {
	out := "Auto-excluding x\n some line\n Imports 3 files\n    file:///not/a/path\n\n/x\n Imports\n    file://bad%zz\n"
	if got := ParsePyright([]byte(out), root); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestPyExternalNamesTheModule(t *testing.T) {
	for in, want := range map[string]string{
		"/venv/lib/python3.12/site-packages/numpy/__init__.pyi":      "numpy",
		"/venv/lib/python3.12/site-packages/yaml-stubs/__init__.pyi": "yaml",
		"/x/typeshed-fallback/stubs/requests/requests/__init__.pyi":  "requests",
		"/x/typeshed-fallback/stubs/six/six.pyi":                     "six",
		"/x/typeshed-fallback/stubs/types-PyYAML/yaml/__init__.pyi":  "yaml",
	} {
		if got, ok := pyExternal(in); !ok || got != want {
			t.Errorf("pyExternal(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	if _, ok := pyExternal("/x/typeshed-fallback/stdlib/os/__init__.pyi"); ok {
		t.Error("the standard library is not an external dependency")
	}
}

func TestParseSwiftModules(t *testing.T) {
	got := ParseSwiftModules("A.swift", []byte("AppIntents\nSwiftUI\nwarning: something odd here\nSwiftUI\n"))
	same(t, lines(got), "A.swift:0 -> AppIntents external", "A.swift:0 -> SwiftUI external")
}

func fakeCmd(out string, err error, delay time.Duration) Cmd {
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []byte(out), err
	}
}

func TestToolMissingIsAnErrorTheCallerTurnsIntoANote(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }
	env := Env{Root: t.TempDir(), Look: missing}
	for name, f := range map[string]func() error{
		"go list": func() error { _, err := GoList(context.Background(), env); return err },
		"tsc":     func() error { _, err := Tsc(context.Background(), env); return err },
		"pyright": func() error { _, err := Pyright(context.Background(), env); return err },
		"swiftc":  func() error { _, err := Swift(context.Background(), env, []string{"a.swift"}); return err },
	} {
		if err := f(); !errors.Is(err, ErrToolMissing) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTscNeedsATsconfig(t *testing.T) {
	env := Env{Root: t.TempDir(), Look: func(s string) (string, error) { return s, nil }, Cmd: fakeCmd("", nil, 0)}
	_, err := Tsc(context.Background(), env)
	var np ErrNoProject
	if !errors.As(err, &np) {
		t.Fatalf("err = %v", err)
	}
}

func TestACommandThatExitsNonZeroWithOutputIsRead(t *testing.T) {
	env := Env{Root: root, Look: func(s string) (string, error) { return s, nil }, Cmd: fakeCmd(string(fixture(t, "pyright.txt")), errors.New("exit status 1"), 0)}
	got, err := Pyright(context.Background(), env)
	if err != nil || len(got) != 4 {
		t.Fatalf("got %d imports, err %v", len(got), err)
	}
	// without output the exit status is the error
	env.Cmd = fakeCmd("", errors.New("exit status 2"), 0)
	if _, err := Pyright(context.Background(), env); err == nil {
		t.Error("no output and a failure must be an error")
	}
}

func TestACommandThatRunsTooLongIsStopped(t *testing.T) {
	env := Env{Root: root, Timeout: 50 * time.Millisecond, Look: func(s string) (string, error) { return s, nil }, Cmd: fakeCmd("x", nil, 5*time.Second)}
	start := time.Now()
	_, err := Pyright(context.Background(), env)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}
