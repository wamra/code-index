package indexer

import (
	"strings"
	"testing"
)

func TestChunkBodyWindows(t *testing.T) {
	var lines []string
	for i := 1; i <= 50; i++ {
		lines = append(lines, "line"+strings.Repeat("x", i%3))
	}
	got := chunkBody(strings.Join(lines, "\n") + "\n")
	// 24-line windows, each starting 20 lines after the last: 1-24, 21-44, 41-50
	want := [][2]int{{1, 24}, {21, 44}, {41, 50}}
	if len(got) != len(want) {
		t.Fatalf("windows = %+v", got)
	}
	for i, w := range want {
		if got[i].start != w[0] || got[i].end != w[1] {
			t.Errorf("window %d = %d-%d, want %d-%d", i, got[i].start, got[i].end, w[0], w[1])
		}
		if n := strings.Count(got[i].text, "\n") + 1; n != w[1]-w[0]+1 {
			t.Errorf("window %d has %d lines", i, n)
		}
	}
}

func TestChunkBodySmallBlankAndOddInput(t *testing.T) {
	if got := chunkBody(""); len(got) != 0 {
		t.Errorf("empty file: %+v", got)
	}
	if got := chunkBody("\n\n   \n\t\n"); len(got) != 0 {
		t.Errorf("blank file: %+v", got)
	}
	got := chunkBody("# a comment\r\nfoo()  \r\n")
	if len(got) != 1 || got[0].start != 1 || got[0].end != 2 || got[0].text != "# a comment\nfoo()" {
		t.Errorf("small CRLF file: %+v", got)
	}
	// a window of blank lines inside a long file is not stored, the text around it is
	text := "first\n" + strings.Repeat("\n", 60) + "last\n"
	for _, c := range chunkBody(text) {
		if strings.TrimSpace(c.text) == "" {
			t.Errorf("blank window stored: %d-%d", c.start, c.end)
		}
	}
	if got := chunkBody("\xef\xbb\xbfbom line\n"); got[0].text != "bom line" {
		t.Errorf("BOM kept: %q", got[0].text)
	}
	if got := chunkBody("bad \xff byte\n"); !strings.Contains(got[0].text, "�") {
		t.Errorf("invalid UTF-8 not replaced: %q", got[0].text)
	}
}

func TestChunkBodyCapsLinesAndWindows(t *testing.T) {
	long := strings.Repeat("a", 5000)
	got := chunkBody("x\n" + long + "\ny\n")
	if len(got) != 1 {
		t.Fatalf("windows = %d", len(got))
	}
	for _, l := range strings.Split(got[0].text, "\n") {
		if len(l) > bodyLineBytes {
			t.Errorf("a line of %d bytes was stored", len(l))
		}
	}
	// long lines end a window early (bodyWindowBytes), and every line is still covered
	var sb strings.Builder
	for i := 0; i < 30; i++ {
		sb.WriteString(strings.Repeat("w", 900) + "\n")
	}
	covered := map[int]bool{}
	for _, c := range chunkBody(sb.String()) {
		if len(c.text) > bodyWindowBytes+bodyLineBytes {
			t.Errorf("window %d-%d is %d bytes", c.start, c.end, len(c.text))
		}
		for l := c.start; l <= c.end; l++ {
			covered[l] = true
		}
	}
	for l := 1; l <= 30; l++ {
		if !covered[l] {
			t.Errorf("line %d is in no window", l)
		}
	}
}
