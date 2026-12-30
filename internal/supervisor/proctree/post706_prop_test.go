package proctree

import (
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"syscall"
	"testing"

	"pgregory.net/rapid"
)

type fakeCustomSignal struct {
	name string
}

func (f fakeCustomSignal) String() string { return f.name }
func (fakeCustomSignal) Signal()          {}

func TestPropProctreeFreshOpsAndSignalGroupBounds(t *testing.T) {
	badPGIDGen := rapid.OneOf(
		rapid.Int64Range(math.MinInt64, 0),
		rapid.SampledFrom([]int64{0, -1, math.MinInt32, math.MaxInt32 + 1, 1 << 32, math.MaxInt64}),
		rapid.Int64Range(math.MaxInt32+1, math.MaxInt64),
	)
	sigGen := rapid.SampledFrom([]os.Signal{os.Kill, syscall.SIGTERM, syscall.SIGINT})

	ops := FreshOps()
	if ops.Table == nil {
		t.Fatal("FreshOps().Table is nil, want TableFresh")
	}
	if reflect.ValueOf(ops.Table).Pointer() != reflect.ValueOf(TableFresh).Pointer() {
		t.Fatal("FreshOps().Table does not point to TableFresh")
	}
	if rows, err := ops.table(); err != nil || len(rows) == 0 {
		t.Fatalf("FreshOps().table() = (len=%d, err=%v), want non-empty rows and nil error", len(rows), err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		pgid := badPGIDGen.Draw(rt, "badPGID")
		sig := sigGen.Draw(rt, "sig")
		if err := SignalGroup(pgid, sig); !errors.Is(err, os.ErrInvalid) {
			rt.Fatalf("SignalGroup(%d, %v) = %v, want os.ErrInvalid", pgid, sig, err)
		}

		validPGID := rapid.Int64Range(1, math.MaxInt32).Draw(rt, "validPGID")
		sigName := rapid.StringMatching(`[a-z]{3,10}`).Draw(rt, "sigName")
		if err := SignalGroup(validPGID, fakeCustomSignal{name: sigName}); !errors.Is(err, os.ErrInvalid) {
			rt.Fatalf("SignalGroup(%d, customSignal) = %v, want os.ErrInvalid", validPGID, err)
		}
	})
}

func TestPropProctreeIsBlockedEnvCredentialValues(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		benignKey := rapid.SampledFrom([]string{
			"APP_SETTING", "CUSTOM_OPT", "INFER_MODE", "WORK_CFG", "USER_PREF", "RUNTIME_FLAG",
		}).Draw(rt, "benignKey") + "_" + rapid.StringMatching(`[A-Z]{2,5}`).Draw(rt, "keySuffix")

		kind := rapid.SampledFrom([]string{
			"tskey", "sb_publishable", "sb_secret", "aws_akia", "jwt", "bearer", "sk", "hf", "ghp", "gh_pat",
		}).Draw(rt, "credKind")
		tail := rapid.StringMatching(`[A-Za-z0-9]{10,20}`).Draw(rt, "tail")

		var secretVal string
		switch kind {
		case "tskey":
			secretVal = "tskey-auth-" + tail
		case "sb_publishable":
			secretVal = "sb_publishable_" + tail
		case "sb_secret":
			secretVal = "sb_secret_" + tail
		case "aws_akia":
			secretVal = "AKIA" + rapid.StringMatching(`[A-Z0-9]{16}`).Draw(rt, "awsTail")
		case "jwt":
			s1 := rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "jwt1")
			s2 := rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "jwt2")
			s3 := rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "jwt3")
			secretVal = "eyJ" + s1 + ".eyJ" + s2 + "." + s3
		case "bearer":
			secretVal = "Bearer " + tail
		case "sk":
			secretVal = "sk-" + tail
		case "hf":
			secretVal = "hf_" + tail
		case "ghp":
			secretVal = "ghp_" + tail
		case "gh_pat":
			secretVal = "github_pat_" + tail
		}

		if !IsBlockedEnv(benignKey, secretVal) {
			rt.Fatalf("IsBlockedEnv(%q, %q [%s]) = false, want true", benignKey, secretVal, kind)
		}

		safeVal := rapid.SampledFrom([]string{
			"normal-value-" + tail,
			"eyJhbGciOiJIUzI1NiJ9",
			"/opt/models/qwen-4b.gguf",
			"4096",
		}).Draw(rt, "safeVal")
		if IsBlockedEnv(benignKey, safeVal) {
			rt.Fatalf("IsBlockedEnv(%q, %q) = true, want false", benignKey, safeVal)
		}
	})
}

