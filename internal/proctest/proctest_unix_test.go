//go:build !windows

package proctest

import (
	"bufio"
	"os"
	"os/exec"
	"testing"
	"time"
)

const envBlock = "CODE_INDEX_PROCTEST_BLOCK"

// TestMain makes the test binary a child that waits on its stdin when asked,
// so the tests have a process of their own to watch and kill.
func TestMain(m *testing.M) {
	if os.Getenv(envBlock) == "1" {
		os.Stdout.WriteString("ready\n")
		bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	os.Exit(m.Run())
}

func TestAliveWaitGoneKill(t *testing.T) {
	if !Alive(os.Getpid()) {
		t.Fatal("the test process itself is not alive")
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), envBlock+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	defer stdin.Close()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		Kill(pid)
		cmd.Wait()
		t.Fatalf("child did not start: %q %v", line, err)
	}
	if !Alive(pid) {
		t.Fatal("running child reported as not alive")
	}
	if WaitGone(pid, 120*time.Millisecond) {
		t.Fatal("WaitGone reported a running child as gone")
	}
	Kill(pid)
	if err := cmd.Wait(); err == nil {
		t.Fatal("the child exited normally; Kill did not kill it")
	}
	if !WaitGone(pid, 5*time.Second) {
		t.Fatal("killed and reaped child still alive")
	}
	if Alive(pid) {
		t.Fatal("Alive after WaitGone")
	}
}
