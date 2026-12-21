package config

import "testing"

func TestTextFallbackDefaultOnAndSourceExtensions(t *testing.T) {
	if !(Config{}).Resolved().Index.TextFallbackOn() {
		t.Error("default is off")
	}
	for _, ext := range []string{".cs", ".CS", ".java"} {
		if !IsSourceExtension(ext) {
			t.Errorf("%s not a source extension", ext)
		}
	}
	if IsSourceExtension(".txt") || IsSourceExtension("") {
		t.Error(".txt is a source extension")
	}
}
