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

func TestHashFileCachedAndLRU(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "engine-bin")
	_ = os.WriteFile(p, []byte("initial-binary-payload"), 0o755)
	want1 := evidence.SHA256Bytes([]byte("initial-binary-payload"))
	id1, err := HashFileCached(context.Background(), p, want1)
	if err != nil || id1.SHA256 != want1 || id1.Inode == 0 {
		t.Fatalf("first call: (%+v, %v)", id1, err)
	}
	if id2, err := HashFileCached(context.Background(), p, want1); err != nil || id2 != id1 {
		t.Fatalf("cache hit: (%+v, %v)", id2, err)
	}
	var pfe *evidence.PreflightError
	if _, err := HashFileCached(context.Background(), p, "0000000000000000000000000000000000000000000000000000000000000000"); !errors.As(err, &pfe) || pfe.Code != "identity_hash_mismatch" {
		t.Fatalf("mismatch err = %v", err)
	}
	_ = os.WriteFile(p, []byte("mutated-binary-payload"), 0o755)
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(p, future, future)
	if id3, err := HashFileCached(context.Background(), p, ""); err != nil || id3.SHA256 != evidence.SHA256Bytes([]byte("mutated-binary-payload")) {
		t.Fatalf("post-modify = (%+v, %v)", id3, err)
	}
	repl := filepath.Join(tmp, "engine-bin.new")
	_ = os.WriteFile(repl, []byte("replaced-binary-payload!"), 0o755)
	_ = os.Rename(repl, p)
	want3 := evidence.SHA256Bytes([]byte("replaced-binary-payload!"))
	if id4, err := HashFileCached(context.Background(), p, want3); err != nil || id4.SHA256 != want3 {
		t.Fatalf("post-rename = (%+v, %v)", id4, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := HashFileCached(ctx, p, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	if _, err := HashFileCached(context.Background(), tmp, ""); !errors.As(err, &pfe) || pfe.Code != "identity_not_regular_file" {
		t.Fatalf("dir err = %v", err)
	}
	lru := newFileHashLRU(3)
	k1, k2, k3, k4 := fileHashCacheKey{resolved: "/a", inode: 1}, fileHashCacheKey{resolved: "/b", inode: 2}, fileHashCacheKey{resolved: "/c", inode: 3}, fileHashCacheKey{resolved: "/d", inode: 4}
	lru.put(k1, "1")
	lru.put(k2, "2")
	lru.put(k3, "3")
	_, _ = lru.get(k1)
	lru.put(k4, "4")
	if _, ok := lru.get(k2); lru.len() != 3 || ok {
		t.Fatalf("LRU eviction failed: len=%d k2=%v", lru.len(), ok)
	}
	lru.put(k1, "1b")
	if got, ok := lru.get(k1); !ok || got != "1b" || lru.len() != 3 {
		t.Fatalf("LRU update failed: (%q,%v) len=%d", got, ok, lru.len())
	}
}

func TestInspectLocalAssetsCachedDeepCopyAndTamper(t *testing.T) {
	tmp := t.TempDir()
	fix := buildQwen4StrataCandidateFixture(t, tmp)
	cfg, err := LoadConfig(fix.candidatePath)
	if err != nil {
		t.Fatal(err)
	}
	rt1, rf1, af1, err := InspectLocalAssetsCached(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	rt1["mutated"] = true
	rt2, rf2, af2, err := InspectLocalAssetsCached(context.Background(), cfg)
	if err != nil || rt2["mutated"] != nil || len(rf2) != len(rf1) || len(af2) != len(af1) {
		t.Fatalf("cache hit failed: err=%v leaked=%v", err, rt2["mutated"])
	}
	// Moving indirect --ple-gguf must be detected immediately.
	resTmp, _ := resolvePath(tmp)
	plePath := filepath.Join(resTmp, "qwen4-pack", "ple.gguf")
	_ = os.Rename(plePath, plePath+".moved")
	var pfe *evidence.PreflightError
	if _, _, _, err := InspectLocalAssetsCached(context.Background(), cfg); !errors.As(err, &pfe) || pfe.Code != "polystrata_config_model_missing" {
		t.Fatalf("moved ple err = %v", err)
	}
	_ = os.Rename(plePath+".moved", plePath)
	_ = os.WriteFile(fix.templatePath, []byte("{{ tampered }}"), 0o644)
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(fix.templatePath, future, future)
	if _, _, _, err := InspectLocalAssetsCached(context.Background(), cfg); !errors.As(err, &pfe) || pfe.Code != "identity_hash_mismatch" {
		t.Fatalf("tampered template err = %v", err)
	}
}
