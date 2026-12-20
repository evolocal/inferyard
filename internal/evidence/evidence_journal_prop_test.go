package evidence

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"

	"pgregory.net/rapid"
)

// TestPropJournalSealPreservesImmutableKeysUnderRedaction covers INF-696-evidence-04.
func TestPropJournalSealPreservesImmutableKeysUnderRedaction(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "seal-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		tokRun := "RTOK" + rapid.StringMatching(`[A-Z0-9]{4,8}`).Draw(rt, "tok_run")
		tokExp := "ETOK" + rapid.StringMatching(`[A-Z0-9]{4,8}`).Draw(rt, "tok_exp")
		tokTrial := "TTOK" + rapid.StringMatching(`[A-Z0-9]{4,8}`).Draw(rt, "tok_trial")
		userSecret := "USEC" + rapid.StringMatching(`[A-Z0-9]{6,10}`).Draw(rt, "user_sec")

		runID := "run-" + tokRun
		expID := "exp-" + tokExp
		trialID := "trial-" + tokTrial
		kind := rapid.SampledFrom([]string{"run", "check"}).Draw(rt, "kind")
		execMode := rapid.SampledFrom([]string{"single", "experiment"}).Draw(rt, "exec_mode")

		// Configure a redactor whose secrets collide with runID, experimentID, trialID,
		// manifest filenames, "measured", and the user secret (while staying disjoint from cfg/bundle fixtures).
		redactor := newTestRedactor(tokRun, tokExp, tokTrial, "inputs.json", "events.jsonl", "measured", userSecret)

		opts := minimalJournalOpts(dir, runID)
		opts.SkipSyncForTesting = true
		opts.Redactor = redactor
		opts.RunMeta["experiment_id"] = expID
		opts.RunMeta["trial_id"] = trialID
		opts.RunMeta["kind"] = kind
		opts.RunMeta["execution_mode"] = execMode
		opts.Plan["experiment"] = map[string]any{"experiment_id": expID}
		opts.Selection["trial_id"] = trialID

		j, err := OpenTrialJournal(opts)
		if err != nil {
			rt.Fatalf("OpenTrialJournal: %v", err)
		}
		rt.Cleanup(func() { _ = j.Close() })

		manifest, err := j.Seal(TrialSealOptions{
			// Extra attempting to overwrite immutable keys must be overridden by immutable post-redaction assignments.
			Extra: map[string]any{
				"origin": "forged-" + userSecret,
				"run_id": "forged-" + userSecret,
			},
			EngineObservation: map[string]any{
				"mode":             "native",
				"engine":           "local_openai_v1",
				"generation":       "/v1/chat/completions",
				"endpoints":        map[string]any{},
				"request_id_scope": "client_only",
				"native_cancel":    map[string]any{"value": nil, "missing_reason": "cancel-" + userSecret},
				"process_evidence": "pid-info-" + userSecret,
				"definition":       "local-engine-observation.v1",
				"family":           "llama-cpp",
			},
		})
		if err != nil {
			rt.Fatalf("TrialJournal.Seal failed: %v", err)
		}
		if !j.Sealed() {
			rt.Fatalf("expected j.Sealed() == true after Seal")
		}

		// Re-read manifest.json from disk and verify BOTH returned and on-disk manifests.
		diskManifest, err := ReadJSONObject(filepath.Join(j.Dir(), "manifest.json"))
		if err != nil {
			rt.Fatalf("ReadJSONObject(manifest.json): %v", err)
		}
		for label, m := range map[string]map[string]any{"returned": manifest, "disk": diskManifest} {
			if sv, ok := asInt64(m["schema_version"]); !ok || sv != SchemaVersion {
				rt.Fatalf("%s schema_version=%v want %d", label, m["schema_version"], SchemaVersion)
			}
			if lv, ok := asInt64(m["evidence_layout_version"]); !ok || lv != LayoutVersionV2 {
				rt.Fatalf("%s evidence_layout_version=%v want %d", label, m["evidence_layout_version"], LayoutVersionV2)
			}
			if m["run_id"] != runID || m["experiment_id"] != expID || m["trial_id"] != trialID ||
				m["kind"] != kind || m["execution_mode"] != execMode || m["origin"] != "measured" || m["sealed"] != true {
				rt.Fatalf("%s immutable identity keys corrupted: %+v", label, m)
			}
			files, ok := asMap(m["files"])
			if !ok {
				rt.Fatalf("%s files missing or not object", label)
			}
			if _, hasInputs := files["inputs.json"]; !hasInputs {
				rt.Fatalf("%s files missing unredacted inputs.json key: %+v", label, files)
			}
			if _, hasEvents := HasManifestFile(files, "events.jsonl"); !hasEvents {
				rt.Fatalf("%s files missing unredacted events.jsonl(.gz) key: %+v", label, files)
			}
			obs, ok := asMap(m["engine_observation"])
			if !ok {
				rt.Fatalf("%s missing engine_observation", label)
			}
			pe, _ := obs["process_evidence"].(string)
			if strings.Contains(pe, userSecret) || !strings.Contains(pe, "[REDACTED]") {
				rt.Fatalf("%s engine_observation.process_evidence not redacted: %q", label, pe)
			}
			nc, _ := asMap(obs["native_cancel"])
			mr, _ := nc["missing_reason"].(string)
			if strings.Contains(mr, userSecret) || !strings.Contains(mr, "[REDACTED]") {
				rt.Fatalf("%s native_cancel.missing_reason not redacted: %q", label, mr)
			}
		}
	})
}

