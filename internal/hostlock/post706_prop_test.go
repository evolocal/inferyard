package hostlock

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func caseMutateKey(rt *rapid.T, key string) string {
	b := []byte(key)
	var letters []int
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			letters = append(letters, i)
		}
	}
	idx := rapid.SampledFrom(letters).Draw(rt, "upper_idx_"+key)
	b[idx] -= 'a' - 'A'
	return string(b)
}

func TestPropB845_29_ProbeAndAcquireConcurrency(t *testing.T) {
	baseDir := t.TempDir()
	var iter atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		n := iter.Add(1)
		dir := filepath.Join(baseDir, fmt.Sprintf("c-%d", n))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		lockPath := filepath.Join(dir, LockFileName)
		statePath := filepath.Join(dir, StateFileName)

		initLk, err := Acquire(lockPath, statePath)
		if err != nil {
			rt.Fatalf("init Acquire: %v", err)
		}
		if err := initLk.Release(); err != nil {
			rt.Fatalf("init Release: %v", err)
		}

		probers := rapid.IntRange(4, 8).Draw(rt, "probers")
		attempts := rapid.IntRange(12, 24).Draw(rt, "attempts")

		var roWG sync.WaitGroup
		var falseProbeHeld atomic.Int32
		for range probers {
			roWG.Add(1)
			go func() {
				defer roWG.Done()
				for range 15 {
					held, err := ProbeLock(lockPath)
					if err != nil || held {
						falseProbeHeld.Add(1)
					}
					if adm := CheckAdmission(lockPath, statePath); !adm.Allowed {
						falseProbeHeld.Add(1)
					}
				}
			}()
		}
		roWG.Wait()
		if c := falseProbeHeld.Load(); c != 0 {
			rt.Fatalf("concurrent read-only probes reported false contention %d times", c)
		}

		stop := make(chan struct{})
		var probeWG sync.WaitGroup
		for i := range probers {
			probeWG.Add(1)
			go func(id int) {
				defer probeWG.Done()
				for {
					select {
					case <-stop:
						return
					default:
						if id%2 == 0 {
							_, _ = ProbeLock(lockPath)
						} else {
							_ = CheckAdmission(lockPath, statePath)
						}
					}
				}
			}(i)
		}

		var falseLockHeld int
		for range attempts {
			lk, err := Acquire(lockPath, statePath)
			if err != nil {
				if IsCode(err, ErrCodeLockHeld) {
					falseLockHeld++
					continue
				}
				close(stop)
				probeWG.Wait()
				rt.Fatalf("unexpected Acquire error: %v", err)
			}
			if err := lk.Release(); err != nil {
				close(stop)
				probeWG.Wait()
				rt.Fatalf("Release: %v", err)
			}
		}
		close(stop)
		probeWG.Wait()
		if falseLockHeld > 0 {
			rt.Fatalf("read-only probes caused %d/%d Acquire calls to fail with host_lock_held", falseLockHeld, attempts)
		}

		acquirers := rapid.IntRange(3, 6).Draw(rt, "acquirers")
		var active, violations, wins atomic.Int32
		var acqWG sync.WaitGroup
		errCh := make(chan error, acquirers*5)
		for g := range acquirers {
			acqWG.Add(1)
			go func(id int) {
				defer acqWG.Done()
				for range 4 {
					lk, err := Acquire(lockPath, statePath)
					if err != nil {
						if !IsCode(err, ErrCodeLockHeld) {
							errCh <- fmt.Errorf("acquirer %d err: %v", id, err)
						}
						continue
					}
					if active.Add(1) != 1 {
						violations.Add(1)
					}
					wins.Add(1)
					active.Add(-1)
					if err := lk.Release(); err != nil {
						errCh <- fmt.Errorf("acquirer %d release: %v", id, err)
					}
				}
			}(g)
		}
		acqWG.Wait()
		close(errCh)
		for err := range errCh {
			rt.Fatal(err)
		}
		if violations.Load() > 0 {
			rt.Fatalf("mutual exclusion violated %d times", violations.Load())
		}
		if wins.Load() == 0 {
			rt.Fatalf("expected at least one successful Acquire")
		}
	})
}

