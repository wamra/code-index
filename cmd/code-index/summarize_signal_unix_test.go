//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/wamra/code-index/internal/filelock"
	"github.com/wamra/code-index/internal/store"
	"github.com/wamra/code-index/internal/summarizetest"
)

// SIGINT and SIGTERM stop a summarize run that is waiting on the model: the
// process exits non-zero promptly, marks nothing failed, and releases the lock.
func TestSummarizeStopsCleanlyOnSignals(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			srv := summarizetest.New("sum-model")
			release := make(chan struct{})
			started := make(chan struct{}, 1)
			srv.OnCall = func() {
				select {
				case started <- struct{}{}:
				default:
				}
				<-release // the model never answers
			}
			defer srv.Close()
			defer close(release)
			e := setupSummarize(t, srv.URL, nil)
			mustOK(t, "index", e.root, "--quiet")

			cmd := exec.Command(os.Args[0], "summarize", "--quiet")
			cmd.Env = append(os.Environ(), "CODE_INDEX_TEST_CLI=1")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			defer cmd.Process.Kill()
			select {
			case <-started:
			case <-time.After(30 * time.Second):
				t.Fatal("summarize never reached the model")
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if ee, ok := err.(*exec.ExitError); err == nil || !ok || ee.ExitCode() <= 0 {
					t.Errorf("summarize must exit non-zero after %v, got %v", sig, err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("summarize did not exit after %v", sig)
			}
			l, err := filelock.Try(filepath.Join(filepath.Dir(e.dbPath), "summarize.lock"))
			if err != nil {
				t.Fatalf("the lock is still held after %v: %v", sig, err)
			}
			l.Release()
			st, err := store.Open(e.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var n int
			st.DB().QueryRow(`SELECT count(*) FROM summaries`).Scan(&n)
			if n != 0 {
				t.Errorf("an interrupted run left %d summary row(s)", n)
			}
		})
	}
}
