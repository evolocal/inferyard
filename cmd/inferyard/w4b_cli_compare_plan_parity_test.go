package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func w4bWriteCompareConfig(t *testing.T, dir, family, modelDir, tplPath, tplSHA, bundlePath, bundleVer string) string {
	t.Helper()
	rtDir := filepath.Join(dir, "rt-"+family)
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(rtDir, "server")
	if err := os.WriteFile(exePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exeID, err := config.HashFile(context.Background(), exePath, "")
	if err != nil {
		t.Fatal(err)
	}
	decl := map[string]any{
		"schema_version":    int64(3),
		"definition":        config.LocalInstallationDefinition,
		"family":            family,
		"executable":        exePath,
		"working_directory": dir,
		"runtime_roots":     []any{rtDir},
		"environment":       map[string]any{"PYTHONDONTWRITEBYTECODE": "1"},
	}
	rtDoc := map[string]any{
		"schema_version": int64(3),
		"definition":     config.LocalRuntimeDefinition,
		"installation":   decl,
		"python":         nil,
		"roots": []any{map[string]any{
			"path": exePath,
			"entries": []any{map[string]any{
				"path": filepath.Base(exePath), "sha256": exeID.SHA256,
				"size": exeID.Size, "symlink": nil,
			}},
		}},
		"unresolved_libraries": []any{},
	}
	rtRaw, err := canonicaljson.MarshalCompact(rtDoc)
	if err != nil {
		t.Fatal(err)
	}
	rtPath := filepath.Join(dir, "runtime-"+family+".json")
	if err := os.WriteFile(rtPath, rtRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	startup := []any{"--model", modelDir, "--host", "127.0.0.1", "--port", "8080"}
	if family == "omlx" {
		startup = []any{"serve", "--model-dir", filepath.Dir(modelDir), "--host", "127.0.0.1", "--port", "8080"}
	}
	cfg := map[string]any{
		"schema_version": int64(3),
		"definition":     "local-engine-config.v1",
		"device":         map[string]any{"id": "W4B-CMP-1", "client_position": "same_host_native"},
		"model": map[string]any{
			"display_name": "Local model", "repo": "local", "revision": "frozen",
			"kind": "directory", "local_path": modelDir, "packing": "4bit",
			"template_path": tplPath, "template_sha256": tplSHA,
		},
		"engine": map[string]any{
			"adapter": "local_openai_v1", "family": family, "backend": "metal",
			"installation_path": rtPath, "installation_sha256": evidence.SHA256Bytes(rtRaw),
			"startup_args": startup, "working_directory": dir, "served_model": filepath.Base(modelDir),
			"environment": map[string]any{"PYTHONDONTWRITEBYTECODE": "1"},
		},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(12345), "process_start_ticks": int64(67890)},
		"bundle":     map[string]any{"path": bundlePath, "version": bundleVer},
		"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(16)},
		"conditions": map[string]any{
			"context_size": int64(4096), "cache_policy": "unknown", "ac_online": true,
			"profile": "balanced", "governor": "unknown", "epp": "unknown",
			"model_loaded": true, "background_load": "idle",
		},
		"execution": map[string]any{"require_fresh_process": true, "warmup_count": int64(0)},
		"safety":    map[string]any{"interval_seconds": 0.5, "check_environment": true},
		"output":    map[string]any{"root": "results"},
	}
	rendered, err := config.RenderTOML(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, family+".toml")
	if err := os.WriteFile(p, []byte(rendered), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func validateComparePlanDoc(t *testing.T, label string, raw []byte) {
	t.Helper()
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatalf("%s invalid JSON: %v\nraw=%s", label, err, raw)
	}
	rootMap, ok := val.(map[string]any)
	if !ok {
		t.Fatalf("%s expected JSON object: %s", label, raw)
	}
	planObj := rootMap
	if det, ok := rootMap["details"].(map[string]any); ok {
		planObj = det
	}
	sha, _ := planObj["plan_sha256"].(string)
	if len(sha) != 64 {
		t.Fatalf("%s expected 64-char plan_sha256, got %q", label, sha)
	}
	if want, err := config.PlanHash(planObj); err != nil || want != sha {
		t.Fatalf("%s plan_sha256 mismatch: got=%q want=%q err=%v", label, sha, want, err)
	}
}

func TestW4bComparePlan(t *testing.T) {
	root := repoRoot(t)
	goBin := buildGoCLI(t, root)
	env := w2bEnvWithOverrides(map[string]string{"INFERYARD_NO_DAEMON": "1"})
	tmp := canonicalTempDir(t)

	// Trailing-space directory + symlink/.. traversal test. Win32 strips trailing
	// spaces from path segments, so Windows keeps the embedded/leading-space case.
	spaceName := "space dir "
	if runtime.GOOS == "windows" {
		spaceName = " space dir"
	}
	spaceDir := filepath.Join(tmp, spaceName)
	modelDir := filepath.Join(spaceDir, "models", "demo-mlx")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "config.json"), []byte(`{"model_type":"qwen2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tplPath := filepath.Join(spaceDir, "chat.jinja")
	if err := os.WriteFile(tplPath, []byte("{{ messages }}"), 0o600); err != nil {
		t.Fatal(err)
	}
	tplSHA := evidence.SHA256Bytes([]byte("{{ messages }}"))
	rawBnd, err := bundles.BundleBytes("zh-smoke")
	if err != nil {
		t.Fatal(err)
	}
	var bndMeta struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(rawBnd, &bndMeta); err != nil || bndMeta.Version == "" {
		t.Fatalf("parse zh-smoke version: %v", err)
	}
	bndPath := filepath.Join(spaceDir, "zh-smoke.json")
	if err := os.WriteFile(bndPath, rawBnd, 0o600); err != nil {
		t.Fatal(err)
	}
	leftCfg := w4bWriteCompareConfig(t, spaceDir, "mlx-lm", modelDir, tplPath, tplSHA, bndPath, bndMeta.Version)
	rightCfg := w4bWriteCompareConfig(t, spaceDir, "omlx", modelDir, tplPath, tplSHA, bndPath, bndMeta.Version)

	dryArgs := []string{
		"compare-plan",
		"--left-config", leftCfg,
		"--right-config", rightCfg,
		"--bundle", bndPath,
		"--experiment-id", "w4b-cmp-exp",
		"--dry-run",
	}
	goDryCode, goDryOut, goDryErr := runCLI(t, root, env, goBin, dryArgs...)
	if goDryCode != 0 {
		t.Fatalf("compare-plan --dry-run failed: code=%d (%s) out=%s", goDryCode, goDryErr, goDryOut)
	}
	validateComparePlanDoc(t, "compare-plan --dry-run", goDryOut)

	linkTarget := filepath.Join(tmp, "deep", "nest")
	if err := os.MkdirAll(linkTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	symLink := filepath.Join(tmp, "sym-link")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(linkTarget, symLink); err != nil {
			t.Fatal(err)
		}
	}
	goOut := filepath.Join(tmp, "deep", " go-plan")
	goOutArg := goOut
	if runtime.GOOS != "windows" {
		goOutArg = symLink + "/../ go-plan"
	}
	goCode, goStdout, goStderr := runCLI(t, root, env, goBin,
		"compare-plan", "--left-config", leftCfg, "--right-config", rightCfg, "--bundle", bndPath, "--out", goOutArg)
	if goCode != 0 {
		t.Fatalf("compare-plan --out failed: code=%d (%s) out=%s", goCode, goStderr, goStdout)
	}
	validateComparePlanDoc(t, "compare-plan --out", goStdout)
	goPlanRaw, err := os.ReadFile(filepath.Join(goOut, "plan.json"))
	if err != nil {
		t.Fatalf("read plan.json in %q: %v", goOut, err)
	}
	validateComparePlanDoc(t, "disk plan.json", goPlanRaw)
	assertW4aVerify(t, root, goBin, env, goOut, "validated")

	// Existing output directory must be rejected with exit 2.
	assertGoCLIExpect(t, root, goBin, env, []string{
		"compare-plan", "--left-config", leftCfg, "--right-config", rightCfg, "--bundle", bndPath, "--out", goOut,
	}, 2, true)
}
