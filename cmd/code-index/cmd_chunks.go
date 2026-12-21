package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/wamra/code-index/internal/metrics"
	"github.com/wamra/code-index/internal/search"
)

const (
	defaultChunkLimit = 20
	maxChunkLimit     = 200
	// maxChunkText caps the text printed per chunk (runes).
	maxChunkText = 2000
)

type chunkOut struct {
	ID            int64  `json:"id"`
	TargetKind    string `json:"target_kind"` // symbol | file
	Kind          string `json:"kind"`        // the symbol's kind, or file
	Name          string `json:"name"`        // qualified name, or the path for a file
	Path          string `json:"path"`
	Lang          string `json:"lang"`
	StartLine     int    `json:"start_line,omitempty"` // 1-based; not set for a file's chunk
	EndLine       int    `json:"end_line,omitempty"`
	Text          string `json:"text"`
	TextTruncated bool   `json:"text_truncated,omitempty"`
	Summary       string `json:"summary,omitempty"`
}

func cmdChunks(args []string, out, errw io.Writer) int {
	cw := metrics.NewCountingWriter(out) // every output form is counted for the savings statistics
	out = cw
	fs := newFlags("chunks", errw)
	limit := fs.Int("limit", defaultChunkLimit, fmt.Sprintf("most chunks to print (default %d, at most %d)", defaultChunkLimit, maxChunkLimit))
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 || *limit < 1 {
		fmt.Fprintln(errw, "chunks: usage: chunks TARGET [--limit N] [--json]   (TARGET: a symbol, a file path or path:line)")
		return 2
	}
	n := min(*limit, maxChunkLimit)
	st, root, err := openExistingReadOnly(errw)
	if err != nil {
		return fail(errw, "chunks: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	t, err := resolveTarget(ctx, st, root, pos[0])
	var amb *ambiguousError
	switch {
	case errors.As(err, &amb):
		fmt.Fprintf(errw, "chunks: %v\n", err)
		amb.print(errw)
		return 1
	case err != nil:
		return fail(errw, "chunks: %v", err)
	case t.kind == "dir":
		return fail(errw, "chunks: %q is a directory; name a file, a symbol or path:line", pos[0])
	}
	where, arg := `c.file_id = ?`, t.fileID
	opened := search.ItemID(t.path, "")
	if t.kind == "symbol" {
		where, arg = `c.target_kind = 'symbol' AND c.target_id = ?`, t.sym.ID
		opened = search.ItemID(t.sym.Path, t.sym.Qualified)
	}
	// a search result that gets opened was a useful one; logged when the output is written
	defer logOpened(metricsFor(st, errw), cw, opened)()
	var total int
	if err := st.DB().QueryRowContext(ctx, `SELECT count(*) FROM chunks c WHERE `+where, arg).Scan(&total); err != nil {
		return fail(errw, "chunks: %v", err)
	}
	rows, err := st.DB().QueryContext(ctx, `SELECT c.id, c.target_kind, c.text, f.path, f.lang, COALESCE(s.kind,''), COALESCE(s.qualified_name,''),
		COALESCE(s.start_line,-1)+1, COALESCE(s.end_line,-1)+1, m.text
		FROM chunks c JOIN files f ON f.id = c.file_id
		LEFT JOIN symbols s ON c.target_kind = 'symbol' AND s.id = c.target_id
		LEFT JOIN summaries m ON m.content_key = c.summary_key AND m.status = 'ok'
		WHERE `+where+` ORDER BY (c.target_kind = 'file') DESC, COALESCE(s.start_line,-1), c.id LIMIT ?`, arg, n)
	if err != nil {
		return fail(errw, "chunks: %v", err)
	}
	defer rows.Close()
	var chunks []chunkOut
	for rows.Next() {
		c, err := scanChunk(rows)
		if err != nil {
			return fail(errw, "chunks: %v", err)
		}
		chunks = append(chunks, c)
	}
	if err := rows.Err(); err != nil {
		return fail(errw, "chunks: %v", err)
	}
	truncated := total > len(chunks)
	if *asJSON {
		if chunks == nil {
			chunks = []chunkOut{}
		}
		b, _ := json.MarshalIndent(map[string]any{"target": pos[0], "kind": t.kind, "total": total, "truncated": truncated, "chunks": chunks}, "", "  ")
		fmt.Fprintln(out, string(b))
		return 0
	}
	for i, c := range chunks {
		where := c.Path
		if c.StartLine > 0 {
			where = fmt.Sprintf("%s:%d-%d", c.Path, c.StartLine, c.EndLine)
		}
		if i > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintf(out, "chunk %d  %s %s  %s\n", c.ID, c.Kind, c.Name, where)
		if c.Summary != "" {
			fmt.Fprintf(out, "summary: %s\n", c.Summary)
		}
		fmt.Fprintln(out, "text:")
		for _, l := range strings.Split(c.Text, "\n") {
			fmt.Fprintf(out, "  %s\n", l)
		}
	}
	if len(chunks) == 0 {
		fmt.Fprintf(out, "no chunks for %s\n", t.label)
	}
	if truncated {
		fmt.Fprintf(out, "\n[showing %d of %d chunks; raise --limit (at most %d) or name a symbol or path:line]\n", len(chunks), total, maxChunkLimit)
	}
	return 0
}

func scanChunk(rows *sql.Rows) (chunkOut, error) {
	var c chunkOut
	var kind, name string
	var sum sql.NullString
	var start, end int
	if err := rows.Scan(&c.ID, &c.TargetKind, &c.Text, &c.Path, &c.Lang, &kind, &name, &start, &end, &sum); err != nil {
		return c, err
	}
	c.Kind, c.Name = kind, name
	if c.TargetKind == "file" {
		c.Kind, c.Name = "file", c.Path
	} else {
		c.StartLine, c.EndLine = start, end
	}
	if r := []rune(c.Text); len(r) > maxChunkText {
		c.Text = string(r[:maxChunkText]) + fmt.Sprintf("\n[cut: %d more characters]", len(r)-maxChunkText)
		c.TextTruncated = true
	}
	c.Summary = oneLine(sum.String, 1000)
	return c, nil
}
