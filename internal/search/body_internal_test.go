package search

import (
	"strings"
	"testing"
)

func TestCapRunes(t *testing.T) {
	long := strings.Repeat("é", 500)
	got := capRunes(long, SnippetRunes)
	if r := []rune(got); len(r) != SnippetRunes+3 || !strings.HasSuffix(got, "...") {
		t.Errorf("len = %d", len(r))
	}
	if capRunes("short", SnippetRunes) != "short" {
		t.Error("short text changed")
	}
}
