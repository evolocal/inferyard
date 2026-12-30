package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/community"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/hostlock"
	"inferyard/internal/matrix"
	"inferyard/internal/platforms"
)

type (
	M = map[string]any
	S = []any
)

var (
	sharedCLIOnce            sync.Once
	sharedCLIDir, sharedPath string
	sharedCLIErr             error
)

func TestMain(m *testing.M) {
	var ownedLockDir string
	if strings.TrimSpace(os.Getenv(hostlock.LockDirEnv)) == "" {
		if dir, err := os.MkdirTemp("", "inferyard-cli-hostlock-*"); err == nil {
			ownedLockDir = dir
			_ = os.Setenv(hostlock.LockDirEnv, dir)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(sharedCLIDir)
	if ownedLockDir != "" {
		_ = os.RemoveAll(ownedLockDir)
	}
	os.Exit(code)
}

func want(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		noErr(t, err)
		return v
	}
}

func buildPkgBinary(t *testing.T, name, pkg string) string {
	t.Helper()
	build := func(dst string) (string, error) {
		cmd := exec.Command("go", "build", "-o", dst, pkg)
		cmd.Dir, cmd.Env = repoRoot(t), append(os.Environ(), "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if pkg == "./cmd/inferyard" {
		sharedCLIOnce.Do(func() {
			if sharedCLIDir, sharedCLIErr = os.MkdirTemp("", "inferyard-cli-test-*"); sharedCLIErr != nil {
				return
			}
			sharedPath = filepath.Join(sharedCLIDir, cliBinaryNameForOS(runtime.GOOS))
			if out, err := build(sharedPath); err != nil {
				sharedCLIErr, sharedPath = err, out
			}
		})
		want(t, sharedCLIErr == nil, "build inferyard CLI: %v\n%s", sharedCLIErr, sharedPath)
		return sharedPath
	}
	bin := filepath.Join(t.TempDir(), name+pick(runtime.GOOS == "windows", ".exe", ""))
	out, err := build(bin)
	want(t, err == nil, "build %s (%s): %v\n%s", name, pkg, err, out)
	return bin
}

func sharedInferyardBin(t *testing.T) string {
	return buildPkgBinary(t, "inferyard", "./cmd/inferyard")
}

func runCLICmd(t *testing.T, bin string, env []string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	code := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		want(t, ok, "run %s %v: %v", bin, args, err)
		code = ee.ExitCode()
	}
	return code, outBuf.String(), errBuf.String()
}

func decodeJSONEnv(t *testing.T, raw string) M {
	t.Helper()
	var env M
	want(t, json.Unmarshal([]byte(strings.TrimSpace(raw)), &env) == nil, "decode JSON failed:\nraw=%s", raw)
	return env
}

func mustParseCanon(t *testing.T, raw string) M {
	t.Helper()
	return must(canonicaljson.ParseStrict([]byte(raw)))(t).(M)
}

func writeTestFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(path), 0o755))
	noErr(t, os.WriteFile(path, data, perm))
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	writeTestFile(t, path, must(json.Marshal(v))(t), 0o644)
}

func captureStdio(t *testing.T, fn func() int) (int, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	os.Stdout, os.Stderr = outW, errW
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr; _ = outR.Close(); _ = errR.Close() }()
	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(&outBuf, outR) }()
	go func() { defer wg.Done(); _, _ = io.Copy(&errBuf, errR) }()
	code := fn()
	_ = outW.Close()
	_ = errW.Close()
	wg.Wait()
	return code, outBuf.String(), errBuf.String()
}

