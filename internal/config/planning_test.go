package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func TestCompilePlanWriteAndReadFrozenPlan(t *testing.T) {
	srcDir := t.TempDir()
	_, bndRaw := writeTestBundle(t, srcDir)
	fixtureTOML, err := os.ReadFile(validFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(fixtureTOML), `path = "../contracts/bundle.valid.json"`, `path = "bundle.json"`, 1)
	_ = os.WriteFile(filepath.Join(srcDir, "config.toml"), []byte(cfgText), 0o644)
	bdoc, err := bundles.ValidateBundleBytes(bndRaw)
	if err != nil {
		t.Fatal(err)
	}
	var caseIDs []string
	for _, rc := range bdoc["cases"].([]any) {
		caseIDs = append(caseIDs, rc.(map[string]any)["case_id"].(string))
	}
	exp := map[string]any{
		"schema_version": int64(3), "experiment_id": "exp-fixture-1", "name": "Fixture Experiment",
		"definition_versions": DefaultDefinitionVersions(),
		"execution":           map[string]any{"concurrency": int64(1), "automatic_retries": int64(0), "order": "seeded", "seed": int64(42), "service_transition": "operator_verified"},
		"comparison":          map[string]any{"mode": "model", "factor": nil},
		"budget":              map[string]any{"max_requests": int64(100), "max_wall_seconds": int64(50000), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		"workloads": []any{map[string]any{
			"workload_id": "wl-main", "purpose": "quality",
			"config":                  map[string]any{"path": "config.toml", "sha256": evidence.SHA256Bytes([]byte(cfgText))},
			"bundle":                  map[string]any{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bndRaw)},
			"protocol":                map[string]any{"kind": "fixed", "case_ids": stringSliceToAny(caseIDs)},
			"repeats":                 int64(2), "timeout_seconds": int64(180), "overhead_budget_seconds": int64(10),
			"input_target_tokens": nil, "output_budget_tokens": int64(512),
		}},
	}
	plan, err := CompilePlan(exp)
	if err != nil {
		t.Fatalf("CompilePlan: %v", err)
	}
	if _, ok := plan["request_budget_seconds"].(int64); !ok {
		t.Fatalf("request_budget_seconds type = %T, want int64", plan["request_budget_seconds"])
	}
	if hash, err := PlanHash(plan); err != nil || hash != plan["plan_sha256"] {
		t.Fatalf("PlanHash mismatch: %s vs %v (%v)", hash, plan["plan_sha256"], err)
	}
	expPath := filepath.Join(srcDir, "experiment.json")
	writeCanonicalJSONFile(t, expPath, exp)
	planDir := filepath.Join(t.TempDir(), "frozen-plan")
	written, err := WritePlan(expPath, planDir, "")
	if err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	frozen, err := ReadFrozenPlan(filepath.Join(planDir, "plan.json"))
	if err != nil || frozen.Plan["plan_sha256"] != written["plan_sha256"] || len(frozen.Workloads) != 1 {
		t.Fatalf("ReadFrozenPlan failed: err=%v", err)
	}
	// Hash verification and version-conflict check precede UnsupportedFormatError.
	tmp := t.TempDir()
	for _, tc := range []struct {
		name, wantCode string
		planVer, expVer int64
		corruptHash    bool
		wantUnsupported bool
	}{
		{"bad hash beats old version", "plan_content_hash_mismatch", 2, 2, true, false},
		{"version conflict beats old version", "plan_version_conflict", 2, 4, false, false},
		{"valid hash triggers unsupported", "", 2, 2, false, true},
	} {
		doc := map[string]any{"schema_version": tc.planVer, "experiment": map[string]any{"schema_version": tc.expVer, "experiment_id": "e1"}}
		h, _ := PlanHash(doc)
		if tc.corruptHash {
			h = strings.Repeat("f", 64)
		}
		doc["plan_sha256"] = h
		p, _ := writeCanonicalJSONFile(t, filepath.Join(tmp, tc.name+".json"), doc)
		_, rErr := ReadFrozenPlan(p)
		if tc.wantUnsupported {
			var ufe *evidence.UnsupportedFormatError
			if !errors.As(rErr, &ufe) {
				t.Fatalf("%s: got %v, want UnsupportedFormatError", tc.name, rErr)
			}
		} else if !evidence.IsEvidenceCode(rErr, tc.wantCode) {
			t.Fatalf("%s: got %v, want %s", tc.name, rErr, tc.wantCode)
		}
	}
	if _, _, err := SourceBytes(planDir, map[string]any{"path": "../escape.json", "sha256": strings.Repeat("a", 64)}); !evidence.IsEvidenceCode(err, "plan_reference_escapes_input_directory") {
		t.Fatalf("escape SourceBytes err = %v", err)
	}
}

