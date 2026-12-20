package hostlock

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// TestPropHostLockConcurrentOpsNoRace covers the concurrent -race aspect of INF-696-hostlock-01.
func TestPropHostLockConcurrentOpsNoRace(t *testing.T) {
	base := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(base, "hl-race-*")
		if err != nil {
			rt.Fatal(err)
		}
		rt.Cleanup(func() { _ = os.RemoveAll(dir) })

		lk, err := Acquire(filepath.Join(dir, LockFileName), filepath.Join(dir, StateFileName))
		if err != nil {
			rt.Fatalf("Acquire: %v", err)
		}
		rt.Cleanup(func() { _ = lk.Release() })

		workers := rapid.IntRange(2, 5).Draw(rt, "workers")
		opsPerWorker := rapid.IntRange(2, 6).Draw(rt, "ops_per_worker")
		releaseStep := rapid.IntRange(0, opsPerWorker-1).Draw(rt, "release_step")
		ops := make([][]int, workers)
		for w := 0; w < workers; w++ {
			ops[w] = rapid.SliceOfN(rapid.IntRange(0, 4), opsPerWorker, opsPerWorker).Draw(rt, fmt.Sprintf("ops_%d", w))
		}

		dead := func(int64, int64) (bool, error) { return false, nil }
		svc := ServiceProcess{PID: 4001, StartTicks: 5001, Workers: []WorkerProcess{}}
		var releaseOnce sync.Once
		var wg sync.WaitGroup
		errCh := make(chan error, workers*opsPerWorker)

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(id int, seq []int) {
				defer wg.Done()
				for step, op := range seq {
					switch op {
					case 0:
						_ = lk.State()
					case 1:
						if _, err := lk.MarkDirty("run-conc", "http://127.0.0.1:8080", 4001, 5001, "req-c", "run"); err != nil && !IsCode(err, ErrCodeLockNotHeld) {
							errCh <- fmt.Errorf("MarkDirty: %w", err)
						}
					case 2:
						if err := lk.MarkClean(); err != nil && !IsCode(err, ErrCodeLockNotHeld) {
							errCh <- fmt.Errorf("MarkClean: %w", err)
						}
					case 3:
						if err := lk.AdmitLocalService(testScopeSHA, svc); err != nil && !IsCode(err, ErrCodeLockNotHeld) {
							errCh <- fmt.Errorf("AdmitLocalService: %w", err)
						}
					case 4:
						if err := lk.VerifyManualRecovery("00000000000000000000000000000000", "note", 9001, 9002, dead); err != nil &&
							!IsCode(err, ErrCodeLockNotHeld) && !IsCode(err, ErrCodeInvalidRecovery) {
							errCh <- fmt.Errorf("VerifyManualRecovery: %w", err)
						}
					}
					if id == 0 && step == releaseStep {
						releaseOnce.Do(func() {
							if rErr := lk.Release(); rErr != nil {
								errCh <- fmt.Errorf("Release: %w", rErr)
							}
						})
					}
				}
			}(w, ops[w])
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			rt.Fatalf("concurrent Lock op failed: %v", err)
		}

		// After Release, lock must reject all further mutations with ErrCodeLockNotHeld.
		if err := lk.MarkClean(); !IsCode(err, ErrCodeLockNotHeld) {
			rt.Fatalf("MarkClean after Release = %v, want host_lock_not_held", err)
		}
	})
}