func TestSafeReasonContract(t *testing.T) {
	for _, r := range []string{
		"mlx_vlm_required", "tiktoken_required", "interrupted", "windows_phase2_live_not_supported",
		"new_internal_reason_without_manual_allowlist", "derived_evidence_damaged:summary.json",
		"unsealed_or_missing:environment.cpu.json", "missing:failed:2", "missing:timeout:14",
		"engine_package_missing:mlx-lm", "native_generation_failed:timeout", "download_hf_failed",
	} {
		want(t, safeReason(r, "preflight_blocked") == r, "safeReason(%q) != itself", r)
	}
	for raw, exp := range map[string]string{
		"local_engine_discovery_failed:context deadline exceeded":       "local_engine_discovery_failed",
		"lab_contract_http_error: required_lab_observation_unavailable": "lab_contract_http_error",
	} {
		want(t, safeReason(raw, "preflight_blocked") == exp, "safeReason(%q) != %q", raw, exp)
	}
	for _, raw := range []string{
		"", "a", "EOF", "has spaces here", "reason_with\nnewline", "reason_with\ttab", "reason_with\x00nul",
		"/Users/alice/secret.gguf", `C:\Users\alice\model.gguf`, "open /Users/alice/model.gguf: no such file or directory",
		`stat C:\Users\alice\key.pem: access denied`, "derived_evidence_damaged:../../etc/passwd",
		"derived_evidence_damaged:sub/file.json", `derived_evidence_damaged:sub\file.json`,
		"local_engine_discovery_failed:open /Users/alice/secret: permission denied", "https://user:pass@example.com/v1",
		"foo_bar:https://example.com/api", "foo_bar:alice@internal.host", "sk-live-1234567890", "hf_abcdef12345678",
		"ghp_abcdef12345678", "gho_abcdef12345678", "ghu_abcdef12345678", "ghs_abcdef12345678", "ghr_abcdef12345678",
		"reason_code:sk-live-1234567890", "reason_code:hf_abcdef12345678", "reason_code:ghp_abcdef12345678",
		"reason_code: leaked token hf_abcdef12345678", "json: cannot unmarshal string into Go value", "http: server closed",
		"exec: executable file not found", "bad__double_underscore", "_leading_underscore", "trailing_underscore_", "a:b:c:d:e", strings.Repeat("a", 129),
	} {
		want(t, safeReason(raw, "evidence_error") == "evidence_error", "safeReason(%q) leaked", raw)
	}
}

func TestFormatDeviceHumanProcessInterference(t *testing.T) {
	hw := M{"platform": "Darwin", "architecture": "arm64", "cpu_model": "Apple M4", "logical_cpus": 10, "memory_total_bytes": int64(16 << 30), "memory_available_bytes": int64(4 << 30), "disk_free_bytes": int64(100 << 30), "disk_path": "/tmp", "gpu": M{"devices": []M{{"name": "Apple M4", "memory_kind": "shared_host", "metal_supported": true}}}}
	mk := func(pi M) string {
		return formatDeviceHuman(commandResult{Command: "device-check", Status: "inspected", Completeness: "complete", Details: M{"hardware": hw, "models": []M{}, "recommendation": M{"status": "blocked", "reason": "no_local_model"}, "platform_capabilities": M{"live_single_run": true, "live_experiments": true}, "process_interference": pi}})
	}
	out := mk(M{"status": "ok", "total_matched": 5, "truncated": true, "processes": []M{
		{"name": "Ollama", "reasons": []string{"ai_runtime", "gpu_memory"}, "gpu_memory_bytes": int64(6 << 30), "rss_bytes": int64(2 << 30), "cpu_percent": 2.0},
		{"name": "Google Chrome", "reasons": []string{"high_memory", "high_cpu"}, "rss_bytes": int64(3 << 30), "cpu_percent": 32.4},
	}})
	for _, sub := range []string{"干扰提示：发现 5 个可能影响测评的本地进程（以下显示前 2 项）", "Ollama（其他 AI/推理服务，占用显存，显存 6.00 GiB，进程内存 2.00 GiB）", "Google Chrome（高内存占用，高 CPU 占用，进程内存 3.00 GiB，CPU 32%）"} {
		want(t, strings.Contains(out, sub), "missing %q in:\n%s", sub, out)
	}
	want(t, !strings.Contains(out, "CPU 2%") && !strings.Contains(mk(M{"status": "ok", "total_matched": 0, "processes": []M{}}), "干扰提示"), "unexpected formatting:\n%s", out)
}

