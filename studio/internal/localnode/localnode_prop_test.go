package localnode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPropEnqueueJobRejectsSpoofedOwnerClientID(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), DefaultDBName))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	d := &Daemon{
		store:         store,
		services:      make(map[string]*managedService),
		activeClients: make(map[string]uint64),
		starting:      make(map[string]struct{}),
	}

	clientIDGen := rapid.StringMatching(`[a-zA-Z0-9_-]{1,24}`)
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		jobID := fmt.Sprintf("job-prop-%d", seq)
		sessClientID := clientIDGen.Draw(rt, "sessClientID")
		clientKind := rapid.SampledFrom([]string{ClientKindStudio, ClientKindCLI}).Draw(rt, "clientKind")

		mode := rapid.IntRange(0, 2).Draw(rt, "ownerMode")
		var ownerParam string
		switch mode {
		case 0:
			ownerParam = ""
		case 1:
			ownerParam = sessClientID
		default:
			ownerParam = clientIDGen.Filter(func(s string) bool { return s != sessClientID }).Draw(rt, "spoofedOwner")
		}

		raw, err := json.Marshal(map[string]string{
			"job_id":          jobID,
			"owner_client_id": ownerParam,
		})
		if err != nil {
			rt.Fatalf("marshal params: %v", err)
		}

		sess := &connSession{id: uint64(seq), clientID: sessClientID, clientKind: clientKind}
		res, callErr := d.dispatch(sess, "EnqueueJob", raw)

		wantAccept := ownerParam == "" || ownerParam == sessClientID
		if wantAccept {
			if callErr != nil {
				rt.Fatalf("expected accept for sess=%q owner=%q, got err: %v", sessClientID, ownerParam, callErr)
			}
			rec, ok := res.(JobRecord)
			if !ok {
				rt.Fatalf("unexpected result type %T", res)
			}
			if rec.JobID != jobID || rec.OwnerClientID != sessClientID || rec.OwnerKind != clientKind || rec.State != JobStateQueued {
				rt.Fatalf("unexpected persisted JobRecord: %+v (want job=%q owner=%q kind=%q)", rec, jobID, sessClientID, clientKind)
			}
		} else {
			if callErr == nil || !strings.Contains(callErr.Error(), "invalid enqueue job request") {
				rt.Fatalf("expected 'invalid enqueue job request' for sess=%q owner=%q, got res=%+v err=%v",
					sessClientID, ownerParam, res, callErr)
			}
		}

		jobs, listErr := store.ListJobs(context.Background())
		if listErr != nil {
			rt.Fatalf("ListJobs: %v", listErr)
		}
		var found *JobRecord
		for i := range jobs {
			if jobs[i].JobID == jobID {
				found = &jobs[i]
				break
			}
		}
		if wantAccept {
			if found == nil || found.OwnerClientID != sessClientID {
				rt.Fatalf("accepted job %q missing or wrong owner in DB: %+v", jobID, found)
			}
		} else if found != nil {
			rt.Fatalf("rejected spoofed job %q was persisted in DB: %+v", jobID, found)
		}
	})
}

