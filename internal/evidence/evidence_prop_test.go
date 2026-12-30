package evidence

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/hostlock"
	"pgregory.net/rapid"
)

func TestPropCompatDirtyStateFailsClosedOnFutureSchemaVersion(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		futureVer := rapid.Int64Range(hostlock.SchemaVersion+1, 1_000_000).Draw(rt, "future_schema_version")
		dirty := rapid.Bool().Draw(rt, "dirty")
		includeOptional := rapid.Bool().Draw(rt, "include_optional")

		var raw string
		if includeOptional {
			raw = fmt.Sprintf(
				`{"schema_version":%d,"dirty":%t,"run_id":"r1","kind":"run","dirty_token":"0123456789abcdef0123456789abcdef","server_pid":123,"process_start_ticks":456}`,
				futureVer, dirty,
			)
		} else {
			raw = fmt.Sprintf(`{"schema_version":%d,"dirty":%t}`, futureVer, dirty)
		}

		dir, err := os.MkdirTemp(base, "dirty-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })
		path := filepath.Join(dir, "host-state.json")
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			rt.Fatal(err)
		}
		if st, err := ReadDirtyState(path); err == nil || st != nil {
			rt.Fatalf("ReadDirtyState(%s) = (%+v, %v), want (nil, error)", raw, st, err)
		}

		badPID := rapid.SampledFrom([]int64{-5, 0, 100}).Draw(rt, "local_pid")
		badTicks := rapid.SampledFrom([]int64{-5, 0, 200}).Draw(rt, "local_ticks")
		if badPID <= 0 || badTicks <= 0 {
			localRaw := fmt.Sprintf(
				`{"schema_version":1,"dirty":true,"run_id":"r1","kind":"run","local_service":{"service":{"pid":%d,"start_ticks":%d,"workers":[]}}}`,
				badPID, badTicks,
			)
			if err := os.WriteFile(path, []byte(localRaw), 0o600); err != nil {
				rt.Fatal(err)
			}
			if st2, err2 := ReadDirtyState(path); err2 == nil || st2 != nil {
				rt.Fatalf("ReadDirtyState accepted non-positive local_service (%d,%d): (%+v, %v)", badPID, badTicks, st2, err2)
			}
		}

		wPID := rapid.SampledFrom([]int64{-5, 0, 300}).Draw(rt, "worker_pid")
		wTicks := rapid.SampledFrom([]int64{-5, 0, 400}).Draw(rt, "worker_ticks")
		if wPID <= 0 || wTicks <= 0 {
			workerRaw := fmt.Sprintf(
				`{"schema_version":1,"dirty":true,"run_id":"r1","kind":"run","local_service":{"service":{"pid":100,"start_ticks":200,"workers":[{"pid":%d,"start_ticks":%d}]}}}`,
				wPID, wTicks,
			)
			if err := os.WriteFile(path, []byte(workerRaw), 0o600); err != nil {
				rt.Fatal(err)
			}
			if st3, err3 := ReadDirtyState(path); err3 == nil || st3 != nil {
				rt.Fatalf("ReadDirtyState accepted non-positive local worker (%d,%d): (%+v, %v)", wPID, wTicks, st3, err3)
			}
		}
	})
}

func TestPropRunStatusDirtyPrecedesCancelledPartialComplete(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sealed := rapid.Bool().Draw(rt, "sealed")
		dirty := rapid.Bool().Draw(rt, "dirty")
		completeness := rapid.OneOf(
			rapid.SampledFrom([]string{"complete", "incomplete", ""}),
			rapid.StringMatching(`[a-z_]{1,12}`),
		).Draw(rt, "completeness")
		stopReason := rapid.OneOf(
			rapid.SampledFrom([]string{"user_cancelled", "plan_finished", "error", "interrupted", "cancelled", ""}),
			rapid.StringMatching(`[a-z_]{1,16}`),
		).Draw(rt, "stop_reason")

		got := RunStatus(sealed, completeness, stopReason, dirty)
		var want string
		switch {
		case dirty:
			want = "dirty"
		case stopReason == "user_cancelled":
			want = "cancelled"
		case !sealed || completeness != "complete":
			want = "partial"
		default:
			want = "complete"
		}
		if got != want {
			rt.Fatalf("RunStatus(sealed=%v, completeness=%q, stopReason=%q, dirty=%v) = %q, want %q",
				sealed, completeness, stopReason, dirty, got, want)
		}
	})
}

