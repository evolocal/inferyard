package platforms

import (
	"context"
	"math"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	processInterferenceDefaultWindow      = 120 * time.Millisecond
	processInterferenceMaxItems           = 8
	processInterferenceMinMemBytes        = 1 * GIB
	processInterferenceMaxMemBytes        = 4 * GIB
	processInterferenceTightMinMemBytes   = 512 * MIB
	processInterferenceTightMaxMemBytes   = 2 * GIB
	processInterferenceFallbackMemBytes   = 2 * GIB
	processInterferenceMemRatio           = 0.06
	processInterferenceTightMemRatio      = 0.03
	processInterferenceTightAvailRatio    = 0.30
	processInterferenceTightAvailMaxBytes = 6 * GIB
	processInterferenceGPUMinBytes        = 256 * MIB
	processInterferenceHostCPUPercent     = 10.0
	processInterferenceCoreCPUPercent     = 100.0
)

// ProcessInterferenceOptions configures InspectProcessInterference.
type ProcessInterferenceOptions struct {
	SampleWindow         time.Duration
	ExcludePIDs          []int
	TotalMemoryBytes     int64
	AvailableMemoryBytes int64
	LogicalCPUs          int
}

type rawProcSample struct {
	PID        int
	PPID       int
	StartTicks int64
	Name       string
	Executable string
	Argv       []string
	RSSBytes   int64
	CPUTimeNS  int64
	HasCPU     bool
	SystemPath bool
	SameUser   bool
}

var (
	sampleProcessesPlatformFunc    = sampleProcessesPlatform
	sampleGPUComputeAppsFunc       = sampleNVIDIAComputeApps
	inspectProcessInterferenceFunc func(context.Context, ProcessInterferenceOptions) map[string]any
)

type pendingInterferenceSample struct {
	startedAt time.Time
	window    time.Duration
	pass1Ch   chan procSampleResult
	gpuCh     chan map[int]int64
}

type procSampleResult struct {
	samples []rawProcSample
	err     error
}

func beginProcessInterferenceSample(ctx context.Context, window time.Duration) *pendingInterferenceSample {
	if ctx == nil {
		ctx = context.Background()
	}
	if window <= 0 {
		window = processInterferenceDefaultWindow
	}
	p := &pendingInterferenceSample{
		startedAt: time.Now(),
		window:    window,
		pass1Ch:   make(chan procSampleResult, 1),
		gpuCh:     make(chan map[int]int64, 1),
	}
	go func() {
		samples, err := sampleProcessesPlatformFunc(ctx, true)
		p.pass1Ch <- procSampleResult{samples: samples, err: err}
	}()
	go func() {
		p.gpuCh <- sampleGPUComputeAppsFunc(ctx)
	}()
	return p
}

func (p *pendingInterferenceSample) finish(ctx context.Context, opts ProcessInterferenceOptions) map[string]any {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.LogicalCPUs <= 0 {
		opts.LogicalCPUs = runtime.NumCPU()
	}
	var pass1Res procSampleResult
	select {
	case pass1Res = <-p.pass1Ch:
	case <-ctx.Done():
		return unavailableInterferenceReport("cancelled", p.window, opts)
	}
	if pass1Res.err != nil {
		return unavailableInterferenceReport("process_enumeration_unavailable", p.window, opts)
	}
	if ctx.Err() != nil {
		return unavailableInterferenceReport("cancelled", p.window, opts)
	}

	if remaining := p.window - time.Since(p.startedAt); remaining > 0 {
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Done():
			timer.Stop()
			return unavailableInterferenceReport("cancelled", p.window, opts)
		case <-timer.C:
		}
	}

	t2 := time.Now()
	pass2, err2 := sampleProcessesPlatformFunc(ctx, false)
	var gpuMem map[int]int64
	select {
	case gpuMem = <-p.gpuCh:
	case <-ctx.Done():
		return unavailableInterferenceReport("cancelled", p.window, opts)
	}

	if err2 != nil {
		pass2 = nil
	}
	wallNS := t2.Sub(p.startedAt).Nanoseconds()
	if wallNS <= 0 {
		wallNS = p.window.Nanoseconds()
	}
	return analyzeProcessInterference(pass1Res.samples, pass2, wallNS, gpuMem, opts, p.window)
}

