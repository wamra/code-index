package extractors

import (
	"bytes"
	"os"
	"testing"
)

func TestEmbeddedReturnsTheScriptOnDisk(t *testing.T) {
	disk, err := os.ReadFile("powershell-ast.ps1")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := Embedded("powershell-ast.ps1")
	if !ok || len(got) == 0 || !bytes.Equal(got, disk) {
		t.Fatalf("Embedded(powershell-ast.ps1) ok=%v, %d bytes; the file has %d", ok, len(got), len(disk))
	}
	for _, name := range []string{"", "README.md", "Powershell-AST.ps1", "extractors/powershell-ast.ps1"} {
		if b, ok := Embedded(name); ok || b != nil {
			t.Errorf("Embedded(%q) = %d bytes, %v; want nothing", name, len(b), ok)
		}
	}
}