func TestPropB845_29_ParseStateStrictSchema(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dirty := rapid.Bool().Draw(rt, "dirty")
		withLocal := rapid.Bool().Draw(rt, "with_local")
		pid := rapid.Int64Range(1, 1<<30).Draw(rt, "pid")
		ticks := rapid.Int64Range(1, 1<<40).Draw(rt, "ticks")
		scope := rapid.StringMatching(`[0-9a-f]{64}`).Draw(rt, "scope")
		runID := rapid.StringMatching(`run-[a-z0-9]{4,10}`).Draw(rt, "run_id")
		tok := rapid.StringMatching(`[0-9a-f]{32}`).Draw(rt, "tok")
		reqID := rapid.StringMatching(`req-[a-z0-9]{4,10}`).Draw(rt, "req_id")

		st := State{SchemaVersion: SchemaVersion, Dirty: dirty}
		if dirty {
			st.DirtyToken, st.RunID, st.Kind = tok, runID, "run"
			st.Endpoint, st.RequestID = "http://127.0.0.1:8080", reqID
			st.ServerPID, st.ProcessStartTicks = pid, ticks
		}
		if withLocal {
			wc := rapid.IntRange(0, 3).Draw(rt, "worker_count")
			workers := make([]WorkerProcess, wc)
			for i := range wc {
				workers[i] = WorkerProcess{
					PID:        rapid.Int64Range(1, 1<<30).Draw(rt, fmt.Sprintf("wp_%d", i)),
					StartTicks: rapid.Int64Range(1, 1<<40).Draw(rt, fmt.Sprintf("wt_%d", i)),
				}
			}
			st.LocalService = &LocalService{
				Definition:  LocalServiceDefinition,
				ScopeSHA256: scope,
				Service:     ServiceProcess{PID: pid, StartTicks: ticks, Workers: workers},
			}
		}

		raw, err := st.MarshalCanonical()
		if err != nil {
			rt.Fatalf("MarshalCanonical: %v", err)
		}
		parsed, err := ParseState(raw)
		if err != nil {
			rt.Fatalf("ParseState(valid): %v", err)
		}
		if !reflect.DeepEqual(*parsed, st) {
			rt.Fatalf("ParseState round-trip mismatch: got=%+v want=%+v", *parsed, st)
		}

		extraKey := "extra_" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "extra_key")
		withUnknown := fmt.Sprintf(`{"schema_version":1,"dirty":false,%q:"bad"}`, extraKey)
		if _, err := ParseState([]byte(withUnknown)); !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("ParseState(unknown key %q) = %v, want invalid_host_state", extraKey, err)
		}

		badVerKey := caseMutateKey(rt, "schema_version")
		caseBad1 := fmt.Sprintf(`{%q:1,"dirty":false}`, badVerKey)
		if _, err := ParseState([]byte(caseBad1)); !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("ParseState(case key %q) = %v, want invalid_host_state", badVerKey, err)
		}

		badLocalKey := caseMutateKey(rt, "local_service")
		caseBad2 := fmt.Sprintf(`{"schema_version":1,"dirty":false,%q:{"definition":"%s","scope_sha256":"%s","service":{"pid":%d,"start_ticks":%d,"workers":[]}}}`,
			badLocalKey, LocalServiceDefinition, scope, pid, ticks)
		if _, err := ParseState([]byte(caseBad2)); !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("ParseState(case local_service %q) = %v, want invalid_host_state", badLocalKey, err)
		}

		badPIDKey := caseMutateKey(rt, "pid")
		caseBad3 := fmt.Sprintf(`{"schema_version":1,"dirty":false,"local_service":{"definition":"%s","scope_sha256":"%s","service":{%q:%d,"start_ticks":%d,"workers":[]}}}`,
			LocalServiceDefinition, scope, badPIDKey, pid, ticks)
		if _, err := ParseState([]byte(caseBad3)); !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("ParseState(case pid %q) = %v, want invalid_host_state", badPIDKey, err)
		}

		floatPID := fmt.Sprintf(`{"schema_version":1,"dirty":true,"dirty_token":%q,"run_id":%q,"kind":"run","endpoint":"http://127.0.0.1:8080","request_id":%q,"server_pid":%d.0,"process_start_ticks":%d}`,
			tok, runID, reqID, pid, ticks)
		if _, err := ParseState([]byte(floatPID)); !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("ParseState(float server_pid) = %v, want invalid_host_state", err)
		}

		strPID := fmt.Sprintf(`{"schema_version":1,"dirty":true,"dirty_token":%q,"run_id":%q,"kind":"run","endpoint":"http://127.0.0.1:8080","request_id":%q,"server_pid":%q,"process_start_ticks":%d}`,
			tok, runID, reqID, strconv.FormatInt(pid, 10), ticks)
		if _, err := ParseState([]byte(strPID)); !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("ParseState(string server_pid) = %v, want invalid_host_state", err)
		}

		floatLocalPID := fmt.Sprintf(`{"schema_version":1,"dirty":false,"local_service":{"definition":"%s","scope_sha256":"%s","service":{"pid":%d.0,"start_ticks":%d,"workers":[]}}}`,
			LocalServiceDefinition, scope, pid, ticks)
		if _, err := ParseState([]byte(floatLocalPID)); !IsCode(err, ErrCodeInvalidHostState) {
			rt.Fatalf("ParseState(float local_service.pid) = %v, want invalid_host_state", err)
		}
	})
}

