package evidence

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

func TestNegativeIntegrityAndLayoutErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	tmp := t.TempDir()

	// 1. Damaged derived summary.json tolerated; tampered original fails
	v2Dir := generateRealV2Run(t, tmp, "neg-derived", true)
	if err := os.WriteFile(filepath.Join(v2Dir, "summary.json"), []byte(`{"tampered":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lims, err := VerifyManifest(v2Dir)
	if err != nil || len(lims) != 1 || lims[0] != "derived_evidence_damaged:summary.json" {
		t.Fatalf("VerifyManifest damaged summary = %v, %v", lims, err)
	}
	if err := os.WriteFile(filepath.Join(v2Dir, "events.jsonl.gz"), []byte(`{"bad":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyManifest(v2Dir); !IsEvidenceCode(err, "original_evidence_hash_mismatch") {
		t.Fatalf("tampered events.jsonl.gz got %v, want original_evidence_hash_mismatch", err)
	}
	if _, err := LoadTrialEvidence(v2Dir, LoadOptions{}); !IsEvidenceCode(err, "original_evidence_hash_mismatch") {
		t.Fatalf("LoadTrialEvidence tampered got %v, want original_evidence_hash_mismatch", err)
	}

	// 2. Symlink escape & path traversal rejected
	outside := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(linkDir, "escape.json")); err == nil {
		if _, err := LocalFile(linkDir, "escape.json"); !IsEvidenceCode(err, "unsafe_evidence_symlink") {
			t.Fatalf("symlink escape got %v, want unsafe_evidence_symlink", err)
		}
	}
	for _, bad := range []string{"", "../x", "a/../b", "/etc/passwd", `a\b`, "C:foo"} {
		if _, err := LocalFile(linkDir, bad); !IsEvidenceCode(err, "unsafe_evidence_path") {
			t.Fatalf("LocalFile(%q) got %v, want unsafe_evidence_path", bad, err)
		}
	}

	// 3. Mixed v1/v2 layout rejected
	mixedDir := generateRealV2Run(t, tmp, "neg-mixed", false)
	if err := os.WriteFile(filepath.Join(mixedDir, "run.json"), []byte(`{"schema_version":3}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrialEvidence(mixedDir, LoadOptions{}); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("mixed v2+run.json got %v, want mixed_evidence_layout", err)
	}
	mixedV1 := filepath.Join(tmp, "mixed-v1")
	_ = os.MkdirAll(mixedV1, 0o700)
	_ = os.WriteFile(filepath.Join(mixedV1, "run.json"), []byte(`{"schema_version":3}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(mixedV1, "observations.jsonl"), []byte{}, 0o600)
	if _, err := LoadTrialEvidence(mixedV1, LoadOptions{AllowUnsealed: true}); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("mixed v1+observations got %v, want mixed_evidence_layout", err)
	}

	// 4. Unsupported legacy sources -> *UnsupportedFormatError
	for _, legacy := range []string{"requests.jsonl", "migration.json", "token-budgets.json", "request-files", "bad.request.json"} {
		var ufe *UnsupportedFormatError
		if err := RequireCurrentSources([]string{"events.jsonl", legacy}); !errors.As(err, &ufe) || ufe.SavedVersion != legacy {
			t.Fatalf("RequireCurrentSources(%q) got %v, want *UnsupportedFormatError", legacy, err)
		}
	}
	reqDir := generateRealV2Run(t, tmp, "neg-reqjsonl", false)
	_ = os.WriteFile(filepath.Join(reqDir, "requests.jsonl"), []byte("{}\n"), 0o600)
	var ufe *UnsupportedFormatError
	if _, err := LoadTrialEvidence(reqDir, LoadOptions{}); !errors.As(err, &ufe) {
		t.Fatalf("requests.jsonl got %v, want *UnsupportedFormatError", err)
	}

	// 5. Truncated sealed layout-2 JSONL -> sealed_jsonl_truncated
	truncDir := generateRealV2Run(t, tmp, "neg-trunc", false)
	rc, _, err := OpenLog(truncDir, "events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	rawEv, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	truncPlain := append(rawEv, []byte(`{"partial":1`)...)
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	if _, err := gzw.Write(truncPlain); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
	truncBytes := gzBuf.Bytes()
	if err := os.WriteFile(filepath.Join(truncDir, "events.jsonl.gz"), truncBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	manPath := filepath.Join(truncDir, "manifest.json")
	manObj, err := ReadJSONObject(manPath)
	if err != nil {
		t.Fatal(err)
	}
	files := manObj["files"].(map[string]any)
	files["events.jsonl.gz"] = map[string]any{"sha256": SHA256Bytes(truncBytes), "bytes": int64(len(truncBytes)), "derived": false}
	newMan, _ := canonicaljson.MarshalCompact(manObj)
	_ = os.WriteFile(manPath, newMan, 0o600)
	evTrunc, err := LoadTrialEvidence(truncDir, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(truncDir): %v", err)
	}
	if _, _, err := evTrunc.Events(); !IsEvidenceCode(err, "sealed_jsonl_truncated") {
		t.Fatalf("truncated sealed events.jsonl got %v, want sealed_jsonl_truncated", err)
	}

	// 6. Pinned partial Studio fixture rejected by strict LoadTrialEvidence, accepted by Studio ReadRun/Index/Tail
	fixtureRun := filepath.Join(repoRootDir(t), "internal", "evidence", "testdata", "run")
	if _, err := LoadTrialEvidence(fixtureRun, LoadOptions{}); !IsEvidenceCode(err, "incomplete_layout_manifest") {
		t.Fatalf("testdata/run LoadTrialEvidence got %v, want incomplete_layout_manifest", err)
	}
	studioRun, err := ReadRun(fixtureRun, "")
	if err != nil || studioRun.State != Sealed || studioRun.ID != "fixture-run" {
		t.Fatalf("Studio ReadRun(testdata/run) = %+v, %v", studioRun, err)
	}
	idx := Index(filepath.Dir(fixtureRun))
	if idx.Error != nil || len(idx.Runs) != 1 {
		t.Fatalf("Studio Index(testdata) = %+v", idx)
	}
	recs, cur, err := Tail(filepath.Join(fixtureRun, "events.jsonl"), Cursor{})
	if err != nil || len(recs) < 1 || cur.Seq < 1 {
		t.Fatalf("Tail(testdata/run/events.jsonl) = %d, %+v, %v", len(recs), cur, err)
	}
}
