package evidence

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadTrialEvidenceSinglePassNoDoubleReadOrHash(t *testing.T) {
	tmp := t.TempDir()
	runDir := generateRealV2Run(t, tmp, "single-pass-run", true)

	ev, err := LoadTrialEvidence(runDir, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}
	if _, err := ev.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, _, err := ev.Events(); err != nil {
		t.Fatalf("Events: %v", err)
	}
	if _, _, err := ev.MemorySamples(); err != nil {
		t.Fatalf("MemorySamples: %v", err)
	}
	if _, _, err := ev.EnvironmentSamples(); err != nil {
		t.Fatalf("EnvironmentSamples: %v", err)
	}
	if _, _, err := ev.ScheduleSamples(); err != nil {
		t.Fatalf("ScheduleSamples: %v", err)
	}
	if _, err := ev.Observation("service_properties", "", ""); err != nil {
		t.Fatalf("Observation: %v", err)
	}
	if _, err := ev.PreparedRequestIDs(); err != nil {
		t.Fatalf("PreparedRequestIDs: %v", err)
	}

	reads := ev.Reads()
	manifestFiles, _ := asMap(ev.Manifest()["files"])
	for name := range manifestFiles {
		if name == "summary.json" || name == "report.html" {
			continue
		}
		if got := reads.diskReadCount[name]; got != 1 {
			t.Errorf("file %s diskReadCount = %d, want 1 (double disk read)", name, got)
		}
		if got := reads.hashCount[name]; got != 1 {
			t.Errorf("file %s hashCount = %d, want 1 (double SHA-256)", name, got)
		}
	}
	// Cached raw buffers must be released after consumption.
	if reads.rawCacheBytes != 0 || len(reads.rawCache) != 0 {
		t.Fatalf("expected rawCache drained after reading all files, remaining entries=%d bytes=%d", len(reads.rawCache), reads.rawCacheBytes)
	}

	// Re-verify tampered original file is still rejected immediately in LoadTrialEvidence.
	if err := os.WriteFile(filepath.Join(runDir, "memory.jsonl.gz"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrialEvidence(runDir, LoadOptions{}); !IsEvidenceCode(err, "original_evidence_hash_mismatch") {
		t.Fatalf("tampered memory.jsonl.gz got %v, want original_evidence_hash_mismatch", err)
	}
}
