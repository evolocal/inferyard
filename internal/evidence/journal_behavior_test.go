package evidence

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/contracts/canonicaljson"
)

func TestTrialJournalObservationsPreparedRedactionAndSeal(t *testing.T) {
	tmp := t.TempDir()
	const secret = "sk-supersecret123456"
	redactor := newTestRedactor(secret)

	// Reject secret inside frozen config.
	badCfg := minimalJournalOpts(tmp, "run-bad-secret")
	badCfg.Redactor = redactor
	badCfg.Config["model"].(map[string]any)["display_name"] = "model-" + secret
	if _, err := OpenTrialJournal(badCfg); !IsEvidenceCode(err, "sensitive_frozen_input") {
		t.Fatalf("secret in config got %v, want sensitive_frozen_input", err)
	}

	opts := minimalJournalOpts(tmp, "run-redacted")
	opts.Redactor = redactor
	opts.ConfigSourceBytes = []byte("api_key = \"" + secret + "\"\n")
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	if !j.Redacted() {
		t.Fatal("expected Redacted() == true after redacting ConfigSourceBytes")
	}

	// Observations: duplicate slot & service_properties stage mismatch checks.
	if err := j.AppendObservation("environment", map[string]any{"note": "start-" + secret}); err != nil {
		t.Fatalf("env start: %v", err)
	}
	if err := j.AppendObservation("environment", map[string]any{"note": "end"}); err != nil {
		t.Fatalf("env end: %v", err)
	}
	if err := j.Observe("environment", "start", "", map[string]any{"dup": true}); !IsEvidenceCode(err, "duplicate_observation_slot") {
		t.Fatalf("duplicate slot got %v, want duplicate_observation_slot", err)
	}
	if err := j.Observe("service_properties", "pre_idle", "", map[string]any{"build_info": PrismBuild}); !IsEvidenceCode(err, "service_properties_stage_mismatch") {
		t.Fatalf("wrong service_properties stage got %v", err)
	}
	if err := j.AppendObservation("service_properties", map[string]any{"build_info": PrismBuild}); err != nil {
		t.Fatalf("service_properties: %v", err)
	}
	if ok, err := j.HasObservation("service_properties", "post_idle", ""); err != nil || !ok {
		t.Fatalf("HasObservation = %v, %v; want true, nil", ok, err)
	}

	// Prepared request checks + secret redaction + lazy logs.
	reqID := "run-redacted:formal:1"
	body := sampleRequestBody("echo " + secret)
	if err := j.AppendEvent(map[string]any{
		"event_type": "request_started", "phase": "formal", "request_id": reqID,
		"data": map[string]any{"case_id": "case-0", "plan_index": 0, "attempt": 1, "body": body},
	}); !IsEvidenceCode(err, "request_snapshot_missing") {
		t.Fatalf("unprepared start got %v, want request_snapshot_missing", err)
	}
	if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": 1, "body": body}); err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": 2, "body": body}); !IsEvidenceCode(err, "duplicate_or_misordered_prepared_request") {
		t.Fatalf("duplicate prepared got %v", err)
	}
	if err := j.AppendEvent(map[string]any{
		"event_type": "request_started", "phase": "formal", "request_id": reqID,
		"data": map[string]any{"case_id": "case-0", "plan_index": 0, "attempt": 1, "body": body},
	}); err != nil {
		t.Fatalf("request_started with redacted body: %v", err)
	}
	if err := j.AppendSafetyCheck(map[string]any{"note": secret}); err != nil {
		t.Fatalf("AppendSafetyCheck: %v", err)
	}
	if err := j.AppendExternalCPU(map[string]any{"note": "cpu-" + secret}); err != nil {
		t.Fatalf("AppendExternalCPU: %v", err)
	}
	if err := j.AppendRequestEnvironment(map[string]any{"note": "reqenv-" + secret}); err != nil {
		t.Fatalf("AppendRequestEnvironment: %v", err)
	}

	manifest, err := j.Seal(TrialSealOptions{})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if manifest["sealed"] != true || manifest["evidence_layout_version"] != LayoutVersionV2 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	if err := j.AppendEnvironment(map[string]any{"after": true}); !IsEvidenceCode(err, "sealed_run") {
		t.Fatalf("post-seal write got %v, want sealed_run", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("idempotent Close after Seal: %v", err)
	}
	if lims, err := VerifyManifest(j.Dir()); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest = %v, %v", lims, err)
	}
	entries, _ := os.ReadDir(j.Dir())
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(j.Dir(), e.Name()))
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("secret leaked into %s", e.Name())
		}
	}
}

