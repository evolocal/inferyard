package preparation

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func TestBindServiceHelperProcess(t *testing.T) {
	mode := os.Getenv("GO_BIND_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "sleep":
		fmt.Printf("READY %d\n", os.Getpid())
		_, _ = io.ReadAll(os.Stdin)
	case "listen", "listen-worker":
		portStr, _ := startupOptionValue(os.Args[1:], []string{"--port"})
		if portStr == "" {
			portStr = "0"
		}
		ln, err := net.Listen("tcp4", "127.0.0.1:"+portStr)
		if err != nil {
			os.Exit(2)
		}
		defer ln.Close()
		var childCmd *exec.Cmd
		var childIn io.WriteCloser
		childPID := 0
		if mode == "listen-worker" {
			childCmd = exec.Command(os.Args[0], "-test.run=^TestBindServiceHelperProcess$")
			childCmd.Env = append(os.Environ(), "GO_BIND_HELPER_MODE=sleep")
			childIn, _ = childCmd.StdinPipe()
			childOut, _ := childCmd.StdoutPipe()
			if err := childCmd.Start(); err != nil {
				os.Exit(3)
			}
			if _, err := bufio.NewReader(childOut).ReadString('\n'); err != nil {
				_ = childCmd.Process.Kill()
				os.Exit(4)
			}
			childPID = childCmd.Process.Pid
		}
		fmt.Printf("READY %d %d %d\n", os.Getpid(), ln.Addr().(*net.TCPAddr).Port, childPID)
		_, _ = io.ReadAll(os.Stdin)
		if childIn != nil {
			_ = childIn.Close()
		}
		if childCmd != nil {
			_ = childCmd.Wait()
		}
	}
	os.Exit(0)
}

func TestBindServiceLocalAndCommunityRealProcesses(t *testing.T) {
	tmp := t.TempDir()
	exeResolved, err := evidence.ResolvePathStrict(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	// 1. Local llama-cpp real listener + child worker + localhost origin.
	port := bindTestFreePort(t)
	fix := bindTestBuildFixture(t, tmp, exeResolved, port, []string{
		"-test.run=^TestBindServiceHelperProcess$", "--", "-m", "$MODEL", "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", "$PORT",
	}, true)
	cmd, _, ready := bindTestStartHelper(t, "listen-worker", fix.workDir,
		"-test.run=^TestBindServiceHelperProcess$", "--", "-m", fix.modelPath, "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", strconv.Itoa(port),
	)
	parts := strings.Fields(ready)
	childPID, _ := strconv.Atoi(parts[3])
	if len(parts) != 4 || childPID <= 0 {
		t.Fatalf("unexpected ready line: %q", ready)
	}
	outDir := filepath.Join(tmp, "bound-local")
	epURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	res, err := BindService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: cmd.Process.Pid, Endpoint: epURL, OutDir: outDir})
	if err != nil {
		t.Fatalf("BindService(local): %v", err)
	}
	wantOut, _ := evidence.ResolvePathStrict(outDir)
	if res["out"] != wantOut || res["pid"] != int64(cmd.Process.Pid) {
		t.Fatalf("unexpected local bind details: %#v", res)
	}
	bindingBytes, err := os.ReadFile(filepath.Join(wantOut, "binding.json"))
	if err != nil {
		t.Fatal(err)
	}
	parsedB, err := canonicaljson.ParseStrict(bindingBytes)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(wantOut, "config.toml")
	cfgRaw, _ := os.ReadFile(cfgPath)
	if !strings.HasPrefix(string(cfgRaw), "# "+config.BoundTOMLComment+"\n") {
		t.Fatalf("missing BoundTOMLComment in %s", cfgPath)
	}
	reloaded, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := evidence.ValidateLocalBinding(parsedB.(map[string]any), reloaded)
	if err != nil {
		t.Fatalf("ValidateLocalBinding: %v", err)
	}
	if workers := svc["workers"].([]any); len(workers) != 1 || fmt.Sprint(workers[0].(map[string]any)["pid"]) != strconv.Itoa(childPID) {
		t.Fatalf("expected worker %d, got %#v", childPID, workers)
	}
	var prepDoc map[string]any
	if rawPrep, err := os.ReadFile(filepath.Join(wantOut, "preparation.json")); err != nil || json.Unmarshal(rawPrep, &prepDoc) != nil || prepDoc["kind"] != bindLocalOutputKind {
		t.Fatalf("unexpected local preparation.json: %s err=%v", string(rawPrep), err)
	}
	if resLH, err := BindLocalService(context.Background(), BindServiceOptions{
		CandidatePath: fix.candidatePath, PID: cmd.Process.Pid, Endpoint: fmt.Sprintf("http://localhost:%d", port), OutDir: filepath.Join(tmp, "bound-lh"),
	}); err != nil || resLH["endpoint"] != fmt.Sprintf("http://localhost:%d", port) {
		t.Fatalf("BindLocalService(localhost): %v err=%v", resLH, err)
	}

	// 2. Community real process: secret not leaked, --port updated, no binding.json.
	commPort := bindTestFreePort(t)
	commFix := bindTestBuildFixture(t, filepath.Join(tmp, "comm-fix"), "", 8080, []string{"-test.run=^TestBindServiceHelperProcess$", "--", "--host", "127.0.0.1", "--port", "8080"}, false)
	commCmd, _, _ := bindTestStartHelper(t, "sleep", commFix.workDir, "-test.run=^TestBindServiceHelperProcess$", "--", "--host", "127.0.0.1", "--port", strconv.Itoa(commPort), "--api-key", "super-secret-value")
	commOut := filepath.Join(tmp, "bound-comm")
	if _, err := BindService(context.Background(), BindServiceOptions{CandidatePath: commFix.candidatePath, PID: commCmd.Process.Pid, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", commPort), OutDir: commOut}); err != nil {
		t.Fatalf("BindService(community): %v", err)
	}
	wantCommOut, _ := evidence.ResolvePathStrict(commOut)
	if _, statErr := os.Stat(filepath.Join(wantCommOut, "binding.json")); !os.IsNotExist(statErr) {
		t.Fatal("community bind must not write binding.json")
	}
	commCfgRaw, _ := os.ReadFile(filepath.Join(wantCommOut, "config.toml"))
	if strings.Contains(string(commCfgRaw), "super-secret-value") {
		t.Fatal("secret leaked into bound config.toml")
	}
	commRel, _ := config.LoadConfig(filepath.Join(wantCommOut, "config.toml"))
	commArgs, _ := stringSliceFromAny(commRel["engine"].(map[string]any)["startup_args"])
	if gotPort, _ := startupOptionValue(commArgs, []string{"--port"}); gotPort != strconv.Itoa(commPort) {
		t.Fatalf("community --port not updated: %v", commArgs)
	}
	var commPrep map[string]any
	if rawPrep, err := os.ReadFile(filepath.Join(wantCommOut, "preparation.json")); err != nil || json.Unmarshal(rawPrep, &commPrep) != nil || commPrep["kind"] != bindCommunityOutputKind {
		t.Fatalf("unexpected community preparation.json: %s err=%v", string(rawPrep), err)
	}
}

