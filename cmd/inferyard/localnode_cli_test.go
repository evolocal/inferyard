package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"inferyard/internal/localnode"
	"inferyard/internal/supervisor/proctree"
)

func envWithoutInferyardd(t *testing.T, stateDir, hostLockDir string, extra ...string) []string {
	t.Helper()
	daemonName := "inferyardd"
	if runtime.GOOS == "windows" {
		daemonName = "inferyardd.exe"
	}
	var filteredPath []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, daemonName)); err == nil {
			continue
		}
		filteredPath = append(filteredPath, dir)
	}
	skip := map[string]bool{
		"PATH":                     true,
		"INFERYARD_DAEMON_BINARY":  true,
		"INFERYARD_LOCAL_NODE":     true,
		"INFERYARD_NO_DAEMON":      true,
		"INFERYARD_NODE_SOCKET":    true,
		"INFERYARD_NODE_STATE_DIR": true,
		"INFERYARD_HOST_LOCK_DIR":  true,
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if skip[strings.ToUpper(k)] || skip[k] {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"PATH="+strings.Join(filteredPath, string(os.PathListSeparator)),
		"INFERYARD_NODE_STATE_DIR="+stateDir,
		"INFERYARD_HOST_LOCK_DIR="+hostLockDir,
	)
	return append(env, extra...)
}

func buildFakeLlamaServerBin(t *testing.T, gateFile string) string {
	t.Helper()
	srcDir := t.TempDir()
	src := fmt.Sprintf(`package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const gatePath = %q

func main() {
	port := "0"
	for i := 1; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "--version":
			fmt.Println("version: 9999 (fake)")
			return
		case "--help", "-h":
			fmt.Println("usage: llama-server --host --port -m -c -ngl")
			return
		case "--port":
			if i+1 < len(os.Args) {
				port = os.Args[i+1]
				i++
			}
		}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		os.Exit(2)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(gatePath); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"status\":\"ok\"}"))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"object\":\"list\",\"data\":[{\"id\":\"fake-localnode-model\"}]}"))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Stream bool `+"`json:\"stream\"`"+`
		}
		_ = json.Unmarshal(body, &req)
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"cmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"<svg></svg>\"},\"finish_reason\":null}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"id\":\"cmpl-1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":4,\"total_tokens\":12}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"id\":\"cmpl-1\",\"object\":\"chat.completion\",\"model\":\"fake-localnode-model\",\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"<svg></svg>\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":4,\"total_tokens\":12}}"))
	})
	srv := &http.Server{Handler: mux}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = srv.Close()
		os.Exit(0)
	}()
	if err := srv.Serve(ln); err != nil && !strings.Contains(err.Error(), "closed") {
		os.Exit(1)
	}
}
`, gateFile)
	srcPath := filepath.Join(srcDir, "main.go")
	noErr(t, os.WriteFile(srcPath, []byte(src), 0o600))
	binName := "llama-server"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(srcDir, binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, srcPath)
	buildCmd.Dir = repoRoot(t)
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := buildCmd.CombinedOutput()
	want(t, err == nil, "build fake llama-server: %v\n%s", err, out)
	return binPath
}

func writeCLILocalNodeTestGGUF(t *testing.T, p string) string {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(p), 0o755))
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(3))
	writeStr := func(k, v string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(k)))
		buf.WriteString(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(v)))
		buf.WriteString(v)
	}
	writeU32 := func(k string, v uint32) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(k)))
		buf.WriteString(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}
	writeStr("general.architecture", "qwen3")
	writeU32("qwen3.context_length", 8192)
	writeStr("tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}")
	noErr(t, os.WriteFile(p, buf.Bytes(), 0o600))
	return p
}

func shortNodeStateDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" && len(os.TempDir()) > 40 {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "iy-cli-ln-*")
	noErr(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func shutdownSelfHostedDaemon(sockPath string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := localnode.Dial(ctx, sockPath)
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	_, _ = c.Shutdown(ctx, localnode.ShutdownParams{Force: true, Reason: "test_cleanup"})
}

func waitCLIProcessGone(t *testing.T, pid, ticks int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		cur, err := proctree.StartTicks(pid)
		if err != nil || cur != ticks {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("engine process pid=%d ticks=%d still alive after %v", pid, ticks, timeout)
}

func TestCLISelfHostedLocalNodeDirectServeAutoSpawnAndSigkillCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	cliBin := sharedInferyardBin(t)

	t.Run("direct_internal_localnode_serve_and_already_running", func(t *testing.T) {
		stateDir := shortNodeStateDir(t)
		lockDir := t.TempDir()
		env := envWithoutInferyardd(t, stateDir, lockDir)

		cmd := exec.Command(cliBin, "_internal", "localnode-serve", "--state-dir", stateDir, "--host-lock-dir", lockDir, "--idle-timeout", "30s")
		cmd.Env = env
		stdout, err := cmd.StdoutPipe()
		noErr(t, err)
		var stderr syncBuffer
		cmd.Stderr = &stderr
		noErr(t, cmd.Start())
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})

		line, err := bufio.NewReader(stdout).ReadString('\n')
		want(t, err == nil, "read ready line failed: %v (stderr=%s)", err, stderr.String())
		var ready struct {
			Ready           bool   `json:"ready"`
			PID             int    `json:"pid"`
			Version         string `json:"version"`
			ProtocolVersion int    `json:"protocol_version"`
			Socket          string `json:"socket"`
		}
		noErr(t, json.Unmarshal([]byte(strings.TrimSpace(line)), &ready))
		want(t, ready.Ready && ready.PID == cmd.Process.Pid && ready.Version == effectiveVersion() && ready.ProtocolVersion == localnode.CurrentProtocolVersion && ready.Socket != "",
			"unexpected ready payload: %+v", ready)

		dupCmd := exec.Command(cliBin, "_internal", "localnode-serve", "--state-dir", stateDir, "--host-lock-dir", lockDir)
		dupCmd.Env = env
		dupErr := dupCmd.Run()
		want(t, dupErr != nil && dupCmd.ProcessState != nil && dupCmd.ProcessState.ExitCode() == localnode.ExitCodeAlreadyRunning,
			"expected ExitCodeAlreadyRunning (%d), got err=%v", localnode.ExitCodeAlreadyRunning, dupErr)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, err := localnode.Dial(ctx, ready.Socket)
		noErr(t, err)
		defer func() { _ = c.Close() }()
		ping, err := c.Ping(ctx)
		noErr(t, err)
		want(t, ping.DaemonVersion == effectiveVersion() && ping.DBIntegrity == "ok", "unexpected ping: %+v", ping)

		shut, err := c.Shutdown(ctx, localnode.ShutdownParams{Reason: "direct_test_done"})
		noErr(t, err)
		want(t, shut.Accepted, "shutdown not accepted: %+v", shut)
		noErr(t, cmd.Wait())
	})

	t.Run("matrix_run_auto_spawns_self_hosted_daemon_clean_exit_and_sigkill", func(t *testing.T) {
		stateDir := shortNodeStateDir(t)
		lockDir := t.TempDir()
		sockPath := localnode.ResolveSocketPath(stateDir, "")
		t.Cleanup(func() { shutdownSelfHostedDaemon(sockPath) })

		workTmp := t.TempDir()
		gateFile := filepath.Join(workTmp, "ready.gate")
		fakeEngine := buildFakeLlamaServerBin(t, gateFile)
		modelPath := writeCLILocalNodeTestGGUF(t, filepath.Join(workTmp, "tiny.gguf"))
		planPath := filepath.Join(workTmp, "plan.json")
		writeJSONFile(t, planPath, M{
			"schema_version":   3,
			"run_id":           "cli-localnode-e2e",
			"node":             "ci",
			"expected_version": effectiveVersion(),
			"suite":            "zh-svg-pelican",
			"reasoning_mode":   "off",
			"memory_override":  true,
			"groups": S{M{
				"id":            "g1",
				"engines":       S{M{"name": "FakeLlama", "path": fakeEngine, "family": "llama-cpp"}},
				"models":        S{M{"name": "tiny.gguf", "path": modelPath}},
				"context_sizes": S{4096},
				"variants":      S{M{"label": "base", "args": S{}}},
			}},
		})

		env := envWithoutInferyardd(t, stateDir, lockDir)
		out1 := filepath.Join(workTmp, "out1")
		cmd1 := exec.Command(cliBin, "matrix", "run", "--plan", planPath, "--out", out1, "--json")
		cmd1.Env = env
		var out1Buf, err1Buf syncBuffer
		cmd1.Stdout, cmd1.Stderr = &out1Buf, &err1Buf
		noErr(t, cmd1.Start())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var svc1 localnode.ServiceRecord
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
			if c, err := localnode.Dial(ctx, sockPath); err == nil {
				svcs, lErr := c.ListServices(ctx)
				_ = c.Close()
				if lErr == nil {
					for _, s := range svcs {
						if s.OwnerKind == localnode.ClientKindCLI && s.Origin == "benchmark" && (s.State == localnode.ServiceStateStarting || s.State == localnode.ServiceStateRunning) {
							svc1 = s
							break
						}
					}
				}
			}
			if svc1.ServiceID != "" {
				break
			}
		}
		want(t, svc1.ServiceID != "" && svc1.PID > 0 && svc1.Retention == localnode.RetentionStopWithOwner,
			"self-hosted localnode did not observe CLI benchmark service (stderr=%s)", err1Buf.String())

		noErr(t, os.WriteFile(gateFile, []byte("ok"), 0o600))
		err1 := cmd1.Wait()
		want(t, err1 == nil || (cmd1.ProcessState != nil && cmd1.ProcessState.ExitCode() == exitIncomplete),
			"matrix run 1 failed: err=%v stdout=%s stderr=%s", err1, out1Buf.String(), err1Buf.String())
		waitCLIProcessGone(t, svc1.PID, svc1.StartTicks, 5*time.Second)

		cCheck, err := localnode.Dial(ctx, sockPath)
		noErr(t, err)
		svcsAfter1, err := cCheck.ListServices(ctx)
		_ = cCheck.Close()
		noErr(t, err)
		for _, s := range svcsAfter1 {
			want(t, s.State != localnode.ServiceStateRunning && s.State != localnode.ServiceStateStarting,
				"expected zero active services after clean CLI exit, found: %+v", s)
		}

		noErr(t, os.Remove(gateFile))
		out2 := filepath.Join(workTmp, "out2")
		cmd2 := exec.Command(cliBin, "matrix", "run", "--plan", planPath, "--out", out2, "--json")
		cmd2.Env = env
		var out2Buf, err2Buf syncBuffer
		cmd2.Stdout, cmd2.Stderr = &out2Buf, &err2Buf
		noErr(t, cmd2.Start())
		t.Cleanup(func() {
			if cmd2.Process != nil {
				_ = cmd2.Process.Kill()
			}
			_ = cmd2.Wait()
		})

		var svc2 localnode.ServiceRecord
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
			if c, err := localnode.Dial(ctx, sockPath); err == nil {
				svcs, lErr := c.ListServices(ctx)
				_ = c.Close()
				if lErr == nil {
					for _, s := range svcs {
						if s.ServiceID != svc1.ServiceID && s.OwnerKind == localnode.ClientKindCLI && s.Origin == "benchmark" && (s.State == localnode.ServiceStateStarting || s.State == localnode.ServiceStateRunning) {
							svc2 = s
							break
						}
					}
				}
			}
			if svc2.ServiceID != "" {
				break
			}
		}
		want(t, svc2.ServiceID != "" && svc2.PID > 0, "second matrix run did not register CLI service (stderr=%s)", err2Buf.String())

		noErr(t, cmd2.Process.Kill())
		_ = cmd2.Wait()

		waitCLIProcessGone(t, svc2.PID, svc2.StartTicks, 8*time.Second)

		var stopped bool
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
			if c, err := localnode.Dial(ctx, sockPath); err == nil {
				svcs, lErr := c.ListServices(ctx)
				_ = c.Close()
				if lErr == nil {
					for _, s := range svcs {
						if s.ServiceID == svc2.ServiceID && (s.State == localnode.ServiceStateStopped || s.State == localnode.ServiceStateExited) {
							stopped = true
							break
						}
					}
				}
			}
			if stopped {
				break
			}
		}
		want(t, stopped, "self-hosted localnode did not transition SIGKILLed CLI service %s to stopped", svc2.ServiceID)
	})
}
