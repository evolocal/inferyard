package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/embedded"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
)

func runEngineCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	os.Stdout, os.Stderr = outW, errW
	code := run(args)
	_ = outW.Close()
	_ = errW.Close()
	os.Stdout, os.Stderr = origOut, origErr
	var outBuf, errBuf bytes.Buffer
	_, _ = outBuf.ReadFrom(outR)
	_, _ = errBuf.ReadFrom(errR)
	_ = outR.Close()
	_ = errR.Close()
	return code, outBuf.String(), errBuf.String()
}

func TestEngineMirrorManifestFromExternalFile(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	var doc map[string]any
	if err := json.Unmarshal(embedded.VerifiedEnginesJSON(), &doc); err != nil {
		t.Fatalf("unmarshal embedded verified.json: %v", err)
	}
	doc["mirror_base"] = "https://mirror.example.test"
	mutated, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal mutated verified.json: %v", err)
	}

	tmpDir := t.TempDir()
	extFile := filepath.Join(tmpDir, "promoted-verified.json")
	if err := os.WriteFile(extFile, mutated, 0o600); err != nil {
		t.Fatalf("write external verified.json: %v", err)
	}
	outFile := filepath.Join(tmpDir, "mirror-manifest.json")

	code, _, stderr := runEngineCLI(t, "engine", "mirror-manifest", "--file", extFile, "--out", outFile)
	if code != exitOK {
		t.Fatalf("engine mirror-manifest --file failed: code=%d stderr=%s", code, stderr)
	}
	rawOut, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read mirror manifest output: %v", err)
	}
	var manifest provisioning.EngineMirrorManifest
	if err := json.Unmarshal(rawOut, &manifest); err != nil {
		t.Fatalf("parse mirror manifest: %v", err)
	}
	if len(manifest.Assets) == 0 {
		t.Fatalf("expected non-empty tier2 assets in manifest")
	}
	if manifest.MirrorBase != provisioning.DefaultEngineMirrorBase {
		t.Fatalf("expected default mirror base %q, got %q", provisioning.DefaultEngineMirrorBase, manifest.MirrorBase)
	}

	badFile := filepath.Join(tmpDir, "bad-verified.json")
	if err := os.WriteFile(badFile, []byte(`{"schema_version":1,"engines":{}}`), 0o600); err != nil {
		t.Fatalf("write bad verified.json: %v", err)
	}
	badCode, _, _ := runEngineCLI(t, "engine", "mirror-manifest", "--file", badFile)
	if badCode != exitBlocked {
		t.Fatalf("expected exitBlocked (%d) for invalid --file, got %d", exitBlocked, badCode)
	}

	missingCode, _, _ := runEngineCLI(t, "engine", "mirror-manifest", "--file", filepath.Join(tmpDir, "missing.json"))
	if missingCode != exitError {
		t.Fatalf("expected exitError (%d) for missing --file, got %d", exitError, missingCode)
	}
}

func TestEngineRefreshCommandAndDiskCacheAutoLoad(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	var doc map[string]any
	if err := json.Unmarshal(embedded.VerifiedEnginesJSON(), &doc); err != nil {
		t.Fatalf("unmarshal embedded verified.json: %v", err)
	}
	doc["generated_at"] = "2026-12-30T19:30:00Z"
	payload, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	sum := sha256.Sum256(payload)
	shaHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"rev-2"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"rev-2"`)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	t.Setenv(enginecatalog.FeedCacheDirEnvVar, cacheDir)
	t.Setenv(enginecatalog.FeedURLEnvVar, srv.URL+"/engines/verified.json")

	code, stdout, stderr := runEngineCLI(t, "engine", "refresh", "--expected-sha256", shaHex)
	if code != exitOK {
		t.Fatalf("engine refresh failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	var res struct {
		Status  string `json:"status"`
		Details struct {
			Status string `json:"status"`
			SHA256 string `json:"sha256"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("parse engine refresh stdout: %v (%s)", err, stdout)
	}
	if res.Status != "updated" || res.Details.SHA256 != shaHex {
		t.Fatalf("unexpected engine refresh output: %+v", res)
	}

	code304, stdout304, stderr304 := runEngineCLI(t, "engine", "refresh", "--expected-sha256", shaHex)
	if code304 != exitOK || !bytes.Contains([]byte(stdout304), []byte(`"not_modified"`)) {
		t.Fatalf("expected 304 not_modified, got code=%d stdout=%s stderr=%s", code304, stdout304, stderr304)
	}

	enginecatalog.SetLive(nil)
	ensureCLIEngineFeedLoaded("engine", []string{"list"})
	if enginecatalog.Active().GeneratedAt != "2026-12-30T19:30:00Z" {
		t.Fatalf("expected disk cache auto-load for runtime command, got %q", enginecatalog.Active().GeneratedAt)
	}

	enginecatalog.SetLive(nil)
	ensureCLIEngineFeedLoaded("engine", []string{"verify-catalog"})
	if enginecatalog.Active().GeneratedAt == "2026-12-30T19:30:00Z" {
		t.Fatalf("expected verify-catalog to skip cached feed auto-load")
	}

	badCode, _, _ := runEngineCLI(t, "engine", "refresh", "--expected-sha256", "0000000000000000000000000000000000000000000000000000000000000000")
	if badCode != exitBlocked {
		t.Fatalf("expected exitBlocked (%d) on sha mismatch, got %d", exitBlocked, badCode)
	}
}
