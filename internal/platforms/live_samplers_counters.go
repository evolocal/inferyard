package platforms

import (
	"errors"
	"os"
)

type swapCounterSpec struct {
	metric string
	source string
	key    string
}

var (
	linuxSwapCounterSpecs = []swapCounterSpec{
		{"system_swap_in", "/proc/vmstat:pswpin", "pswpin"},
		{"system_swap_out", "/proc/vmstat:pswpout", "pswpout"},
	}
	macosSwapCounterSpecs = []swapCounterSpec{
		{"system_swap_in", "host_statistics64:swapins", "pswpin"},
		{"system_swap_out", "host_statistics64:swapouts", "pswpout"},
	}
)

func (s *liveSampler) isProcessLost() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.processLost
}

func (s *liveSampler) markProcessLost() {
	s.mu.Lock()
	s.processLost = true
	s.mu.Unlock()
}

func (s *liveSampler) counterRow(
	phase, reqID, metric, source string,
	value *int64,
	reason string,
	startedNS, finishedNS int64,
	capture string,
	pid *int,
	ticks *int64,
	rawCPU map[string]any,
) map[string]any {
	isCPU := metric == "service_cpu_ticks"
	unit := "pages"
	if isCPU {
		unit = "ticks"
	}
	var valAny, pidAny, ticksAny, bootAny, hzAny, pageAny, rawAny any
	if reason == "" && value != nil {
		valAny = *value
	}
	if isCPU && pid != nil {
		pidAny = *pid
	}
	if isCPU && ticks != nil {
		ticksAny = *ticks
	}
	if s.hasBootID && s.bootID != "" {
		bootAny = s.bootID
	}
	if isCPU && s.hasTickRate && s.tickRate > 0 {
		hzAny = s.tickRate
	}
	if !isCPU && s.hasPageSize && s.pageSize > 0 {
		pageAny = s.pageSize
	}
	if isCPU && reason == "" && rawCPU != nil {
		rawAny = rawCPU
	}
	return map[string]any{
		"phase":                  phase,
		"request_id":             strOrNilSampler(reqID),
		"metric_name":            metric,
		"value":                  valAny,
		"unit":                   unit,
		"source":                 source,
		"read_started_ns":        startedNS,
		"read_finished_ns":       finishedNS,
		"server_pid":             pidAny,
		"process_start_ticks":    ticksAny,
		"missing_reason":         strOrNilSampler(reason),
		"collector":              s.collectorID,
		"boot_id":                bootAny,
		"clock_ticks_per_second": hzAny,
		"page_size_bytes":        pageAny,
		"raw_cpu":                rawAny,
		"capture":                capture,
	}
}

func (s *liveSampler) verifyBootIdentity() string {
	if !s.hasBootID || s.bootID == "" {
		return "boot_identity_unavailable"
	}
	return ""
}

func (s *liveSampler) readCPUCounter(phase, reqID, capture string) map[string]any {
	started := s.clock()
	macos := s.collectorID == "macos-resource.v1"
	source := "/proc/<pid>/stat:utime+stime"
	if macos {
		source = "psutil:Process.cpu_times:user+system"
	}

	var valPtr *int64
	var rawCPU map[string]any
	reason := s.verifyBootIdentity()
	if reason == "" {
		if !macos && (!s.hasTickRate || s.tickRate <= 0) {
			reason = "counter_scale_unavailable"
		} else if s.isProcessLost() {
			reason = "source_changed"
		} else {
			var c procCPUCounters
			if macos {
				c, reason = readNativeProcessCPU(s.serverPID, s.startTicks)
			} else {
				c, reason = readProcCPUFrom(effectiveProcRoot(s.procRoot), s.serverPID, s.startTicks)
			}
			if reason == "" {
				if postReason := s.verifyBootIdentity(); postReason != "" {
					reason = postReason
				} else {
					sum := c.userTicks + c.systemTicks
					valPtr = &sum
					rawCPU = map[string]any{
						"user_ticks":   c.userTicks,
						"system_ticks": c.systemTicks,
					}
				}
			}
		}
	}
	if reason == "source_changed" {
		s.markProcessLost()
	}
	if reason != "" {
		valPtr = nil
		rawCPU = nil
	}
	finished := s.clock()
	if finished < started {
		finished = started
	}
	pidCopy, ticksCopy := s.serverPID, s.startTicks
	return s.counterRow(
		phase, reqID, "service_cpu_ticks", source, valPtr, reason,
		started, finished, capture, &pidCopy, &ticksCopy, rawCPU,
	)
}

