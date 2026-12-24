package engines

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/evidence"
)

func writeNInferStartupFixture(t *testing.T) (exe, cwd, model string, args []string) {
	t.Helper()
	cwd = t.TempDir()
	exe = filepath.Join(cwd, "ninfer-serve")
	if err := os.WriteFile(exe, []byte("ninfer-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	model = filepath.Join(cwd, "qwen3.ninfer")
	if err := os.WriteFile(model, []byte("NINFER\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	args = []string{
		model, "--max-context", "2048", "--model-id", "smollm2-gate", "--kv-dtype", "int8",
		"--spec", "mtp", "--draft-tokens", "4", "--adaptive-mtp", "--host", "127.0.0.1", "--port", "48999",
	}
	return exe, cwd, model, args
}

func TestValidateLocalStartupNInferFormalPositionalArgs(t *testing.T) {
	exe, cwd, model, args := writeNInferStartupFixture(t)
	if err := ValidateLocalArguments("ninfer", args, model, 2048, ""); err != nil {
		t.Fatalf("ValidateLocalArguments(ninfer formal): %v", err)
	}
	var pf *evidence.PreflightError
	if err := ValidateLocalArguments("ninfer", args, filepath.Join(cwd, "other.ninfer"), 2048, ""); !errors.As(err, &pf) || pf.Code != "local_engine_model_argument_mismatch" {
		t.Fatalf("wrong model err = %v", err)
	}
	if err := ValidateLocalArguments("ninfer", args, model, 4096, ""); !errors.As(err, &pf) || pf.Code != "local_engine_context_argument_mismatch" {
		t.Fatalf("wrong context err = %v", err)
	}
	cred := append([]string{model, "--api-key", "secret"}, args[1:]...)
	if err := ValidateLocalArguments("ninfer", cred, model, 2048, ""); !errors.As(err, &pf) || pf.Code != "engine_credentials_forbidden" {
		t.Fatalf("credential err = %v", err)
	}
	if err := ValidateLocalStartup(StartupValidationInput{
		Family: "ninfer", ExpectedExecutable: exe, ExpectedCWD: cwd, DeclarationCWD: cwd,
		StartupArgs: args, ModelPath: model, ContextSize: 2048,
		Executable: exe, Argv: append([]string{exe}, args...), CWD: cwd,
	}); err != nil {
		t.Fatalf("ValidateLocalStartup(ninfer formal): %v", err)
	}
	if err := ValidateLocalStartup(StartupValidationInput{
		Family: "ninfer", ExpectedExecutable: exe, ExpectedCWD: cwd, DeclarationCWD: cwd,
		StartupArgs: args, ModelPath: model, ContextSize: 2048,
		Executable: exe, Argv: append([]string{exe}, args[:len(args)-1]...), CWD: cwd,
	}); !errors.As(err, &pf) || pf.Code != "local_engine_startup_mismatch" {
		t.Fatalf("mismatched argv err = %v", err)
	}
}