func TestPropProctreeDiscoverWorkersPostBFSPIDReuse(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rootPID := rapid.Int64Range(100, 500).Draw(rt, "rootPID")
		rootTicks := rapid.Int64Range(1000, 5000).Draw(rt, "rootTicks")
		pgid := rootPID
		root := Identity{PID: rootPID, StartTicks: rootTicks}

		nWorkers := rapid.IntRange(1, 6).Draw(rt, "nWorkers")
		rows := make([]Row, 0, nWorkers+1)
		rows = append(rows, Row{PID: rootPID, Parent: 1, Group: pgid})
		ticksByPID := map[int64]int64{rootPID: rootTicks}
		parentByPID := map[int64]int64{rootPID: 1}
		groupByPID := map[int64]int64{rootPID: pgid}

		workerPIDs := make([]int64, 0, nWorkers)
		for i := 0; i < nWorkers; i++ {
			pid := rootPID + int64(i+1)
			sameGroup := rapid.Bool().Draw(rt, fmt.Sprintf("sameGrp_%d", i))
			grp := pgid
			if !sameGroup {
				grp = pid
			}
			ticks := rootTicks + rapid.Int64Range(1, 500).Draw(rt, fmt.Sprintf("ticks_%d", i))
			rows = append(rows, Row{PID: pid, Parent: rootPID, Group: grp})
			ticksByPID[pid] = ticks
			parentByPID[pid] = rootPID
			groupByPID[pid] = grp
			workerPIDs = append(workerPIDs, pid)
		}

		targetPID := rapid.SampledFrom(workerPIDs).Draw(rt, "targetPID")
		mutationKind := rapid.SampledFrom([]string{"reused", "perm_err", "exited"}).Draw(rt, "mutationKind")
		tickDelta := rapid.Int64Range(1, 9999).Draw(rt, "tickDelta")
		shuffledRows := rapid.Permutation(rows).Draw(rt, "shuffledRows")

		targetCalls := 0
		ops := Ops{
			Table: func() ([]Row, error) { return shuffledRows, nil },
			ReadTicks: func(pid int64) (int64, error) {
				if pid == targetPID {
					targetCalls++
					if targetCalls >= 3 {
						switch mutationKind {
						case "reused":
							return ticksByPID[pid] + tickDelta, nil
						case "perm_err":
							return 0, os.ErrPermission
						case "exited":
							return 0, os.ErrNotExist
						}
					}
				}
				if v, ok := ticksByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadParent: func(pid int64) (int64, error) {
				if v, ok := parentByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(pid int64) (int64, error) {
				if v, ok := groupByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
		}

		workers, err := ops.DiscoverWorkers(root, pgid, nil, false)
		switch mutationKind {
		case "reused":
			if !errors.Is(err, os.ErrInvalid) {
				rt.Fatalf("post-BFS PID reuse on %d (calls=%d): got workers=%+v err=%v, want os.ErrInvalid", targetPID, targetCalls, workers, err)
			}
		case "perm_err":
			if !errors.Is(err, os.ErrPermission) {
				rt.Fatalf("post-BFS permission error on %d (calls=%d): got err=%v, want os.ErrPermission", targetPID, targetCalls, err)
			}
		case "exited":
			if err != nil {
				rt.Fatalf("post-BFS exited worker on %d (calls=%d): got err=%v, want nil", targetPID, targetCalls, err)
			}
		}
	})
}
