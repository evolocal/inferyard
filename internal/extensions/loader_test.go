package extensions

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/engine"
	"inferyard/internal/tuning"
)

func copyFileForTest(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func TestLoaderMissingDirIsCleanEmpty(t *testing.T) {
	t.Cleanup(func() {
		ApplyToCore(nil)
	})
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	reg, err := Reload(missing)
	if err != nil {
		t.Fatalf("Reload(missing): unexpected error: %v", err)
	}
	if len(reg.Engines) != 0 || len(reg.Evals) != 0 || len(reg.Tuners) != 0 || len(reg.Diagnostics) != 0 {
		t.Fatalf("expected empty registry, got %+v", reg)
	}
}

func TestLoaderResolveDirPrecedence(t *testing.T) {
	t.Setenv(EnvExtDir, "/tmp/env-ext-dir")
	if got := ResolveDir("/tmp/flag-ext-dir"); got != filepath.Clean("/tmp/flag-ext-dir") {
		t.Fatalf("override precedence: got %q", got)
	}
	if got := ResolveDir(""); got != filepath.Clean("/tmp/env-ext-dir") {
		t.Fatalf("env precedence: got %q", got)
	}
	t.Setenv(EnvExtDir, "")
	if got := ResolveDir(""); got != DefaultDir() {
		t.Fatalf("default fallback: got %q, want %q", got, DefaultDir())
	}
}

func TestLoaderWithRealExamplesAndDiagnostics(t *testing.T) {
	t.Cleanup(func() {
		ApplyToCore(nil)
	})

	extRoot := t.TempDir()
	// Copy all 3 real reference examples from internal/extensions/examples/.
	copyFileForTest(t, filepath.Join("examples", "sglang.engine.json"), filepath.Join(extRoot, "engines", "sglang.engine.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "extension.json"), filepath.Join(extRoot, "evals", "echo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "eval_echo.py"), filepath.Join(extRoot, "evals", "echo", "eval_echo.py"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "extension.json"), filepath.Join(extRoot, "tuners", "demo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "tuner.py"), filepath.Join(extRoot, "tuners", "demo", "tuner.py"))

	// Also add one broken JSON file and one engine colliding with built-in llama-cpp to verify graceful diagnostics.
	if err := os.WriteFile(filepath.Join(extRoot, "engines", "broken.json"), []byte(`{"schema_version":1,"unknown":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	collisionSpec := `{
		"schema_version": 1,
		"id": "llama-cpp",
		"display_name": "Shadow Llama",
		"launch_args": ["--model", "{model_path}"]
	}`
	if err := os.WriteFile(filepath.Join(extRoot, "engines", "shadow_llama.json"), []byte(collisionSpec), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := Reload(extRoot)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if len(reg.Engines) != 2 { // sglang + shadow_llama parsed; shadow_llama rejected at ApplyToCore
		t.Fatalf("Engines parsed = %d, want 2", len(reg.Engines))
	}
	if len(reg.Evals) != 1 || reg.Evals[0].Manifest().ID != "ext:echo-demo" {
		t.Fatalf("unexpected Evals: %+v", reg.Evals)
	}
	if len(reg.Tuners) != 1 || reg.Tuners[0].Manifest().ID != "ext-tuner-demo" {
		t.Fatalf("unexpected Tuners: %+v", reg.Tuners)
	}
	// Expect at least 2 diagnostics: broken.json parse failure + llama-cpp built-in collision.
	if len(reg.Diagnostics) < 2 {
		t.Fatalf("expected >= 2 diagnostics (broken + collision), got %+v", reg.Diagnostics)
	}
	var sawBroken, sawCollision bool
	for _, d := range reg.Diagnostics {
		if strings.Contains(d.Path, "broken.json") {
			sawBroken = true
		}
		if strings.Contains(d.Message, "llama-cpp") {
			sawCollision = true
		}
	}
	if !sawBroken || !sawCollision {
		t.Fatalf("missing expected diagnostics: sawBroken=%v sawCollision=%v diags=%+v", sawBroken, sawCollision, reg.Diagnostics)
	}

	// Verify core registries received the valid extensions while built-ins remain intact.
	if drv, ok := engine.Lookup("sglang"); !ok || drv.Meta().DisplayName != "SGLang" {
		t.Fatalf("engine.Lookup(sglang) failed: ok=%v", ok)
	}
	if !engine.IsBuiltin("llama-cpp") {
		t.Fatal("llama-cpp must remain builtin")
	}
	if drv, ok := engine.Lookup("llama-cpp"); !ok || drv.Meta().DisplayName == "Shadow Llama" {
		t.Fatalf("built-in llama-cpp was overwritten: %+v", drv)
	}
	if suite, ok := bundles.LookupExternalSuite("ext:echo-demo"); !ok || suite.ScorerVersion != "ext:echo-demo@1.0.0" {
		t.Fatalf("bundles.LookupExternalSuite(ext:echo-demo) unexpected: ok=%v suite=%+v", ok, suite)
	}
	if !slices.Contains(tuning.ExternalTuneStrategyFamilies(), "sglang") {
		t.Fatalf("expected sglang in tuning.ExternalTuneStrategyFamilies(), got %v", tuning.ExternalTuneStrategyFamilies())
	}
	if _, ok := LookupEval("ext:echo-demo"); !ok {
		t.Fatal("LookupEval(ext:echo-demo) failed")
	}
	if _, ok := LookupTuner("ext-tuner-demo"); !ok {
		t.Fatal("LookupTuner(ext-tuner-demo) failed")
	}

	// Run real end-to-end Python stdio handshakes + list_cases/score_case + PlanCLITune when python3 is available.
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH; skipping live python example handshake")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cleanRoot := t.TempDir()
	copyFileForTest(t, filepath.Join("examples", "sglang.engine.json"), filepath.Join(cleanRoot, "engines", "sglang.engine.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "extension.json"), filepath.Join(cleanRoot, "evals", "echo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "eval_echo.py"), filepath.Join(cleanRoot, "evals", "echo", "eval_echo.py"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "extension.json"), filepath.Join(cleanRoot, "tuners", "demo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "tuner.py"), filepath.Join(cleanRoot, "tuners", "demo", "tuner.py"))

	cleanReg, err := Reload(cleanRoot)
	if err != nil {
		t.Fatalf("Reload(cleanRoot): %v", err)
	}
	if checkDiags := CheckAll(ctx, cleanReg); len(checkDiags) != 0 {
		t.Fatalf("CheckAll(cleanReg) returned unexpected diagnostics: %+v", checkDiags)
	}

	// Live Python eval session end-to-end.
	evalExt, _ := LookupEval("ext:echo-demo")
	sess, err := evalExt.OpenSession(ctx, nil)
	if err != nil {
		t.Fatalf("OpenSession(eval_echo_py): %v", err)
	}
	defer sess.Close()
	cases, err := sess.ListCases(ctx)
	if err != nil || len(cases) == 0 {
		t.Fatalf("ListCases: len=%d err=%v", len(cases), err)
	}
	scored, err := sess.ScoreCase(ctx, EvalScoreRequest{
		CaseID: cases[0]["case_id"].(string),
		Prompt: "Reply with exact token",
		Answer: "INFERYARD_OK",
	})
	if err != nil {
		t.Fatalf("ScoreCase(eval_echo_py): %v", err)
	}
	if !scored.Passed || scored.Score < 1.0 {
		t.Fatalf("expected passing score from eval_echo_py, got %+v", scored)
	}

	// Live Python tuner PlanCLITune end-to-end.
	plan, err := tuning.PlanCLITune(ctx, tuning.CLITuneRequest{
		Family:      "sglang",
		ModelPath:   "/models/qwen3-8b",
		ServedModel: "qwen3-8b",
		ContextSize: 8192,
		Backend:     "cuda",
		System:      "Linux",
		Options:     tuning.AutoTuneOptions{Goal: "speed"},
	})
	if err != nil {
		t.Fatalf("PlanCLITune(sglang via tuner_py): %v", err)
	}
	if len(plan.Try) == 0 {
		t.Fatalf("expected planned arms from tuner_py, got %+v", plan)
	}
}
