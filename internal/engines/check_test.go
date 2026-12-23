package engines

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
)

func validateEngineCheckSchema(t *testing.T, res *CheckExecution) {
	t.Helper()
	sch, err := schemas.Compile("engine_check")
	if err != nil {
		t.Fatalf("compile engine_check schema: %v", err)
	}
	limits := res.Limitations
	if limits == nil {
		limits = []string{}
	}
	wire := map[string]any{
		"command": "engine check", "status": res.Status, "completeness": res.Completeness,
		"run_id": nil, "evidence_dir": nil, "limitations": limits, "details": res.Details,
	}
	raw, err := canonicaljson.MarshalCompact(wire)
	if err != nil {
		t.Fatalf("marshal wire: %v", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("unmarshal wire: %v", err)
	}
	if err := sch.Validate(doc); err != nil {
		t.Fatalf("wire failed engine_check.schema.json validation: %v\nwire:\n%s", err, string(raw))
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestCheckMutualExclusivityAndInstallationBranch(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	for _, opts := range []CheckOptions{
		{},
		{EnginePath: "/a", InstallationPath: "/b"},
		{EnginePath: "/a", RuntimeReceiptPath: "/b", InstallationPath: "/c"},
	} {
		res, err := Check(ctx, opts)
		if err != nil || res.ExitCode != 2 || res.Status != "blocked" || res.Limitations[0] != "invalid_input" {
			t.Fatalf("expected blocked invalid_input, got err=%v res=%+v", err, res)
		}
		validateEngineCheckSchema(t, res)
	}

	exe := writeTestFile(t, filepath.Join(tmp, "llama-server"), []byte("binary"), 0o755)
	instPath := filepath.Join(tmp, "inst.json")
	if initRes, err := InitInstallation(ctx, InitInstallationOptions{
		Family: "llama-cpp", Executable: exe, OutPath: instPath,
	}); err != nil || initRes.ExitCode != 0 {
		t.Fatalf("init failed: err=%v res=%+v", err, initRes)
	}
	res, err := Check(ctx, CheckOptions{InstallationPath: instPath})
	if err != nil {
		t.Fatalf("Check err: %v", err)
	}
	validateEngineCheckSchema(t, res)
	if res.ExitCode != 0 || res.Status != "checked" || res.Details["eligible"] != true ||
		res.Details["family"] != "llama-cpp" || res.Details["reason"] != nil ||
		res.Details["definition"] != localCheckDefinition ||
		res.Details["verification_scope"] != "installation_runtime_closure_only" ||
		res.Details["model_requests_sent"] != 0 || res.Details["ready_to_run"] != false {
		t.Fatalf("unexpected valid installation check: %+v", res)
	}
	if sha, _ := res.Details["declaration_sha256"].(string); !digestHexRe.MatchString(sha) {
		t.Fatalf("invalid declaration_sha256: %v", res.Details["declaration_sha256"])
	}

	badJSON := writeTestFile(t, filepath.Join(tmp, "bad.json"), []byte("{invalid"), 0o600)
	for _, p := range []string{filepath.Join(tmp, "nope.json"), badJSON} {
		r, err := Check(ctx, CheckOptions{InstallationPath: p})
		if err != nil {
			t.Fatalf("Check err: %v", err)
		}
		validateEngineCheckSchema(t, r)
		if r.ExitCode != 0 || r.Details["eligible"] != false ||
			r.Details["reason"] != "local_engine_json_unreadable" ||
			r.Details["family"] != nil || r.Details["declaration_sha256"] != nil {
			t.Fatalf("unexpected unreadable result for %s: %+v", p, r)
		}
	}

	psRoot := filepath.Join(tmp, "ps-no-engine")
	writeTestFile(t, filepath.Join(psRoot, "serve", "server.py"), []byte("# s"), 0o644)
	writeTestFile(t, filepath.Join(psRoot, "setup.py"), []byte("# setup"), 0o644)
	psPy := writeTestFile(t, filepath.Join(psRoot, ".venv", "bin", "python"), []byte("#!/bin/sh\n"), 0o755)
	psRootRes, _ := safeResolve(psRoot)
	psPyRes, _ := safeResolve(psPy)
	psInst := writeTestFile(t, filepath.Join(tmp, "ps.json"), mustMarshal(t, map[string]any{
		"schema_version": 3, "definition": installationDef, "family": "polystrata",
		"executable": psPyRes, "working_directory": psRootRes,
		"runtime_roots": []string{psRootRes}, "environment": map[string]any{},
	}), 0o600)
	psRes, _ := Check(ctx, CheckOptions{InstallationPath: psInst})
	validateEngineCheckSchema(t, psRes)
	if psRes.ExitCode != 0 || psRes.Details["eligible"] != false ||
		psRes.Details["family"] != "polystrata" ||
		psRes.Details["reason"] != "local_engine_polystrata_engine_missing" ||
		psRes.Details["declaration_sha256"] != nil {
		t.Fatalf("unexpected polystrata missing-engine check: %+v", psRes)
	}

	secretInst := writeTestFile(t, filepath.Join(tmp, "secret.json"), mustMarshal(t, map[string]any{
		"schema_version": 3, "definition": installationDef, "family": "llama-cpp",
		"executable": exe, "working_directory": tmp, "runtime_roots": []string{tmp},
		"environment": map[string]any{"OPENAI_API_KEY": "sk-secret1234567890"},
	}), 0o600)
	secRes, _ := Check(ctx, CheckOptions{InstallationPath: secretInst})
	validateEngineCheckSchema(t, secRes)
	if secRes.ExitCode != 2 || secRes.Status != "blocked" || secRes.Limitations[0] != "invalid_input" ||
		secRes.Details["field"] != "installation.environment" {
		t.Fatalf("unexpected secret ContractError check: %+v", secRes)
	}
	arrayInst := writeTestFile(t, filepath.Join(tmp, "arr.json"), []byte("[]"), 0o600)
	arrRes, _ := Check(ctx, CheckOptions{InstallationPath: arrayInst})
	validateEngineCheckSchema(t, arrRes)
	if arrRes.ExitCode != 2 || arrRes.Status != "blocked" || arrRes.Details["field"] != "installation" {
		t.Fatalf("unexpected non-object ContractError check: %+v", arrRes)
	}
}

func TestCheckLegacyDarwinEngineAndSubprocessErrors(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	linuxEnv := legacyEnv{platformFn: func() (string, string) { return "Linux", "x64" }}
	res, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: "/unused"}, linuxEnv)
	if res.ExitCode != 2 || res.Limitations[0] != "unsupported_platform" {
		t.Fatalf("expected unsupported_platform, got %+v", res)
	}
	validateEngineCheckSchema(t, res)

	darwinEnv := func(out versionOutput, runErr error) legacyEnv {
		return legacyEnv{
			platformFn:      func() (string, string) { return "Darwin", "arm64" },
			runVersion:      func(context.Context, string, time.Duration) (versionOutput, error) { return out, runErr },
			useVersionCache: false,
		}
	}
	wrongFlag, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: "/unused"}, darwinEnv(versionOutput{}, nil))
	if wrongFlag.ExitCode != 2 || wrongFlag.Limitations[0] != "invalid_input" {
		t.Fatalf("expected invalid_input for wrong Darwin flag, got %+v", wrongFlag)
	}
	validateEngineCheckSchema(t, wrongFlag)

	dirMetal := filepath.Join(tmp, "metal-eng")
	engMetal := writeTestFile(t, filepath.Join(dirMetal, "llama-server"), []byte("bin"), 0o755)
	writeTestFile(t, filepath.Join(dirMetal, "libggml-metal.dylib"), []byte("dylib"), 0o644)
	rMetal, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engMetal}, darwinEnv(versionOutput{stderr: "version: 10743 (adfffbe41)\n"}, nil))
	validateEngineCheckSchema(t, rMetal)
	modes := rMetal.Details["modes"].(map[string]any)
	if rMetal.ExitCode != 0 || rMetal.Details["eligible"] != true || rMetal.Details["expected_release"] != Release ||
		rMetal.Details["reported_version"] != "version: 10743 (adfffbe41)" ||
		modes["cpu"] != true || modes["metal"] != true || rMetal.Details["mode"] != nil {
		t.Fatalf("unexpected Darwin metal check: %+v", rMetal)
	}

	dirCPU := filepath.Join(tmp, "cpu-eng")
	engCPU := writeTestFile(t, filepath.Join(dirCPU, "llama-server"), []byte("bin"), 0o755)
	writeTestFile(t, filepath.Join(dirCPU, "libllama.dylib"), []byte("dylib"), 0o644)
	rCPU, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engCPU}, darwinEnv(versionOutput{stdout: "version: 5123 (abcdef012)\n"}, nil))
	validateEngineCheckSchema(t, rCPU)
	if rCPU.Details["eligible"] != true || rCPU.Details["expected_release"] != "b5123-abcdef012" ||
		rCPU.Details["modes"].(map[string]any)["metal"] != false {
		t.Fatalf("unexpected Darwin CPU-only check: %+v", rCPU)
	}

	dirNoLib := filepath.Join(tmp, "nolib")
	engNoLib := writeTestFile(t, filepath.Join(dirNoLib, "llama-server"), []byte("bin"), 0o755)
	rNoLib, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engNoLib}, darwinEnv(versionOutput{}, nil))
	validateEngineCheckSchema(t, rNoLib)
	if rNoLib.ExitCode != 0 || rNoLib.Details["eligible"] != false || rNoLib.Details["reason"] != "invalid_library_manifest" {
		t.Fatalf("expected invalid_library_manifest, got %+v", rNoLib)
	}

	if runtime.GOOS != "windows" {
		outside := writeTestFile(t, filepath.Join(tmp, "outside.dylib"), []byte("x"), 0o644)
		dirEsc := filepath.Join(tmp, "esc")
		engEsc := writeTestFile(t, filepath.Join(dirEsc, "llama-server"), []byte("bin"), 0o755)
		_ = os.Symlink(outside, filepath.Join(dirEsc, "libesc.dylib"))
		rEsc, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engEsc}, darwinEnv(versionOutput{}, nil))
		validateEngineCheckSchema(t, rEsc)
		if rEsc.ExitCode != 0 || rEsc.Details["reason"] != "invalid_library_manifest" {
			t.Fatalf("expected invalid_library_manifest on escape, got %+v", rEsc)
		}

		dirBroken := filepath.Join(tmp, "broken")
		engBroken := writeTestFile(t, filepath.Join(dirBroken, "llama-server"), []byte("bin"), 0o755)
		_ = os.Symlink(filepath.Join(dirBroken, "missing.dylib"), filepath.Join(dirBroken, "libbad.dylib"))
		rBroken, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engBroken}, darwinEnv(versionOutput{}, nil))
		validateEngineCheckSchema(t, rBroken)
		if rBroken.ExitCode != 0 || rBroken.Details["reason"] != "invalid_library_manifest" {
			t.Fatalf("expected invalid_library_manifest on broken symlink, got %+v", rBroken)
		}
	}

	rUnsup, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engCPU}, darwinEnv(versionOutput{stdout: "custom-build-unknown"}, nil))
	validateEngineCheckSchema(t, rUnsup)
	if rUnsup.ExitCode != 0 || rUnsup.Details["reason"] != "unsupported_engine_build_requires_adapter_validation" {
		t.Fatalf("expected unsupported build ineligible, got %+v", rUnsup)
	}

	if runtime.GOOS != "windows" {
		dirFail := filepath.Join(tmp, "fail-sub")
		script := "#!/bin/sh\nprintf 'prefix-" + strings.Repeat("x", 550) + "\\033[31m\\007--hf-token=hf_topsecret99999 missing lib\\033[0m\\n' >&2\nexit 127\n"
		engFail := writeTestFile(t, filepath.Join(dirFail, "llama-server"), []byte(script), 0o755)
		writeTestFile(t, filepath.Join(dirFail, "libllama.dylib"), []byte("d"), 0o644)
		realEnv := defaultLegacyEnv()
		realEnv.platformFn = func() (string, string) { return "Darwin", "arm64" }
		realEnv.useVersionCache = false
		rFail, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engFail}, realEnv)
		validateEngineCheckSchema(t, rFail)
		if rFail.ExitCode != 4 || rFail.Status != "error" || rFail.Limitations[0] != "engine_version_query_failed" || rFail.Details["exit_code"] != 127 {
			t.Fatalf("unexpected non-zero subprocess result: %+v", rFail)
		}
		tail, _ := rFail.Details["stderr_tail"].(string)
		if len([]rune(tail)) > 512 || !strings.HasSuffix(tail, "--hf-token=*** missing lib") ||
			strings.Contains(tail, "hf_topsecret99999") || strings.Contains(tail, "\x1b") || strings.Contains(tail, "\x07") {
			t.Fatalf("unexpected sanitized stderr_tail: %q", tail)
		}

		dirHang := filepath.Join(tmp, "hang-sub")
		engHang := writeTestFile(t, filepath.Join(dirHang, "llama-server"), []byte("#!/bin/sh\nprintf 'hung in init' >&2\nexec sleep 5\n"), 0o755)
		writeTestFile(t, filepath.Join(dirHang, "libllama.dylib"), []byte("d"), 0o644)
		realEnv.versionTimeout = 150 * time.Millisecond
		rHang, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: engHang}, realEnv)
		validateEngineCheckSchema(t, rHang)
		if rHang.ExitCode != 4 || rHang.Details["exit_code"] != nil || rHang.Details["timed_out"] != true {
			t.Fatalf("unexpected timeout result: %+v", rHang)
		}
	}
}