// TestPropRunStatusAndIndexMalformedIsolation covers INF-CORE-36786f51-01.
func TestPropRunStatusAndIndexMalformedIsolation(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		// Part (1): RunStatus strictly matches "user_cancelled" (never "interrupted" or "cancelled"),
		// and dirty takes precedence.
		sealed := rapid.Bool().Draw(rt, "sealed")
		dirty := rapid.Bool().Draw(rt, "dirty")
		completeness := rapid.SampledFrom([]string{"complete", "incomplete", "", "other"}).Draw(rt, "completeness")
		stopReason := rapid.SampledFrom([]string{"user_cancelled", "interrupted", "cancelled", "plan_finished", "error", ""}).Draw(rt, "stop_reason")

		gotStatus := RunStatus(sealed, completeness, stopReason, dirty)
		if dirty && gotStatus != "dirty" {
			rt.Fatalf("RunStatus(dirty=true) = %q, want dirty", gotStatus)
		}
		if !dirty && stopReason == "user_cancelled" && gotStatus != "cancelled" {
			rt.Fatalf("RunStatus(!dirty, user_cancelled) = %q, want cancelled", gotStatus)
		}
		if !dirty && (stopReason == "interrupted" || stopReason == "cancelled") && gotStatus == "cancelled" {
			rt.Fatalf("legacy stopReason %q must NOT map to cancelled", stopReason)
		}

		// Part (2): Index isolates malformed runs/batches without aborting scan of K valid siblings.
		dir, err := os.MkdirTemp(base, "idx-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		kValid := rapid.IntRange(0, 4).Draw(rt, "k_valid")
		mCorrupt := rapid.IntRange(1, 4).Draw(rt, "m_corrupt")

		for i := 0; i < kValid; i++ {
			runID := fmt.Sprintf("valid-run-%d", i)
			rDir := filepath.Join(dir, runID)
			if err := os.MkdirAll(rDir, 0o755); err != nil {
				rt.Fatal(err)
			}
			inputs := fmt.Sprintf(`{"schema_version":3,"evidence_layout_version":2,"run_id":%q,"documents":{"run":{"payload":{"run_id":%q}}}}`, runID, runID)
			if err := os.WriteFile(filepath.Join(rDir, "inputs.json"), []byte(inputs), 0o600); err != nil {
				rt.Fatal(err)
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("valid_sealed_%d", i)) {
				manifest := fmt.Sprintf(`{"schema_version":3,"evidence_layout_version":2,"run_id":%q,"sealed":true,"files":{}}`, runID)
				if err := os.WriteFile(filepath.Join(rDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
					rt.Fatal(err)
				}
			}
		}

		for j := 0; j < mCorrupt; j++ {
			cDir := filepath.Join(dir, fmt.Sprintf("corrupt-%d", j))
			if err := os.MkdirAll(cDir, 0o755); err != nil {
				rt.Fatal(err)
			}
			kind := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("corrupt_kind_%d", j))
			switch kind {
			case 0: // corrupt JSON in inputs.json
				if err := os.WriteFile(filepath.Join(cDir, "inputs.json"), []byte("{not-json"), 0o600); err != nil {
					rt.Fatal(err)
				}
			case 1: // wrong schema_version in inputs.json
				if err := os.WriteFile(filepath.Join(cDir, "inputs.json"), []byte(`{"schema_version":1,"evidence_layout_version":1,"run_id":"x"}`), 0o600); err != nil {
					rt.Fatal(err)
				}
			case 2: // valid inputs.json + mismatched manifest.json
				if err := os.WriteFile(filepath.Join(cDir, "inputs.json"), []byte(`{"schema_version":3,"evidence_layout_version":2,"run_id":"r-a","documents":{"run":{"payload":{}}}}`), 0o600); err != nil {
					rt.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(cDir, "manifest.json"), []byte(`{"schema_version":3,"evidence_layout_version":2,"run_id":"r-b","sealed":true}`), 0o600); err != nil {
					rt.Fatal(err)
				}
			default: // corrupt batch.json
				if err := os.WriteFile(filepath.Join(cDir, "batch.json"), []byte("[not-an-object]"), 0o600); err != nil {
					rt.Fatal(err)
				}
			}
		}

		idx := Index(dir)
		if idx.Error != nil {
			rt.Fatalf("Index(%s) returned fatal Error=%v, want nil", dir, idx.Error)
		}
		if len(idx.Runs) != kValid {
			rt.Fatalf("Index(%s) len(Runs)=%d, want %d", dir, len(idx.Runs), kValid)
		}
		if idx.Skipped < mCorrupt {
			rt.Fatalf("Index(%s) Skipped=%d, want >= %d", dir, idx.Skipped, mCorrupt)
		}
	})
}

