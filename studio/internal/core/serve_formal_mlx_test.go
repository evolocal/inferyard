package core

import (
	"inferyard/studio/internal/inferyard"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func TestFormalMLXPlanCacheIsolationAndArgValidation(t *testing.T) {
	if standalonePlanFilename(false) != "serve-plan.json" || standalonePlanFilename(true) != "serve-plan-formal.json" {
		t.Fatalf("unexpected plan filenames: std=%q formal=%q", standalonePlanFilename(false), standalonePlanFilename(true))
	}

	tmp := t.TempDir()
	exeSuffix := ""
	if runtime.GOOS == "windows" {
		exeSuffix = ".exe"
	}
	py := filepath.Join(tmp, "venv", "bin", "python"+exeSuffix)
	mustWriteFile(t, py, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	instPath := filepath.Join(tmp, "installation.json")
	mustWriteJSON(t, instPath, map[string]any{"executable": py, "family": "mlx-lm"}, 0o600)
	modelDir := filepath.Join(tmp, "qwen-mlx")
	mustMkdir(t, modelDir)
	mustWriteJSON(t, filepath.Join(modelDir, "config.json"), map[string]any{"model_type": "qwen3", "max_position_embeddings": 131072}, 0o644)
	formalScript := filepath.Join(tmp, "state", "mlx_server.py")
	mustWriteFile(t, formalScript, []byte("# formal mlx\n"), 0o600)

	port := strconv.Itoa(freePort(t))
	eng := registryEntry{installation: instPath, family: "mlx-lm"}

	stdPlanPath := filepath.Join(tmp, "serve-plan.json")
	stdPlan := inferyard.ServePlan{
		SchemaVersion: 3,
		Argv:          []string{py, "-m", "mlx_lm.server", "--model", modelDir, "--host", "127.0.0.1", "--port", port},
		Environment:   map[string]string{}, WorkingDirectory: tmp, Endpoint: "http://127.0.0.1:" + port,
		ModelPath: modelDir, ModelKind: "directory", ContextSize: 8192, Family: "mlx-lm", Adapter: "local_openai_v1", Local: true,
	}
	mustWriteJSON(t, stdPlanPath, stdPlan, 0o600)

	formalPlanPath := filepath.Join(tmp, "serve-plan-formal.json")
	formalPlan := inferyard.ServePlan{
		SchemaVersion: 3,
		Argv:          []string{py, formalScript, "--model", modelDir, "--max-model-len", "8192", "--served-model-name", "qwen-mlx", "--host", "127.0.0.1", "--port", port},
		Environment:   map[string]string{}, WorkingDirectory: tmp, Endpoint: "http://127.0.0.1:" + port,
		ModelPath: modelDir, ModelKind: "directory", ContextSize: 8192, Family: "mlx-lm", Adapter: "local_openai_v1", Local: true,
	}
	mustWriteJSON(t, formalPlanPath, formalPlan, 0o600)

	// Matching mode succeeds.
	if _, _, _, ok := loadCachedStandalonePlanMode(stdPlanPath, modelDir, eng, 8192, false); !ok {
		t.Fatal("expected standalone plan cache hit for formal=false")
	}
	if _, _, _, ok := loadCachedStandalonePlanMode(formalPlanPath, modelDir, eng, 8192, true); !ok {
		t.Fatal("expected formal plan cache hit for formal=true")
	}

	// Cross-mode reads MUST be rejected even if the wrong plan sits in the target path.
	if _, _, _, ok := loadCachedStandalonePlanMode(formalPlanPath, modelDir, eng, 8192, false); ok {
		t.Fatal("standalone mode must reject formal mlx_server.py plan")
	}
	if _, _, _, ok := loadCachedStandalonePlanMode(stdPlanPath, modelDir, eng, 8192, true); ok {
		t.Fatal("formal mode must reject standalone mlx_lm.server plan")
	}

	// Formal plan with context > 32768 or mismatched --max-model-len is rejected.
	badCtxPath := filepath.Join(tmp, "serve-plan-formal-bad-ctx.json")
	badCtx := formalPlan
	badCtx.ContextSize = 65536
	badCtx.Argv = []string{py, formalScript, "--model", modelDir, "--max-model-len", "65536", "--served-model-name", "qwen-mlx", "--host", "127.0.0.1", "--port", port}
	mustWriteJSON(t, badCtxPath, badCtx, 0o600)
	if _, _, _, ok := loadCachedStandalonePlanMode(badCtxPath, modelDir, eng, 65536, true); ok {
		t.Fatal("formal cache must reject context_size > 32768")
	}

	// existingStandaloneMatches separates standalone vs formal mlx-lm instances.
	stdState := EngineState{Candidate: "slug", Family: "mlx-lm", Command: stdPlan.Argv}
	if existingStandaloneMatches(stdState, "slug", StandaloneStartRequest{Formal: true}) {
		t.Fatal("standalone mlx-lm service must not match formal request")
	}
	formalState := EngineState{Candidate: "slug", Family: "mlx-lm", Command: formalPlan.Argv}
	if existingStandaloneMatches(formalState, "slug", StandaloneStartRequest{Formal: false}) {
		t.Fatal("formal mlx-lm service must not match standalone request")
	}

	// prepareStandaloneFormalMLXArgs strips --max-tokens and enforces whitelist.
	cleaned, apiErr := prepareStandaloneFormalMLXArgs("mlx-lm", true, []string{"--max-tokens", "4096", "--kv-bits", "8", "--prefill-step-size", "1024"})
	if apiErr != nil || len(cleaned) != 4 || cleaned[0] != "--kv-bits" {
		t.Fatalf("prepareStandaloneFormalMLXArgs valid = %v, %+v", cleaned, apiErr)
	}
	if _, apiErr := prepareStandaloneFormalMLXArgs("mlx-lm", true, []string{"--kv-bits", "8", "--max-kv-size", "4096"}); apiErr == nil || apiErr.Code != "mlx_lm_extra_args_unsupported" {
		t.Fatalf("expected mlx_lm_extra_args_unsupported, got %+v", apiErr)
	}
}