func TestTrialJournalHashOnlyRequestStartedAndLocalAdapter(t *testing.T) {
	tmp := t.TempDir()
	opts := minimalJournalOpts(tmp, "run-local-hash")
	opts.Config["engine"].(map[string]any)["adapter"] = LocalAdapter
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer j.Close()

	// local_openai_v1 observes service_properties in pre_idle, rejecting post_idle.
	if err := j.Observe("service_properties", "post_idle", "", map[string]any{"ok": true}); !IsEvidenceCode(err, "service_properties_stage_mismatch") {
		t.Fatalf("local post_idle got %v, want service_properties_stage_mismatch", err)
	}
	if err := j.AppendObservation("service_properties", map[string]any{"ok": true}); err != nil {
		t.Fatalf("local pre_idle AppendObservation: %v", err)
	}

	reqID := "run-local-hash:formal:1"
	body := sampleRequestBody("hello hash-only")
	if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": 1, "body": body}); err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	msgHash, err := canonicaljson.Digest(body["messages"], true)
	if err != nil {
		t.Fatal(err)
	}
	// Wrong hash rejected.
	if err := j.AppendEvent(map[string]any{
		"event_type": "request_started", "phase": "formal", "request_id": reqID,
		"data": map[string]any{
			"case_id": "case-0", "plan_index": 0, "attempt": 1,
			"body": map[string]any{
				"model": "unit-model", "messages_sha256": strings.Repeat("b", 64),
				"stream": true, "generation": body["generation"],
			},
		},
	}); !IsEvidenceCode(err, "request_messages_hash_mismatch") {
		t.Fatalf("bad messages_sha256 got %v, want request_messages_hash_mismatch", err)
	}
	// Exact hash accepted.
	if err := j.AppendEvent(map[string]any{
		"event_type": "request_started", "phase": "formal", "request_id": reqID,
		"data": map[string]any{
			"case_id": "case-0", "plan_index": 0, "attempt": 1,
			"body": map[string]any{
				"model": "unit-model", "messages_sha256": msgHash,
				"stream": true, "generation": body["generation"],
			},
		},
	}); err != nil {
		t.Fatalf("valid messages_sha256 request_started: %v", err)
	}
	if _, err := j.Seal(TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
}

func TestTrialJournalLiveEventsAndConcurrency(t *testing.T) {
	t.Setenv(StderrEventsEnv, "1")
	var stderrBuf bytes.Buffer
	stderrEmitter := NewLiveEventEmitter(nil)
	stderrEmitter.SetStderr(&stderrBuf)
	stderrEmitter.Emit("run_created", map[string]any{"run_id": "r-stderr", "run_path": "/tmp/r"})
	line := stderrBuf.String()
	if !strings.HasPrefix(line, EventStderrPrefix) || !strings.HasSuffix(line, "\n") {
		t.Fatalf("unexpected stderr line: %q", line)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSuffix(line, "\n"), EventStderrPrefix)), &parsed); err != nil {
		t.Fatalf("invalid stderr JSON: %v", err)
	}
	if parsed["kind"] != "run_created" || parsed["run_id"] != "r-stderr" {
		t.Fatalf("unexpected stderr payload: %+v", parsed)
	}

	stderrBuf.Reset()
	stderrEmitter.SetWorkerMode(true)
	stderrEmitter.Emit("trial_event", map[string]any{"run_id": "r-stderr"})
	if stderrBuf.Len() != 0 {
		t.Fatalf("worker mode wrote to stderr: %q", stderrBuf.String())
	}

	var mu sync.Mutex
	counts := map[string]int{}
	emitter := NewLiveEventEmitter(func(eventType string, _ map[string]any) {
		mu.Lock()
		counts[eventType]++
		mu.Unlock()
	})
	tmp := t.TempDir()
	opts := minimalJournalOpts(tmp, "run-race")
	opts.LiveEvents = emitter
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				_ = j.AppendMemory(map[string]any{
					"phase": "formal", "request_id": nil,
					"metric_name": "system_mem_available", "value": int64(4096 + i),
					"unit": "bytes", "source": "race-test",
					"read_started_ns": int64(100 + i), "read_finished_ns": int64(110 + i),
					"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
				})
				_ = j.AppendEnvironment(map[string]any{"monotonic_ns": int64(1000 + id*100 + i), "snapshot": map[string]any{"ok": true}})
				_ = j.AppendSchedule(map[string]any{"scheduled_ns": 1, "actual_ns": 2, "late_ns": 1, "collector_work_ns": 3})
				_ = j.AppendSafetyCheck(map[string]any{"worker": id, "i": i})
			}
		}(g)
	}
	wg.Wait()

	if _, err := j.Seal(TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if lims, err := VerifyManifest(j.Dir()); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest(race) = %v, %v", lims, err)
	}
	ev, err := LoadTrialEvidence(j.Dir(), LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(race): %v", err)
	}
	mems, _, err := ev.MemorySamples()
	if err != nil || len(mems) != 60 {
		t.Fatalf("MemorySamples = %d, %v; want 60", len(mems), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["run_created"] != 1 || counts["memory_sample"] != 60 {
		t.Fatalf("live event counts = %+v, want run_created=1 memory_sample=60", counts)
	}
}

func TestTrialJournalDefaultClockSharesSingleMonotonicOrigin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	tmp := t.TempDir()
	baseOpts := minimalJournalOpts(tmp, "run-clock-base")
	baseOpts.SkipSyncForTesting = true
	j1, err := OpenTrialJournal(baseOpts)
	if err != nil {
		t.Fatalf("OpenTrialJournal(base): %v", err)
	}
	defer j1.Close()

	// Opening additional journals later with default MonotonicNS must share the
	// same process-wide monotonic origin so interleaved timestamps never move
	// backwards across journals or adapters.
	for i := 0; i < 32; i++ {
		time.Sleep(137 * time.Microsecond)
		opts := minimalJournalOpts(tmp, "run-clock-"+string(rune('a'+i%26))+string(rune('0'+i/26)))
		opts.SkipSyncForTesting = true
		j2, err := OpenTrialJournal(opts)
		if err != nil {
			t.Fatalf("OpenTrialJournal(%d): %v", i, err)
		}
		j1.mu.Lock()
		t1a := j1.monotonicNSLocked()
		j1.mu.Unlock()
		before := MonotonicNS()
		j2.mu.Lock()
		t2 := j2.monotonicNSLocked()
		j2.mu.Unlock()
		after := MonotonicNS()
		j1.mu.Lock()
		t1b := j1.monotonicNSLocked()
		j1.mu.Unlock()
		_ = j2.Close()
		if t2 <= 0 || t2 < t1a || t2 > t1b || t2 < before || t2 > after {
			t.Fatalf("iter %d: default journal clock diverged from process monotonic origin: j1=[%d, %d], mono=[%d, %d], j2=%d (delta=%dns)",
				i, t1a, t1b, before, after, t2, t2-t1a)
		}
	}
}