func TestPropG33_DefaultPathsHonorLockDirEnv(t *testing.T) {
	const envKey = "INFERYARD_HOST_LOCK_DIR"
	t.Setenv(envKey, "")
	platformDir, err := ResolveDefaultDir()
	if err != nil {
		t.Fatalf("ResolveDefaultDir(default): %v", err)
	}
	baseDir := t.TempDir()
	wsChars := []string{" ", "\t", "\n"}

	rapid.Check(t, func(rt *rapid.T) {
		segCount := rapid.IntRange(1, 4).Draw(rt, "seg_count")
		parts := make([]string, segCount)
		for i := range segCount {
			parts[i] = rapid.StringMatching(`[a-z0-9_-]{1,10}`).Draw(rt, fmt.Sprintf("seg_%d", i))
		}
		sep := string(filepath.Separator)
		rawDir := baseDir
		for _, p := range parts {
			if rapid.Bool().Draw(rt, "dup_sep_"+p) {
				rawDir += sep + sep + "." + sep + p
			} else {
				rawDir += sep + p
			}
		}
		if rapid.Bool().Draw(rt, "trail_sep") {
			rawDir += sep
		}
		lead := strings.Repeat(rapid.SampledFrom(wsChars).Draw(rt, "lead_ws"), rapid.IntRange(0, 3).Draw(rt, "lead_n"))
		trail := strings.Repeat(rapid.SampledFrom(wsChars).Draw(rt, "trail_ws"), rapid.IntRange(0, 3).Draw(rt, "trail_n"))

		if err := os.Setenv(envKey, lead+rawDir+trail); err != nil {
			rt.Fatalf("Setenv: %v", err)
		}
		wantDir := filepath.Clean(rawDir)
		gotDir, err := ResolveDefaultDir()
		if err != nil || gotDir != wantDir {
			rt.Fatalf("ResolveDefaultDir() = (%q, %v), want %q", gotDir, err, wantDir)
		}
		gotLock, err := ResolveDefaultLockPath()
		wantLock := filepath.Join(wantDir, LockFileName)
		if err != nil || gotLock != wantLock {
			rt.Fatalf("ResolveDefaultLockPath() = (%q, %v), want %q", gotLock, err, wantLock)
		}
		gotState, err := ResolveDefaultStatePath()
		wantState := filepath.Join(wantDir, StateFileName)
		if err != nil || gotState != wantState {
			rt.Fatalf("ResolveDefaultStatePath() = (%q, %v), want %q", gotState, err, wantState)
		}
		if DefaultDir() != wantDir || DefaultLockPath() != wantLock || DefaultStatePath() != wantState {
			rt.Fatalf("Default* wrappers disagree with ResolveDefault*")
		}

		blank := strings.Repeat(rapid.SampledFrom(wsChars).Draw(rt, "blank_ws"), rapid.IntRange(0, 5).Draw(rt, "blank_n"))
		if err := os.Setenv(envKey, blank); err != nil {
			rt.Fatalf("Setenv(blank): %v", err)
		}
		fallback, err := ResolveDefaultDir()
		if err != nil || fallback != platformDir {
			rt.Fatalf("ResolveDefaultDir(blank=%q) = (%q, %v), want %q", blank, fallback, err, platformDir)
		}
	})
}