func TestClassifyContextSpeedProfileAndStartupValidation(t *testing.T) {
	rawBundle, err := bundles.BundleBytes("zh-context-speed")
	if err != nil {
		t.Fatal(err)
	}
	bundleDoc, err := bundles.ValidateBundleBytes(rawBundle)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(validFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg["bundle"].(map[string]any)["version"] = ContextSpeedBundleVersion
	cfg["generation"] = ContextSpeedGeneration()
	cfg["conditions"].(map[string]any)["context_size"] = int64(65536)
	cfg["conditions"].(map[string]any)["cache_policy"] = "disabled"
	cfg["engine"].(map[string]any)["startup_args"] = []any{"-m", "/models/m.gguf", "-c", "65536", "-np", "1", "--reasoning", "off", "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0"}
	hex64 := strings.Repeat("a", 64)
	exp := map[string]any{
		"schema_version": int64(3), "experiment_id": "exp-cs-1", "name": "Context Speed 64k", "profile": ContextSpeedProfile,
		"definition_versions": DefaultDefinitionVersions(), "execution": FixedSerialExecution(),
		"comparison": map[string]any{"mode": "model", "factor": nil},
		"budget":     map[string]any{"max_requests": int64(5), "max_wall_seconds": int64(10000), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		"workloads": []any{map[string]any{
			"workload_id": "wl-cs-64k", "purpose": "performance",
			"config": map[string]any{"path": "config.toml", "sha256": hex64}, "bundle": map[string]any{"path": "bundle.json", "sha256": hex64},
			"protocol": map[string]any{"kind": "fixed", "case_ids": []any{"context-speed-64k"}}, "repeats": int64(5),
			"timeout_seconds": int64(180), "overhead_budget_seconds": int64(0), "input_target_tokens": nil,
			"output_budget_tokens": int64(256), "output_mode": FixedOutputMode,
		}},
	}
	plan, err := CompilePlan(exp)
	if err != nil {
		t.Fatalf("CompilePlan: %v", err)
	}
	if got, err := ClassifyVerifiedInputs(plan, cfg, bundleDoc); err != nil || got != ContextSpeedProfile {
		t.Fatalf("ClassifyVerifiedInputs = (%q, %v)", got, err)
	}
	var ce *evidence.ContractError
	if _, err := ClassifyWorkloadInputs(exp["workloads"].([]any)[0].(map[string]any), cfg, bundleDoc, ""); !errors.As(err, &ce) || ce.Reason != "profile_missing" {
		t.Fatalf("missing profile err = %v", err)
	}
	// Bounded --device and --log-verbosity startup option checks.
	baseArgs := []any{"-m", "/tmp/m.gguf", "-c", "4096", "-np", "1", "--reasoning", "off", "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0"}
	for _, tc := range []struct {
		backend    string
		extra      []any
		wantReason string
	}{
		{"cuda", []any{"--device", "CUDA0", "--log-verbosity=4"}, ""},
		{"metal", []any{"--device=CUDA0"}, "startup_recipe_mismatch"},
		{"cuda", []any{"--device=CUDA01"}, "startup_recipe_mismatch"},
		{"cuda", []any{"--log-verbosity", "3"}, "startup_recipe_mismatch"},
		{"cuda", []any{"--device="}, "startup_value_missing"},
		{"cuda", []any{"--log-verbosity"}, "startup_value_missing"},
		{"cuda", []any{"--device", "CUDA0", "--device=CUDA1"}, "startup_option_ambiguous"},
		{"cuda", []any{"--unknown-flag"}, "startup_option_unsupported"},
	} {
		err := validateContextSpeedStartup(map[string]any{
			"engine":     map[string]any{"backend": tc.backend, "startup_args": append(append([]any(nil), baseArgs...), tc.extra...)},
			"conditions": map[string]any{"context_size": int64(4096)},
		})
		if tc.wantReason == "" {
			if err != nil {
				t.Fatalf("args=%v unexpected err=%v", tc.extra, err)
			}
		} else if !errors.As(err, &ce) || ce.Reason != tc.wantReason {
			t.Fatalf("args=%v err=%v, want %s", tc.extra, err, tc.wantReason)
		}
	}
	if _, err := canonicaljson.MarshalCompact(plan); err != nil {
		t.Fatal(err)
	}
}

func TestClassifySplashContextSpeedStartupValidation(t *testing.T) {
	rawBundle, err := bundles.BundleBytes("zh-context-speed")
	if err != nil {
		t.Fatal(err)
	}
	bundleDoc, err := bundles.ValidateBundleBytes(rawBundle)
	if err != nil {
		t.Fatal(err)
	}
	splashBase := []any{"serve", "--model", "local/muse", "--model-dir", "/m/muse.gguf", "--max-context", "65536", "--no-webui", "--max-concurrent-requests", "1", "--host", "127.0.0.1", "--port", "48857", "--max-cache-disk", "0"}
	mkCfg := func(family, adapter string, args []any) map[string]any {
		return map[string]any{
			"bundle":     map[string]any{"version": ContextSpeedBundleVersion},
			"engine":     map[string]any{"adapter": adapter, "family": family, "backend": "metal", "startup_args": args},
			"conditions": map[string]any{"context_size": int64(65536), "slots": int64(1), "cache_policy": "disabled"},
			"generation": ContextSpeedGeneration(),
			"execution":  map[string]any{"repeats": int64(1), "concurrency": int64(1), "warmup_count": int64(0), "order": "fixed", "require_fresh_process": false},
		}
	}
	wl := map[string]any{
		"workload_id": "context-speed", "purpose": "performance", "repeats": int64(5),
		"output_mode": FixedOutputMode, "protocol": map[string]any{"kind": "fixed", "case_ids": []any{"context-speed-64k"}},
		"input_target_tokens": nil, "output_budget_tokens": int64(256),
	}
	if got, err := ClassifyWorkloadInputs(wl, mkCfg("splash", LocalAdapter, splashBase), bundleDoc, ContextSpeedProfile); err != nil || got != ContextSpeedProfile {
		t.Fatalf("valid splash context-speed failed: got=%q err=%v", got, err)
	}
	var ce *evidence.ContractError
	for name, tc := range map[string]struct {
		family, adapter, want string
		args                  []any
	}{
		"mlx_rejected":         {"mlx-lm", LocalAdapter, "engine_unsupported", splashBase},
		"missing_serve":        {"splash", LocalAdapter, "startup_recipe_mismatch", splashBase[1:]},
		"missing_cache_disk_0": {"splash", LocalAdapter, "cold_cache_startup_required", splashBase[:len(splashBase)-2]},
		"persistent_cache":     {"splash", LocalAdapter, "cold_cache_startup_required", append(append([]any(nil), splashBase...), "--persistent-cache")},
		"wrong_max_context":    {"splash", LocalAdapter, "startup_recipe_mismatch", append(append([]any(nil), splashBase[:6]...), append([]any{"131072"}, splashBase[7:]...)...)},
		"reasoning_on_flag":    {"splash", LocalAdapter, "startup_recipe_mismatch", append(append([]any(nil), splashBase...), "--reasoning-effort", "high")},
	} {
		if _, err := ClassifyWorkloadInputs(wl, mkCfg(tc.family, tc.adapter, tc.args), bundleDoc, ContextSpeedProfile); !errors.As(err, &ce) || ce.Reason != tc.want {
			t.Fatalf("%s: err=%v want %s", name, err, tc.want)
		}
	}

	// Ordinary local configs must reject ignored context-speed sampling fields or mismatched recipes.
	if err := validateLocalContextSpeedFields("splash", map[string]any{"cache_policy": "disabled", "slots": int64(1)}, ContextSpeedGeneration()); err != nil {
		t.Fatalf("valid splash context-speed fields rejected: %v", err)
	}
	for name, tc := range map[string]struct {
		family string
		cond   map[string]any
		gen    map[string]any
	}{
		"splash_normal_seed_stop": {"splash", map[string]any{"cache_policy": "unknown"}, map[string]any{"temperature": int64(0), "max_tokens": int64(512), "seed": int64(7), "stop": []any{"END"}}},
		"splash_normal_slots":     {"splash", map[string]any{"cache_policy": "unknown", "slots": int64(1)}, map[string]any{"temperature": int64(0), "max_tokens": int64(512)}},
		"splash_cs_wrong_seed":    {"splash", map[string]any{"cache_policy": "disabled", "slots": int64(1)}, func() map[string]any { g := ContextSpeedGeneration(); g["seed"] = int64(7); return g }()},
		"mlx_normal_seed":         {"mlx-lm", map[string]any{"cache_policy": "unknown"}, map[string]any{"temperature": int64(0), "max_tokens": int64(512), "seed": int64(7)}},
		"mlx_disabled_cache":      {"mlx-lm", map[string]any{"cache_policy": "disabled", "slots": int64(1)}, ContextSpeedGeneration()},
	} {
		if err := validateLocalContextSpeedFields(tc.family, tc.cond, tc.gen); !errors.As(err, &ce) {
			t.Fatalf("%s: expected ContractError, got %v", name, err)
		}
	}
}
