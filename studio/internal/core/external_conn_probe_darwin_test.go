//go:build darwin

package core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"inferyard/studio/internal/core/proctree"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExternalConnProbeHelperProcess(t *testing.T) {
	if os.Getenv("INFERYARD_TEST_CONN_HELPER") != "1" {
		return
	}
	if listenAddr := strings.TrimSpace(os.Getenv("INFERYARD_TEST_LISTEN_ADDR")); listenAddr != "" {
		ln, err := net.Listen("tcp6", listenAddr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "listen %s: %v\n", listenAddr, err)
			os.Exit(5)
		}
		defer ln.Close()
		accepted := make(chan net.Conn, 1)
		go func() {
			if c, err := ln.Accept(); err == nil {
				accepted <- c
			}
		}()
		client, err := net.DialTimeout("tcp6", ln.Addr().String(), 5*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dial %s: %v\n", ln.Addr().String(), err)
			os.Exit(6)
		}
		defer client.Close()
		srv := <-accepted
		defer srv.Close()
		if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
			os.Exit(4)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	addr := strings.TrimSpace(os.Getenv("INFERYARD_TEST_CONN_ADDR"))
	if addr == "" {
		os.Exit(2)
	}
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dial %s: %v\n", addr, err)
		os.Exit(3)
	}
	defer conn.Close()
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		os.Exit(4)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestDarwinExternalConnProbeRealLibprocAndLsof(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	port, selfPID := ln.Addr().(*net.TCPAddr).Port, os.Getpid()

	if idle, ok, _ := probeServerPortNative(port, []int{selfPID}); !ok || idle.Status != ExclusivityExclusive || idle.Port != port {
		t.Fatalf("expected native libproc idle exclusive on port %d, got probe=%+v ok=%v", port, idle, ok)
	}

	var mu sync.Mutex
	var accepted []net.Conn
	acceptedCh := make(chan struct{}, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, c)
			mu.Unlock()
			select {
			case acceptedCh <- struct{}{}:
			default:
			}
		}
	}()
	closeAccepted := func() {
		mu.Lock()
		conns := accepted
		accepted = nil
		mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	}
	t.Cleanup(closeAccepted)

	cmd := exec.Command(os.Args[0], "-test.run=^TestExternalConnProbeHelperProcess$")
	cmd.Env = append(os.Environ(), "INFERYARD_TEST_CONN_HELPER=1", "INFERYARD_TEST_CONN_ADDR="+ln.Addr().String())
	stdin, err := cmd.StdinPipe()
	must(t, err)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	var waitErr error
	waitDone := make(chan struct{})
	go func() { waitErr = cmd.Wait(); close(waitDone) }()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-waitDone
		}
	})

	readyCh := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); readyCh <- strings.TrimSpace(line) }()
	select {
	case line := <-readyCh:
		if line != "ready" {
			t.Fatalf("unexpected helper handshake %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for helper child TCP connection")
	}
	waitChan(t, acceptedCh, "timed out waiting for server accept")

	// With active descendant ESTABLISHED socket, native probe must resolve exclusive directly without lsof.
	if ownedNative, ok, _ := probeServerPortNative(port, []int{selfPID}); !ok || ownedNative.Status != ExclusivityExclusive {
		t.Fatalf("expected native libproc to resolve own descendant ESTABLISHED socket as exclusive, got probe=%+v ok=%v", ownedNative, ok)
	}
	origDescendants := descendantPIDsFunc
	t.Cleanup(func() { descendantPIDsFunc = origDescendants })

	descendantPIDsFunc = func(int) []int { return nil }
	extNative, extOK, _ := probeServerPortNative(port, []int{selfPID})
	wantPIDToken := fmt.Sprintf("PID %d", cmd.Process.Pid)
	if !extOK || extNative.Status != ExclusivityExternal || extNative.Count < 1 || extNative.Port != port ||
		!slices.ContainsFunc(extNative.Clients, func(c string) bool { return strings.Contains(c, wantPIDToken) }) ||
		!slices.ContainsFunc(extNative.Connections, func(d ExternalConnDetail) bool {
			return d.PID == cmd.Process.Pid && !d.Excluded && strings.Contains(d.Address, "127.0.0.1:")
		}) {
		t.Fatalf("expected native external client %q and raw connection detail without lsof, got probe=%+v ok=%v", wantPIDToken, extNative, extOK)
	}
	ext := ProbePortExternalConnections(context.Background(), port, []int{selfPID})
	if ext.Status != ExclusivityExternal || ext.Count < 1 || ext.Port != port ||
		!slices.ContainsFunc(ext.Clients, func(c string) bool { return strings.Contains(c, wantPIDToken) }) ||
		!slices.ContainsFunc(ext.Connections, func(d ExternalConnDetail) bool {
			return d.PID == cmd.Process.Pid && !d.Excluded && strings.Contains(d.Address, "127.0.0.1:")
		}) {
		t.Fatalf("expected external client %q and raw connection detail, got %+v", wantPIDToken, ext)
	}

	descendantPIDsFunc = origDescendants
	if owned := ProbePortExternalConnections(context.Background(), port, []int{selfPID}); owned.Status != ExclusivityExclusive {
		t.Fatalf("expected descendant client excluded as exclusive, got %+v", owned)
	}

	_ = stdin.Close()
	closeAccepted()
	waitChan(t, waitDone, "timed out waiting for helper child exit")
	must(t, waitErr)
	wait(t, func() bool {
		after, ok, _ := probeServerPortNative(port, []int{selfPID})
		return ok && after.Status == ExclusivityExclusive
	})
}