func TestPropEventLedgerRejectsDuplicateLabUsageAllowsCumulativeUsage(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nUsage := rapid.IntRange(0, 5).Draw(rt, "n_usage")
		nLabUsage := rapid.IntRange(0, 4).Draw(rt, "n_lab_usage")
		nOther := rapid.IntRange(0, 4).Draw(rt, "n_other")

		stream := make([]string, 0, nUsage+nLabUsage+nOther)
		for i := 0; i < nUsage; i++ {
			stream = append(stream, "usage")
		}
		for i := 0; i < nLabUsage; i++ {
			stream = append(stream, "lab_usage")
		}
		for i := 0; i < nOther; i++ {
			stream = append(stream, rapid.SampledFrom([]string{"content", "engine_timings"}).Draw(rt, fmt.Sprintf("other_%d", i)))
		}
		stream = rapid.Permutation(stream).Draw(rt, "perm_stream")

		startEv := map[string]any{
			"data": map[string]any{
				"body": map[string]any{"stream": true},
			},
		}
		p := &requestProtocolState{}
		if err := applyActiveResponseEvent("arrival_capture", 100, startEv, map[string]any{"streaming": true}, p); err != nil {
			rt.Fatalf("arrival_capture: %v", err)
		}
		if err := applyActiveResponseEvent("http_response", 101, startEv, map[string]any{"status_code": int64(200)}, p); err != nil {
			rt.Fatalf("http_response: %v", err)
		}

		var mono int64 = 102
		var lastUsage map[string]any
		labCount := 0
		var dupErr error
		for i, kind := range stream {
			mono++
			var data map[string]any
			switch kind {
			case "usage":
				data = map[string]any{
					"completion_tokens": int64(i + 1),
					"prompt_tokens":     int64(10),
					"source":            "endpoint.usage",
					"scope":             "completion_tokens",
				}
			case "lab_usage":
				labCount++
				data = map[string]any{
					"prompt_tokens":     int64(10),
					"completion_tokens": int64(i + 1),
				}
			case "content":
				data = map[string]any{"text": fmt.Sprintf("tok-%d ", i)}
			case "engine_timings":
				data = map[string]any{"prompt_n": int64(10), "predicted_n": int64(i + 1)}
			}
			err := applyActiveResponseEvent(kind, mono, startEv, data, p)
			if kind == "lab_usage" && labCount >= 2 {
				if !IsEvidenceCode(err, "duplicate_lab_usage") {
					rt.Fatalf("event #%d (%dth lab_usage) got err=%v, want duplicate_lab_usage", i, labCount, err)
				}
				dupErr = err
				break
			}
			if err != nil {
				rt.Fatalf("event #%d (%s) unexpected error: %v", i, kind, err)
			}
			if kind == "usage" {
				lastUsage = data
			}
		}

		if nLabUsage >= 2 {
			if !IsEvidenceCode(dupErr, "duplicate_lab_usage") {
				rt.Fatalf("expected duplicate_lab_usage for %d lab_usage events, got %v", nLabUsage, dupErr)
			}
		} else {
			if dupErr != nil {
				rt.Fatalf("unexpected error with %d lab_usage events: %v", nLabUsage, dupErr)
			}
			if !reflect.DeepEqual(p.usage, lastUsage) {
				rt.Fatalf("cumulative usage did not retain last usage event:\n  got =%+v\n  want=%+v", p.usage, lastUsage)
			}
			if (nLabUsage == 1) != (p.labUsage != nil) {
				rt.Fatalf("labUsage presence=%v want %v", p.labUsage != nil, nLabUsage == 1)
			}
		}
	})
}

