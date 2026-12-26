package modelguard

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/logging"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	logger, closer, err := logging.New(logging.Config{
		Component: "test",
		Level:     slog.LevelWarn,
		Format:    logging.FormatJSON,
		Writer:    &buf,
	})
	if err != nil {
		t.Fatalf("create test logger: %v", err)
	}
	prev := logging.Default()
	logging.SetDefault(logger)
	t.Cleanup(func() {
		logging.SetDefault(prev)
		_ = closer.Close()
	})
	return &buf
}

func TestDefaultPolicyLoadsAndBlocksAmbreAi(t *testing.T) {
	pol := DefaultPolicy()
	if errs := ValidatePolicy(pol); len(errs) > 0 {
		t.Fatalf("default policy invalid: %v", errs)
	}
	for _, tc := range []SourceIdentity{
		{SourceURL: "https://huggingface.co/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF/blob/main/foo.gguf"},
		{SourceURL: "https://hf-mirror.com/ambreai/qwen4-35b-a3b-uncensored-gguf/resolve/main/foo.gguf"},
		{SourceURL: "https://huggingface.co/api/models/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"},
		{ModelName: "hf.co/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF:Q4_K_M"},
		{ModelName: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"},
		{Platform: "huggingface", Repo: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"},
	} {
		findings := MatchAdvisory(tc, pol)
		if len(findings) == 0 || findings[0].AdvisoryID != "EVO-SEC-2026-0001" || findings[0].Severity != VerdictBlock {
			t.Fatalf("expected EVO-SEC-2026-0001 block for %+v, got %+v", tc, findings)
		}
	}

	for _, tc := range []struct {
		hash   string
		family string
	}{
		{"fa5c7fb06ab489f810663114f507c0473460162d89721c3b6b85081a1b65da4f", "qwen4-35b-a3b"},
		{"50383841da44f207c2963a785171af043576cd160e905140878537cf72dd4e78", "qwen4-35b-a3b"},
		{"57f1fd00f0013a2be96aa79b857391f27e23df5b5f847072b524c897e24d0361", "qwen3"},
	} {
		trusted, hasBase := IsTrustedTemplateHash(tc.hash, tc.family, pol)
		if !trusted || !hasBase {
			t.Fatalf("expected trusted hash %s for %s, got trusted=%v hasBase=%v", tc.hash, tc.family, trusted, hasBase)
		}
	}
}

func TestMatchAdvisoryAllScopesAndRevokedStatus(t *testing.T) {
	rev := strings.Repeat("a", 40)
	fileHash := strings.Repeat("b", 64)
	tplHash := strings.Repeat("c", 64)
	pol := Policy{
		SchemaVersion: PolicySchemaVersion,
		Definition:    PolicyDefinition,
		Advisories: []Advisory{
			{
				ID: "EVO-SEC-2026-0010", Status: "active", Severity: VerdictBlock, Scope: "publisher",
				Platform: "huggingface", Publisher: "EvilOrg", Summary: "Blocked publisher", AddedAt: "2026-12-25",
			},
			{
				ID: "EVO-SEC-2026-0011", Status: "active", Severity: VerdictBlock, Scope: "revision",
				Platform: "huggingface", Repo: "SomeOrg/MixedRepo", Revision: rev, Summary: "Bad commit", AddedAt: "2026-12-25",
			},
			{
				ID: "EVO-SEC-2026-0012", Status: "active", Severity: VerdictBlock, Scope: "sha256",
				Platform: "huggingface", SHA256: []string{fileHash}, Summary: "Bad file hash", AddedAt: "2026-12-25",
			},
			{
				ID: "EVO-SEC-2026-0013", Status: "active", Severity: VerdictBlock, Scope: "template_sha256",
				Platform: "huggingface", TemplateSHA256: []string{tplHash}, Summary: "Bad template hash", AddedAt: "2026-12-25",
			},
			{
				ID: "EVO-SEC-2026-0014", Status: "revoked", Severity: VerdictBlock, Scope: "repo",
				Repo: "FalsePositive/CleanModel", Summary: "Cleared", RevokedReason: "Verified clean", AddedAt: "2026-12-25",
			},
		},
	}
	if errs := ValidatePolicy(pol); len(errs) > 0 {
		t.Fatalf("synthetic policy invalid: %v", errs)
	}

	if f := MatchAdvisory(SourceIdentity{SourceURL: "https://huggingface.co/evilorg/any-model"}, pol); len(f) != 1 || f[0].Code != "advisory_blocked_publisher" {
		t.Fatalf("publisher match failed: %+v", f)
	}
	if f := MatchAdvisory(SourceIdentity{Platform: "huggingface", Repo: "SomeOrg/MixedRepo", Revision: rev}, pol); len(f) != 1 || f[0].Code != "advisory_blocked_revision" {
		t.Fatalf("revision match failed: %+v", f)
	}
	if f := MatchAdvisory(SourceIdentity{Platform: "huggingface", Repo: "SomeOrg/MixedRepo", Revision: strings.Repeat("d", 40)}, pol); len(f) != 0 {
		t.Fatalf("different revision must not match: %+v", f)
	}
	if f := MatchAdvisory(SourceIdentity{Platform: "modelscope", FileSHA256s: []string{"sha256:" + strings.ToUpper(fileHash)}}, pol); len(f) != 1 || f[0].Code != "advisory_blocked_sha256" {
		t.Fatalf("cross-platform sha256 match failed: %+v", f)
	}
	if f := MatchAdvisory(SourceIdentity{Platform: "ollama", TemplateSHA256: tplHash}, pol); len(f) != 1 || f[0].Code != "advisory_blocked_template" {
		t.Fatalf("cross-platform template_sha256 match failed: %+v", f)
	}
	if f := MatchAdvisory(SourceIdentity{Repo: "FalsePositive/CleanModel"}, pol); len(f) != 0 {
		t.Fatalf("revoked advisory must not match: %+v", f)
	}
}

func TestMergePoliciesRuntimeAndLocalOverlay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Cleanup(ClearRuntimePolicy)

	extraHash := strings.Repeat("e", 64)
	runtimePol := Policy{
		SchemaVersion: PolicySchemaVersion,
		Definition:    PolicyDefinition,
		Advisories: []Advisory{
			{
				ID: "EVO-SEC-2026-0099", Status: "active", Severity: VerdictBlock, Scope: "repo",
				Repo: "RuntimeEvil/Model", Summary: "Runtime advisory", AddedAt: "2026-12-26",
			},
		},
		TrustedChatTemplates: map[string][]TrustedTemplate{
			"qwen4-35b-a3b": {{SHA256: extraHash, Origin: "custom/test"}},
		},
	}
	SetRuntimePolicy(runtimePol)

	active := ActivePolicy()
	if f := MatchAdvisory(SourceIdentity{Repo: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"}, active); len(f) == 0 {
		t.Fatalf("expected embedded baseline advisory to remain active")
	}
	if f := MatchAdvisory(SourceIdentity{Repo: "RuntimeEvil/Model"}, active); len(f) != 1 || f[0].AdvisoryID != "EVO-SEC-2026-0099" {
		t.Fatalf("expected runtime advisory to be active, got %+v", f)
	}
	if trusted, _ := IsTrustedTemplateHash(extraHash, "qwen4-35b-a3b", active); !trusted {
		t.Fatalf("expected runtime trusted template hash to merge")
	}

	localDir := filepath.Join(home, ".inferyard")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localPath := filepath.Join(localDir, "security-policy.local.json")
	localJSON := `{
		"schema_version": 1,
		"definition": "model-security-policy.v1",
		"advisories": [
			{
				"id": "EVO-SEC-2026-0099",
				"status": "revoked",
				"severity": "block",
				"scope": "repo",
				"repo": "RuntimeEvil/Model",
				"summary": "Revoked locally",
				"revoked_reason": "Local verification",
				"added_at": "2026-12-26"
			},
			{
				"id": "LOCAL-SEC-0001",
				"status": "active",
				"severity": "block",
				"scope": "publisher",
				"publisher": "LocalBlockedOrg",
				"summary": "Blocked by local org policy",
				"added_at": "2026-12-26"
			}
		]
	}`
	if err := os.WriteFile(localPath, []byte(localJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	activeWithLocal := ActivePolicy()
	if f := MatchAdvisory(SourceIdentity{Repo: "RuntimeEvil/Model"}, activeWithLocal); len(f) != 0 {
		t.Fatalf("expected local overlay revocation to override runtime advisory, got %+v", f)
	}
	if f := MatchAdvisory(SourceIdentity{Repo: "LocalBlockedOrg/SomeModel"}, activeWithLocal); len(f) != 1 || f[0].AdvisoryID != "LOCAL-SEC-0001" {
		t.Fatalf("expected local overlay advisory to trigger, got %+v", f)
	}

	logBuf := captureLogs(t)
	if err := os.WriteFile(localPath, []byte("{bad-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := ActivePolicy()
	if f := MatchAdvisory(SourceIdentity{Repo: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"}, fallback); len(f) == 0 {
		t.Fatalf("corrupt local policy must preserve embedded baseline advisories")
	}
	if !strings.Contains(logBuf.String(), "parse_optional_policy_failed") {
		t.Fatalf("expected structured warning log for corrupt local policy, got %q", logBuf.String())
	}
}

func TestValidatePolicyRejectsInvalidInputs(t *testing.T) {
	bad := Policy{
		SchemaVersion: 99,
		Definition:    "wrong",
		Advisories: []Advisory{
			{ID: "bad id", Status: "unknown", Severity: "fatal", Scope: "unknown"},
			{ID: "DUP-001", Status: "active", Severity: VerdictBlock, Scope: "repo", Repo: "no-slash", Summary: "x"},
			{ID: "DUP-001", Status: "active", Severity: VerdictBlock, Scope: "revision", Repo: "a/b", Revision: "short", Summary: "x"},
			{ID: "HASH-001", Status: "active", Severity: VerdictBlock, Scope: "sha256", SHA256: []string{"not-hex"}, Summary: "x"},
		},
		TrustedChatTemplates: map[string][]TrustedTemplate{
			"qwen3": {{SHA256: "not-hex"}},
		},
	}
	errs := ValidatePolicy(bad)
	if len(errs) < 8 {
		t.Fatalf("expected multiple validation errors, got %d: %v", len(errs), errs)
	}
}

func TestReadSourceIdentityFromDirAndInvalidJSONLogging(t *testing.T) {
	root := t.TempDir()
	rev := strings.Repeat("1", 40)
	snapDir := filepath.Join(root, "models--AmbreAi--Qwen4-35B-A3B-Uncensored-GGUF", "snapshots", rev)
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	blobHex := strings.Repeat("2", 64)
	blobPath := filepath.Join(snapDir, "sha256-"+blobHex)
	if err := os.WriteFile(blobPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := ReadSourceIdentityFromDir(blobPath)
	if id.Platform != "huggingface" || id.Repo != "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF" || id.Revision != rev {
		t.Fatalf("unexpected HF snapshot identity: %+v", id)
	}
	if len(id.FileSHA256s) != 1 || id.FileSHA256s[0] != blobHex {
		t.Fatalf("expected blob sha256 extraction, got %+v", id.FileSHA256s)
	}

	logBuf := captureLogs(t)
	if err := os.WriteFile(filepath.Join(snapDir, "source.json"), []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = ReadSourceIdentityFromDir(blobPath)
	if !strings.Contains(logBuf.String(), "parse_source_json_failed") {
		t.Fatalf("expected parse_source_json_failed warning log, got %q", logBuf.String())
	}
}
