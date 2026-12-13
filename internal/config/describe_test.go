package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
)

func TestDescribeCandidateMLXNormalizationAndRemap(t *testing.T) {
	requireDarwinArm64(t)
	stateDir := t.TempDir()
	mat, err := embedded.MaterializeMLX(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Existing mlx_server.py on disk is preserved verbatim.
	tmp1 := t.TempDir()
	existingScript := filepath.Join(tmp1, "inferyard", "data", "local_engine", "mlx_server.py")
	if err := os.MkdirAll(filepath.Dir(existingScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existingScript, []byte("# existing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fix1 := buildMLXCandidateFixture(t, tmp1, []string{existingScript, "--model", "$MODEL", "--max-model-len", "8192"})
	desc1, err := DescribeCandidate(context.Background(), fix1.candidatePath, DescribeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("DescribeCandidate(mlx existing): %v", err)
	}
	argv1 := desc1["launch"].(map[string]any)["argv"].([]any)
	if argv1[1] != existingScript {
		t.Fatalf("existing mlx_server.py was rewritten: got %v, want %s", argv1[1], existingScript)
	}

	// 2. Legacy bootstrap.py mlx-lm -> materialized FormalPath (including default StateDir via env).
	envStateDir := t.TempDir()
	t.Setenv("INFERYARD_NODE_STATE_DIR", envStateDir)
	envMat, err := embedded.MaterializeMLX(envStateDir)
	if err != nil {
		t.Fatal(err)
	}
	fix2 := buildMLXCandidateFixture(t, t.TempDir(), []string{"/old/inferyard/data/local_engine/bootstrap.py", "mlx-lm", "--model", "$MODEL"})
	desc2, err := DescribeCandidate(context.Background(), fix2.candidatePath, DescribeOptions{})
	if err != nil {
		t.Fatalf("DescribeCandidate(mlx bootstrap default stateDir): %v", err)
	}
	argv2 := desc2["launch"].(map[string]any)["argv"].([]any)
	if argv2[1] != envMat.FormalPath {
		t.Fatalf("bootstrap mlx-lm argv[1] = %v, want %s", argv2[1], envMat.FormalPath)
	}

	// 3. Missing managed mlx_server.py -> remapped via RemapManagedMLXScript.
	missingManaged := "/retired/venv/site-packages/inferyard/data/local_engine/mlx_server.py"
	fix3 := buildMLXCandidateFixture(t, t.TempDir(), []string{missingManaged, "--model", "$MODEL"})
	desc3, err := DescribeCandidate(context.Background(), fix3.candidatePath, DescribeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("DescribeCandidate(mlx remap): %v", err)
	}
	argv3 := desc3["launch"].(map[string]any)["argv"].([]any)
	if argv3[1] != mat.FormalPath {
		t.Fatalf("missing managed mlx_server.py argv[1] = %v, want %s", argv3[1], mat.FormalPath)
	}

	// 4. Missing custom (non-managed) mlx_server.py -> preserved as-is.
	missingCustom := "/custom/user/mlx_server.py"
	fix4 := buildMLXCandidateFixture(t, t.TempDir(), []string{missingCustom, "--model", "$MODEL"})
	desc4, err := DescribeCandidate(context.Background(), fix4.candidatePath, DescribeOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("DescribeCandidate(mlx custom): %v", err)
	}
	argv4 := desc4["launch"].(map[string]any)["argv"].([]any)
	if argv4[1] != missingCustom {
		t.Fatalf("custom mlx_server.py argv[1] = %v, want %s", argv4[1], missingCustom)
	}

	// 5. Legacy bootstrap.py vllm -> -m vllm.entrypoints.openai.api_server.
	vllmNorm, err := normalizeStartupArgsForDescribe("vllm", []string{"-u", "/pkg/data/local_engine/bootstrap.py", "vllm", "--model", "/m"}, stateDir)
	if err != nil || len(vllmNorm) != 4 || vllmNorm[0] != "-m" || vllmNorm[1] != "vllm.entrypoints.openai.api_server" {
		t.Fatalf("vllm bootstrap normalize = %v, err=%v", vllmNorm, err)
	}
}

func TestDescribeCandidatePolystrataQwen4AndNegativeCases(t *testing.T) {
	fix := buildQwen4StrataCandidateFixture(t, t.TempDir())
	desc, err := DescribeCandidate(context.Background(), fix.candidatePath, DescribeOptions{})
	if err != nil {
		t.Fatalf("DescribeCandidate(qwen4 strata): %v", err)
	}
	if desc["family"] != "strata" || len(desc) != 14 {
		t.Fatalf("unexpected strata desc family=%v len=%d", desc["family"], len(desc))
	}

	// Plaintext credential in polystrata payload is rejected.
	if err := CheckNoPlaintextCredentials(map[string]any{"api_key": "secret"}); err == nil {
		t.Fatal("expected api_key rejection")
	}
	if err := CheckNoPlaintextCredentials(map[string]any{"env": map[string]any{"HF_TOKEN": 12345}}); err == nil {
		t.Fatal("expected non-string env secret rejection")
	}

	// Context cancellation returns ctx.Err() directly.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DescribeCandidate(canceledCtx, fix.candidatePath, DescribeOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled DescribeCandidate err = %v, want context.Canceled", err)
	}
	if _, err := HashFile(canceledCtx, fix.modelPath, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled HashFile err = %v, want context.Canceled", err)
	}

	// Tampered polystrata config triggers identity_hash_mismatch.
	if err := os.WriteFile(fix.psConfigPath, []byte(`{"tampered":true}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var pfe *evidence.PreflightError
	if _, err := DescribeCandidate(context.Background(), fix.candidatePath, DescribeOptions{}); !errors.As(err, &pfe) || pfe.Code != "identity_hash_mismatch" {
		t.Fatalf("tampered polystrata err = %v, want PreflightError(identity_hash_mismatch)", err)
	}

	// Non-canonical runtime JSON fails with local_engine_frozen_json_not_canonical.
	nonCanon := []byte("{ \"a\": 1 }\n")
	nonCanonPath := filepath.Join(t.TempDir(), "noncanon.json")
	if err := os.WriteFile(nonCanonPath, nonCanon, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadBoundJSON(context.Background(), nonCanonPath, evidence.SHA256Bytes(nonCanon)); !errors.As(err, &pfe) || pfe.Code != "local_engine_frozen_json_not_canonical" {
		t.Fatalf("non-canonical bound json err = %v, want local_engine_frozen_json_not_canonical", err)
	}
}
