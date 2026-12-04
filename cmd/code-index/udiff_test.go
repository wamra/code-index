package main

import (
	"strings"
	"testing"
)

func TestUnifiedDiff(t *testing.T) {
	if d := unifiedDiff("a", "b", "x\ny\n", "x\ny\n"); d != "" {
		t.Errorf("equal texts: %q", d)
	}
	var a, b []string
	for i := 1; i <= 20; i++ {
		a = append(a, "line"+string(rune('a'+i)))
		b = append(b, "line"+string(rune('a'+i)))
	}
	b[1] = "CHANGED"
	b = append(b[:15], b[16:]...) // drop one line far from the first change
	got := unifiedDiff("old", "new", strings.Join(a, "\n")+"\n", strings.Join(b, "\n")+"\n")
	want := "--- old\n+++ new\n" +
		"@@ -1,5 +1,5 @@\n lineb\n-linec\n+CHANGED\n lined\n linee\n linef\n" +
		"@@ -13,7 +13,6 @@\n linen\n lineo\n linep\n-lineq\n liner\n lines\n linet\n"
	if got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
}
