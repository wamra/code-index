package config

import (
	"errors"
	"strings"
	"testing"
)

func look(found ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		for _, f := range found {
			if f == name {
				return "/bin/" + name, nil
			}
		}
		return "", errors.New("not found")
	}
}

func TestDiscoverTypeScriptModuleExtensions(t *testing.T) {
	got, _ := Discover(t.TempDir(), look("typescript-language-server"))
	want := ".ts .tsx .js .jsx .mjs .cjs .mts .cts"
	if s := strings.Join(got["typescript"].Extensions, " "); s != want {
		t.Errorf("extensions = %q, want %q", s, want)
	}
}

func TestDiscoverSwiftAndObjectiveC(t *testing.T) {
	cases := []struct {
		found      []string
		swift, obj string
	}{
		{[]string{"sourcekit-lsp", "clangd"}, "sourcekit-lsp", "sourcekit-lsp"},
		{[]string{"sourcekit-lsp"}, "sourcekit-lsp", "sourcekit-lsp"},
		{[]string{"clangd"}, "", "clangd"},
		{nil, "", ""},
	}
	for _, c := range cases {
		got, exs := Discover(t.TempDir(), look(c.found...))
		if got["swift"].Command != c.swift || got["objective-c"].Command != c.obj {
			t.Errorf("%v: swift %q, objective-c %q", c.found, got["swift"].Command, got["objective-c"].Command)
		}
		r := Config{Languages: got, Extractors: exs}.Resolved()
		if err := r.Validate(); err != nil {
			t.Errorf("%v: %v", c.found, err)
		}
	}
	got, _ := Discover(t.TempDir(), look("sourcekit-lsp", "clangd"))
	r := Config{Languages: got}.Resolved()
	for ext, lang := range map[string]string{".swift": "swift", ".m": "objective-c", ".mm": "objective-c", ".h": "c"} {
		if n, _ := r.LanguageFor(ext); n != lang {
			t.Errorf("%s belongs to %q, want %q", ext, n, lang)
		}
	}
}

func TestDiscoverTypeScriptFallsBackToTsc7(t *testing.T) {
	old := TscMajor
	defer func() { TscMajor = old }()
	for _, c := range []struct {
		found []string
		major int
		want  string
	}{
		{[]string{"tsc"}, 7, "tsc --lsp --stdio"},
		{[]string{"tsc"}, 5, ""},
		{[]string{"tsc", "typescript-language-server"}, 7, "typescript-language-server --stdio"},
		{nil, 7, ""},
	} {
		TscMajor = func(string) int { return c.major }
		got, exs := Discover(t.TempDir(), look(c.found...))
		l, ok := got["typescript"]
		have := strings.TrimSpace(l.Command + " " + strings.Join(l.Args, " "))
		if have != c.want || ok != (c.want != "") {
			t.Errorf("%v tsc %d: %q, want %q", c.found, c.major, have, c.want)
		}
		if ok {
			if err := (Config{Languages: got, Extractors: exs}).Resolved().Validate(); err != nil {
				t.Error(err)
			}
			if len(l.Extensions) != 8 || l.LanguageID != "typescript" {
				t.Errorf("%+v", l)
			}
		}
	}
}
