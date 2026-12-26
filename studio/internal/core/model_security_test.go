package core

import (
	"context"
	"errors"
	"testing"

	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

func TestCheckCatalogModelSecurity(t *testing.T) {
	rep := CheckCatalogModelSecurity("https://huggingface.co/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF/blob/main/Qwen4-35B-A3B-Uncensored-Q4_K_M.gguf", "Qwen4-35B-A3B-Uncensored")
	if rep == nil || !rep.Blocked() || !rep.HasAdvisoryBlock() || rep.CanOverride {
		t.Fatalf("expected non-overridable advisory block for AmbreAi URL, got %+v", rep)
	}
	f, ok := rep.PrimaryFinding()
	if !ok || f.AdvisoryID != "EVO-SEC-2026-0001" {
		t.Fatalf("expected EVO-SEC-2026-0001 primary finding, got %+v", f)
	}

	repRepo := CheckCatalogModelSecurity("AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF", "")
	if repRepo == nil || !repRepo.Blocked() || !repRepo.HasAdvisoryBlock() {
		t.Fatalf("expected advisory block for owner/repo form, got %+v", repRepo)
	}

	repOllama := CheckCatalogModelSecurity("", "hf.co/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF:Q4_K_M")
	if repOllama == nil || !repOllama.Blocked() || !repOllama.HasAdvisoryBlock() {
		t.Fatalf("expected advisory block for hf.co model name, got %+v", repOllama)
	}

	if clean := CheckCatalogModelSecurity("https://huggingface.co/Qwen/Qwen3-8B-GGUF/blob/main/Qwen3-8B-Q4_K_M.gguf", "Qwen3-8B"); clean != nil {
		t.Fatalf("expected nil report for clean repo, got %+v", clean)
	}
}

func TestSecurityErrorPreservationAcrossProvisioningAndServe(t *testing.T) {
	srcReport := modelguard.Report{
		Verdict:     modelguard.VerdictBlock,
		Target:      "/models/exp-mlx",
		ModelName:   "Qwen4-Experimental-MLX",
		Format:      "directory",
		CanOverride: true,
		Findings: []modelguard.Finding{{
			Code:     "malicious_python_code",
			Severity: modelguard.VerdictBlock,
			Subject:  "tokenization_qwen4.py",
			Title:    "Dangerous Python call in model directory",
			Message:  "Invokes subprocess",
			Line:     5,
		}},
	}
	prepErr := &provisioning.PreparationError{
		Reason: modelguard.ErrorCodeBlocked,
		Code:   2,
		Details: map[string]any{
			"security_report": srcReport.ToMap(),
			"message":         "Dangerous Python call in model directory",
		},
		Err: errors.New("Dangerous Python call in model directory"),
	}

	dlErr, _ := provisioningErrorToAPI(context.Background(), prepErr)
	if dlErr == nil || dlErr.Code != modelguard.ErrorCodeBlocked {
		t.Fatalf("provisioningErrorToAPI lost code: %+v", dlErr)
	}
	if !IsModelSecurityBlockedError(dlErr) {
		t.Fatalf("expected IsModelSecurityBlockedError true for download error: %+v", dlErr)
	}
	gotDL, ok := ExtractSecurityReportFromError(dlErr)
	if !ok || !gotDL.Blocked() || !gotDL.CanOverride || len(gotDL.Findings) != 1 || gotDL.Findings[0].Code != "malicious_python_code" {
		t.Fatalf("ExtractSecurityReportFromError(dlErr) mismatch: ok=%v rep=%+v", ok, gotDL)
	}

	serveErr := servePrepareErrorToAPI(context.Background(), prepErr)
	if serveErr == nil || serveErr.Code != modelguard.ErrorCodeBlocked {
		t.Fatalf("servePrepareErrorToAPI lost code: %+v", serveErr)
	}
	gotServe, ok := ExtractSecurityReportFromError(serveErr)
	if !ok || !gotServe.Blocked() || !gotServe.CanOverride || gotServe.ModelName != srcReport.ModelName {
		t.Fatalf("ExtractSecurityReportFromError(serveErr) mismatch: ok=%v rep=%+v", ok, gotServe)
	}

	gotPrep, ok := ExtractSecurityReportFromError(prepErr)
	if !ok || !gotPrep.Blocked() {
		t.Fatalf("ExtractSecurityReportFromError(prepErr) failed: ok=%v rep=%+v", ok, gotPrep)
	}
}

func TestSecurityPropagationInRegistryAndServeOptions(t *testing.T) {
	rep := &inferyard.ModelSecurityReport{
		Verdict: modelguard.VerdictWarn,
		Findings: []inferyard.ModelSecurityFinding{{
			Code:     "custom_python_code",
			Severity: modelguard.VerdictWarn,
			Subject:  "tokenization_qwen4.py",
		}},
	}
	entry := registryEntryFromScannedModel("/tmp/model-dir", inferyard.ScannedModel{
		Path:      "/tmp/model-dir",
		Name:      "model-dir",
		Format:    "directory",
		Available: true,
		Security:  rep,
	})
	if entry.model.Security == nil || !entry.model.Security.Warned() {
		t.Fatalf("expected Security report propagated into ModelAsset, got %+v", entry.model.Security)
	}

	opts, apiErr := standaloneServePrepareOptions(
		StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: 8192, AllowUnsafeModel: true},
		registryEntry{path: "/tmp/model.gguf"},
		registryEntry{path: "/tmp/llama-server", family: "llama-cpp", receipt: "/tmp/receipt.json"},
		8080,
		"/tmp/serve",
	)
	if apiErr != nil {
		t.Fatalf("standaloneServePrepareOptions unexpected error: %+v", apiErr)
	}
	if !opts.AllowUnsafeModel {
		t.Fatal("expected AllowUnsafeModel to propagate to ServePrepareOptions")
	}
}