// InspectProcessInterference scans local running processes and returns a bounded summary
// of processes that may interfere with benchmark performance (other local AI runtimes,
// GPU VRAM consumers, high-memory apps, and high-CPU processes).
// It never returns an error so device-check remains non-blocking on restricted hosts.
func InspectProcessInterference(ctx context.Context, opts ProcessInterferenceOptions) map[string]any {
	window := opts.SampleWindow
	if window <= 0 {
		window = processInterferenceDefaultWindow
	}
	return beginProcessInterferenceSample(ctx, window).finish(ctx, opts)
}

func unavailableInterferenceReport(reason string, window time.Duration, opts ProcessInterferenceOptions) map[string]any {
	report := map[string]any{
		"status":           "unavailable",
		"reason":           reason,
		"observed_at":      nowISO(),
		"sample_window_ms": window.Milliseconds(),
		"processes":        []map[string]any{},
		"total_matched":    0,
		"truncated":        false,
	}
	if opts.TotalMemoryBytes > 0 {
		report["total_memory_bytes"] = opts.TotalMemoryBytes
	}
	if opts.LogicalCPUs > 0 {
		report["logical_cpus"] = opts.LogicalCPUs
	}
	return report
}

type procGroupAcc struct {
	key            string
	name           string
	pids           map[int]struct{}
	members        []rawProcSample
	aiRuntime      bool
	allSystemPath  bool
	rssBytes       int64
	gpuMemBytes    int64
	cpuDeltaNS     int64
	hasCPU         bool
	reasons        []string
	cpuHostPercent float64
	cpuCorePercent float64
	memPercent     float64
	impactScore    float64
}

