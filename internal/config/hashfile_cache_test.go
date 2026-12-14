package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

func TestHashFileCachedHitInvalidationAndErrors(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "engine-bin")
	if err := os.WriteFile(p, []byte("initial-binary-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	want1 := evidence.SHA256Bytes([]byte("initial-binary-payload"))

	id1, err := HashFileCached(context.Background(), p, want1)
	if err != nil {
		t.Fatalf("HashFileCached first call: %v", err)
	}
	if id1.SHA256 != want1 || id1.Inode == 0 {
		t.Fatalf("unexpected identity: %+v", id1)
	}

	// Second call hits cache and enforces expected mismatch.
	id2, err := HashFileCached(context.Background(), p, want1)
	if err != nil || id2 != id1 {
		t.Fatalf("HashFileCached hit = (%+v, %v), want %+v", id2, err, id1)
	}
	var pfe *evidence.PreflightError
	if _, err := HashFileCached(context.Background(), p, "0000000000000000000000000000000000000000000000000000000000000000"); !errors.As(err, &pfe) || pfe.Code != "identity_hash_mismatch" {
		t.Fatalf("expected identity_hash_mismatch on cached hit, got %v", err)
	}

	// Same-length overwrite with bumped mtime invalidates cache and recomputes digest.
	if err := os.WriteFile(p, []byte("mutated-binary-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(p, future, future); err != nil {
		t.Fatal(err)
	}
	want2 := evidence.SHA256Bytes([]byte("mutated-binary-payload"))
	id3, err := HashFileCached(context.Background(), p, "")
	if err != nil {
		t.Fatalf("HashFileCached after modification: %v", err)
	}
	if id3.SHA256 != want2 {
		t.Fatalf("stale cache returned %q, want %q", id3.SHA256, want2)
	}

	// Atomic rename replacement (new inode) also invalidates cache.
	repl := filepath.Join(tmp, "engine-bin.new")
	if err := os.WriteFile(repl, []byte("replaced-binary-payload!"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(repl, p); err != nil {
		t.Fatal(err)
	}
	want3 := evidence.SHA256Bytes([]byte("replaced-binary-payload!"))
	id4, err := HashFileCached(context.Background(), p, want3)
	if err != nil || id4.SHA256 != want3 {
		t.Fatalf("HashFileCached after rename = (%+v, %v), want %q", id4, err, want3)
	}

	// Context cancellation & non-regular file errors match HashFile.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HashFileCached(canceledCtx, p, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled HashFileCached err = %v, want context.Canceled", err)
	}
	if _, err := HashFileCached(context.Background(), tmp, ""); !errors.As(err, &pfe) || pfe.Code != "identity_not_regular_file" {
		t.Fatalf("directory HashFileCached err = %v, want identity_not_regular_file", err)
	}
}

func TestInspectLocalAssetsCachedHitDeepCopyAndTamperDetection(t *testing.T) {
	fix := buildQwen4StrataCandidateFixture(t, t.TempDir())
	cfg, err := LoadConfig(fix.candidatePath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	rt1, rf1, af1, err := InspectLocalAssetsCached(context.Background(), cfg)
	if err != nil {
		t.Fatalf("InspectLocalAssetsCached miss: %v", err)
	}
	// Mutate returned map to verify cache returns deep copy.
	rt1["mutated_sentinel"] = true

	rt2, rf2, af2, err := InspectLocalAssetsCached(context.Background(), cfg)
	if err != nil {
		t.Fatalf("InspectLocalAssetsCached hit: %v", err)
	}
	if _, leaked := rt2["mutated_sentinel"]; leaked {
		t.Fatal("cached runtime map was mutated through caller reference")
	}
	if len(rf2) != len(rf1) || len(af2) != len(af1) || len(rf2) == 0 || len(af2) == 0 {
		t.Fatalf("unexpected cached file identities: rf=%d/%d af=%d/%d", len(rf2), len(rf1), len(af2), len(af1))
	}

	// Tampering with template file invalidates cache and returns identity_hash_mismatch.
	if err := os.WriteFile(fix.templatePath, []byte("{{ tampered_template }}"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(fix.templatePath, future, future); err != nil {
		t.Fatal(err)
	}
	var pfe *evidence.PreflightError
	if _, _, _, err := InspectLocalAssetsCached(context.Background(), cfg); !errors.As(err, &pfe) || pfe.Code != "identity_hash_mismatch" {
		t.Fatalf("tampered template err = %v, want identity_hash_mismatch", err)
	}
}

func TestInspectLocalAssetsCachedDetectsMovedStrataIndirectDependency(t *testing.T) {
	tmp := t.TempDir()
	fix := buildQwen4StrataCandidateFixture(t, tmp)
	cfg, err := LoadConfig(fix.candidatePath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if _, _, _, err := InspectLocalAssetsCached(context.Background(), cfg); err != nil {
		t.Fatalf("first InspectLocalAssetsCached: %v", err)
	}
	// Move indirect --ple-gguf dependency without touching main model, config, or installation.
	resTmp, err := resolvePath(tmp)
	if err != nil {
		t.Fatal(err)
	}
	plePath := filepath.Join(resTmp, "qwen4-pack", "ple.gguf")
	if err := os.Rename(plePath, plePath+".moved"); err != nil {
		t.Fatalf("rename ple.gguf: %v", err)
	}
	var pfe *evidence.PreflightError
	if _, _, _, err := InspectLocalAssetsCached(context.Background(), cfg); !errors.As(err, &pfe) || pfe.Code != "polystrata_config_model_missing" {
		t.Fatalf("after moving indirect --ple-gguf err = %v, want polystrata_config_model_missing", err)
	}
}
