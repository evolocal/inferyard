package engines

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCheckLegacyWindowsRuntimeReceipt(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	baseEnv := defaultLegacyEnv()
	baseEnv.platformFn = func() (string, string) { return "Windows", "x64" }
	baseEnv.useVersionCache = false
	baseEnv.runVersion = func(context.Context, string, time.Duration) (versionOutput, error) {
		return versionOutput{stdout: "version: 10743 (adfffbe41)\n"}, nil
	}

	wrongFlag, _ := checkLegacyWithEnv(ctx, CheckOptions{EnginePath: "/unused"}, baseEnv)
	if wrongFlag.ExitCode != 2 || wrongFlag.Limitations[0] != "invalid_input" {
		t.Fatalf("expected invalid_input for Windows --engine, got %+v", wrongFlag)
	}
	validateEngineCheckSchema(t, wrongFlag)

	if _, _, err := loadProfile(Release+"-win-cuda-12.4-x64", baseEnv); err != nil {
		t.Fatalf("loadProfile CUDA failed: %v", err)
	}
	rtRoot := filepath.Join(tmp, "win-runtime")
	_, _, manifestPath, receiptPath, validReceiptDoc := makeTestWindowsRuntimeReceipt(t, rtRoot, baseEnv)

	okRes, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: receiptPath}, baseEnv)
	validateEngineCheckSchema(t, okRes)
	if okRes.ExitCode != 0 || okRes.Details["eligible"] != true || okRes.Details["mode"] != "cpu" ||
		okRes.Details["modes"] != nil || okRes.Details["expected_release"] != Release {
		t.Fatalf("unexpected valid Windows receipt result: %+v", okRes)
	}

	if runtime.GOOS != "windows" {
		symReceipt := filepath.Join(rtRoot, "sym-receipt.json")
		_ = os.Symlink(receiptPath, symReceipt)
		rSym, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: symReceipt}, baseEnv)
		validateEngineCheckSchema(t, rSym)
		if rSym.ExitCode != 0 || rSym.Details["reason"] != "runtime_receipt_invalid" {
			t.Fatalf("expected runtime_receipt_invalid for symlink receipt, got %+v", rSym)
		}
		_ = os.Remove(symReceipt)

		// Symlinked root dir rejected; symlink/.. traversing to real rtRoot succeeds.
		symRoot := filepath.Join(tmp, "sym-root")
		_ = os.Symlink(rtRoot, symRoot)
		rSymRoot, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: filepath.Join(symRoot, "runtime-receipt.json")}, baseEnv)
		if rSymRoot.ExitCode != 0 || rSymRoot.Details["reason"] != "runtime_asset_mismatch" {
			t.Fatalf("expected runtime_asset_mismatch for symlinked root, got %+v", rSymRoot)
		}
		subDir := filepath.Join(rtRoot, "nested")
		_ = os.MkdirAll(subDir, 0o755)
		activeLink := filepath.Join(tmp, "active-rt")
		_ = os.Symlink(subDir, activeLink)
		rDotDot, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: activeLink + "/../runtime-receipt.json"}, baseEnv)
		if rDotDot.ExitCode != 0 || rDotDot.Details["eligible"] != true {
			t.Fatalf("expected eligible=true for symlink/.. receipt, got %+v", rDotDot)
		}
		_ = os.RemoveAll(subDir)
	}

	badProfDoc := validReceiptDoc()
	badProfDoc["profile"] = "unknown-profile"
	badProfPath := writeTestFile(t, filepath.Join(rtRoot, "bad-prof.json"), mustMarshal(t, badProfDoc), 0o644)
	r1, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: badProfPath}, baseEnv)
	validateEngineCheckSchema(t, r1)
	if r1.ExitCode != 0 || r1.Details["reason"] != "unsupported_runtime_profile" {
		t.Fatalf("expected unsupported_runtime_profile, got %+v", r1)
	}

	mismatchDoc := validReceiptDoc()
	mismatchDoc["profile_sha256"] = strings.Repeat("0", 64)
	mismatchPath := writeTestFile(t, filepath.Join(rtRoot, "mismatch.json"), mustMarshal(t, mismatchDoc), 0o644)
	r2, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: mismatchPath}, baseEnv)
	validateEngineCheckSchema(t, r2)
	if r2.ExitCode != 0 || r2.Details["reason"] != "runtime_profile_mismatch" {
		t.Fatalf("expected runtime_profile_mismatch, got %+v", r2)
	}

	badVerDoc := validReceiptDoc()
	badVerDoc["version"] = map[string]any{"argv": []string{"--version"}, "returncode": 1, "stdout": "", "stderr": ""}
	badVerPath := writeTestFile(t, filepath.Join(rtRoot, "bad-ver.json"), mustMarshal(t, badVerDoc), 0o644)
	r3, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: badVerPath}, baseEnv)
	validateEngineCheckSchema(t, r3)
	if r3.ExitCode != 0 || r3.Details["reason"] != "runtime_receipt_invalid" {
		t.Fatalf("expected runtime_receipt_invalid, got %+v", r3)
	}

	writeTestFile(t, manifestPath, []byte(`{"llama-server.exe":"`+strings.Repeat("a", 64)+`"}`), 0o644)
	r4, _ := checkLegacyWithEnv(ctx, CheckOptions{RuntimeReceiptPath: receiptPath}, baseEnv)
	validateEngineCheckSchema(t, r4)
	if r4.ExitCode != 0 || r4.Details["reason"] != "runtime_asset_mismatch" {
		t.Fatalf("expected runtime_asset_mismatch, got %+v", r4)
	}
}