func TestMemoryCheckAndInternalSampleMemoryCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := sharedInferyardBin(t)
	for _, argv := range [][]string{{"memory-check", "--help"}, {"memory-check", "--protect-pid", "1", "--help"}} {
		c, o, _ := runCLICmd(t, bin, nil, argv...)
		want(t, c == 0 && strings.Contains(o, "usage: inferyard memory-check"), "%v: %d %s", argv, c, o)
	}
	for _, bad := range []string{"0", "-1", "abc"} {
		c, o, _ := runCLICmd(t, bin, nil, "memory-check", "--protect-pid", bad)
		doc := decodeJSONEnv(t, o)
		want(t, c == 2 && doc["command"] == "memory-check" && doc["status"] == "blocked", "--protect-pid %s: %d %+v", bad, c, doc)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		outDir := filepath.Join(t.TempDir(), "mem-out")
		c, o, stderr := runCLICmd(t, bin, nil, "memory-check", "--protect-pid", strconv.Itoa(os.Getpid()), "--out", outDir)
		doc := mustParseCanon(t, o)
		det := doc["details"].(M)
		want(t, (c == 0 || c == 3) && doc["command"] == "memory-check" && platforms.ValidateMemoryCheckResult(det) == nil && len(det["protected_requests"].(S)) == 1 && det["protected_requests"].(S)[0].(M)["status"] == "verified", "memory-check: %d stderr=%s doc=%+v", c, stderr, doc)
		noErr(t, platforms.ValidateMemoryCheckResult(mustParseCanon(t, string(must(os.ReadFile(filepath.Join(outDir, "memory-check.json")))(t)))))
		dc, do, _ := runCLICmd(t, bin, nil, "memory-check", "--out", outDir)
		want(t, dc == 4 && decodeJSONEnv(t, do)["status"] == "error", "existing --out: %d %s", dc, do)
	}
	for _, tgt := range []struct{ name, pkg string }{{"inferyard", "./cmd/inferyard"}, {"inferyard-studio", "./studio"}, {"inferyardd", "./studio/cmd/inferyardd"}} {
		t.Run(tgt.name, func(t *testing.T) {
			b := buildPkgBinary(t, tgt.name, tgt.pkg)
			c, o, e := runCLICmd(t, b, nil, "--help")
			want(t, c == 0 && !strings.Contains(o+e, "_internal"), "--help: %d %q %q", c, o, e)
			c, _, e = runCLICmd(t, b, nil, "_internal", "sample-memory", "--max-processes", "0")
			want(t, c == 2 && strings.TrimSpace(e) != "", "bad max-processes: %d %q", c, e)
			if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
				return
			}
			c, out, errOut := runCLICmd(t, b, nil, "_internal", "sample-memory", "--max-processes", "4")
			lines := strings.Split(strings.TrimSpace(out), "\n")
			var first, last S
			want(t, c == 0 && len(lines) >= 2 && json.Unmarshal([]byte(lines[0]), &first) == nil && first[0] == "host" && json.Unmarshal([]byte(lines[len(lines)-1]), &last) == nil && last[0] == "done", "sample-memory: %d err=%s out=%q", c, errOut, out)
		})
	}
}

func TestCleanCLICommandContractAndGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin, tmp := sharedInferyardBin(t), t.TempDir()
	lockDir, ws, mxDir := filepath.Join(tmp, "hostlock"), filepath.Join(tmp, "ws"), filepath.Join(tmp, "mx")
	noErr(t, os.MkdirAll(lockDir, 0o700))
	env := []string{"INFERYARD_HOST_LOCK_DIR=" + lockDir}
	c, o, _ := runCLICmd(t, bin, env, "--help")
	want(t, c == 0 && strings.Contains(o, "clean"), "root --help: %d", c)
	c, o, _ = runCLICmd(t, bin, env, "clean", "--help")
	want(t, c == 0 && strings.Contains(o, "usage: inferyard clean"), "clean --help: %d", c)
	for _, argv := range [][]string{{"clean", "--dry-run=false"}, {"clean", "--yes=false"}, {"clean", "--json=false"}, {"clean", "--workspace", ws, "--matrix-dir", mxDir}} {
		c, _, _ := runCLICmd(t, bin, env, argv...)
		want(t, c == 2, "%v expected exit 2, got %d", argv, c)
	}
	assertBlocked := func(lim string, args ...string) {
		t.Helper()
		c, o, _ := runCLICmd(t, bin, env, args...)
		e := decodeJSONEnv(t, o)
		lims := stringSliceFromAny(e["limitations"])
		want(t, c == 2 && len(lims) == 1 && lims[0] == lim, "%v want 2/%s, got %d %+v", args, lim, c, e)
	}
	for rel, body := range map[string]string{"preparation.json": `{"kind":"community_init.v1"}`, "candidates/c1/prep.json": `{"a":1}`, "results/r1/inputs.json": `{"b":2}`, "models/m1/model.gguf": "w", "engines/e1/llama-server": "b"} {
		writeTestFile(t, filepath.Join(ws, rel), []byte(body), 0o644)
	}
	c, o, _ = runCLICmd(t, bin, env, "clean", "--workspace", ws, "--dry-run", "--json")
	e := decodeJSONEnv(t, o)
	want(t, c == 0 && e["status"] == "dry_run" && int(e["details"].(M)["target_count"].(float64)) == 1 && int(e["details"].(M)["removed_count"].(float64)) == 0, "dry-run: %d %+v", c, e)
	assertBlocked("confirmation_required", "clean", "--workspace", ws, "--scope", "all")
	lk := must(hostlock.Acquire(filepath.Join(lockDir, hostlock.LockFileName), filepath.Join(lockDir, hostlock.StateFileName)))(t)
	assertBlocked("run_active", "clean", "--workspace", ws, "--scope", "all", "--yes")
	_ = lk.Release()
	c, o, _ = runCLICmd(t, bin, env, "clean", "--workspace", ws, "--scope", "all", "--yes", "--json")
	e = decodeJSONEnv(t, o)
	want(t, c == 0 && e["status"] == "cleaned" && int(e["details"].(M)["removed_count"].(float64)) == 2, "cleaned: %d %+v", c, e)
	for _, keep := range []string{"models/m1/model.gguf", "engines/e1/llama-server"} {
		_ = must(os.Stat(filepath.Join(ws, keep)))(t)
	}
	writeTestFile(t, filepath.Join(mxDir, "matrix-summary.json"), []byte(`{"status":"partial"}`), 0o644)
	writeTestFile(t, filepath.Join(mxDir, "trials/t1/attempt-1/results/e.json"), []byte(`{}`), 0o644)
	assertBlocked("matrix_incomplete", "clean", "--matrix-dir", mxDir, "--scope", "all", "--yes")
	for rel, body := range map[string]string{"matrix-summary.json": `{"status":"complete"}`, "report/studio.json": `{"runs":[]}`, "smoke/t1/attempt-1/results/s.json": `{}`, matrix.NodeStateDir + "/services/s1/engine.log": "log"} {
		writeTestFile(t, filepath.Join(mxDir, rel), []byte(body), 0o644)
	}
	mxLock := must(matrix.AcquireOutputLock(mxDir, 0))(t)
	assertBlocked("matrix_active", "clean", "--matrix-dir", mxDir, "--scope", "all", "--yes")
	_ = mxLock.Release()
	c, o, _ = runCLICmd(t, bin, env, "clean", "--matrix-dir", mxDir, "--scope", "all", "--yes", "--json")
	want(t, c == 0, "matrix clean: %d %s", c, o)
	for _, rm := range []string{"smoke", "trials", matrix.NodeStateDir} {
		_, err := os.Stat(filepath.Join(mxDir, rm))
		want(t, os.IsNotExist(err), "expected %s removed", rm)
	}
	_ = must(os.Stat(filepath.Join(mxDir, "report/studio.json")))(t)
	if runtime.GOOS != "windows" {
		symWS := filepath.Join(tmp, "ws-link")
		noErr(t, os.Symlink(ws, symWS))
		assertBlocked("symlink_refused", "clean", "--workspace", symWS)
	}
}

