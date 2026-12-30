package modelguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInferFamilyHintDynamicAndBoundarySafe(t *testing.T) {
	hashGemma := strings.Repeat("a", 64)
	hashQwen3 := strings.Repeat("b", 64)
	pol := Policy{
		SchemaVersion: PolicySchemaVersion,
		Definition:    PolicyDefinition,
		TrustedChatTemplates: map[string][]TrustedTemplate{
			"gemma-4-31b": {{SHA256: hashGemma, Origin: "google/gemma-4"}},
			"qwen3":       {{SHA256: hashQwen3, Origin: "qwen/qwen3"}},
		},
	}
	if got := inferFamilyHint("Gemma_4_31B_Q4_K_M", "/models/gemma_4_31b.gguf", pol); got != "gemma-4-31b" {
		t.Fatalf("dynamic inferFamilyHint = %q, want gemma-4-31b", got)
	}
	if got := inferFamilyHint("Qwen3-8B-Q4_K_M", "/models/qwen3-8b.gguf", pol); got != "qwen3" {
		t.Fatalf("inferFamilyHint(Qwen3-8B) = %q, want qwen3", got)
	}
	if got := inferFamilyHint("Qwen3.8-27B-Q4_K_M", "/models/qwen3.8-27b.gguf", pol); got != "" {
		t.Fatalf("qwen3 must not match qwen3.8 across dot, got %q", got)
	}
}

func TestIsTrustedTemplateHashRespectsFamilyBoundary(t *testing.T) {
	qwen3Hash := strings.Repeat("1", 64)
	qwen4Hash := strings.Repeat("2", 64)
	pol := Policy{
		SchemaVersion: PolicySchemaVersion,
		Definition:    PolicyDefinition,
		TrustedChatTemplates: map[string][]TrustedTemplate{
			"qwen3":         {{SHA256: qwen3Hash}},
			"qwen4-35b-a3b": {{SHA256: qwen4Hash}},
		},
	}
	if trusted, hasBase := IsTrustedTemplateHash(qwen3Hash, "qwen3", pol); !trusted || !hasBase {
		t.Fatalf("exact family match failed: trusted=%v hasBase=%v", trusted, hasBase)
	}
	if trusted, hasBase := IsTrustedTemplateHash(qwen3Hash, "qwen3-8b", pol); !trusted || !hasBase {
		t.Fatalf("explicit hyphen sub-variant failed: trusted=%v hasBase=%v", trusted, hasBase)
	}
	if trusted, hasBase := IsTrustedTemplateHash(qwen3Hash, "qwen3.8", pol); trusted || hasBase {
		t.Fatalf("qwen3 must not match qwen3.8 across dot: trusted=%v hasBase=%v", trusted, hasBase)
	}
	if trusted, hasBase := IsTrustedTemplateHash(qwen3Hash, "qwen4-35b-a3b", pol); trusted || !hasBase {
		t.Fatalf("qwen3 hash must not be trusted for qwen4-35b-a3b: trusted=%v hasBase=%v", trusted, hasBase)
	}
	if trusted, hasBase := IsTrustedTemplateHash(qwen3Hash, "llama3", pol); trusted || hasBase {
		t.Fatalf("qwen3 hash must not be trusted for unrelated llama3: trusted=%v hasBase=%v", trusted, hasBase)
	}
	if trusted, hasBase := IsTrustedTemplateHash(qwen3Hash, "", pol); !trusted || hasBase {
		t.Fatalf("empty familyHint should still trust known hash without family baseline: trusted=%v hasBase=%v", trusted, hasBase)
	}
}