func TestBindServiceErrorsTOCTOUAndSymlinkPaths(t *testing.T) {
	resTmp, _ := evidence.ResolvePathStrict(t.TempDir())
	exeResolved, _ := evidence.ResolvePathStrict(os.Args[0])
	port := bindTestFreePort(t)
	epURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	fix := bindTestBuildFixture(t, resTmp, exeResolved, port, []string{"-test.run=^TestBindServiceHelperProcess$", "--", "-m", "$MODEL", "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", "$PORT"}, true)

	// Non-loopback endpoint, invalid PID, existing dir, real listener mismatch.
	var ce *evidence.ContractError
	if _, err := BindService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: os.Getpid(), Endpoint: "http://192.168.1.5:8080", OutDir: filepath.Join(resTmp, "no-write")}); !errors.As(err, &ce) || ce.Field != "config.endpoint.url" {
		t.Fatalf("expected ContractError(config.endpoint.url), got %v", err)
	}
	_, err := BindService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: 0, Endpoint: epURL, OutDir: filepath.Join(resTmp, "bad-pid")})
	assertPrepReason(t, err, "invalid_input")
	existing := filepath.Join(resTmp, "existing-out")
	_ = os.MkdirAll(existing, 0o755)
	_, err = BindService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: os.Getpid(), Endpoint: epURL, OutDir: existing})
	assertPrepReason(t, err, "output_exists")

	wrongPort := bindTestFreePort(t)
	cmd, _, _ := bindTestStartHelper(t, "sleep", fix.workDir, "-test.run=^TestBindServiceHelperProcess$", "--", "-m", fix.modelPath, "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", strconv.Itoa(port))
	_, err = BindLocalService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: cmd.Process.Pid, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", wrongPort), OutDir: filepath.Join(resTmp, "mismatch")})
	assertPreflightErr(t, err, "local_engine_listener_mismatch")

	// Deterministic TOCTOU, SameUser, PID reuse, CWD change, community identity/args mismatch, symlink/.. + re-bind.
	origTicks, origInspect, origListen, origWorkers := bindStartTicksFn, bindInspectLiveFn, bindVerifyListenerFn, bindObserveWorkersFn
	t.Cleanup(func() {
		bindStartTicksFn, bindInspectLiveFn, bindVerifyListenerFn, bindObserveWorkersFn = origTicks, origInspect, origListen, origWorkers
	})
	baseSnap := platforms.LiveProcessSnapshot{
		PID: 5555, StartTicks: 9001, Executable: exeResolved, CWD: fix.workDir, SameUser: true,
		Argv: []string{exeResolved, "-test.run=^TestBindServiceHelperProcess$", "--", "-m", fix.modelPath, "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", strconv.Itoa(port)},
	}
	bindStartTicksFn = func(int) (int64, error) { return 9001, nil }
	bindVerifyListenerFn = func(h string, p, pid int, _ bool) (int, string, error) {
		return pid, fmt.Sprintf("tcp://%s:%d/pid:%d", h, p, pid), nil
	}
	bindObserveWorkersFn = func(int) ([]map[string]any, error) { return nil, nil }

	bindInspectLiveFn = func(int) (platforms.LiveProcessSnapshot, error) { s := baseSnap; s.SameUser = false; return s, nil }
	_, err = BindLocalService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: 5555, Endpoint: epURL, OutDir: filepath.Join(resTmp, "u-err")})
	assertPreflightErr(t, err, "local_engine_service_user_mismatch")

	calls := 0
	bindInspectLiveFn = func(int) (platforms.LiveProcessSnapshot, error) {
		calls++
		s := baseSnap
		if calls >= 2 {
			s.StartTicks = 9002
		}
		return s, nil
	}
	_, err = BindLocalService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: 5555, Endpoint: epURL, OutDir: filepath.Join(resTmp, "reuse-err")})
	assertPreflightErr(t, err, "local_engine_pid_reused")

	calls = 0
	bindInspectLiveFn = func(int) (platforms.LiveProcessSnapshot, error) {
		calls++
		s := baseSnap
		if calls >= 2 {
			s.CWD = resTmp
		}
		return s, nil
	}
	_, err = BindLocalService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: 5555, Endpoint: epURL, OutDir: filepath.Join(resTmp, "mut-err")})
	assertPreflightErr(t, err, "local_engine_service_changed")

	commFix := bindTestBuildFixture(t, filepath.Join(resTmp, "comm"), "", 8080, []string{"--host", "127.0.0.1", "--port", "8080"}, false)
	tickCalls := 0
	bindStartTicksFn = func(int) (int64, error) {
		tickCalls++
		if tickCalls == 1 {
			return 100, nil
		}
		return 101, nil
	}
	bindInspectLiveFn = func(int) (platforms.LiveProcessSnapshot, error) {
		return platforms.LiveProcessSnapshot{PID: 5555, StartTicks: 100, Argv: []string{"llama-server", "--host", "127.0.0.1", "--port", "8080"}, SameUser: true}, nil
	}
	_, err = BindCommunityService(context.Background(), BindServiceOptions{CandidatePath: commFix.candidatePath, PID: 5555, Endpoint: "http://127.0.0.1:8080", OutDir: filepath.Join(resTmp, "comm-id")})
	assertPrepReason(t, err, "service_identity_changed")

	if runtime.GOOS != "windows" {
		nested := filepath.Join(resTmp, "nested-target", "child")
		_ = os.MkdirAll(nested, 0o755)
		link := filepath.Join(resTmp, "dir-link")
		_ = os.Symlink(nested, link)
		bindStartTicksFn = func(int) (int64, error) { return 9001, nil }
		bindInspectLiveFn = func(int) (platforms.LiveProcessSnapshot, error) { return baseSnap, nil }
		rawOut := link + "/../ spaced out "
		res, err := BindLocalService(context.Background(), BindServiceOptions{CandidatePath: fix.candidatePath, PID: 5555, Endpoint: epURL, OutDir: rawOut})
		wantOut := filepath.Join(resTmp, "nested-target", " spaced out ")
		if err != nil || res["out"] != wantOut {
			t.Fatalf("symlink/.. spaced bind: got %v want %q err=%v", res, wantOut, err)
		}
		res2, err := BindService(context.Background(), BindServiceOptions{CandidatePath: rawOut + "/config.toml", PID: 5555, Endpoint: epURL, OutDir: filepath.Join(resTmp, "rebound")})
		if err != nil || res2["candidate"] != filepath.Join(wantOut, "config.toml") {
			t.Fatalf("re-bind bound config failed: %v err=%v", res2, err)
		}
	}
}
