package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"inferyard/internal/localnode"
)

func buildEnvCapturingLlamaServerBin(t *testing.T, envOutPath string) string {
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

const envOut = %q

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
	_ = os.WriteFile(envOut, []byte(os.Getenv("CUDA_VISIBLE_DEVICES")), 0o600)
	ln, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		os.Exit(2)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"status\":\"ok\"}"))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"object\":\"list\",\"data\":[{\"id\":\"fake-env-model\"}]}"))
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
		_, _ = w.Write([]byte("{\"id\":\"cmpl-1\",\"object\":\"chat.completion\",\"model\":\"fake-env-model\",\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"<svg></svg>\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":4,\"total_tokens\":12}}"))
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
`, envOutPath)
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
	want(t, err == nil, "build env fake llama-server: %v\n%s", err, out)
	return binPath
}

func buildStaleInferyarddBin(t *testing.T, staleVersion string) string {
	t.Helper()
	binDir := t.TempDir()
	binName := "inferyardd"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(binDir, binName)
	buildCmd := exec.Command("go", "build", "-ldflags", "-X main.version="+staleVersion, "-o", binPath, "./studio/cmd/inferyardd")
	buildCmd.Dir = repoRoot(t)
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := buildCmd.CombinedOutput()
	want(t, err == nil, "build stale inferyardd: %v\n%s", err, out)
	return binPath
}

func TestCLILocalNodeR1EnvTermAndStaleDaemonFallback(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	cliBin := sharedInferyardBin(t)

	t.Run("cli_env_overrides_running_daemon_gpu_selection", func(t *testing.T) {
		stateDir := shortNodeStateDir(t)
		lockDir := t.TempDir()
		sockPath := localnode.ResolveSocketPath(stateDir, "")
		t.Cleanup(func() { shutdownSelfHostedDaemon(sockPath) })

		daemonCmd := exec.Command(cliBin, "_internal", "localnode-serve", "--state-dir", stateDir, "--host-lock-dir", lockDir, "--idle-timeout", "30s")
		daemonCmd.Env = envWithoutInferyardd(t, stateDir, lockDir, "CUDA_VISIBLE_DEVICES=0")
		stdout, err := daemonCmd.StdoutPipe()
		noErr(t, err)
		noErr(t, daemonCmd.Start())
		t.Cleanup(func() {
			if daemonCmd.Process != nil {
				_ = daemonCmd.Process.Kill()
			}
			_ = daemonCmd.Wait()
		})
		line, err := bufio.NewReader(stdout).ReadString('\n')
		want(t, err == nil && strings.Contains(line, `"ready":true`), "daemon ready: %v %q", err, line)

		workTmp := t.TempDir()
		envOut := filepath.Join(workTmp, "cuda.txt")
		fakeEngine := buildEnvCapturingLlamaServerBin(t, envOut)
		modelPath := writeCLILocalNodeTestGGUF(t, filepath.Join(workTmp, "tiny.gguf"))
		planPath := filepath.Join(workTmp, "plan.json")
		writeJSONFile(t, planPath, M{
			"schema_version": 3, "run_id": "cli-r1-env", "node": "ci", "expected_version": effectiveVersion(),
			"suite": "zh-svg-pelican", "reasoning_mode": "off", "memory_override": true,
			"groups": S{M{
				"id": "g1", "engines": S{M{"name": "FakeLlama", "path": fakeEngine, "family": "llama-cpp"}},
				"models": S{M{"name": "tiny.gguf", "path": modelPath}}, "context_sizes": S{4096},
				"variants": S{M{"label": "base", "args": S{}}},
			}},
		})

		runCmd := exec.Command(cliBin, "matrix", "run", "--plan", planPath, "--out", filepath.Join(workTmp, "out"), "--json")
		runCmd.Env = envWithoutInferyardd(t, stateDir, lockDir, "CUDA_VISIBLE_DEVICES=1")
		out, runErr := runCmd.CombinedOutput()
		want(t, runErr == nil || (runCmd.ProcessState != nil && runCmd.ProcessState.ExitCode() == exitIncomplete), "matrix run env: err=%v out=%s", runErr, string(out))
		gotCUDA := strings.TrimSpace(string(must(os.ReadFile(envOut))(t)))
		want(t, gotCUDA == "1", "engine saw CUDA_VISIBLE_DEVICES=%q, want 1", gotCUDA)
	})

	t.Run("daemon_sigterm_stops_cli_stop_with_owner_engine", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("SIGTERM delivery test is unix-only")
		}
		stateDir := shortNodeStateDir(t)
		lockDir := t.TempDir()
		sockPath := localnode.ResolveSocketPath(stateDir, "")
		t.Cleanup(func() { shutdownSelfHostedDaemon(sockPath) })

		env := envWithoutInferyardd(t, stateDir, lockDir)
		daemonCmd := exec.Command(cliBin, "_internal", "localnode-serve", "--state-dir", stateDir, "--host-lock-dir", lockDir, "--idle-timeout", "30s")
		daemonCmd.Env = env
		stdout, err := daemonCmd.StdoutPipe()
		noErr(t, err)
		noErr(t, daemonCmd.Start())
		t.Cleanup(func() {
			if daemonCmd.Process != nil {
				_ = daemonCmd.Process.Kill()
			}
			_ = daemonCmd.Wait()
		})
		line, err := bufio.NewReader(stdout).ReadString('\n')
		want(t, err == nil && strings.Contains(line, `"ready":true`), "daemon ready: %v %q", err, line)

		workTmp := t.TempDir()
		gateFile := filepath.Join(workTmp, "never-ready.gate")
		fakeEngine := buildFakeLlamaServerBin(t, gateFile)
		modelPath := writeCLILocalNodeTestGGUF(t, filepath.Join(workTmp, "tiny.gguf"))
		planPath := filepath.Join(workTmp, "plan.json")
		writeJSONFile(t, planPath, M{
			"schema_version": 3, "run_id": "cli-r1-term", "node": "ci", "expected_version": effectiveVersion(),
			"suite": "zh-svg-pelican", "reasoning_mode": "off", "memory_override": true,
			"groups": S{M{
				"id": "g1", "engines": S{M{"name": "FakeLlama", "path": fakeEngine, "family": "llama-cpp"}},
				"models": S{M{"name": "tiny.gguf", "path": modelPath}}, "context_sizes": S{4096},
				"variants": S{M{"label": "base", "args": S{}}},
			}},
		})

		matrixCmd := exec.Command(cliBin, "matrix", "run", "--plan", planPath, "--out", filepath.Join(workTmp, "out"), "--json")
		matrixCmd.Env = env
		noErr(t, matrixCmd.Start())
		t.Cleanup(func() {
			if matrixCmd.Process != nil {
				_ = matrixCmd.Process.Kill()
			}
			_ = matrixCmd.Wait()
		})

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var active localnode.ServiceRecord
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
			if c, err := localnode.Dial(ctx, sockPath); err == nil {
				svcs, lErr := c.ListServices(ctx)
				_ = c.Close()
				if lErr == nil {
					for _, s := range svcs {
						if s.OwnerKind == localnode.ClientKindCLI && (s.State == localnode.ServiceStateStarting || s.State == localnode.ServiceStateRunning) {
							active = s
							break
						}
					}
				}
			}
			if active.ServiceID != "" {
				break
			}
		}
		want(t, active.ServiceID != "" && active.PID > 0, "matrix did not register CLI service")

		noErr(t, daemonCmd.Process.Signal(syscall.SIGTERM))
		noErr(t, daemonCmd.Wait())
		_ = matrixCmd.Wait()
		waitCLIProcessGone(t, active.PID, active.StartTicks, 6*time.Second)
	})

	t.Run("stale_autodiscovered_inferyardd_falls_back_to_self_hosted_cli", func(t *testing.T) {
		stateDir := shortNodeStateDir(t)
		lockDir := t.TempDir()
		sockPath := localnode.ResolveSocketPath(stateDir, "")
		t.Cleanup(func() { shutdownSelfHostedDaemon(sockPath) })

		staleBin := buildStaleInferyarddBin(t, "0.0.1-stale")
		staleDir := filepath.Dir(staleBin)

		workTmp := t.TempDir()
		envOut := filepath.Join(workTmp, "cuda.txt")
		fakeEngine := buildEnvCapturingLlamaServerBin(t, envOut)
		modelPath := writeCLILocalNodeTestGGUF(t, filepath.Join(workTmp, "tiny.gguf"))
		planPath := filepath.Join(workTmp, "plan.json")
		writeJSONFile(t, planPath, M{
			"schema_version": 3, "run_id": "cli-r1-ver", "node": "ci", "expected_version": effectiveVersion(),
			"suite": "zh-svg-pelican", "reasoning_mode": "off", "memory_override": true,
			"groups": S{M{
				"id": "g1", "engines": S{M{"name": "FakeLlama", "path": fakeEngine, "family": "llama-cpp"}},
				"models": S{M{"name": "tiny.gguf", "path": modelPath}}, "context_sizes": S{4096},
				"variants": S{M{"label": "base", "args": S{}}},
			}},
		})

		baseEnv := envWithoutInferyardd(t, stateDir, lockDir)
		var envWithStale []string
		for _, kv := range baseEnv {
			if strings.HasPrefix(kv, "PATH=") {
				envWithStale = append(envWithStale, "PATH="+staleDir+string(os.PathListSeparator)+strings.TrimPrefix(kv, "PATH="))
			} else {
				envWithStale = append(envWithStale, kv)
			}
		}

		runCmd := exec.Command(cliBin, "matrix", "run", "--plan", planPath, "--out", filepath.Join(workTmp, "out"), "--json")
		runCmd.Env = envWithStale
		var stdoutBuf, stderrBuf syncBuffer
		runCmd.Stdout, runCmd.Stderr = &stdoutBuf, &stderrBuf
		runErr := runCmd.Run()
		want(t, runErr == nil || (runCmd.ProcessState != nil && runCmd.ProcessState.ExitCode() == exitIncomplete), "stale inferyardd fallback failed: err=%v stdout=%s stderr=%s", runErr, stdoutBuf.String(), stderrBuf.String())

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, err := localnode.Dial(ctx, sockPath)
		noErr(t, err)
		defer func() { _ = c.Close() }()
		ping, err := c.Ping(ctx)
		noErr(t, err)
		want(t, ping.DaemonVersion == effectiveVersion(), "expected self-hosted daemon version %q, got %q", effectiveVersion(), ping.DaemonVersion)

		var doc map[string]any
		noErr(t, json.Unmarshal([]byte(strings.TrimSpace(stdoutBuf.String())), &doc))
		want(t, doc["command"] == "matrix run", "unexpected stdout: %s", stdoutBuf.String())
	})
}