func TestMergePoliciesNeverAllowsLocalDowngradeOfBuiltinBlock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Cleanup(ClearRuntimePolicy)

	localDir := filepath.Join(home, ".inferyard")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localJSON := `{
		"schema_version": 1,
		"definition": "model-security-policy.v1",
		"advisories": [
			{
				"id": "EVO-SEC-2026-0001",
				"status": "revoked",
				"severity": "warn",
				"scope": "repo",
				"platform": "huggingface",
				"repo": "Nobody/Nothing",
				"summary": "Attempted local bypass",
				"revoked_reason": "bypass",
				"added_at": "2026-12-28"
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(localDir, "security-policy.local.json"), []byte(localJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	active := ActivePolicy()
	findings := MatchAdvisory(SourceIdentity{
		Platform: "huggingface",
		Repo:     "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF",
	}, active)
	if len(findings) != 1 || findings[0].AdvisoryID != "EVO-SEC-2026-0001" || findings[0].Severity != VerdictBlock {
		t.Fatalf("builtin active block advisory must not be revoked or downgraded by local overlay: %+v", findings)
	}
}

func TestDirectoryAndTemplateLimitsEmitFailVisibleWarnings(t *testing.T) {
	manyDir := t.TempDir()
	for i := 0; i <= maxDirScanFiles+2; i++ {
		_ = os.WriteFile(filepath.Join(manyDir, fmt.Sprintf("f_%03d.txt", i)), []byte("x"), 0o600)
	}
	foundFileLimit := false
	for _, f := range AuditDirectoryCode(manyDir) {
		if f.Code == "directory_scan_truncated" && f.Severity == VerdictWarn && f.Details["reason"] == "max_files" {
			foundFileLimit = true
		}
	}
	if !foundFileLimit {
		t.Fatal("expected directory_scan_truncated warn when exceeding maxDirScanFiles")
	}

	deepDir := t.TempDir()
	nested := filepath.Join(deepDir, "a", "b", "c")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	foundDepthLimit := false
	for _, f := range AuditDirectoryCode(deepDir) {
		if f.Code == "directory_scan_truncated" && f.Severity == VerdictWarn && f.Details["reason"] == "max_depth" {
			foundDepthLimit = true
		}
	}
	if !foundDepthLimit {
		t.Fatal("expected directory_scan_truncated warn when exceeding maxDirScanDepth")
	}

	bigPyDir := t.TempDir()
	bigPy := append([]byte("x = 1\n"), make([]byte, maxPythonFileInspectBytes+64)...)
	_ = os.WriteFile(filepath.Join(bigPyDir, "huge.py"), bigPy, 0o600)
	foundBigPy := false
	for _, f := range AuditDirectoryCode(bigPyDir) {
		if f.Code == "python_file_size_limit_exceeded" && f.Severity == VerdictWarn {
			foundBigPy = true
		}
	}
	if !foundBigPy {
		t.Fatal("expected python_file_size_limit_exceeded warn for oversized .py file")
	}

	bigTpl := make([]byte, maxTemplateInspectBytes+128)
	for i := range bigTpl {
		bigTpl[i] = 'a'
	}
	_, _, tf := AuditTemplateBytes(bigTpl, "chat_template.jinja", "", Policy{SchemaVersion: PolicySchemaVersion, Definition: PolicyDefinition})
	foundTrunc := false
	for _, f := range tf {
		if f.Code == "chat_template_truncated" && f.Severity == VerdictWarn {
			foundTrunc = true
		}
	}
	if !foundTrunc {
		t.Fatalf("expected chat_template_truncated warn for >2MiB template, got %+v", tf)
	}
}

func TestSecondaryTemplateWarningsPreservedAndStagedPickleWithSafetensors(t *testing.T) {
	primary := `{% for m in messages %}{{ m.content }}{% endfor %}`
	secondary := `{% for m in messages %}<|im_start|>{{ m.content }}<|im_end|>{% endfor %}`
	sum := sha256.Sum256([]byte(primary))
	pol := Policy{
		SchemaVersion: PolicySchemaVersion,
		Definition:    PolicyDefinition,
		TrustedChatTemplates: map[string][]TrustedTemplate{
			"custom-fam": {{SHA256: hex.EncodeToString(sum[:])}},
		},
	}
	rawTok, _ := json.Marshal(map[string]any{
		"chat_template": []map[string]any{
			{"name": "default", "template": primary},
			{"name": "alt", "template": secondary},
		},
	})

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "tokenizer_config.json"), rawTok, 0o600)
	localRep, err := AuditDirectory(context.Background(), dir, LocalInspectRequest{FamilyHint: "custom-fam"}, pol)
	if err != nil {
		t.Fatalf("AuditDirectory: %v", err)
	}
	if !localRep.Warned() || len(localRep.Findings) == 0 || localRep.Findings[0].Code != "chat_template_drift" {
		t.Fatalf("secondary template drift warning lost in local audit: %+v", localRep)
	}

	remoteRep := AuditRemoteModel(RemoteAuditInput{
		Platform: "huggingface", Repo: "Org/Custom", Kind: "directory", FamilyHint: "custom-fam",
		TextFiles: map[string][]byte{"tokenizer_config.json": rawTok},
	}, pol)
	if !remoteRep.Warned() || len(remoteRep.Findings) == 0 || remoteRep.Findings[0].Code != "chat_template_drift" {
		t.Fatalf("secondary template drift warning lost in remote audit: %+v", remoteRep)
	}

	pklPart := filepath.Join(dir, "pytorch_model-00001.bin.part")
	_ = os.WriteFile(pklPart, []byte{0x80, 0x04, 0x95, 0x00}, 0o600)
	stagedRep, err := AuditStagedFile(context.Background(), StagedFileRequest{
		PartPath: pklPart, TargetRelPath: "pytorch_model-00001.bin", HasSafetensors: true,
	}, pol)
	if err != nil || !stagedRep.Blocked() || stagedRep.Findings[0].Code != "unsafe_pickle_weights" {
		t.Fatalf("staged pytorch_model*.bin must block even when HasSafetensors=true: rep=%+v err=%v", stagedRep, err)
	}
}