func analyzeProcessInterference(
	pass1, pass2 []rawProcSample,
	wallNS int64,
	gpuMemByPID map[int]int64,
	opts ProcessInterferenceOptions,
	window time.Duration,
) map[string]any {
	logicalCPUs := opts.LogicalCPUs
	if logicalCPUs <= 0 {
		logicalCPUs = 1
	}
	memThreshold := interferenceMemoryThreshold(opts.TotalMemoryBytes, opts.AvailableMemoryBytes)

	exclude := make(map[int]bool, len(opts.ExcludePIDs)+2)
	exclude[os.Getpid()] = true
	for _, pid := range opts.ExcludePIDs {
		if pid > 0 {
			exclude[pid] = true
		}
	}

	p1ByPID := make(map[int]rawProcSample, len(pass1))
	for _, s := range pass1 {
		if s.PID > 0 {
			p1ByPID[s.PID] = s
		}
	}
	p2ByPID := make(map[int]rawProcSample, len(pass2))
	for _, s := range pass2 {
		if s.PID > 0 {
			p2ByPID[s.PID] = s
		}
	}

	merged := make([]rawProcSample, 0, len(p1ByPID))
	for pid, s1 := range p1ByPID {
		cur := s1
		if s2, ok := p2ByPID[pid]; ok && sameProcessIdentity(s1, s2) {
			if s2.RSSBytes > 0 {
				cur.RSSBytes = s2.RSSBytes
			}
			if s2.Name != "" && cur.Name == "" {
				cur.Name = s2.Name
			}
			if s2.Executable != "" && cur.Executable == "" {
				cur.Executable = s2.Executable
			}
		}
		merged = append(merged, cur)
	}

	groups := make(map[string]*procGroupAcc)
	for _, sample := range merged {
		if shouldExcludeProcess(sample, exclude) {
			continue
		}
		key, displayName, isAI := classifyProcessGroup(sample)
		if key == "" || displayName == "" {
			continue
		}
		acc, ok := groups[key]
		if !ok {
			acc = &procGroupAcc{
				key:           key,
				name:          displayName,
				pids:          make(map[int]struct{}),
				allSystemPath: true,
			}
			groups[key] = acc
		}
		acc.pids[sample.PID] = struct{}{}
		acc.members = append(acc.members, sample)
		if isAI {
			acc.aiRuntime = true
		}
		if !sample.SystemPath {
			acc.allSystemPath = false
		}
		if sample.RSSBytes > 0 {
			acc.rssBytes += sample.RSSBytes
		}
		if gmem := gpuMemByPID[sample.PID]; gmem > 0 {
			acc.gpuMemBytes += gmem
		}
		if s1, ok1 := p1ByPID[sample.PID]; ok1 {
			if s2, ok2 := p2ByPID[sample.PID]; ok2 && sameProcessIdentity(s1, s2) && s1.HasCPU && s2.HasCPU && s2.CPUTimeNS >= s1.CPUTimeNS {
				acc.cpuDeltaNS += s2.CPUTimeNS - s1.CPUTimeNS
				acc.hasCPU = true
			}
		}
	}

	matched := make([]*procGroupAcc, 0)
	for _, acc := range groups {
		if acc.hasCPU && wallNS > 0 {
			acc.cpuCorePercent = float64(acc.cpuDeltaNS) / float64(wallNS) * 100.0
			acc.cpuHostPercent = math.Min(100.0, acc.cpuCorePercent/float64(logicalCPUs))
		}
		if opts.TotalMemoryBytes > 0 && acc.rssBytes > 0 {
			acc.memPercent = math.Min(100.0, float64(acc.rssBytes)/float64(opts.TotalMemoryBytes)*100.0)
		}

		if acc.aiRuntime {
			acc.reasons = append(acc.reasons, "ai_runtime")
		}
		if acc.gpuMemBytes >= processInterferenceGPUMinBytes {
			acc.reasons = append(acc.reasons, "gpu_memory")
		}
		if !acc.allSystemPath && acc.rssBytes >= memThreshold {
			acc.reasons = append(acc.reasons, "high_memory")
		}
		if acc.hasCPU && (acc.cpuHostPercent >= processInterferenceHostCPUPercent || acc.cpuCorePercent >= processInterferenceCoreCPUPercent) {
			acc.reasons = append(acc.reasons, "high_cpu")
		}
		if len(acc.reasons) == 0 {
			continue
		}
		acc.impactScore = math.Max(acc.memPercent, acc.cpuHostPercent)
		matched = append(matched, acc)
	}

	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.aiRuntime != b.aiRuntime {
			return a.aiRuntime
		}
		aGPU := a.gpuMemBytes >= processInterferenceGPUMinBytes
		bGPU := b.gpuMemBytes >= processInterferenceGPUMinBytes
		if aGPU != bGPU {
			return aGPU
		}
		if a.gpuMemBytes != b.gpuMemBytes {
			return a.gpuMemBytes > b.gpuMemBytes
		}
		if math.Abs(a.impactScore-b.impactScore) > 0.5 {
			return a.impactScore > b.impactScore
		}
		if a.rssBytes != b.rssBytes {
			return a.rssBytes > b.rssBytes
		}
		return strings.ToLower(a.name) < strings.ToLower(b.name)
	})

	ancestors := collectSampleAncestors(os.Getpid(), p1ByPID)
	totalMatched := len(matched)
	truncated := totalMatched > processInterferenceMaxItems
	limit := min(totalMatched, processInterferenceMaxItems)
	items := make([]map[string]any, 0, limit)
	for _, acc := range matched[:limit] {
		pids := make([]int, 0, len(acc.pids))
		for pid := range acc.pids {
			pids = append(pids, pid)
		}
		sort.Ints(pids)
		targets := buildClosableGroupTargets(acc, ancestors)
		item := map[string]any{
			"name":          acc.name,
			"group_key":     acc.key,
			"pids":          pids,
			"process_count": len(pids),
			"reasons":       acc.reasons,
			"closable":      len(targets) > 0,
		}
		if len(targets) > 0 {
			item["targets"] = targets
		}
		if acc.rssBytes > 0 {
			item["rss_bytes"] = acc.rssBytes
		}
		if acc.memPercent >= 0.1 {
			item["memory_percent"] = math.Round(acc.memPercent*10) / 10
		}
		if acc.gpuMemBytes > 0 {
			item["gpu_memory_bytes"] = acc.gpuMemBytes
		}
		if acc.cpuHostPercent >= 0.5 {
			item["cpu_percent"] = math.Round(acc.cpuHostPercent*10) / 10
		}
		items = append(items, item)
	}

	report := map[string]any{
		"status":           "ok",
		"observed_at":      nowISO(),
		"sample_window_ms": window.Milliseconds(),
		"processes":        items,
		"total_matched":    totalMatched,
		"truncated":        truncated,
	}
	if opts.TotalMemoryBytes > 0 {
		report["total_memory_bytes"] = opts.TotalMemoryBytes
	}
	if logicalCPUs > 0 {
		report["logical_cpus"] = logicalCPUs
	}
	return report
}

