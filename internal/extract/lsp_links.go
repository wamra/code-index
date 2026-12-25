package extract

import (
	"context"
	"os"
	"strings"
	"unicode/utf16"

	"github.com/wamra/code-index/internal/lsp"
)

// DocLink is a document link of a file: the 1-based line, the text it covers and its target.
type DocLink struct {
	Line   int
	Text   string
	Target string
}

// LinkSession is a session that can list the document links of files (the include
// directives of C, the import statements of Go). Only language-server sessions are.
type LinkSession interface {
	// HasLinks says the server advertises documentLinkProvider.
	HasLinks() bool
	// DocumentLinks asks for the links of each file (absolute paths) and calls emit
	// with them, file by file. A file that cannot be read or answered is skipped; the
	// first such error is returned after all files were tried.
	DocumentLinks(ctx context.Context, files []string, emit func(file string, links []DocLink)) error
}

func (s *lspSession) HasLinks() bool { return s.caps.DocumentLink }

func (s *lspSession) DocumentLinks(ctx context.Context, files []string, emit func(string, []DocLink)) error {
	var first error
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := os.ReadFile(f)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		text := string(data)
		uri := lsp.PathToURI(f)
		if err := s.cl.DidOpen(uri, s.ex.languageID(f), 1, text); err != nil {
			return err
		}
		var raw []struct {
			Range  lsp.Range `json:"range"`
			Target string    `json:"target"`
		}
		err = s.cl.Call(ctx, "textDocument/documentLink", map[string]any{"textDocument": map[string]any{"uri": uri}}, &raw)
		_ = s.cl.DidClose(uri)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if first == nil {
				first = err
			}
			continue
		}
		lines := strings.Split(text, "\n")
		links := make([]DocLink, 0, len(raw))
		for _, r := range raw {
			if r.Target == "" {
				continue
			}
			links = append(links, DocLink{Line: r.Range.Start.Line + 1, Text: sliceUTF16(lines, r.Range), Target: r.Target})
		}
		emit(f, links)
	}
	return first
}

// sliceUTF16 is the text a range covers on its first line (UTF-16 columns).
func sliceUTF16(lines []string, r lsp.Range) string {
	if r.Start.Line < 0 || r.Start.Line >= len(lines) {
		return ""
	}
	u := utf16.Encode([]rune(strings.TrimRight(lines[r.Start.Line], "\r")))
	a, b := r.Start.Character, r.End.Character
	if r.End.Line != r.Start.Line || b > len(u) {
		b = len(u)
	}
	if a < 0 || a > b {
		return ""
	}
	return string(utf16.Decode(u[a:b]))
}
