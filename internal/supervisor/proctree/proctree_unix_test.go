//go:build darwin || linux

package proctree

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestConfigureSubprocessGroupKillsEscapedChild(t *testing.T) {
	if os.Getenv("INFERYARD_PROCTREE_ESCAPED_HELPER") == "1" {
		_, _ = os.Stdout.WriteString("ready\n")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConfigureSubprocessGroupKillsEscapedChild$")
	cmd.Env = append(os.Environ(), "INFERYARD_PROCTREE_ESCAPED_HELPER=1")
	ConfigureSubprocessGroup(cmd)
	// Simulate a process whose pgid is not its own PID so Kill(-pid, SIGKILL) returns ESRCH while pid is alive.
	cmd.SysProcAttr = nil
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()

	readyCh := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		readyCh <- strings.TrimSpace(line)
	}()
	select {
	case line := <-readyCh:
		if line != "ready" {
			_ = cmd.Process.Kill()
			<-waitDone
			t.Fatalf("unexpected helper output %q", line)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-waitDone
		t.Fatal("timed out waiting for escaped helper")
	}

	if probeErr := syscall.Kill(-cmd.Process.Pid, 0); !errors.Is(probeErr, syscall.ESRCH) {
		_ = cmd.Process.Kill()
		<-waitDone
		t.Fatalf("expected ESRCH probing -%d, got %v", cmd.Process.Pid, probeErr)
	}
	if err := cmd.Cancel(); err != nil {
		t.Fatalf("cmd.Cancel() on non-leader child returned %v, want nil", err)
	}
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-waitDone
		t.Fatal("child was not killed by cmd.Cancel() after ESRCH on -pid")
	}
	// Repeating Cancel after child already exited should return nil (ESRCH + ErrProcessDone).
	if err := cmd.Cancel(); err != nil {
		t.Fatalf("cmd.Cancel() after exit returned %v, want nil", err)
	}
}