func TestCheckLegacyDarwinSplashVersion(t *testing.T) {
	if v, ok := ParseSplashVersion("Splash 1.9.1\n"); !ok || v != "1.9.1" {
		t.Fatalf("ParseSplashVersion(Splash 1.9.1) = (%q, %v)", v, ok)
	}
	if _, ok := ParseSplashVersion("unrelated 1.0"); ok {
		t.Fatal("expected non-Splash version string to fail")
	}

	tmp := t.TempDir()
	splashBin := writeTestFile(t, filepath.Join(tmp, "splash"), []byte("#!/bin/sh\n"), 0o755)
	env := legacyEnv{
		platformFn: func() (string, string) { return "Darwin", "arm64" },
		runVersion: func(context.Context, string, time.Duration) (versionOutput, error) {
			return versionOutput{stdout: "Splash 1.9.1\n"}, nil
		},
		useVersionCache: false,
	}
	res, err := checkLegacyWithEnv(context.Background(), CheckOptions{EnginePath: splashBin}, env)
	if err != nil {
		t.Fatalf("checkLegacyWithEnv(splash): %v", err)
	}
	validateEngineCheckSchema(t, res)
	modes := res.Details["modes"].(map[string]any)
	if res.ExitCode != 0 || res.Details["eligible"] != true ||
		res.Details["expected_release"] != "1.9.1" ||
		res.Details["reported_version"] != "Splash 1.9.1" ||
		modes["metal"] != true || modes["cpu"] != false {
		t.Fatalf("unexpected splash legacy check result: %+v", res)
	}
}