func TestPropManifestInputsIdentityCrossCheckRejectsMismatch(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "idcheck-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		runID := "run-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "run_id")
		expID := "exp-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "exp_id")
		trialID := "trial-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "trial_id")
		inKind := rapid.SampledFrom([]string{"", "run", "check"}).Draw(rt, "in_kind")
		inExec := rapid.SampledFrom([]string{"", "single", "experiment"}).Draw(rt, "in_exec")

		opts := minimalJournalOpts(dir, runID)
		opts.SkipSyncForTesting = true
		opts.RunMeta["experiment_id"] = expID
		opts.RunMeta["trial_id"] = trialID
		if inKind == "" {
			delete(opts.RunMeta, "kind")
		} else {
			opts.RunMeta["kind"] = inKind
		}
		if inExec == "" {
			delete(opts.RunMeta, "execution_mode")
		} else {
			opts.RunMeta["execution_mode"] = inExec
		}
		opts.Plan["experiment"] = map[string]any{"experiment_id": expID}
		opts.Selection["trial_id"] = trialID

		j, err := OpenTrialJournal(opts)
		if err != nil {
			rt.Fatalf("OpenTrialJournal: %v", err)
		}
		manifest, err := j.Seal(TrialSealOptions{})
		_ = j.Close()
		if err != nil {
			rt.Fatalf("Seal: %v", err)
		}

		expected := map[string]string{
			"run_id":         runID,
			"experiment_id":  expID,
			"trial_id":       trialID,
			"kind":           inKind,
			"execution_mode": inExec,
		}
		if expected["kind"] == "" {
			expected["kind"] = "run"
		}
		if expected["execution_mode"] == "" {
			expected["execution_mode"] = "experiment"
		}

		omitIdentityGroup := rapid.Bool().Draw(rt, "omit_identity_group")
		expectMismatch := false
		expectInvalidSchema := false

		if omitIdentityGroup {
			for _, k := range []string{"experiment_id", "trial_id", "kind", "execution_mode", "origin"} {
				delete(manifest, k)
			}
			actRun := rapid.IntRange(0, 2).Draw(rt, "act_run_omit")
			switch actRun {
			case 1:
				manifest["run_id"] = runID + "-mutated"
				expectMismatch = true
			case 2:
				manifest["run_id"] = int64(42)
				expectInvalidSchema = true
			}
		} else {
			for _, key := range []string{"run_id", "experiment_id", "trial_id", "kind", "execution_mode"} {
				action := rapid.IntRange(0, 2).Draw(rt, "act_"+key)
				switch action {
				case 0:
					manifest[key] = expected[key]
				case 1:
					switch key {
					case "kind":
						if expected[key] == "run" {
							manifest[key] = "check"
						} else {
							manifest[key] = "run"
						}
					case "execution_mode":
						if expected[key] == "single" {
							manifest[key] = "experiment"
						} else {
							manifest[key] = "single"
						}
					default:
						manifest[key] = expected[key] + "-mutated"
					}
					expectMismatch = true
				case 2:
					if rapid.Bool().Draw(rt, "nil_"+key) {
						manifest[key] = nil
					} else {
						manifest[key] = int64(42)
					}
					expectInvalidSchema = true
				}
			}
		}

		rawMan, err := canonicaljson.MarshalCompact(manifest)
		if err != nil {
			rt.Fatalf("MarshalCompact(manifest): %v", err)
		}
		if err := os.WriteFile(filepath.Join(j.Dir(), "manifest.json"), rawMan, 0o600); err != nil {
			rt.Fatal(err)
		}

		_, loadErr := LoadTrialEvidence(j.Dir(), LoadOptions{Projection: true})
		switch {
		case expectInvalidSchema:
			if loadErr == nil || (!IsEvidenceCode(loadErr, "invalid_manifest") && !IsEvidenceCode(loadErr, "manifest_identity_mismatch")) {
				rt.Fatalf("LoadTrialEvidence invalid type got %v, want invalid_manifest or manifest_identity_mismatch", loadErr)
			}
		case expectMismatch:
			if !IsEvidenceCode(loadErr, "manifest_identity_mismatch") {
				rt.Fatalf("LoadTrialEvidence mismatch got %v, want manifest_identity_mismatch (manifest=%+v, expected=%+v)", loadErr, manifest, expected)
			}
		default:
			if loadErr != nil {
				rt.Fatalf("LoadTrialEvidence valid match unexpected error: %v (manifest=%+v, expected=%+v)", loadErr, manifest, expected)
			}
		}
	})
}

func TestPropSharedMonotonicClockOrderingAndBaseFloor(t *testing.T) {
	base := t.TempDir()
	j1, err := OpenTrialJournal(minimalJournalOpts(base, "mono-j1"))
	if err != nil {
		t.Fatalf("OpenTrialJournal j1: %v", err)
	}
	t.Cleanup(func() { _ = j1.Close() })

	if defaultMonoBaseNS < 1_000_000_000 {
		t.Fatalf("defaultMonoBaseNS = %d, want >= 1_000_000_000", defaultMonoBaseNS)
	}
	if want := max(defaultMonoOrigin.UnixNano(), int64(1_000_000_000)); defaultMonoBaseNS != want {
		t.Fatalf("defaultMonoBaseNS = %d, want %d", defaultMonoBaseNS, want)
	}

	iter := 0
	rapid.Check(t, func(rt *rapid.T) {
		iter++
		time.Sleep(time.Duration(rapid.IntRange(50, 200).Draw(rt, "delay_us")) * time.Microsecond)
		j2, err := OpenTrialJournal(minimalJournalOpts(base, fmt.Sprintf("mono-j2-%d", iter)))
		if err != nil {
			rt.Fatalf("OpenTrialJournal j2: %v", err)
		}
		defer func() { _ = j2.Close() }()

		steps := rapid.IntRange(3, 30).Draw(rt, "steps")
		var prev int64
		for i := 0; i < steps; i++ {
			src := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("src_%d", i))
			var cur int64
			switch src {
			case 0:
				cur = MonotonicNS()
			case 1:
				j1.mu.Lock()
				cur = j1.monotonicNSLocked()
				j1.mu.Unlock()
			default:
				j2.mu.Lock()
				cur = j2.monotonicNSLocked()
				j2.mu.Unlock()
			}
			if cur < 1_000_000_000 {
				rt.Fatalf("step %d src %d returned %d < 1_000_000_000", i, src, cur)
			}
			if i > 0 && cur < prev {
				rt.Fatalf("monotonic regression at step %d (src=%d): prev=%d cur=%d", i, src, prev, cur)
			}
			prev = cur
		}
	})
}
