package extensions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

const rpcHelperEnvKey = "INFERYARD_RPC_HELPER_PROCESS"

func TestHelperProcess(_ *testing.T) {
	if os.Getenv(rpcHelperEnvKey) != "1" {
		return
	}
	defer os.Exit(0)

	reader := bufio.NewReader(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			_, _ = fmt.Fprintf(os.Stderr, "helper read error: %v\n", err)
			os.Exit(2)
		}

		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      int64           `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "helper decode error: %v\n", err)
			os.Exit(2)
		}

		switch req.Method {
		case "echo":
			_, _ = fmt.Fprintf(os.Stderr, "echo-diag:%d\n", req.ID)
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  json.RawMessage(req.Params),
			})
		case "pid":
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]int{"pid": os.Getpid()},
			})
		case "fail":
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error": map[string]any{
					"code":    -32042,
					"message": "remote boom",
				},
			})
		case "bad_id":
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID + 999,
				"result":  map[string]bool{"ok": true},
			})
		case "oversize":
			pad := strings.Repeat("a", MaxRPCFrameBytes+4096)
			_, _ = fmt.Fprintf(os.Stdout, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"blob\":\"%s\"}}\n", req.ID, pad)
		case "hang":
			time.Sleep(30 * time.Second)
		case "env":
			var p struct {
				Keys []string `json:"keys"`
			}
			_ = json.Unmarshal(req.Params, &p)
			found := make(map[string]bool, len(p.Keys))
			values := make(map[string]string, len(p.Keys))
			for _, k := range p.Keys {
				v, ok := os.LookupEnv(k)
				found[k] = ok
				values[k] = v
			}
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"found":  found,
					"values": values,
				},
			})
		case "stderr_flood":
			_, _ = os.Stderr.WriteString(strings.Repeat("x", rpcMaxStderrBytes+16384))
			_, _ = os.Stderr.WriteString("STDERR_TAIL_SENTINEL")
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]bool{"ok": true},
			})
		case "stderr_exit":
			_, _ = os.Stderr.WriteString("PROBE_STDERR_TAIL")
			os.Exit(3)
		default:
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error": map[string]any{
					"code":    -32601,
					"message": "method not found",
				},
			})
		}
	}
}

func rpcTestSpawnHelper(t *testing.T, ctx context.Context, extraEnv map[string]string) *RPCClient {
	t.Helper()
	env := map[string]string{rpcHelperEnvKey: "1"}
	for k, v := range extraEnv {
		env[k] = v
	}
	client, err := SpawnRPCClient(ctx, RPCSpawnOptions{
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestHelperProcess$"},
		Env:     env,
	})
	if err != nil {
		t.Fatalf("SpawnRPCClient failed: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func rpcTestWaitProcessGone(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, err := proctree.StartTicks(int64(pid))
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected helper pid %d to terminate within %v", pid, timeout)
}

func TestRPCCallSuccessAndConcurrency(t *testing.T) {
	client := rpcTestSpawnHelper(t, context.Background(), nil)

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var out struct {
				Message string `json:"message"`
				Index   int    `json:"index"`
			}
			err := client.Call(context.Background(), "echo", map[string]any{
				"message": "hello",
				"index":   idx,
			}, &out)
			if err != nil {
				errs <- err
				return
			}
			if out.Message != "hello" || out.Index != idx {
				errs <- fmt.Errorf("unexpected echo response: %+v (want index %d)", out, idx)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	var floodOut struct {
		OK bool `json:"ok"`
	}
	if err := client.Call(context.Background(), "stderr_flood", nil, &floodOut); err != nil {
		t.Fatalf("stderr_flood call failed: %v", err)
	}
	if !floodOut.OK {
		t.Fatal("expected stderr_flood ok=true")
	}
	_ = client.Close()

	stderr := client.Stderr()
	if len(stderr) > rpcMaxStderrBytes {
		t.Fatalf("stderr length %d exceeds bound %d", len(stderr), rpcMaxStderrBytes)
	}
	if !strings.HasSuffix(stderr, "STDERR_TAIL_SENTINEL") {
		t.Fatalf("expected stderr to preserve tail sentinel, got suffix %q", stderr[max(0, len(stderr)-32):])
	}
}

func TestRPCRemoteError(t *testing.T) {
	client := rpcTestSpawnHelper(t, context.Background(), nil)

	err := client.Call(context.Background(), "fail", nil, nil)
	if err == nil {
		t.Fatal("expected *RPCError, got nil")
	}
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("expected *RPCError, got %T: %v", err, err)
	}
	if rpcErr.Code != -32042 || rpcErr.Message != "remote boom" {
		t.Fatalf("unexpected RPCError: %+v", rpcErr)
	}

	var echo struct {
		OK bool `json:"ok"`
	}
	if err := client.Call(context.Background(), "echo", map[string]bool{"ok": true}, &echo); err != nil {
		t.Fatalf("subsequent call after RPCError failed: %v", err)
	}
	if !echo.OK {
		t.Fatal("expected echo.OK=true")
	}
}

func TestRPCOversizeFrameRejected(t *testing.T) {
	client := rpcTestSpawnHelper(t, context.Background(), nil)

	var pidRes struct {
		PID int `json:"pid"`
	}
	if err := client.Call(context.Background(), "pid", nil, &pidRes); err != nil {
		t.Fatalf("pid call failed: %v", err)
	}

	err := client.Call(context.Background(), "oversize", nil, nil)
	if err == nil {
		t.Fatal("expected oversize frame error, got nil")
	}
	if !errors.Is(err, rpcErrFrameTooLarge) {
		t.Fatalf("expected rpcErrFrameTooLarge, got %v", err)
	}

	rpcTestWaitProcessGone(t, pidRes.PID, 2*time.Second)
	if err := client.Call(context.Background(), "echo", map[string]bool{"ok": true}, nil); err == nil {
		t.Fatal("expected follow-up call on closed client to fail")
	}
}

func TestRPCResponseIDMismatch(t *testing.T) {
	client := rpcTestSpawnHelper(t, context.Background(), nil)

	err := client.Call(context.Background(), "bad_id", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "id mismatch") {
		t.Fatalf("expected id mismatch error, got %v", err)
	}
}

func TestRPCContextCancelKillsSubprocessNoLeak(t *testing.T) {
	t.Run("call_timeout", func(t *testing.T) {
		baseGoroutines := runtime.NumGoroutine()
		client := rpcTestSpawnHelper(t, context.Background(), nil)

		var pidRes struct {
			PID int `json:"pid"`
		}
		if err := client.Call(context.Background(), "pid", nil, &pidRes); err != nil {
			t.Fatalf("pid call failed: %v", err)
		}

		callCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()

		start := time.Now()
		err := client.Call(callCtx, "hang", nil, nil)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("timed-out call took too long to abort: %v", elapsed)
		}

		rpcTestWaitProcessGone(t, pidRes.PID, 2*time.Second)

		deadline := time.Now().Add(1 * time.Second)
		for time.Now().Before(deadline) && runtime.NumGoroutine() > baseGoroutines+2 {
			time.Sleep(20 * time.Millisecond)
		}
		if after := runtime.NumGoroutine(); after > baseGoroutines+2 {
			t.Fatalf("possible goroutine leak: before=%d after=%d", baseGoroutines, after)
		}
	})

	t.Run("spawn_ctx_cancel", func(t *testing.T) {
		spawnCtx, cancel := context.WithCancel(context.Background())
		defer cancel()

		client := rpcTestSpawnHelper(t, spawnCtx, nil)
		var pidRes struct {
			PID int `json:"pid"`
		}
		if err := client.Call(context.Background(), "pid", nil, &pidRes); err != nil {
			t.Fatalf("pid call failed: %v", err)
		}

		cancel()
		rpcTestWaitProcessGone(t, pidRes.PID, 2*time.Second)
		if err := client.Call(context.Background(), "echo", map[string]bool{"ok": true}, nil); err == nil {
			t.Fatal("expected call after spawn ctx cancel to fail")
		}
	})
}

func TestRPCEnvSanitization(t *testing.T) {
	t.Setenv("HF_TOKEN", "hf_parent_secret_value")
	t.Setenv("OPENAI_API_KEY", "sk-parent-secret-value")
	t.Setenv("R2_SECRET_ACCESS_KEY", "r2-parent-secret-value")

	client := rpcTestSpawnHelper(t, context.Background(), map[string]string{
		"INFERYARD_RPC_SAFE_VAR": "visible-value",
	})

	var envRes struct {
		Found  map[string]bool   `json:"found"`
		Values map[string]string `json:"values"`
	}
	err := client.Call(context.Background(), "env", map[string]any{
		"keys": []string{"HF_TOKEN", "OPENAI_API_KEY", "R2_SECRET_ACCESS_KEY", "INFERYARD_RPC_SAFE_VAR"},
	}, &envRes)
	if err != nil {
		t.Fatalf("env call failed: %v", err)
	}

	for _, secretKey := range []string{"HF_TOKEN", "OPENAI_API_KEY", "R2_SECRET_ACCESS_KEY"} {
		if envRes.Found[secretKey] || envRes.Values[secretKey] != "" {
			t.Fatalf("secret env %s leaked into subprocess: found=%v val=%q", secretKey, envRes.Found[secretKey], envRes.Values[secretKey])
		}
	}
	if !envRes.Found["INFERYARD_RPC_SAFE_VAR"] || envRes.Values["INFERYARD_RPC_SAFE_VAR"] != "visible-value" {
		t.Fatalf("expected safe override env to pass through, got found=%v val=%q", envRes.Found["INFERYARD_RPC_SAFE_VAR"], envRes.Values["INFERYARD_RPC_SAFE_VAR"])
	}
}

func TestRPCCredentialArgumentRejected(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "api_key_flag", args: []string{"--api-key", "supersecret"}},
		{name: "openai_token_prefix", args: []string{"--key=sk-1234567890"}},
		{name: "hf_token_prefix", args: []string{"hf_abcdef123456"}},
		{name: "embedded_url_creds", args: []string{"https://user:pass@example.com/v1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, err := SpawnRPCClient(context.Background(), RPCSpawnOptions{
				Command: os.Args[0],
				Args:    tc.args,
			})
			if client != nil {
				_ = client.Close()
				t.Fatal("expected nil client when credential arg is forbidden")
			}
			if !errors.Is(err, supervisor.ErrCredentialArgumentForbidden) {
				t.Fatalf("expected ErrCredentialArgumentForbidden, got %v", err)
			}
		})
	}
}

func TestRPCCallSurfacesSubprocessStderrOnAbort(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := rpcTestSpawnHelper(t, ctx, nil)
	var out map[string]any
	err := client.Call(ctx, "stderr_exit", nil, &out)
	if err == nil {
		t.Fatal("expected stderr_exit helper to abort the call")
	}
	if !strings.Contains(err.Error(), "PROBE_STDERR_TAIL") {
		t.Fatalf("error should surface subprocess stderr, got: %v", err)
	}
}

func TestRPCClientRejectsMalformedResultErrorAndAllowsNull(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for _, tc := range []struct {
		name    string
		payload string
		wantErr bool
	}{
		{name: "neither_result_nor_error", payload: `{"jsonrpc":"2.0","id":1}`, wantErr: true},
		{name: "both_result_and_error", payload: `{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":-32000,"message":"boom"}}`, wantErr: true},
		{name: "result_with_null_error", payload: `{"jsonrpc":"2.0","id":1,"result":{"id":"ext:echo-demo"},"error":null}`, wantErr: true},
		{name: "only_null_error", payload: `{"jsonrpc":"2.0","id":1,"error":null}`, wantErr: true},
		{name: "valid_null_result", payload: `{"jsonrpc":"2.0","id":1,"result":null}`, wantErr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "import sys; sys.stdin.readline(); sys.stdout.write(" + `'` + tc.payload + `\n'` + "); sys.stdout.flush()"
			client, err := SpawnRPCClient(ctx, RPCSpawnOptions{
				Command: "python3",
				Args:    []string{"-u", "-c", script},
			})
			if err != nil {
				t.Fatalf("SpawnRPCClient: %v", err)
			}
			defer func() { _ = client.Close() }()
			var out map[string]any
			err = client.Call(ctx, "ping", nil, &out)
			if tc.wantErr && err == nil {
				t.Fatalf("%s: expected error, got nil (out=%v)", tc.name, out)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("%s: unexpected error: %v", tc.name, err)
			}
		})
	}
}
