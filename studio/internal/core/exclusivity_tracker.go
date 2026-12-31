package core

import (
	"cmp"
	"context"
	"os"
	"slices"
	"time"

	"inferyard/internal/supervisor/proctree"
)

const exclusivityConfirmProbes = 2

func (tr *runExclusivityTracker) poll(ctx context.Context, t *runEntry) {
	if tr == nil || tr.port <= 0 {
		return
	}
	if tr.initDone != nil {
		select {
		case <-tr.initDone:
		default:
			return
		}
	}
	tr.mu.Lock()
	if tr.stopped || tr.probing || tr.status == ExclusivityExternal || (!tr.lastProbe.IsZero() && time.Since(tr.lastProbe) < exclusivityPollInterval) {
		tr.mu.Unlock()
		return
	}
	tr.probing = true
	probeCtx := cmp.Or[context.Context](tr.pollCtx, ctx)
	tr.wg.Add(1)
	tr.mu.Unlock()
	go func() {
		defer tr.wg.Done()
		defer func() { tr.mu.Lock(); tr.probing = false; tr.mu.Unlock() }()
		tr.probeNow(probeCtx, t)
	}()
}

func (tr *runExclusivityTracker) probeNow(ctx context.Context, t *runEntry) {
	res := ProbePortExternalConnections(ctx, tr.port, tr.excludePIDs)
	if ctx != nil && ctx.Err() != nil && res.Status == ExclusivityUnknown {
		return
	}
	nowAt := time.Now()
	tr.mu.Lock()
	if tr.stopped {
		tr.mu.Unlock()
		return
	}
	next := res.Status
	if next == ExclusivityExternal && tr.status != ExclusivityExternal {
		tr.extStreak++
		if tr.extStreak < exclusivityConfirmProbes {
			next = ExclusivityExclusive
		}
	} else if next != ExclusivityExternal {
		tr.extStreak = 0
	}
	tr.status = pickStr(tr.status == "", next, mergeExclusivityStatus(tr.status, next))
	if next == ExclusivityExternal && tr.evidence == nil {
		selfPID, exc := cmp.Or(res.SelfPID, os.Getpid()), slices.Clone(res.ExcludePIDs)
		if len(exc) == 0 {
			exc = proctree.UniquePositivePIDs(append([]int{selfPID}, tr.excludePIDs...))
			slices.Sort(exc)
		}
		tr.evidence = &ExclusivityEvidence{
			DetectedAt: cmp.Or(res.DetectedAt, nowAt.UTC().Format(time.RFC3339Nano)), Source: "probe",
			Port: cmp.Or(res.Port, tr.port), SelfPID: selfPID, ExcludePIDs: exc,
			Clients: slices.Clone(res.Clients), Connections: slices.Clone(res.Connections),
		}
	}
	tr.lastProbe = nowAt
	status := tr.status
	tr.mu.Unlock()
	tr.service.withLock(func() { t.Task.Exclusivity = status })
}

func (tr *runExclusivityTracker) finish(t *runEntry) {
	if tr == nil {
		return
	}
	if tr.initDone != nil {
		<-tr.initDone
	}
	tr.mu.Lock()
	tr.stopped = true
	pollCancel := tr.pollCancel
	tr.mu.Unlock()
	if pollCancel != nil {
		pollCancel()
	}
	tr.wg.Wait()
	tr.mu.Lock()
	status, ev := tr.status, clone(tr.evidence)
	tr.mu.Unlock()
	status = pickStr(validExclusivityStatus(status), status, ExclusivityUnknown)
	var ids []string
	tr.service.withLock(func() {
		t.Task.Exclusivity, ids = status, []string{str(t.Task.RunId)}
	})
	for _, id := range ids {
		if id != "" {
			tr.service.recordRunExclusivityWithEvidence(id, status, ev)
		}
	}
}