func TestPropTerminalServiceNeverRevertsToIdentityUnverified(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), DefaultDBName))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	d := &Daemon{
		store:         store,
		services:      make(map[string]*managedService),
		activeClients: make(map[string]uint64),
		starting:      make(map[string]struct{}),
		ops: ProcessOps{
			ReadTicks: func(int64) (int64, error) { return 0, os.ErrPermission },
		},
	}

	allStates := []string{
		ServiceStateStarting,
		ServiceStateRunning,
		ServiceStateExited,
		ServiceStateStopped,
		"failed",
		ServiceStateIdentityUnverified,
	}
	targetStates := []string{
		ServiceStateIdentityUnverified,
		ServiceStateStopped,
		ServiceStateExited,
		ServiceStateRunning,
	}
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		ctx := context.Background()
		svcID := fmt.Sprintf("svc-prop-%d", seq)
		initState := rapid.SampledFrom(allStates).Draw(rt, "initState")
		targetState := rapid.SampledFrom(targetStates).Draw(rt, "targetState")
		pid := rapid.Int64Range(100, 99999).Draw(rt, "pid")
		ticks := rapid.Int64Range(1000, 9999999).Draw(rt, "ticks")
		matchPID := rapid.Bool().Draw(rt, "matchPID")
		matchTicks := rapid.Bool().Draw(rt, "matchTicks")

		queryPID := pid
		if !matchPID {
			queryPID = pid + 1
		}
		queryTicks := ticks
		if !matchTicks {
			queryTicks = ticks + 1
		}

		now := nowRFC3339()
		seed := ServiceRecord{
			ServiceID:     svcID,
			OwnerClientID: "client-1",
			OwnerKind:     ClientKindStudio,
			Cmd:           "/bin/true",
			Args:          []string{},
			PID:           pid,
			StartTicks:    ticks,
			Retention:     RetentionKeepOnExit,
			State:         initState,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := store.UpsertService(ctx, seed); err != nil {
			rt.Fatalf("UpsertService: %v", err)
		}

		wantTerminal := initState == ServiceStateExited || initState == ServiceStateStopped || initState == "failed"

		updated, err := store.UpdateServiceStateIfMatch(ctx, svcID, queryPID, queryTicks, targetState, nowRFC3339())
		if err != nil {
			rt.Fatalf("UpdateServiceStateIfMatch: %v", err)
		}
		gotRec, found, err := store.GetService(ctx, svcID)
		if err != nil || !found {
			rt.Fatalf("GetService(%q): found=%v err=%v", svcID, found, err)
		}

		blockedByTerminal := wantTerminal && targetState == ServiceStateIdentityUnverified
		wantUpdated := matchPID && matchTicks && !blockedByTerminal
		if updated != wantUpdated {
			rt.Fatalf("UpdateServiceStateIfMatch(init=%q target=%q matchPID=%v matchTicks=%v) updated=%v, want %v",
				initState, targetState, matchPID, matchTicks, updated, wantUpdated)
		}
		wantState := initState
		if wantUpdated {
			wantState = targetState
		}
		if gotRec.State != wantState {
			rt.Fatalf("persisted state = %q, want %q", gotRec.State, wantState)
		}

		missingID := fmt.Sprintf("svc-missing-%d", seq)
		missingSeed := seed
		missingSeed.ServiceID = missingID
		_, _ = d.executeStop(missingSeed, nil)
		d.mu.Lock()
		_, reinserted := d.services[missingID]
		d.mu.Unlock()
		if reinserted {
			rt.Fatalf("executeStop reinserted missing service %q into d.services", missingID)
		}

		if wantTerminal {
			termID := fmt.Sprintf("svc-term-stop-%d", seq)
			termSeed := seed
			termSeed.ServiceID = termID
			if err := store.UpsertService(ctx, termSeed); err != nil {
				rt.Fatalf("UpsertService(term): %v", err)
			}
			inMem := rapid.Bool().Draw(rt, "inMem")
			if inMem {
				d.mu.Lock()
				d.services[termID] = &managedService{rec: termSeed, leases: map[string]struct{}{}}
				d.mu.Unlock()
			}
			resRec, stopErr := d.executeStop(termSeed, nil)
			if stopErr != nil {
				rt.Fatalf("executeStop on terminal service %q returned error: %v", termID, stopErr)
			}
			if resRec.State != initState {
				rt.Fatalf("executeStop on terminal service %q returned state=%q, want %q", termID, resRec.State, initState)
			}
			persisted, ok, gErr := store.GetService(ctx, termID)
			if gErr != nil || !ok || persisted.State != initState {
				rt.Fatalf("DB state drifted after executeStop on terminal service: ok=%v err=%v state=%q want=%q",
					ok, gErr, persisted.State, initState)
			}
			d.mu.Lock()
			_, present := d.services[termID]
			d.mu.Unlock()
			if present {
				rt.Fatalf("executeStop left or reinserted terminal service %q in d.services (inMem=%v)", termID, inMem)
			}
		}
	})
}
