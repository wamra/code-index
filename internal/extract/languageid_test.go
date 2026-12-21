package extract

import (
	"testing"

	"github.com/wamra/code-index/internal/config"
)

func TestLanguageIDPerExtension(t *testing.T) {
	cases := []struct{ configured, file, want string }{
		{"typescript", "a.ts", "typescript"},
		{"typescript", "a.mts", "typescript"},
		{"typescript", "a.cts", "typescript"},
		{"typescript", "a.tsx", "typescriptreact"},
		{"typescript", "a.js", "javascript"},
		{"typescript", "a.MJS", "javascript"},
		{"typescript", "a.cjs", "javascript"},
		{"typescript", "a.jsx", "javascriptreact"},
		{"objective-c", "a.m", "objective-c"},
		{"objective-c", "a.mm", "objective-cpp"},
		{"cpp", "a.m", "cpp"},
		{"custom", "a.js", "custom"},
	}
	for _, c := range cases {
		e := &lspExtractor{ec: config.Extractor{LanguageID: c.configured}}
		if got := e.languageID(c.file); got != c.want {
			t.Errorf("languageID(%s as %s) = %q, want %q", c.file, c.configured, got, c.want)
		}
	}
}