func interferenceMemoryThreshold(totalMem, availMem int64) int64 {
	if totalMem <= 0 {
		return processInterferenceFallbackMemBytes
	}
	tight := availMem > 0 && (float64(availMem)/float64(totalMem) < processInterferenceTightAvailRatio || availMem < processInterferenceTightAvailMaxBytes)
	if tight {
		t := int64(float64(totalMem) * processInterferenceTightMemRatio)
		if t < processInterferenceTightMinMemBytes {
			return processInterferenceTightMinMemBytes
		}
		if t > processInterferenceTightMaxMemBytes {
			return processInterferenceTightMaxMemBytes
		}
		return t
	}
	t := int64(float64(totalMem) * processInterferenceMemRatio)
	if t < processInterferenceMinMemBytes {
		return processInterferenceMinMemBytes
	}
	if t > processInterferenceMaxMemBytes {
		return processInterferenceMaxMemBytes
	}
	return t
}

func sameProcessIdentity(a, b rawProcSample) bool {
	if a.StartTicks > 0 && b.StartTicks > 0 {
		return a.StartTicks == b.StartTicks
	}
	return a.Name == b.Name && a.Executable == b.Executable
}

func collectSampleAncestors(selfPID int, byPID map[int]rawProcSample) map[int]bool {
	out := map[int]bool{}
	pid := selfPID
	for range 64 {
		if pid <= 1 || out[pid] {
			break
		}
		out[pid] = true
		s, ok := byPID[pid]
		if !ok || s.PPID <= 1 || s.PPID == pid {
			break
		}
		pid = s.PPID
	}
	return out
}

func buildClosableGroupTargets(acc *procGroupAcc, ancestors map[int]bool) []map[string]any {
	if acc.allSystemPath || len(acc.members) == 0 {
		return nil
	}
	var closable []rawProcSample
	for _, m := range acc.members {
		if ancestors[m.PID] {
			// If ANY member of this app/group is an ancestor of InferYard, never offer closing the group.
			return nil
		}
		if m.SystemPath || !m.SameUser || m.StartTicks <= 0 || m.PID <= 1 {
			continue
		}
		closable = append(closable, m)
	}
	if len(closable) == 0 {
		return nil
	}
	closablePIDs := make(map[int]bool, len(closable))
	for _, m := range closable {
		closablePIDs[m.PID] = true
	}
	roots := make([]rawProcSample, 0, len(closable))
	for _, m := range closable {
		if !closablePIDs[m.PPID] {
			roots = append(roots, m)
		}
	}
	if len(roots) == 0 {
		roots = closable
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].PID < roots[j].PID })
	out := make([]map[string]any, 0, len(roots))
	for _, r := range roots {
		out = append(out, map[string]any{
			"pid":         r.PID,
			"start_ticks": r.StartTicks,
		})
	}
	return out
}
