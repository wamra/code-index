package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTryExcludesASecondHolderUntilRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	first, err := Try(path)
	if err != nil {
		t.Fatalf("first Try: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Try did not create the lock file: %v", err)
	}
	if second, err := Try(path); !errors.Is(err, ErrLocked) {
		if second != nil {
			second.Release()
		}
		first.Release()
		t.Fatalf("second Try while held: err = %v, want ErrLocked", err)
	}
	first.Release()
	third, err := Try(path)
	if err != nil {
		t.Fatalf("Try after Release: %v", err)
	}
	third.Release()
}

// The holder can keep state in the locked file.
func TestFileIsTheLockedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.lock")
	l, err := Try(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.File().WriteString("pid 42"); err != nil {
		l.Release()
		t.Fatal(err)
	}
	l.Release()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "pid 42" {
		t.Fatalf("lock file holds %q, %v", b, err)
	}
}

func TestTryInAMissingDirectoryFails(t *testing.T) {
	l, err := Try(filepath.Join(t.TempDir(), "no-such-dir", "x.lock"))
	if err == nil {
		l.Release()
		t.Fatal("Try created a lock in a directory that does not exist")
	}
	if errors.Is(err, ErrLocked) {
		t.Fatalf("a missing directory reported as locked: %v", err)
	}
}