func TestFeedbackCLIScreenshotDryRunValidationAndMultipartSubmit(t *testing.T) {
	dir := t.TempDir()
	mkImg := func(name string, w, h int, asPNG bool) string {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		img.Set(0, 0, color.RGBA{R: 12, G: 99, B: 220, A: 255})
		var buf bytes.Buffer
		if asPNG {
			_ = png.Encode(&buf, img)
		} else {
			_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85})
		}
		p := filepath.Join(dir, name)
		writeTestFile(t, p, buf.Bytes(), 0o600)
		return p
	}
	runFB := func(args ...string) (int, M) {
		orig := feedbackHardwareSnapshotFn
		feedbackHardwareSnapshotFn = nil
		defer func() { feedbackHardwareSnapshotFn = orig }()
		code, out, _ := captureStdio(t, func() int { return runFeedback(args) })
		return code, decodeJSONEnv(t, out)
	}
	pngPath, jpgPath := mkImg("screen 1.JPG", 120, 80, true), mkImg("photo.jpeg", 64, 48, false)
	code, env := runFB("--title", "Screenshot preview test", "--attach-env=false", "--dry-run", "--screenshot", pngPath, "--screenshot", jpgPath)
	atts := env["details"].(M)["attachments"].(S)
	a0, a1 := atts[0].(M), atts[1].(M)
	want(t, code == exitOK && env["status"] == "previewed" && len(atts) == 2 && a0["filename"] == "screen-1.png" && a0["content_type"] == "image/png" && int(a0["width"].(float64)) == 120 && int(a0["height"].(float64)) == 80 && a1["filename"] == "photo.jpg" && a1["content_type"] == "image/jpeg" && int(a1["width"].(float64)) == 64 && int(a1["height"].(float64)) == 48, "dry-run: %d %+v", code, env)
	for name, raw := range map[string][]byte{"not-image.txt": []byte("plain"), "trunc.png": {0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, "trunc.jpg": {0xFF, 0xD8, 0xFF}, "trunc.webp": []byte("RIFF\x00\x00\x00\x00WEBP")} {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, raw, 0o600)
		c, _ := runFB("--title", "Bad "+name, "--attach-env=false", "--dry-run", "--screenshot", p)
		want(t, c == exitBlocked, "bad %s: %d", name, c)
	}
	c, _ := runFB("--title", "Too many", "--attach-env=false", "--screenshot", pngPath, "--screenshot", pngPath, "--screenshot", pngPath, "--screenshot", pngPath)
	want(t, c == exitBlocked, ">3 screenshots: %d", c)
	var gotCT string
	var gotFiles []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-feedback" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotCT = r.Header.Get("Content-Type")
		if mr, err := r.MultipartReader(); err == nil {
			for p, err := mr.NextPart(); err == nil; p, err = mr.NextPart() {
				_, _ = io.ReadAll(p)
				if p.FormName() == "screenshots" {
					gotFiles = append(gotFiles, p.FileName())
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":77,"status":"open","attachments_count":1,"workspace_url":"https://evolocal.ai/me#feedback-77"}`))
	}))
	defer srv.Close()
	authPath := filepath.Join(dir, "auth.json")
	writeJSONFile(t, authPath, community.Credentials{SchemaVersion: 1, SupabaseURL: srv.URL, AccessToken: "cli-token", UserID: "uid-cli", GitHubLogin: "cli-dev"})
	t.Setenv("INFERYARD_AUTH_PATH", authPath)
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-cli")
	code, env = runFB("--title", "CLI multipart upload", "--attach-env=false", "--screenshot", mkImg("bug.png", 90, 60, true))
	det := env["details"].(M)
	want(t, code == exitOK && env["status"] == "created" && strings.HasPrefix(gotCT, "multipart/form-data;") && len(gotFiles) == 1 && gotFiles[0] == "bug.png" && int(det["ticket_id"].(float64)) == 77 && int(det["attachments_count"].(float64)) == 1, "live submit: code=%d ct=%q files=%v env=%+v", code, gotCT, gotFiles, env)
}

func TestEngineListCLIManifestContract(t *testing.T) {
	code, out, errOut := captureStdio(t, func() int { return run([]string{"engine", "list", "--json"}) })
	want(t, code == exitOK && errOut == "", "engine list --json: code=%d err=%q", code, errOut)
	var manifest []engine.DriverManifest
	noErr(t, json.Unmarshal([]byte(out), &manifest))
	want(t, len(manifest) == len(engine.ExportManifest()), "manifest len=%d want %d", len(manifest), len(engine.ExportManifest()))
	want(t, manifest[0].ID == engine.ExportManifest()[0].ID, "first driver mismatch: %+v", manifest[0])

	code, humanOut, errOut := captureStdio(t, func() int { return run([]string{"engine", "list"}) })
	want(t, code == exitOK && errOut == "" && strings.Contains(humanOut, "llama-cpp") && strings.Contains(humanOut, "mlx-lm"), "engine list human: code=%d err=%q out=%q", code, errOut, humanOut)
}