// TestPropUnsealedPartialTrialMissingJSONLVsSealedFailClosed covers INF-CORE-30e44917-01.
func TestPropUnsealedPartialTrialMissingJSONLVsSealedFailClosed(t *testing.T) {
	base := t.TempDir()
	optionalLogs := []string{"events.jsonl", "memory.jsonl", "request-bodies.jsonl", "external-cpu.jsonl"}

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "partial-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		sealed := rapid.Bool().Draw(rt, "sealed")
		opts := minimalJournalOpts(dir, "run-partial")
		opts.SkipSyncForTesting = true
		j, err := OpenTrialJournal(opts)
		if err != nil {
			rt.Fatalf("OpenTrialJournal: %v", err)
		}
		if sealed {
			if _, err := j.Seal(TrialSealOptions{}); err != nil {
				_ = j.Close()
				rt.Fatalf("Seal: %v", err)
			}
		} else {
			if err := j.Close(); err != nil {
				rt.Fatalf("Close: %v", err)
			}
		}

		// Randomly omit a subset of logs on disk (removing both .jsonl and .jsonl.gz).
		omitted := make(map[string]bool, len(optionalLogs))
		for _, logName := range optionalLogs {
			if rapid.Bool().Draw(rt, "omit_"+logName) {
				omitted[logName] = true
				_ = os.Remove(filepath.Join(j.Dir(), logName))
				_ = os.Remove(filepath.Join(j.Dir(), logName+".gz"))
			}
		}

		loadOpts := LoadOptions{
			AllowUnsealed: !sealed,
			Projection:    sealed, // projection skips upfront manifest file hashing so we directly exercise lazy JSONL/Scan paths
		}
		ev, err := LoadTrialEvidence(j.Dir(), loadOpts)
		if err != nil {
			rt.Fatalf("LoadTrialEvidence(sealed=%v): %v", sealed, err)
		}

		// Invariant (2): JSONL("request-bodies.jsonl") and CheckedJSONL("request-bodies.jsonl")
		// ALWAYS return prepared_requests_require_identity_query regardless of seal state.
		if _, _, err := ev.JSONL("request-bodies.jsonl"); !IsEvidenceCode(err, "prepared_requests_require_identity_query") {
			rt.Fatalf("JSONL(request-bodies.jsonl) sealed=%v got %v, want prepared_requests_require_identity_query", sealed, err)
		}
		if _, _, err := ev.CheckedJSONL("request-bodies.jsonl"); !IsEvidenceCode(err, "prepared_requests_require_identity_query") {
			rt.Fatalf("CheckedJSONL(request-bodies.jsonl) sealed=%v got %v, want prepared_requests_require_identity_query", sealed, err)
		}

		if !sealed {
			// Invariant (1): unsealed missing non-request-bodies logs return empty records and nil error.
			for _, name := range []string{"events.jsonl", "memory.jsonl", "external-cpu.jsonl"} {
				recs, _, err := ev.JSONL(name)
				if err != nil || len(recs) != 0 {
					rt.Fatalf("unsealed JSONL(%s) omitted=%v got (%d, %v), want (0, nil)", name, omitted[name], len(recs), err)
				}
				recs2, _, err2 := ev.CheckedJSONL(name)
				if err2 != nil || len(recs2) != 0 {
					rt.Fatalf("unsealed CheckedJSONL(%s) omitted=%v got (%d, %v), want (0, nil)", name, omitted[name], len(recs2), err2)
				}
			}
			// PreparedRequests.Scan succeeds with empty entries when request-bodies.jsonl is absent on unsealed trial.
			if err := ev.prepared.Scan(); err != nil {
				rt.Fatalf("unsealed PreparedRequests.Scan (omitted=%v) failed: %v", omitted["request-bodies.jsonl"], err)
			}
			if len(ev.prepared.entries) != 0 {
				rt.Fatalf("unsealed PreparedRequests.Scan expected 0 entries, got %d", len(ev.prepared.entries))
			}
		} else {
			// Invariant (3): sealed trial with missing request-bodies.jsonl fails closed with invalid_prepared_request.
			scanErr := ev.prepared.Scan()
			if omitted["request-bodies.jsonl"] {
				if !IsEvidenceCode(scanErr, "invalid_prepared_request") {
					rt.Fatalf("sealed missing request-bodies.jsonl Scan() got %v, want invalid_prepared_request", scanErr)
				}
			} else if scanErr != nil {
				rt.Fatalf("sealed present request-bodies.jsonl Scan() unexpected error: %v", scanErr)
			}
		}
	})
}

