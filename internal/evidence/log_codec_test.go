package evidence

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

func TestSealCompressesJSONLAndAchievesHighRatio(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	tmp := t.TempDir()
	runID := "compress-ratio-v2"
	runMeta, plan, selection, cfg, bundle, rawTOML := buildRealV2FixtureInputs(t, tmp, runID)

	j, err := OpenTrialJournal(TrialJournalOptions{
		OutputRoot:            tmp,
		RunID:                 runID,
		RunMeta:               runMeta,
		Plan:                  plan,
		Selection:             selection,
		Config:                cfg,
		Bundle:                bundle,
		ConfigSourceBytes:     rawTOML,
		ConfigSourceMediaType: "application/toml",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer func() { _ = j.Close() }()

	longPrompt := strings.Repeat("System context block with repeated structured instructions and JSON tokens. ", 80)
	nowNS := int64(1_000_000_000)
	for i := 1; i <= 20; i++ {
		reqID := fmt.Sprintf("%s:formal:%d", runID, i)
		body := map[string]any{
			"model": cfg["model"].(map[string]any)["display_name"],
			"messages": []any{
				map[string]any{"role": "system", "content": longPrompt},
				map[string]any{"role": "user", "content": fmt.Sprintf("Question %d: compute deterministic summary.", i)},
			},
			"stream":     true,
			"generation": cfg["generation"],
		}
		if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": i, "body": body}); err != nil {
			t.Fatalf("PrepareRequest(%d): %v", i, err)
		}
		nowNS += 1_000_000
		if err := j.AppendEvent(map[string]any{
			"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": nowNS,
			"data": map[string]any{"case_id": "case-0", "plan_index": i - 1, "attempt": 1, "body": body},
		}); err != nil {
			t.Fatalf("AppendEvent(start): %v", err)
		}
		for tok := 1; tok <= 40; tok++ {
			nowNS += 1_000_000
			if err := j.AppendEvent(map[string]any{
				"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": nowNS,
				"data": map[string]any{"index": tok, "channel": "content"},
			}); err != nil {
				t.Fatalf("AppendEvent(block_arrived): %v", err)
			}
			if err := j.AppendEvent(map[string]any{
				"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": nowNS,
				"data": map[string]any{"text": "token "},
			}); err != nil {
				t.Fatalf("AppendEvent(content): %v", err)
			}
		}
		if err := j.AppendMemory(map[string]any{
			"phase": "formal", "request_id": reqID, "metric_name": "system_mem_available", "value": int64(8) << 30,
			"unit": "bytes", "source": "fixture", "read_started_ns": nowNS + 10, "read_finished_ns": nowNS + 11,
			"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
		}); err != nil {
			t.Fatalf("AppendMemory: %v", err)
		}
		if err := j.AppendEnvironment(map[string]any{"cpu_temp_c": 52.5, "sample_idx": i}); err != nil {
			t.Fatalf("AppendEnvironment: %v", err)
		}
		if err := j.AppendSchedule(map[string]any{"kind": "periodic", "tick": i}); err != nil {
			t.Fatalf("AppendSchedule: %v", err)
		}
	}
	nowNS += 1_000_000
	if err := j.AppendEvent(map[string]any{
		"event_type": "run_stopped", "phase": "finalizing", "request_id": nil,
		"monotonic_ns": nowNS, "data": map[string]any{"reason": "plan_finished"},
	}); err != nil {
		t.Fatalf("AppendEvent(stop): %v", err)
	}
	if err := j.Flush(true); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	rawBytesTotal := dirJSONLBytes(t, j.Dir(), ".jsonl")
	if rawBytesTotal < 100_000 {
		t.Fatalf("expected >=100KB raw JSONL before seal, got %d bytes", rawBytesTotal)
	}

	manifest, err := j.Seal(TrialSealOptions{})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if remaining := dirJSONLBytes(t, j.Dir(), ".jsonl"); remaining != 0 {
		t.Fatalf("expected all plain .jsonl files removed after seal, still found %d bytes", remaining)
	}
	gzBytesTotal := dirJSONLBytes(t, j.Dir(), ".jsonl.gz")
	if gzBytesTotal == 0 {
		t.Fatalf("expected compressed .jsonl.gz files after seal")
	}
	ratioPct := float64(gzBytesTotal) * 100.0 / float64(rawBytesTotal)
	t.Logf("compression ratio: raw=%d bytes -> gz=%d bytes (%.2f%% of original, %.2f%% savings)",
		rawBytesTotal, gzBytesTotal, ratioPct, 100.0-ratioPct)
	if ratioPct >= 20.0 {
		t.Fatalf("expected compressed size < 20%% of raw size, got %.2f%% (%d / %d)", ratioPct, gzBytesTotal, rawBytesTotal)
	}

	// Verify deterministic gzip header fields on every compressed file.
	files, _ := asMap(manifest["files"])
	for name := range files {
		if !strings.HasSuffix(name, ".jsonl.gz") {
			if strings.HasSuffix(name, ".jsonl") {
				t.Fatalf("manifest still contains uncompressed log %q", name)
			}
			continue
		}
		f, err := os.Open(filepath.Join(j.Dir(), name))
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		gzr, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			t.Fatalf("gzip.NewReader(%s): %v", name, err)
		}
		if !gzr.Header.ModTime.IsZero() || gzr.Header.Name != "" || gzr.Header.OS != 255 {
			t.Fatalf("non-deterministic gzip header in %s: ModTime=%v Name=%q OS=%d",
				name, gzr.Header.ModTime, gzr.Header.Name, gzr.Header.OS)
		}
		_ = gzr.Close()
		_ = f.Close()
	}

	// Verify deterministic reproducibility across two independent compressions of identical bytes.
	detA := filepath.Join(t.TempDir(), "det-a")
	detB := filepath.Join(t.TempDir(), "det-b")
	if err := os.MkdirAll(detA, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(detB, 0o700); err != nil {
		t.Fatal(err)
	}
	sample := []byte(strings.Repeat("{\"seq\":1,\"event_type\":\"content\",\"data\":{\"text\":\"hello\"}}\n", 100))
	if err := os.WriteFile(filepath.Join(detA, "events.jsonl"), sample, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(detB, "events.jsonl"), sample, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CompressTopLevelJSONL(detA); err != nil {
		t.Fatalf("CompressTopLevelJSONL(detA): %v", err)
	}
	if err := CompressTopLevelJSONL(detB); err != nil {
		t.Fatalf("CompressTopLevelJSONL(detB): %v", err)
	}
	shaA, szA, err := SHA256File(filepath.Join(detA, "events.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	shaB, szB, err := SHA256File(filepath.Join(detB, "events.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if shaA != shaB || szA != szB {
		t.Fatalf("non-deterministic gzip output: (%s, %d) != (%s, %d)", shaA, szA, shaB, szB)
	}

	if lims, err := VerifyManifest(j.Dir()); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest(compressed) = %v, %v; want nil, nil", lims, err)
	}
}

func TestCompressedTrialRoundTripAndTamperDetection(t *testing.T) {
	tmp := t.TempDir()
	v2Dir := generateRealV2Run(t, tmp, "roundtrip-gz", false)

	// Confirm sealed directory contains .jsonl.gz and no plain .jsonl.
	for _, base := range []string{"events.jsonl", "memory.jsonl", "observations.jsonl", "request-bodies.jsonl", "environment.jsonl", "schedule.jsonl"} {
		if _, err := os.Lstat(filepath.Join(v2Dir, base)); !os.IsNotExist(err) {
			t.Fatalf("expected plain %s removed after seal", base)
		}
		if _, err := os.Lstat(filepath.Join(v2Dir, base+".gz")); err != nil {
			t.Fatalf("expected compressed %s.gz after seal: %v", base, err)
		}
	}

	if lims, err := VerifyManifest(v2Dir); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest: lims=%v err=%v", lims, err)
	}
	ev, err := LoadTrialEvidence(v2Dir, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}

	events, tails, err := ev.Events()
	if err != nil || len(tails) != 0 || len(events) == 0 {
		t.Fatalf("Events(): len=%d tails=%v err=%v", len(events), tails, err)
	}
	memSamples, memTails, err := ev.MemorySamples()
	if err != nil || len(memTails) != 0 || len(memSamples) == 0 {
		t.Fatalf("MemorySamples(): len=%d tails=%v err=%v", len(memSamples), memTails, err)
	}
	logRef, err := ev.LogRef("events.jsonl")
	if err != nil {
		t.Fatalf("LogRef(events.jsonl): %v", err)
	}
	if logRef["path"] != "events.jsonl.gz" {
		t.Fatalf("LogRef path = %v, want events.jsonl.gz", logRef["path"])
	}
	manifestFiles, _ := asMap(ev.Manifest()["files"])
	evInfo, _ := asMap(manifestFiles["events.jsonl.gz"])
	if logRef["sha256"] != evInfo["sha256"] {
		t.Fatalf("LogRef sha256 %v != manifest %v", logRef["sha256"], evInfo["sha256"])
	}
	if sha, ok := ev.LogSHA256("events.jsonl"); !ok || sha != evInfo["sha256"] {
		t.Fatalf("LogSHA256(events.jsonl) = %q, %v; want %v", sha, ok, evInfo["sha256"])
	}
	if err := VerifyReference(v2Dir, logRef, ev); err != nil {
		t.Fatalf("VerifyReference(logRef): %v", err)
	}

	obsRef, err := ev.ObservationRef("environment", "start", "")
	if err != nil || obsRef["path"] != "observations.jsonl.gz" {
		t.Fatalf("ObservationRef = %v, %v", obsRef, err)
	}
	if err := VerifyReference(v2Dir, obsRef, ev); err != nil {
		t.Fatalf("VerifyReference(obsRef): %v", err)
	}

	reqIDs, err := ev.PreparedRequestIDs()
	if err != nil || len(reqIDs) < 2 {
		t.Fatalf("PreparedRequestIDs = %v, %v", reqIDs, err)
	}
	rec, err := ev.PreparedRequest(reqIDs[1])
	if err != nil || rec.RequestID != reqIDs[1] || len(rec.Body) == 0 {
		t.Fatalf("PreparedRequest(%s) = %+v, %v", reqIDs[1], rec, err)
	}
	reqRef, err := ev.PreparedRequestRef(reqIDs[1])
	if err != nil || reqRef["path"] != "request-bodies.jsonl.gz" {
		t.Fatalf("PreparedRequestRef = %v, %v", reqRef, err)
	}
	if err := VerifyReference(v2Dir, reqRef, ev); err != nil {
		t.Fatalf("VerifyReference(reqRef): %v", err)
	}

	// Tampering request-bodies.jsonl.gz after Scan() must trigger request_body_changed on uncached reqID.
	reqGZPath := filepath.Join(v2Dir, "request-bodies.jsonl.gz")
	origReqGZ, err := os.ReadFile(reqGZPath)
	if err != nil {
		t.Fatal(err)
	}
	flipped := append([]byte(nil), origReqGZ...)
	flipped[len(flipped)-1] ^= 0xff
	if err := os.WriteFile(reqGZPath, flipped, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.PreparedRequest(reqIDs[0]); !IsEvidenceCode(err, "request_body_changed") {
		t.Fatalf("tampered request-bodies.jsonl.gz after scan got %v, want request_body_changed", err)
	}
	if err := os.WriteFile(reqGZPath, append(origReqGZ, byte('x')), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.PreparedRequest(reqIDs[0]); !IsEvidenceCode(err, "request_body_changed") {
		t.Fatalf("resized request-bodies.jsonl.gz after scan got %v, want request_body_changed", err)
	}
	// Fresh load must reject tampered request-bodies.jsonl.gz with original_evidence_hash_mismatch.
	if _, err := LoadTrialEvidence(v2Dir, LoadOptions{}); !IsEvidenceCode(err, "original_evidence_hash_mismatch") {
		t.Fatalf("LoadTrialEvidence tampered gz got %v, want original_evidence_hash_mismatch", err)
	}
}

func TestUncompressedLegacyV2CompatibilityAndMixedLayoutRejection(t *testing.T) {
	tmp := t.TempDir()
	v2Dir := generateRealV2Run(t, tmp, "legacy-plain-v2", false)

	// Decompress all .jsonl.gz back to plain .jsonl and rebuild manifest.json to simulate pre-compression layout-2.
	entries, err := os.ReadDir(v2Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if !strings.HasSuffix(ent.Name(), ".jsonl.gz") {
			continue
		}
		plainName := CanonicalLogName(ent.Name())
		rc, _, err := OpenLog(v2Dir, ent.Name())
		if err != nil {
			t.Fatalf("OpenLog(%s): %v", ent.Name(), err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(v2Dir, plainName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(v2Dir, ent.Name())); err != nil {
			t.Fatal(err)
		}
	}
	manPath := filepath.Join(v2Dir, "manifest.json")
	manDoc, err := ReadJSONObject(manPath)
	if err != nil {
		t.Fatal(err)
	}
	files, err := hashRunFiles(v2Dir)
	if err != nil {
		t.Fatal(err)
	}
	manDoc["files"] = files
	rawMan, err := canonicaljson.MarshalCompact(manDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manPath, rawMan, 0o600); err != nil {
		t.Fatal(err)
	}

	if lims, err := VerifyManifest(v2Dir); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest(plain v2) = %v, %v", lims, err)
	}
	ev, err := LoadTrialEvidence(v2Dir, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(plain v2): %v", err)
	}
	events, _, err := ev.Events()
	if err != nil || len(events) == 0 {
		t.Fatalf("Events(plain v2): len=%d err=%v", len(events), err)
	}
	logRef, err := ev.LogRef("events.jsonl")
	if err != nil || logRef["path"] != "events.jsonl" {
		t.Fatalf("LogRef(plain v2) = %v, %v", logRef, err)
	}
	if err := VerifyReference(v2Dir, logRef, ev); err != nil {
		t.Fatalf("VerifyReference(plain v2): %v", err)
	}
	reqIDs, err := ev.PreparedRequestIDs()
	if err != nil || len(reqIDs) == 0 {
		t.Fatalf("PreparedRequestIDs(plain v2) = %v, %v", reqIDs, err)
	}
	if _, err := ev.PreparedRequest(reqIDs[0]); err != nil {
		t.Fatalf("PreparedRequest(plain v2): %v", err)
	}

	// Coexistence of events.jsonl and events.jsonl.gz must be rejected with mixed_evidence_layout.
	if err := os.WriteFile(filepath.Join(v2Dir, "events.jsonl.gz"), []byte("not-allowed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ResolveLogName(v2Dir, "events.jsonl"); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("ResolveLogName mixed got %v, want mixed_evidence_layout", err)
	}
	if _, err := LoadTrialEvidence(v2Dir, LoadOptions{}); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("LoadTrialEvidence mixed got %v, want mixed_evidence_layout", err)
	}

	// HasManifestFile semantics.
	if p, ok := HasManifestFile(map[string]any{"events.jsonl.gz": map[string]any{}}, "events.jsonl"); !ok || p != "events.jsonl.gz" {
		t.Fatalf("HasManifestFile gz = %q, %v", p, ok)
	}
	if p, ok := HasManifestFile(map[string]any{"events.jsonl": map[string]any{}, "events.jsonl.gz": map[string]any{}}, "events.jsonl"); ok || p != "" {
		t.Fatalf("HasManifestFile mixed = %q, %v; want '', false", p, ok)
	}
	if p, ok := HasManifestFile(map[string]any{"inputs.json": map[string]any{}}, "inputs.json"); !ok || p != "inputs.json" {
		t.Fatalf("HasManifestFile non-jsonl = %q, %v", p, ok)
	}
}

func TestTailLogTransitionsFromPlainToGzip(t *testing.T) {
	dir := t.TempDir()
	line1 := "{\"seq\":1,\"phase\":\"formal\",\"event_type\":\"request_started\"}\n"
	line2 := "{\"seq\":2,\"phase\":\"formal\",\"event_type\":\"run_stopped\"}\n"
	plainPath := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(plainPath, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}
	recs, cur, err := TailLog(dir, "events.jsonl", Cursor{})
	if err != nil || len(recs) != 1 || cur.Seq != 1 || cur.Offset != int64(len(line1)) {
		t.Fatalf("first TailLog = %d, %+v, %v", len(recs), cur, err)
	}
	// Append second line then compress (simulating Seal()).
	if err := os.WriteFile(plainPath, []byte(line1+line2), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CompressTopLevelJSONL(dir); err != nil {
		t.Fatalf("CompressTopLevelJSONL: %v", err)
	}
	recs2, cur2, err := TailLog(dir, "events.jsonl", cur)
	if err != nil || len(recs2) != 1 || recs2[0].Seq != 2 || recs2[0].EventType != "run_stopped" || cur2.Seq != 2 {
		t.Fatalf("post-seal TailLog = %+v, %+v, %v", recs2, cur2, err)
	}
}

func dirJSONLBytes(t *testing.T, dir, suffix string) int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), suffix) {
			info, err := ent.Info()
			if err != nil {
				t.Fatal(err)
			}
			total += info.Size()
		}
	}
	return total
}
