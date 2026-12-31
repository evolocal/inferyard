package provisioning

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
)

func TestInitWorkspaceEnforcesStandalonePredictsWorkload(t *testing.T) {
	rawSmoke, err := bundles.BundleBytes("zh-smoke")
	if err != nil {
		t.Fatalf("BundleBytes(zh-smoke): %v", err)
	}
	doc, err := bundles.ValidateBundleBytes(rawSmoke)
	if err != nil {
		t.Fatalf("ValidateBundleBytes(zh-smoke): %v", err)
	}

	tmp := t.TempDir()
	frozenPath := filepath.Join(tmp, "zh-smoke-frozen.json")
	if err := os.WriteFile(frozenPath, rawSmoke, 0o644); err != nil {
		t.Fatalf("write frozen smoke: %v", err)
	}
	if _, err := InitWorkspace(context.Background(), InitWorkspaceOptions{
		OutDir:  filepath.Join(tmp, "ws-frozen"),
		Bundles: []string{frozenPath},
	}); err != nil {
		t.Fatalf("InitWorkspace(frozen builtin copy) should pass: %v", err)
	}

	doc["bundle_id"] = "local-qa-v1"
	doc["cases"] = doc["cases"].([]any)[:1]
	delete(doc, "metadata")
	delete(doc, "review_records")
	if h, err := bundles.ContentHash(doc); err == nil {
		doc["review_records"] = []any{map[string]any{"reviewer": "test", "reviewed_at": "2026-12-31", "content_sha256": h, "conclusion": "approved"}}
	}
	missingPath := filepath.Join(tmp, "local-qa.json")
	missingRaw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatalf("marshal missing: %v", err)
	}
	if err := os.WriteFile(missingPath, missingRaw, 0o644); err != nil {
		t.Fatalf("write missing: %v", err)
	}
	if _, err := InitWorkspace(context.Background(), InitWorkspaceOptions{
		OutDir:  filepath.Join(tmp, "ws-missing"),
		Bundles: []string{missingPath},
	}); err == nil {
		t.Fatal("InitWorkspace(missing predicts_workload) must fail")
	}

	doc["metadata"] = map[string]any{
		"predicts_workload": map[string]any{"en": "Local Q&A workflow", "zh-Hans": "本地问答工作负载"},
	}
	delete(doc, "review_records")
	if h, err := bundles.ContentHash(doc); err == nil {
		doc["review_records"] = []any{map[string]any{"reviewer": "test", "reviewed_at": "2026-12-31", "content_sha256": h, "conclusion": "approved"}}
	}
	validPath := filepath.Join(tmp, "local-qa-valid.json")
	validRaw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatalf("marshal valid: %v", err)
	}
	if err := os.WriteFile(validPath, validRaw, 0o644); err != nil {
		t.Fatalf("write valid: %v", err)
	}
	if _, err := InitWorkspace(context.Background(), InitWorkspaceOptions{
		OutDir:  filepath.Join(tmp, "ws-valid"),
		Bundles: []string{validPath},
	}); err != nil {
		t.Fatalf("InitWorkspace(with predicts_workload) should pass: %v", err)
	}
}