// TestPropDirtyStateSchemaAndRecoveryValidation covers INF-SUI2-533b55cf-08
// (hostlock dirty-state schema validation, checkRecoveryConfirmation, isValidNewEndpoint, and VerifyManualRecovery).
func TestPropDirtyStateSchemaAndRecoveryValidation(t *testing.T) {
	base := t.TempDir()

	t.Run("ParseState_rejects_nonpositive_pid_ticks_and_bad_schema_version", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			schemaVer := rapid.SampledFrom([]int64{-1, 0, 1, 2, 99, 1_000_000}).Draw(rt, "schema_version")
			pid := rapid.SampledFrom([]int64{-10, -1, 0, 1, 4242}).Draw(rt, "server_pid")
			ticks := rapid.SampledFrom([]int64{-10, -1, 0, 1, 98765}).Draw(rt, "process_start_ticks")
			withLocal := rapid.Bool().Draw(rt, "with_local")
			locPID := rapid.SampledFrom([]int64{-1, 0, 5001}).Draw(rt, "loc_pid")
			locTicks := rapid.SampledFrom([]int64{-1, 0, 6001}).Draw(rt, "loc_ticks")

			localPart := ""
			if withLocal {
				localPart = fmt.Sprintf(`,"local_service":{"definition":%q,"scope_sha256":%q,"service":{"pid":%d,"start_ticks":%d,"workers":[]}}`,
					LocalServiceDefinition, testScopeSHA, locPID, locTicks)
			}
			raw := fmt.Sprintf(
				`{"schema_version":%d,"dirty":true,"dirty_token":"0123456789abcdef0123456789abcdef","run_id":"r1","kind":"run","endpoint":"http://127.0.0.1:8080","server_pid":%d,"process_start_ticks":%d,"request_id":"req-1"%s}`,
				schemaVer, pid, ticks, localPart,
			)

			st, err := ParseState([]byte(raw))
			wantValid := schemaVer == SchemaVersion && pid > 0 && ticks > 0 && (!withLocal || (locPID > 0 && locTicks > 0))
			if wantValid {
				if err != nil || st == nil || !st.Dirty || st.ServerPID != pid || st.ProcessStartTicks != ticks {
					rt.Fatalf("ParseState valid payload failed: st=%+v err=%v raw=%s", st, err, raw)
				}
			} else {
				if err == nil || !IsCode(err, ErrCodeInvalidHostState) {
					rt.Fatalf("ParseState invalid payload got (%+v, %v), want invalid_host_state for raw=%s", st, err, raw)
				}
			}
		})
	})

	t.Run("checkRecoveryConfirmation_isValidNewEndpoint_and_VerifyManualRecovery", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			oldPID := rapid.Int64Range(1, 50000).Draw(rt, "old_pid")
			oldTicks := rapid.Int64Range(1, 500000).Draw(rt, "old_ticks")
			oldDirty := rapid.Bool().Draw(rt, "old_dirty")
			realTok := "abcdef0123456789abcdef0123456789"
			old := State{
				SchemaVersion:     SchemaVersion,
				Dirty:             oldDirty,
				DirtyToken:        realTok,
				RunID:             "run-1",
				Kind:              "run",
				Endpoint:          "http://127.0.0.1:8080",
				ServerPID:         oldPID,
				ProcessStartTicks: oldTicks,
				RequestID:         "req-1",
			}

			tokChoice := rapid.SampledFrom([]string{"", "wrong-token", realTok}).Draw(rt, "token")
			noteChoice := rapid.SampledFrom([]string{"", "   ", "\t\n", "restarted server"}).Draw(rt, "note")
			nilAlive := rapid.Bool().Draw(rt, "nil_alive")
			var isAlive func(int64, int64) (bool, error)
			if !nilAlive {
				isAlive = func(int64, int64) (bool, error) { return false, nil }
			}

			confErr := checkRecoveryConfirmation(old, tokChoice, noteChoice, isAlive)
			wantConfOK := oldDirty && tokChoice != "" && tokChoice == realTok && strings.TrimSpace(noteChoice) != "" && !nilAlive
			if wantConfOK {
				if confErr != nil {
					rt.Fatalf("checkRecoveryConfirmation failed on valid confirmation: %v", confErr)
				}
			} else {
				if !IsCode(confErr, ErrCodeInvalidRecovery) {
					rt.Fatalf("checkRecoveryConfirmation = %v, want invalid_recovery_confirmation (dirty=%v tok=%q note=%q nilAlive=%v)",
						confErr, oldDirty, tokChoice, noteChoice, nilAlive)
				}
			}

			// Candidate replacement endpoint identity checks.
			newPID := rapid.SampledFrom([]int64{-5, 0, oldPID, oldPID + 1}).Draw(rt, "new_pid")
			newTicks := rapid.SampledFrom([]int64{-5, 0, oldTicks, oldTicks + 1}).Draw(rt, "new_ticks")
			gotNewOK := isValidNewEndpoint(old, newPID, newTicks)
			wantNewOK := newPID > 0 && newTicks > 0 && (newPID != oldPID || newTicks != oldTicks)
			if gotNewOK != wantNewOK {
				rt.Fatalf("isValidNewEndpoint(old=(%d,%d), new=(%d,%d)) = %v, want %v",
					oldPID, oldTicks, newPID, newTicks, gotNewOK, wantNewOK)
			}

			// End-to-end VerifyManualRecovery on a real Lock instance.
			if oldDirty {
				dir, err := os.MkdirTemp(base, "rec-*")
				if err != nil {
					rt.Fatal(err)
				}
				rt.Cleanup(func() { _ = os.RemoveAll(dir) })
				lk, err := Acquire(filepath.Join(dir, LockFileName), filepath.Join(dir, StateFileName))
				if err != nil {
					rt.Fatalf("Acquire: %v", err)
				}
				rt.Cleanup(func() { _ = lk.Release() })

				liveTok, err := lk.MarkDirty("run-rec", "http://127.0.0.1:8080", oldPID, oldTicks, "req-rec", "run")
				if err != nil {
					rt.Fatalf("MarkDirty: %v", err)
				}
				passTok := tokChoice
				if tokChoice == realTok {
					passTok = liveTok
				}
				oldStillAlive := rapid.Bool().Draw(rt, "old_still_alive")
				var liveChecker func(int64, int64) (bool, error)
				if !nilAlive {
					liveChecker = func(p, tk int64) (bool, error) {
						return oldStillAlive && p == oldPID && tk == oldTicks, nil
					}
				}
				recErr := lk.VerifyManualRecovery(passTok, noteChoice, newPID, newTicks, liveChecker)
				switch {
				case !wantConfOK:
					if !IsCode(recErr, ErrCodeInvalidRecovery) {
						rt.Fatalf("VerifyManualRecovery bad confirmation = %v, want invalid_recovery_confirmation", recErr)
					}
				case oldStillAlive:
					if !IsCode(recErr, ErrCodeOldServiceAlive) {
						rt.Fatalf("VerifyManualRecovery old alive = %v, want old_service_still_alive", recErr)
					}
				case !wantNewOK:
					if !IsCode(recErr, ErrCodeRecoveryNeedsNewProc) {
						rt.Fatalf("VerifyManualRecovery reused/invalid new proc = %v, want recovery_requires_new_process", recErr)
					}
				default:
					if recErr != nil {
						rt.Fatalf("VerifyManualRecovery valid case failed: %v", recErr)
					}
				}
			}
		})
	})
}