// TestPropEvidenceJSONRoundtripAndRawCacheBudgetBound covers INF-CORE-1bff4046-01.
func TestPropEvidenceJSONRoundtripAndRawCacheBudgetBound(t *testing.T) {
	base := t.TempDir()

	t.Run("ReadJSON_roundtrip_and_strict_rejections", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir, err := os.MkdirTemp(base, "rjson-*")
			if err != nil {
				rt.Fatal(err)
			}
			rt.Cleanup(func() { _ = os.RemoveAll(dir) })

			// Build arbitrary canonical JSON object and verify roundtrip via ReadJSON / ReadJSONObject.
			nKeys := rapid.IntRange(0, 6).Draw(rt, "n_keys")
			doc := make(map[string]any, nKeys)
			for i := 0; i < nKeys; i++ {
				k := fmt.Sprintf("k_%d_%s", i, rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, fmt.Sprintf("k_%d", i)))
				valKind := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("vk_%d", i))
				switch valKind {
				case 0:
					doc[k] = rapid.StringN(0, 16, -1).Draw(rt, fmt.Sprintf("vs_%d", i))
				case 1:
					doc[k] = json.Number(fmt.Sprintf("%d", rapid.Int64Range(-100000, 100000).Draw(rt, fmt.Sprintf("vi_%d", i))))
				case 2:
					doc[k] = rapid.Bool().Draw(rt, fmt.Sprintf("vb_%d", i))
				default:
					doc[k] = nil
				}
			}

			raw, err := canonicaljson.MarshalCompact(doc)
			if err != nil {
				rt.Fatalf("MarshalCompact: %v", err)
			}
			goodPath := filepath.Join(dir, "good.json")
			if err := os.WriteFile(goodPath, raw, 0o600); err != nil {
				rt.Fatal(err)
			}
			gotObj, err := ReadJSONObject(goodPath)
			if err != nil {
				rt.Fatalf("ReadJSONObject failed on valid canonical JSON: %v", err)
			}
			if !reflect.DeepEqual(gotObj, doc) {
				rt.Fatalf("ReadJSONObject roundtrip mismatch:\n  got =%#v\n  want=%#v", gotObj, doc)
			}

			// Negative cases must return EvidenceError(invalid_json_evidence).
			negKind := rapid.IntRange(0, 4).Draw(rt, "neg_kind")
			negPath := filepath.Join(dir, "neg.json")
			switch negKind {
			case 0: // duplicate JSON key
				if err := os.WriteFile(negPath, []byte(`{"dup":1,"dup":2}`), 0o600); err != nil {
					rt.Fatal(err)
				}
			case 1: // invalid UTF-8 bytes
				if err := os.WriteFile(negPath, []byte("{\"a\":\"\x80\xff\"}"), 0o600); err != nil {
					rt.Fatal(err)
				}
			case 2: // non-regular file (directory)
				if err := os.Mkdir(negPath, 0o755); err != nil {
					rt.Fatal(err)
				}
			case 3: // non-object JSON array (ReadJSON succeeds, ReadJSONObject rejects)
				if err := os.WriteFile(negPath, []byte(`[1,2,3]`), 0o600); err != nil {
					rt.Fatal(err)
				}
				if _, err := ReadJSON(negPath); err != nil {
					rt.Fatalf("ReadJSON on valid array failed: %v", err)
				}
				if _, err := ReadJSONObject(negPath); !IsEvidenceCode(err, "invalid_json_evidence") {
					rt.Fatalf("ReadJSONObject on array got %v, want invalid_json_evidence", err)
				}
				return
			default: // symlink (on Unix) or missing file (on Windows)
				if runtime.GOOS != "windows" {
					if err := os.Symlink(goodPath, negPath); err != nil {
						rt.Fatal(err)
					}
				}
			}
			if _, err := ReadJSON(negPath); !IsEvidenceCode(err, "invalid_json_evidence") {
				rt.Fatalf("negKind=%d ReadJSON got %v, want invalid_json_evidence", negKind, err)
			}
		})
	})

	t.Run("TrialReads_canCacheRaw_budget_bound", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			r := &TrialReads{
				rawCache: map[string][]byte{},
			}
			steps := rapid.IntRange(1, 12).Draw(rt, "steps")
			for i := 0; i < steps; i++ {
				name := rapid.SampledFrom([]string{
					"inputs.json",
					"events.jsonl",
					"events.jsonl.gz",
					"report.html",
					"binary.bin",
					"notes.txt",
				}).Draw(rt, fmt.Sprintf("name_%d", i))
				size := rapid.OneOf(
					rapid.Int64Range(-1024, -1),
					rapid.SampledFrom([]int64{0, 1, rawCachePerFileMaxBytes, rawCachePerFileMaxBytes + 1, rawCacheTotalMaxBytes, 64 << 20}),
					rapid.Int64Range(0, 64<<20),
				).Draw(rt, fmt.Sprintf("size_%d", i))

				got := r.canCacheRaw(name, size)
				isAllowedExt := strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.gz")
				want := isAllowedExt && size >= 0 && size <= rawCachePerFileMaxBytes && r.rawCacheBytes+size <= rawCacheTotalMaxBytes
				if got != want {
					rt.Fatalf("step %d canCacheRaw(%q, %d) with rawCacheBytes=%d = %v, want %v",
						i, name, size, r.rawCacheBytes, got, want)
				}
				// Advance cache accounting arithmetically without allocating large buffers.
				if got {
					r.rawCacheBytes += size
					if r.rawCacheBytes > rawCacheTotalMaxBytes {
						rt.Fatalf("rawCacheBytes exceeded budget: %d > %d", r.rawCacheBytes, rawCacheTotalMaxBytes)
					}
				}
			}
		})
	})
}
