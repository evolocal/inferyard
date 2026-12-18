package platforms

import (
	"context"
	"time"
)

func (s *liveSampler) recordError(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	if s.loopErr == nil {
		s.loopErr = err
	}
	s.mu.Unlock()
}

func (s *liveSampler) waitInterval(ctx context.Context, dur time.Duration) bool {
	if dur <= 0 {
		select {
		case <-s.stopCh:
			return false
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}
	timer := time.NewTimer(dur)
	defer timer.Stop()
	select {
	case <-s.stopCh:
		return false
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *liveSampler) runLoop(ctx context.Context) {
	defer func() {
		s.cleanupResources()
		s.mu.Lock()
		s.alive = false
		s.mu.Unlock()
		close(s.doneCh)
	}()

	intervalNS := s.intervalMS * int64(time.Millisecond)
	if s.mode == SamplerModeResourceOff || s.mode == SamplerModeBoundaryOnly {
		for s.waitInterval(ctx, time.Duration(intervalNS)) {
		}
		return
	}

	dueNS := s.clock()
	envDueNS := dueNS
	for {
		select {
		case <-s.stopCh:
			return
		case <-ctx.Done():
			return
		default:
		}
		actualNS := s.clock()
		resourceDue := s.mode == SamplerModeMemory || actualNS >= dueNS
		var sched map[string]any
		if resourceDue {
			lateNS := actualNS - dueNS
			if lateNS < 0 {
				lateNS = 0
			}
			sched = map[string]any{
				"scheduled_ns": dueNS,
				"actual_ns":    actualNS,
				"late_ns":      lateNS,
			}
			if err := s.runPeriodicTick(ctx); err != nil {
				s.recordError(err)
				return
			}
		}
		if actualNS >= envDueNS {
			if err := s.emitPeriodicEnvironment(ctx); err != nil {
				s.recordError(err)
				return
			}
			if s.mode == SamplerModeMemory {
				envDueNS = actualNS + int64(time.Second)
			} else {
				envDueNS = advanceScheduleNS(envDueNS, int64(time.Second), s.clock())
			}
		}
		if s.sink != nil {
			if err := s.sink.FlushDue(); err != nil {
				s.recordError(err)
				return
			}
		}
		if resourceDue {
			workNS := s.clock() - actualNS
			if workNS < 0 {
				workNS = 0
			}
			sched["collector_work_ns"] = workNS
			if err := s.emitLog("schedule.jsonl", sched); err != nil {
				s.recordError(err)
				return
			}
			dueNS = advanceScheduleNS(dueNS, intervalNS, s.clock())
		}
		nextNS := dueNS
		if s.mode != SamplerModeMemory && envDueNS < nextNS {
			nextNS = envDueNS
		}
		if !s.waitInterval(ctx, time.Duration(nextNS-s.clock())) {
			return
		}
	}
}

func (s *liveSampler) snapshotState() (string, string, []BoundWorker, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase, s.requestID, append([]BoundWorker(nil), s.workers...), s.envConsts
}

func (s *liveSampler) runPeriodicTick(ctx context.Context) error {
	s.periodicMu.Lock()
	phase, reqID, workers, _ := s.snapshotState()
	var rows []map[string]any
	switch {
	case s.mode == SamplerModeMemory:
		rows = SampleMemory(s.serverPID, s.startTicks, phase, reqID, s.procRoot, workers, s.clock)
	case s.mode == SamplerModeEnvironmentOnly:
		if err := s.emitExternalCPU(phase, reqID); err != nil {
			s.periodicMu.Unlock()
			return err
		}
	case s.collectorID == "windows-resource.v1":
		rows = s.collectWindowsMemory(phase, reqID, workers)
	default:
		if err := s.emitExternalCPU(phase, reqID); err != nil {
			s.periodicMu.Unlock()
			return err
		}
		rows = append(rows, SampleMemory(s.serverPID, s.startTicks, phase, reqID, s.procRoot, workers, s.clock)...)
		rows = append(rows, s.collectCounters(phase, reqID, "periodic")...)
	}
	var gpuRows []map[string]any
	if s.usesGPUMemory() && s.gpuPoller != nil {
		gpuRows = s.gpuPoller.Collect(ctx, s.serverPID, s.startTicks, workers, phase, reqID)
	}
	s.periodicMu.Unlock()

	var sensorRows []map[string]any
	if s.usesResourceCounters() && s.sensors != nil {
		sensorRows = s.collectAnchoredSensors(phase, reqID)
	}
	for _, row := range rows {
		if err := s.emitSample(row, false); err != nil {
			return err
		}
	}
	for _, row := range gpuRows {
		if err := s.emitSample(row, true); err != nil {
			return err
		}
	}
	for _, row := range sensorRows {
		if err := s.emitSample(row, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *liveSampler) collectAnchoredSensors(phase, reqID string) []map[string]any {
	batchStart := s.clock()
	rows := s.sensors.Collect(phase, strOrNilSampler(reqID))
	batchEnd := s.clock()
	if batchEnd < batchStart {
		batchEnd = batchStart
	}
	if len(rows) == 0 {
		return nil
	}
	wall0, _ := strictInt(rows[0]["read_started_ns"])
	span := batchEnd - batchStart
	for _, row := range rows {
		origS, _ := strictInt(row["read_started_ns"])
		origE, _ := strictInt(row["read_finished_ns"])
		relS := origS - wall0
		if relS < 0 {
			relS = 0
		}
		if relS > span {
			relS = span
		}
		relE := origE - wall0
		if relE < relS {
			relE = relS
		}
		if relE > span {
			relE = span
		}
		row["read_started_ns"] = batchStart + relS
		row["read_finished_ns"] = batchStart + relE
	}
	return rows
}

func (s *liveSampler) emitPeriodicEnvironment(ctx context.Context) error {
	phase, _, _, consts := s.snapshotState()
	envRaw, err := s.envFn(ctx, consts)
	if err != nil || envRaw == nil {
		envRaw = map[string]any{}
	}
	monoNS := s.clock()
	s.mu.Lock()
	if s.counts.environment > 0 && monoNS <= s.lastEnvNS {
		monoNS = s.lastEnvNS + 1
	}
	s.lastEnvNS = monoNS
	s.mu.Unlock()
	return s.emitLog("environment.jsonl", map[string]any{
		"monotonic_ns": monoNS,
		"phase":        phase,
		"snapshot":     PeriodicEnvironment(envRaw),
	})
}

func (s *liveSampler) emitSample(row map[string]any, isGPU bool) error {
	if s.sink != nil {
		if err := s.sink.RecordSample(row); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.counts.samples++
	if isGPU {
		s.counts.gpuSamples++
	}
	s.mu.Unlock()
	return nil
}

func (s *liveSampler) emitLog(name string, row map[string]any) error {
	if s.sink != nil {
		if err := s.sink.RecordObservationLog(name, row); err != nil {
			return err
		}
	}
	s.mu.Lock()
	switch name {
	case "environment.jsonl":
		s.counts.environment++
	case "schedule.jsonl":
		s.counts.schedule++
	case "external-cpu.jsonl":
		s.counts.externalCPU++
	case "request-environment.jsonl":
		s.counts.boundary++
	}
	s.mu.Unlock()
	return nil
}

func (s *liveSampler) emitExternalCPU(phase, reqID string) error {
	s.externalCPUMu.Lock()
	defer s.externalCPUMu.Unlock()
	row := CaptureExternalCPU(
		s.serverPID, s.startTicks, s.bootID, s.tickRate, phase, reqID, s.clock, s.procRoot,
	)
	return s.emitLog("external-cpu.jsonl", row)
}

// OnBoundary handles request/cycle boundary events matching boundary_observer.py and environment_observer.py.
func (s *liveSampler) OnBoundary(stage string, requestID string, extra map[string]any) {
	s.mu.Lock()
	if requestID != "" && (stage == "before_request" || stage == "before_send" || stage == "request_start") {
		s.requestID = requestID
	}
	phase := s.phase
	reqID := requestID
	if reqID == "" {
		reqID = s.requestID
	}
	if extra != nil {
		if p, ok := extra["phase"].(string); ok && p != "" {
			phase = p
		}
	}
	s.mu.Unlock()

	if s.mode == SamplerModeMemory || s.mode == SamplerModeResourceOff || s.collectorID == "windows-resource.v1" {
		return
	}

	s.boundaryMu.Lock()
	defer s.boundaryMu.Unlock()

	ctx := context.Background()
	switch stage {
	case "before_request", "before_send":
		s.observeBoundary(ctx, phase, reqID, "before_send")
	case "after_terminal":
		s.observeBoundary(ctx, phase, reqID, "after_terminal")
	case "idle_cycle_rss":
		if s.usesResourceCounters() {
			s.emitIdleCycleRSS(reqID)
		}
	case "request_start", "request_end", "idle":
		if stage == "idle" && extra != nil && (extra["idle_cycle_rss"] == true || extra["cycle_rss"] == true) && s.usesResourceCounters() {
			s.emitIdleCycleRSS(reqID)
		}
		if s.mode == SamplerModeBoundaryOnly {
			if stage == "request_end" {
				s.observeBoundary(ctx, phase, reqID, "after_terminal")
			}
			return
		}
		started := s.clock()
		if stage == "request_end" {
			if err := s.emitExternalCPU(phase, reqID); err != nil {
				s.recordError(err)
			}
			s.observeBoundary(ctx, phase, reqID, "after_terminal")
		}
		if s.usesResourceCounters() {
			for _, row := range s.collectCounters(phase, reqID, stage) {
				if err := s.emitSample(row, false); err != nil {
					s.recordError(err)
				}
			}
		}
		finished := s.clock()
		if finished < started {
			finished = started
		}
		if err := s.emitLog("schedule.jsonl", map[string]any{
			"phase":            phase,
			"request_id":       strOrNilSampler(reqID),
			"capture":          stage,
			"read_started_ns":  started,
			"read_finished_ns": finished,
			"kind":             "resource_boundary",
		}); err != nil {
			s.recordError(err)
		}
	}
}

func (s *liveSampler) observeBoundary(ctx context.Context, phase, reqID, boundary string) {
	if s.boundaryGuard == nil {
		return
	}
	if err := s.boundaryGuard.Observe(ctx, phase, reqID, boundary); err != nil {
		s.recordError(err)
		return
	}
	s.mu.Lock()
	s.counts.boundary++
	s.mu.Unlock()
}