func (s *liveSampler) readSwapCounters(phase, reqID, capture string) []map[string]any {
	started := s.clock()
	macos := s.collectorID == "macos-resource.v1"
	specs := linuxSwapCounterSpecs
	if macos {
		specs = macosSwapCounterSpecs
	}

	var snap map[string]int64
	commonReason := s.verifyBootIdentity()
	if commonReason == "" {
		if !s.hasPageSize || s.pageSize <= 0 {
			commonReason = "counter_scale_unavailable"
		} else if macos {
			snap, commonReason = readNativeSwap(s.pageSize)
		} else {
			var err error
			snap, err = readProcSwapFrom(effectiveProcRoot(s.procRoot))
			if err != nil {
				if errors.Is(err, os.ErrPermission) {
					commonReason = "permission_denied"
				} else {
					commonReason = "source_unavailable"
				}
			}
		}
		if commonReason == "" {
			commonReason = s.verifyBootIdentity()
		}
	}

	finished := s.clock()
	if finished < started {
		finished = started
	}
	rows := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		var valPtr *int64
		reason := commonReason
		if reason == "" {
			v, exists := snap[spec.key]
			if !exists {
				if macos {
					reason = "source_unavailable"
				} else {
					reason = "invalid_counter"
				}
			} else if v < 0 {
				reason = "invalid_counter"
			} else {
				vv := v
				valPtr = &vv
			}
		}
		rows = append(rows, s.counterRow(
			phase, reqID, spec.metric, spec.source, valPtr, reason,
			started, finished, capture, nil, nil, nil,
		))
	}
	return rows
}

func (s *liveSampler) collectCounters(phase, reqID, capture string) []map[string]any {
	cpu := s.readCPUCounter(phase, reqID, capture)
	swaps := s.readSwapCounters(phase, reqID, capture)
	out := make([]map[string]any, 0, 1+len(swaps))
	out = append(out, cpu)
	out = append(out, swaps...)
	return out
}

func (s *liveSampler) emitIdleCycleRSS(reqID string) {
	started := s.clock()
	_, _, workers, _ := s.snapshotState()
	val, reason := ReadRSS(s.serverPID, s.startTicks, s.procRoot, workers)
	source := "/proc/<pid>/status:VmRSS:cycle_confirmed_idle"
	if s.collectorID == "macos-resource.v1" {
		source = "psutil:Process.memory_info:rss:cycle_confirmed_idle"
	}
	finished := s.clock()
	if finished < started {
		finished = started
	}
	pidCopy, ticksCopy := s.serverPID, s.startTicks
	row := MemorySample(
		"residual", reqID, "service_rss", val, source,
		started, finished, &pidCopy, &ticksCopy, reason,
	)
	if err := s.emitSample(row, false); err != nil {
		s.recordError(err)
	}
}

func (s *liveSampler) collectWindowsMemory(phase, reqID string, workers []BoundWorker) []map[string]any {
	rows := make([]map[string]any, 0, 2)
	// 1. system_mem_available
	started := s.clock()
	var availVal *int64
	availReason := ""
	if v, r := readNativeMemAvailable(); r == "" {
		availVal = &v
	} else {
		availReason = "source_unavailable"
	}
	finished := s.clock()
	if finished < started {
		finished = started
	}
	rows = append(rows, MemorySample(
		phase, reqID, "system_mem_available", availVal, "psutil:virtual_memory:available",
		started, finished, nil, nil, availReason,
	))

	// 2. service_rss
	started = s.clock()
	var rssVal *int64
	rssReason := ""
	if s.isProcessLost() {
		rssReason = "source_changed"
	} else {
		targets := make([]BoundWorker, 0, 1+len(workers))
		targets = append(targets, BoundWorker{PID: s.serverPID, StartTicks: s.startTicks})
		targets = append(targets, workers...)
		var total int64
		for _, t := range targets {
			part, reason, perm, gone := readNativeSingleRSS(t.PID, t.StartTicks)
			if reason != "" {
				switch {
				case perm:
					rssReason = "permission_denied"
				case reason == "source_changed":
					s.markProcessLost()
					rssReason = "source_changed"
				case gone:
					s.markProcessLost()
					rssReason = "source_unavailable"
				default:
					rssReason = "source_unavailable"
				}
				break
			}
			total += part
		}
		if rssReason == "" {
			rssVal = &total
		}
	}
	finished = s.clock()
	if finished < started {
		finished = started
	}
	pidCopy, ticksCopy := s.serverPID, s.startTicks
	rows = append(rows, MemorySample(
		phase, reqID, "service_rss", rssVal, "psutil:Process.memory_info:rss",
		started, finished, &pidCopy, &ticksCopy, rssReason,
	))
	return rows
}
