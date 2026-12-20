package evidence

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func sampleRequestBody(prompt string) map[string]any {
	return map[string]any{
		"model": "unit-model", "messages": []any{map[string]any{"role": "user", "content": prompt}},
		"stream": true, "generation": map[string]any{"max_tokens": int64(16), "temperature": 0.0},
	}
}

func TestTrialJournalOpenPathSafetyAndSymlinkTraversal(t *testing.T) {
	tmp := t.TempDir()
	opts := minimalJournalOpts(tmp, "run-open-1")
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer j.Close()

	for _, name := range append([]string{"inputs.json"}, layout2CoreLogs...) {
		if _, err := os.Lstat(filepath.Join(j.Dir(), name)); err != nil {
			t.Fatalf("expected core file %s: %v", name, err)
		}
	}
	for _, absent := range []string{"external-cpu.jsonl", "request-environment.jsonl", "safety-checks.jsonl", "run.json"} {
		if _, err := os.Lstat(filepath.Join(j.Dir(), absent)); !os.IsNotExist(err) {
			t.Fatalf("unexpected file %s present", absent)
		}
	}
	if _, err := OpenTrialJournal(opts); !errors.Is(err, os.ErrExist) {
		t.Fatalf("reopening existing dir got %v, want os.ErrExist", err)
	}

	linkPath := filepath.Join(tmp, "run-symlink")
	if err := os.Symlink(filepath.Join(tmp, "target"), linkPath); err == nil {
		symOpts := minimalJournalOpts("", "run-symlink")
		symOpts.RunDir = linkPath
		if _, err := OpenTrialJournal(symOpts); !IsEvidenceCode(err, "unsafe_evidence_symlink") {
			t.Fatalf("symlink RunDir got %v", err)
		}
	}

	// Preserve symlink/.. traversal order (link -> real/nested => link/.. == real).
	realNested, anchorDir := filepath.Join(tmp, "real", "nested"), filepath.Join(tmp, "anchor")
	_ = os.MkdirAll(realNested, 0o755)
	_ = os.MkdirAll(anchorDir, 0o755)
	if err := os.Symlink(realNested, filepath.Join(anchorDir, "link")); err == nil {
		j2, err := OpenTrialJournal(minimalJournalOpts(filepath.Join(anchorDir, "link")+"/../out", "run-dotdot"))
		if err != nil {
			t.Fatalf("OpenTrialJournal(symlink/..): %v", err)
		}
		defer j2.Close()
		wantReal, _ := ResolvePath(filepath.Join(tmp, "real", "out", "run-dotdot"))
		if j2.Dir() != wantReal {
			t.Fatalf("symlink/.. resolved to %q, want %q", j2.Dir(), wantReal)
		}
	}

	if _, err := OpenTrialJournal(minimalJournalOpts(tmp, "../escape")); !IsEvidenceCode(err, "invalid_run_id") {
		t.Fatalf("invalid run_id got %v", err)
	}
	autoOpts := minimalJournalOpts(tmp, "")
	delete(autoOpts.RunMeta, "run_id")
	delete(autoOpts.Selection, "run_id")
	jAuto, err := OpenTrialJournal(autoOpts)
	if err != nil || !isValidRunID(jAuto.RunID()) {
		t.Fatalf("auto RunID = (%v, %v)", jAuto, err)
	}
	_ = jAuto.Close()
}