func TestDarwinExternalConnProbeIgnoresSeparateIPv6ServiceOnSamePort(t *testing.T) {
	ln4, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln4.Close() })
	port, selfPID := ln4.Addr().(*net.TCPAddr).Port, os.Getpid()

	accepted4 := make(chan net.Conn, 1)
	go func() {
		if c, err := ln4.Accept(); err == nil {
			accepted4 <- c
		}
	}()
	ownClient, err := net.DialTimeout("tcp4", ln4.Addr().String(), 5*time.Second)
	must(t, err)
	t.Cleanup(func() { _ = ownClient.Close() })
	srvConn4 := <-accepted4
	t.Cleanup(func() { _ = srvConn4.Close() })

	cmd := exec.Command(os.Args[0], "-test.run=^TestExternalConnProbeHelperProcess$")
	cmd.Env = append(os.Environ(), "INFERYARD_TEST_CONN_HELPER=1", fmt.Sprintf("INFERYARD_TEST_LISTEN_ADDR=[::1]:%d", port))
	stdin, err := cmd.StdinPipe()
	must(t, err)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	waitDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waitDone) }()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-waitDone
		}
	})

	readyCh := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); readyCh <- strings.TrimSpace(line) }()
	select {
	case line := <-readyCh:
		if line != "ready" {
			t.Skipf("IPv6 loopback helper unavailable on port %d: handshake=%q", port, line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for IPv6 helper listener")
	}

	origDescendants := descendantPIDsFunc
	descendantPIDsFunc = func(int) []int { return nil }
	t.Cleanup(func() { descendantPIDsFunc = origDescendants })

	got := ProbePortExternalConnections(context.Background(), port, []int{selfPID})
	if got.Status != ExclusivityExclusive {
		t.Fatalf("separate IPv6 service on [::1]:%d must not mark IPv4 engine external, got %+v", port, got)
	}
}

func TestDarwinExternalConnProbeErrorsAndLANPeer(t *testing.T) {
	if got := ProbePortExternalConnections(context.Background(), 0, nil); got.Status != ExclusivityUnknown {
		t.Fatalf("invalid port 0 must report unknown, got %+v", got)
	}
	for _, tc := range []struct {
		name   string
		stderr []byte
		code   int
		err    error
		want   string
	}{
		{"missing lsof", nil, -1, exec.ErrNotFound, ExclusivityUnknown},
		{"stderr error", []byte("permission denied"), 1, errors.New("exit status 1"), ExclusivityUnknown},
		{"empty exit 1", nil, 1, errors.New("exit status 1"), ExclusivityExclusive},
	} {
		got := probePortUsingRunner(context.Background(), 18080, nil, func(context.Context, int) ([]byte, []byte, int, error) {
			return nil, tc.stderr, tc.code, tc.err
		})
		if got.Status != tc.want {
			t.Fatalf("%s: got %+v, want %q", tc.name, got, tc.want)
		}
	}
	lsofLAN := "p4242\ncllama-server\nn127.0.0.1:18080->127.0.0.1:51000\nn192.168.1.10:18080->192.168.1.42:51001"
	if clients := parseLsofEstablished([]byte(lsofLAN), map[int]bool{4242: true}); len(clients) != 1 || clients[0] != "LAN (192.168.1.42)" {
		t.Fatalf("expected single LAN peer client, got %v", clients)
	}
}

func TestProcessStartTicksTreatsZombieAndExitingStatesAsNotExistOnDarwin(t *testing.T) {
	for _, tc := range []struct {
		raw                string
		wantDead, wantExit bool
	}{
		{"", true, false}, {"Z+", true, false}, {"Z", true, false},
		{"UE", false, true}, {"RE+", false, true}, {"?E", false, true},
		{"S+", false, false}, {"R", false, false},
	} {
		if dead, exiting := proctree.ClassifyDarwinPSState(tc.raw); dead != tc.wantDead || exiting != tc.wantExit {
			t.Fatalf("ClassifyDarwinPSState(%q) = (%v, %v), want (%v, %v)", tc.raw, dead, exiting, tc.wantDead, tc.wantExit)
		}
	}
	cmd := exec.Command("/usr/bin/true")
	must(t, cmd.Start())
	defer func() { _ = cmd.Wait() }()
	wait(t, func() bool { return proctree.IsZombieOrExitedDarwinPID(int64(cmd.Process.Pid)) })
	if _, err := proctree.StartTicks(int64(cmd.Process.Pid)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for unreaped zombie PID %d, got %v", cmd.Process.Pid, err)
	}
}