func TestTrialJournalRedactionSealAndConcurrency(t *testing.T) {
	tmp := t.TempDir()
	secret := "sk-live-secret-token-999"

	// Secrets inside frozen config or bundle must be rejected fail-closed.
	badOpts := minimalJournalOpts(tmp, "run-secret-cfg")
	badOpts.Redactor = &testRedactor{secrets: []string{secret}}
	badOpts.Config["note"] = "token=" + secret
	if _, err := OpenTrialJournal(badOpts); !IsEvidenceCode(err, "sensitive_frozen_input") {
		t.Fatalf("secret in frozen config got %v", err)
	}

	// Redaction preserves immutable manifest keys while redacting payload & engine_observation.
	var liveMu sync.Mutex
	var liveKinds []string
	emitter := NewLiveEventEmitter(func(eventType string, _ map[string]any) {
		liveMu.Lock()
		liveKinds = append(liveKinds, eventType)
		liveMu.Unlock()
	})
	opts := minimalJournalOpts(tmp, "run-redacted")
	opts.Redactor = &testRedactor{secrets: []string{secret}}
	opts.LiveEvents = emitter
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}

	if err := j.Observe("environment", "start", "", map[string]any{"note": "val=" + secret}); err != nil {
		t.Fatal(err)
	}
	if err := j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": PrismBuild}); err != nil {
		t.Fatal(err)
	}
	if err := j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": PrismBuild}); !IsEvidenceCode(err, "duplicate_observation_slot") {
		t.Fatalf("duplicate slot got %v", err)
	}
	body := sampleRequestBody("hello " + secret)
	if err := j.PrepareRequest(map[string]any{"request_id": "req-1", "phase": "formal", "ordinal": 1, "body": body}); err != nil {
		t.Fatal(err)
	}
	msgDigest, _ := MessagesSHA256([]any{map[string]any{"role": "user", "content": "hello [REDACTED]"}})
	if err := j.AppendEvent(map[string]any{
		"event_type": "request_started", "phase": "formal", "request_id": "req-1",
		"data": map[string]any{"case_id": "case-0", "plan_index": 0, "attempt": 1, "body": map[string]any{"model": "unit-model", "messages_sha256": msgDigest, "stream": true, "generation": map[string]any{"max_tokens": 16}}},
	}); err != nil {
		t.Fatalf("hash-only request_started: %v", err)
	}

	// Concurrent appends under -race.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				_ = j.AppendMemory(map[string]any{
					"phase": "formal", "request_id": "req-1", "metric_name": "system_mem_available", "value": int64(1024 + id*100 + i),
					"unit": "bytes", "source": "race", "read_started_ns": int64(10), "read_finished_ns": int64(20),
					"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
				})
				_ = j.AppendEnvironment(map[string]any{"worker": id, "i": i})
				_ = j.AppendExternalCPU(map[string]any{"worker": id, "i": i})
			}
		}(g)
	}
	wg.Wait()

	manifest, err := j.Seal(TrialSealOptions{
		Extra: map[string]any{"experiment_id": "hijacked"},
		EngineObservation: map[string]any{
			"mode": "native", "engine": LocalAdapter, "generation": "/v1/chat/completions", "endpoints": map[string]any{},
			"request_id_scope": "client_only", "native_cancel": map[string]any{"value": nil, "missing_reason": "unsupported"},
			"process_evidence": "pid " + secret, "definition": LocalObservationDefinition, "family": "llama-cpp",
		},
	})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if manifest["experiment_id"] != "exp-unit" {
		t.Fatalf("immutable experiment_id modified: %v", manifest["experiment_id"])
	}
	if mapAt(manifest, "engine_observation")["process_evidence"] != "pid [REDACTED]" {
		t.Fatalf("engine_observation not redacted: %v", manifest["engine_observation"])
	}
	if err := j.AppendEnvironment(map[string]any{"after": true}); !IsEvidenceCode(err, "sealed_run") {
		t.Fatalf("append after seal got %v", err)
	}
	liveMu.Lock()
	if len(liveKinds) < 42 {
		t.Fatalf("expected live events emitted, got %d", len(liveKinds))
	}
	liveMu.Unlock()

	// Inactive & worker-mode LiveEventEmitter must be zero-alloc.
	t.Setenv(StderrEventsEnv, "")
	inactive := NewLiveEventEmitter(nil)
	payload := map[string]any{"run_id": "r1"}
	if allocs := testing.AllocsPerRun(50, func() { inactive.Emit("trial_event", payload) }); allocs != 0 {
		t.Fatalf("inactive Emit allocated %v allocs/op", allocs)
	}
	t.Setenv(StderrEventsEnv, "1")
	worker := NewLiveEventEmitter(nil)
	worker.SetWorkerMode(true)
	if allocs := testing.AllocsPerRun(50, func() { worker.Emit("trial_event", payload) }); allocs != 0 {
		t.Fatalf("worker-mode Emit allocated %v allocs/op", allocs)
	}

	// Local adapter requires pre_idle for service_properties.
	locOpts := minimalJournalOpts(tmp, "run-local-stage")
	locOpts.Config["engine"] = map[string]any{"adapter": LocalAdapter}
	jl, err := OpenTrialJournal(locOpts)
	if err != nil {
		t.Fatal(err)
	}
	defer jl.Close()
	if err := jl.Observe("service_properties", "post_idle", "", map[string]any{"ok": true}); !IsEvidenceCode(err, "service_properties_stage_mismatch") {
		t.Fatalf("local post_idle got %v", err)
	}
	if err := jl.Observe("service_properties", "pre_idle", "", map[string]any{"ok": true}); err != nil {
		t.Fatalf("local pre_idle: %v", err)
	}
}

func TestSealCompressionAndTailLogRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	opts := minimalJournalOpts(tmp, "run-compress")
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 50; i++ {
		_ = j.AppendMemory(map[string]any{
			"phase": "formal", "request_id": nil, "metric_name": "system_mem_available", "value": int64(4096 + i),
			"unit": "bytes", "source": "compress-test", "read_started_ns": int64(i * 10), "read_finished_ns": int64(i*10 + 5),
			"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
		})
		_ = j.AppendEnvironment(map[string]any{"seq": i, "note": strings.Repeat("compressible-payload-", 4)})
		_ = j.AppendSchedule(map[string]any{"seq": i})
		_ = j.AppendRequestEnvironment(map[string]any{"seq": i})
		_ = j.AppendSafetyCheck(map[string]any{"ok": true, "seq": i})
	}
	// Tail plain memory.jsonl before sealing.
	_ = j.Flush(true)
	recs1, cur1, err := TailLog(j.Dir(), "memory.jsonl", Cursor{})
	if err != nil || len(recs1) != 50 || cur1.Seq != 50 {
		t.Fatalf("TailLog plain = (%d, %+v, %v)", len(recs1), cur1, err)
	}
	// Append 1 more, seal (compresses to .jsonl.gz), then continue tailing with same cursor.
	_ = j.AppendMemory(map[string]any{
		"phase": "formal", "request_id": nil, "metric_name": "system_mem_available", "value": int64(9999),
		"unit": "bytes", "source": "compress-test", "read_started_ns": int64(600), "read_finished_ns": int64(605),
		"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
	})
	manifest, err := j.Seal(TrialSealOptions{})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if lims, err := VerifyManifest(j.Dir()); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest = (%v, %v)", lims, err)
	}
	recs2, cur2, err := TailLog(j.Dir(), "memory.jsonl", cur1)
	if err != nil || len(recs2) != 1 || cur2.Seq != 51 {
		t.Fatalf("TailLog after gzip = (%d, %+v, %v)", len(recs2), cur2, err)
	}
	if _, _, err := TailLog(j.Dir(), "memory.jsonl", Cursor{Offset: cur2.Offset + 100, Seq: cur2.Seq}); !errors.Is(err, ErrTruncated) {
		t.Fatalf("oversized cursor got %v, want ErrTruncated", err)
	}

	// Verify gzip files exist, plain files removed, and compression ratio is meaningful.
	files := mapAt(manifest, "files")
	for _, base := range []string{"events.jsonl.gz", "memory.jsonl.gz", "observations.jsonl.gz", "environment.jsonl.gz", "schedule.jsonl.gz", "request-environment.jsonl.gz", "safety-checks.jsonl.gz", "request-bodies.jsonl.gz"} {
		if files[base] == nil {
			t.Fatalf("missing manifest entry %s", base)
		}
		if _, err := os.Lstat(filepath.Join(j.Dir(), strings.TrimSuffix(base, ".gz"))); !os.IsNotExist(err) {
			t.Fatalf("plain %s still exists after Seal", base)
		}
	}
	gzPath := filepath.Join(j.Dir(), "environment.jsonl.gz")
	gzInfo, _ := os.Stat(gzPath)
	f, _ := os.Open(gzPath)
	gzr, _ := gzip.NewReader(f)
	plainBytes, _ := io.ReadAll(gzr)
	_ = gzr.Close()
	_ = f.Close()
	if gzInfo.Size()*2 >= int64(len(plainBytes)) {
		t.Fatalf("expected >2x compression ratio, gz=%d plain=%d", gzInfo.Size(), len(plainBytes))
	}

	// Mixed .jsonl + .jsonl.gz in same directory must be rejected.
	_ = os.WriteFile(filepath.Join(j.Dir(), "events.jsonl"), []byte(fmt.Sprintf("{}\n")), 0o600)
	if _, err := LoadTrialEvidence(j.Dir(), LoadOptions{}); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("mixed plain+gz got %v", err)
	}
}
