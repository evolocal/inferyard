package platforms

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	processInterferenceDefaultWindow      = 45 * time.Millisecond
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
	interferenceNvidiaTimeout             = 1500 * time.Millisecond
	defaultCloseWaitTimeout               = 2500 * time.Millisecond
	defaultClosePollInterval              = 100 * time.Millisecond
)

type (
	ProcessInterferenceOptions struct {
		SampleWindow                           time.Duration
		ExcludePIDs                            []int
		TotalMemoryBytes, AvailableMemoryBytes int64
		LogicalCPUs                            int
	}
	ProcessCloseTarget struct {
		PID        int   `json:"pid"`
		StartTicks int64 `json:"start_ticks"`
	}
	ProcessCloseRequest struct {
		Name    string               `json:"name"`
		Targets []ProcessCloseTarget `json:"targets"`
	}
	ProcessCloseResult struct {
		Status           string         `json:"status"`
		ClosedPIDs       []int          `json:"closed_pids,omitempty"`
		StillRunningPIDs []int          `json:"still_running_pids,omitempty"`
		SkippedReasons   map[int]string `json:"skipped_reasons,omitempty"`
	}
	procSampleResult struct {
		samples []rawProcSample
		err     error
	}
	pendingInterferenceSample struct {
		startedAt  time.Time
		window     time.Duration
		sampleProc func(context.Context, bool) ([]rawProcSample, error)
		cancel     context.CancelFunc
		pass1Ch    chan procSampleResult
		gpuCh      chan map[int]int64
	}
	procGroupAcc struct {
		key, name                                            string
		rootPID                                              int
		bundleOwned, aiRuntime, allSystemPath, hasCPU        bool
		pids                                                 map[int]struct{}
		members                                              []rawProcSample
		rssBytes, gpuMemBytes, cpuDeltaNS                    int64
		reasons                                              []string
		cpuHostPercent, cpuCorePercent, memPercent, impactSc float64
	}
	procClassification struct {
		baseKey, displayName, appBundleKey string
		isAI                               bool
	}
)

var (
	errGracefulCloseUnavailable    = errors.New("graceful_close_unavailable")
	sampleProcessesPlatformFunc    = sampleProcessesPlatform
	sampleGPUComputeAppsFunc       = sampleNVIDIAComputeApps
	inspectProcessInterferenceFunc func(context.Context, ProcessInterferenceOptions) map[string]any
	inspectLiveForCloseFunc        = InspectLiveProcess
	startTicksForCloseFunc         = ProcessStartTicks
	parentPIDForCloseFunc          = processParentPIDPlatform
	gracefulClosePIDFunc           = gracefulCloseProcessPlatform
	closeWaitTimeout               = defaultCloseWaitTimeout
	closePollInterval              = defaultClosePollInterval

	interferenceSelfNames   = stringSet("inferyard", "inferyardd", "inferyard-studio", "inferyard studio")
	interferenceCoreOSNames = stringSet(
		"kernel_task", "launchd", "windowserver", "finder", "dock", "loginwindow", "systemuiserver", "controlcenter",
		"notificationcenter", "coreaudiod", "bluetoothd", "airportd", "opendirectoryd", "configd", "fseventsd",
		"distnoted", "cfprefsd", "usbd", "hidd", "powerd", "logd", "syslogd", "notifyd", "trustd", "securityd",
		"runningboardd", "dasd", "nsurlsessiond", "watchdogd",
		"system", "system idle process", "registry", "memcompression", "memory compression", "csrss", "smss", "wininit",
		"winlogon", "services", "lsass", "svchost", "dwm", "explorer", "fontdrvhost", "sihost", "ctfmon", "conhost",
		"audiodg", "spoolsv", "searchhost", "startmenuexperiencehost", "shellhost", "shellexperiencehost",
		"runtimebroker", "taskhostw", "dllhost", "wmiprvse",
		"systemd", "init", "kthreadd", "xorg", "xwayland", "gnome-shell", "kwin_wayland", "kwin_x11", "sway",
		"hyprland", "waybar", "pipewire", "wireplumber", "pulseaudio", "dbus-daemon", "dbus-broker",
		"systemd-journald", "systemd-udevd", "systemd-logind", "networkmanager", "polkitd", "sshd",
	)
	interferenceKernelPrefixes = []string{"kworker", "ksoftirqd", "migration/", "rcu_", "kswapd", "jbd2/", "irq/", "watchdog/"}
	aiRuntimeByName            = map[string]string{
		"ollama": "Ollama", "ollama app": "Ollama", "ollama-runner": "Ollama", "ollama_llama_server": "Ollama",
		"lm studio": "LM Studio", "lmstudio": "LM Studio", "lms": "LM Studio",
		"llama-server": "llama.cpp", "llama-cli": "llama.cpp", "llama-bench": "llama.cpp", "llama-rpc-server": "llama.cpp",
		"llama-kvmem-server": "KVMem", "omlx": "oMLX", "omlx-server": "oMLX",
		"mlx_lm": "mlx-lm", "mlx-lm": "mlx-lm", "mlx_vlm": "mlx-vlm", "mlx-vlm": "mlx-vlm",
		"vllm": "vLLM", "sglang": "SGLang", "polystrata": "PolyStrata", "strata-server": "PolyStrata",
		"ninfer": "NInfer", "ninfer-server": "NInfer", "koboldcpp": "KoboldCpp", "comfyui": "ComfyUI",
		"whisper-server": "whisper.cpp", "whisper-cli": "whisper.cpp",
		"sd-server": "Stable Diffusion", "stable-diffusion": "Stable Diffusion",
		"text-generation-launcher": "TGI", "text-generation-router": "TGI", "tritonserver": "Triton",
		"local-ai": "LocalAI", "localai": "LocalAI", "xinference": "Xinference", "xinference-local": "Xinference",
		"exo": "exo", "ramalama": "Ramalama", "msty": "Msty", "gpt4all": "GPT4All", "tabbyapi": "TabbyAPI",
	}
	aiModuleMatches = []struct{ prefix, name string }{
		{"mlx_lm", "mlx-lm"}, {"mlx_vlm", "mlx-vlm"}, {"vllm", "vLLM"}, {"sglang", "SGLang"},
		{"omlx", "oMLX"}, {"llama_cpp.server", "llama.cpp"}, {"xinference", "Xinference"},
		{"tabbyapi", "TabbyAPI"}, {"torchrun", "PyTorch"}, {"deepspeed", "PyTorch"},
	}
	friendlyDesktopAppAliases = map[string]string{
		"chrome": "Google Chrome", "google-chrome": "Google Chrome", "chromium": "Chromium", "chromium-browser": "Chromium",
		"msedge": "Microsoft Edge", "firefox": "Firefox", "firefox-bin": "Firefox", "brave": "Brave", "brave-browser": "Brave",
		"code": "VS Code", "cursor": "Cursor", "docker": "Docker", "dockerd": "Docker", "docker desktop": "Docker",
		"com.docker.backend": "Docker", "com.docker.virtual": "Docker", "orbstack": "OrbStack",
		"wechat": "WeChat", "slack": "Slack", "discord": "Discord", "blender": "Blender", "ffmpeg": "FFmpeg",
	}
	uvValueFlags   = stringSet("-p", "--python", "-c", "--directory", "--project", "--with", "--with-editable", "--from", "--env-file", "--index-url", "--extra-index-url")
	nodeValueFlags = stringSet("-r", "--require", "--loader", "--import", "--env-file")
)

func sampleNVIDIAComputeApps(ctx context.Context) map[int]int64 {
	exe := FindNVIDIASMI()
	if exe == "" {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, interferenceNvidiaTimeout)
	defer cancel()
	if stdout, code, err := defaultNvidiaGPURun(qCtx, exe, nvidiaGPUQueryArgs); err == nil && code == 0 {
		return parseNVIDIAComputeAppsByPID(stdout)
	}
	return nil
}

func parseNVIDIAComputeAppsByPID(stdout string) map[int]int64 {
	out := make(map[int]int64)
	for _, line := range strings.Split(stdout, "\n") {
		if parts := strings.Split(strings.TrimSpace(line), ","); len(parts) == 2 {
			pid, e1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			mib, e2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
			if e1 == nil && pid > 0 && e2 == nil && !math.IsNaN(mib) && !math.IsInf(mib, 0) && mib > 0 && mib*float64(MIB) <= float64(math.MaxInt64) {
				out[pid] += int64(mib * float64(MIB))
			}
		}
	}
	return out
}

func beginProcessInterferenceSample(ctx context.Context, window time.Duration) *pendingInterferenceSample {
	if ctx == nil {
		ctx = context.Background()
	}
	if window <= 0 {
		window = processInterferenceDefaultWindow
	}
	sampleCtx, cancel := context.WithCancel(ctx)
	sampleProc, sampleGPU := sampleProcessesPlatformFunc, sampleGPUComputeAppsFunc
	p := &pendingInterferenceSample{time.Now(), window, sampleProc, cancel, make(chan procSampleResult, 1), make(chan map[int]int64, 1)}
	go func() { s, err := sampleProc(sampleCtx, true); p.pass1Ch <- procSampleResult{s, err} }()
	go func() { p.gpuCh <- sampleGPU(sampleCtx) }()
	return p
}

func (p *pendingInterferenceSample) finish(ctx context.Context, opts ProcessInterferenceOptions) map[string]any {
	defer p.cancel()
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.LogicalCPUs <= 0 {
		opts.LogicalCPUs = runtime.NumCPU()
	}
	unavail := func(reason string) map[string]any {
		rep := map[string]any{
			"status": "unavailable", "reason": reason, "observed_at": nowISO(),
			"sample_window_ms": p.window.Milliseconds(), "processes": []map[string]any{}, "total_matched": 0, "truncated": false,
		}
		if opts.TotalMemoryBytes > 0 {
			rep["total_memory_bytes"] = opts.TotalMemoryBytes
		}
		if opts.LogicalCPUs > 0 {
			rep["logical_cpus"] = opts.LogicalCPUs
		}
		return rep
	}
	var pass1Res procSampleResult
	select {
	case pass1Res = <-p.pass1Ch:
	case <-ctx.Done():
		return unavail("cancelled")
	}
	if pass1Res.err != nil {
		p.cancel()
		select {
		case <-p.gpuCh:
		case <-ctx.Done():
		}
		return unavail("process_enumeration_unavailable")
	}
	if rem := p.window - time.Since(p.startedAt); rem > 0 {
		timer := time.NewTimer(rem)
		select {
		case <-ctx.Done():
			timer.Stop()
			return unavail("cancelled")
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return unavail("cancelled")
	}
	t2 := time.Now()
	pass2, err2 := p.sampleProc(ctx, false)
	var gpuMem map[int]int64
	select {
	case gpuMem = <-p.gpuCh:
	case <-ctx.Done():
		return unavail("cancelled")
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

// InspectProcessInterference scans local running processes for benchmark interference.
func InspectProcessInterference(ctx context.Context, opts ProcessInterferenceOptions) map[string]any {
	return beginProcessInterferenceSample(ctx, opts.SampleWindow).finish(ctx, opts)
}

func analyzeProcessInterference(pass1, pass2 []rawProcSample, wallNS int64, gpuMemByPID map[int]int64, opts ProcessInterferenceOptions, window time.Duration) map[string]any {
	logicalCPUs, memThreshold := max(opts.LogicalCPUs, 1), int64(processInterferenceFallbackMemBytes)
	if opts.TotalMemoryBytes > 0 {
		if opts.AvailableMemoryBytes > 0 && (float64(opts.AvailableMemoryBytes)/float64(opts.TotalMemoryBytes) < processInterferenceTightAvailRatio || opts.AvailableMemoryBytes < processInterferenceTightAvailMaxBytes) {
			memThreshold = min(max(int64(float64(opts.TotalMemoryBytes)*processInterferenceTightMemRatio), processInterferenceTightMinMemBytes), processInterferenceTightMaxMemBytes)
		} else {
			memThreshold = min(max(int64(float64(opts.TotalMemoryBytes)*processInterferenceMemRatio), processInterferenceMinMemBytes), processInterferenceMaxMemBytes)
		}
	}
	exclude := map[int]bool{os.Getpid(): true}
	for _, pid := range opts.ExcludePIDs {
		if pid > 0 {
			exclude[pid] = true
		}
	}
	p1ByPID, p2ByPID := make(map[int]rawProcSample, len(pass1)), make(map[int]rawProcSample, len(pass2))
	for _, s := range pass1 {
		if s.PID > 0 {
			p1ByPID[s.PID] = s
		}
	}
	for _, s := range pass2 {
		if s.PID > 0 {
			p2ByPID[s.PID] = s
		}
	}
	sameID := func(a, b rawProcSample) bool {
		if a.StartTicks > 0 && b.StartTicks > 0 {
			return a.StartTicks == b.StartTicks
		}
		return a.Name == b.Name && a.Executable == b.Executable
	}
	merged, classified := make([]rawProcSample, 0, len(p1ByPID)), make(map[int]procClassification, len(p1ByPID))
	for pid, s1 := range p1ByPID {
		cur := s1
		if s2, ok := p2ByPID[pid]; ok && sameID(s1, s2) {
			if s2.RSSBytes > 0 {
				cur.RSSBytes = s2.RSSBytes
			}
			cur.Name, cur.Executable = firstNonBlankText(cur.Name, s2.Name), firstNonBlankText(cur.Executable, s2.Executable)
		}
		merged = append(merged, cur)
		if cur.PID > 1 && !exclude[cur.PID] && !isProtectedInterferenceProcess(cur.Name, cur.Executable) {
			if cls := classifyProcessSample(cur); cls.baseKey != "" && cls.displayName != "" {
				classified[cur.PID] = cls
			}
		}
	}
	groups := map[string]*procGroupAcc{}
	for _, sample := range merged {
		cls, ok := classified[sample.PID]
		if !ok {
			continue
		}
		key, rootPID, bundleOwned := resolveProcessGroup(sample, classified, p1ByPID)
		acc := groups[key]
		if acc == nil {
			acc = &procGroupAcc{key: key, name: cls.displayName, rootPID: rootPID, bundleOwned: bundleOwned, pids: map[int]struct{}{}, allSystemPath: true}
			groups[key] = acc
		}
		acc.pids[sample.PID], acc.members = struct{}{}, append(acc.members, sample)
		acc.aiRuntime, acc.allSystemPath = acc.aiRuntime || cls.isAI, acc.allSystemPath && sample.SystemPath
		acc.rssBytes, acc.gpuMemBytes = acc.rssBytes+max(sample.RSSBytes, 0), acc.gpuMemBytes+max(gpuMemByPID[sample.PID], 0)
		if s1, ok1 := p1ByPID[sample.PID]; ok1 {
			if s2, ok2 := p2ByPID[sample.PID]; ok2 && sameID(s1, s2) && s1.HasCPU && s2.HasCPU && s2.CPUTimeNS >= s1.CPUTimeNS {
				acc.cpuDeltaNS, acc.hasCPU = acc.cpuDeltaNS+(s2.CPUTimeNS-s1.CPUTimeNS), true
			}
		}
	}
	var matched []*procGroupAcc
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
		if len(acc.reasons) > 0 {
			acc.impactSc = math.Max(acc.memPercent, acc.cpuHostPercent)
			matched = append(matched, acc)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.aiRuntime != b.aiRuntime {
			return a.aiRuntime
		}
		if aGPU, bGPU := a.gpuMemBytes >= processInterferenceGPUMinBytes, b.gpuMemBytes >= processInterferenceGPUMinBytes; aGPU != bGPU {
			return aGPU
		}
		if a.gpuMemBytes != b.gpuMemBytes {
			return a.gpuMemBytes > b.gpuMemBytes
		}
		if math.Abs(a.impactSc-b.impactSc) > 0.5 {
			return a.impactSc > b.impactSc
		}
		if a.rssBytes != b.rssBytes {
			return a.rssBytes > b.rssBytes
		}
		if la, lb := strings.ToLower(a.name), strings.ToLower(b.name); la != lb {
			return la < lb
		}
		return a.key < b.key
	})
	ancestors := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !ancestors[pid] && len(ancestors) < 64; {
		ancestors[pid] = true
		if s, ok := p1ByPID[pid]; !ok || s.PPID <= 1 || s.PPID == pid {
			break
		} else {
			pid = s.PPID
		}
	}
	items := make([]map[string]any, 0, min(len(matched), processInterferenceMaxItems))
	for _, acc := range matched[:min(len(matched), processInterferenceMaxItems)] {
		pids := make([]int, 0, len(acc.pids))
		for pid := range acc.pids {
			pids = append(pids, pid)
		}
		sort.Ints(pids)
		targets := buildClosableGroupTargets(acc, ancestors)
		item := map[string]any{"name": acc.name, "group_key": acc.key, "pids": pids, "process_count": len(pids), "reasons": acc.reasons, "closable": len(targets) > 0}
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
	rep := map[string]any{
		"status": "ok", "observed_at": nowISO(), "sample_window_ms": window.Milliseconds(),
		"processes": items, "total_matched": len(matched), "truncated": len(matched) > processInterferenceMaxItems, "logical_cpus": logicalCPUs,
	}
	if opts.TotalMemoryBytes > 0 {
		rep["total_memory_bytes"] = opts.TotalMemoryBytes
	}
	return rep
}

// --- Process classification & grouping rules ---

func isProtectedInterferenceProcess(name, executable string) bool {
	stem := normalizedProcessStem(name, executable)
	if stem == "" || interferenceSelfNames[stem] || interferenceCoreOSNames[stem] {
		return true
	}
	if _, appName := extractMacOSAppBundle(executable); appName != "" {
		if low := strings.ToLower(appName); interferenceSelfNames[low] || interferenceCoreOSNames[low] {
			return true
		}
	}
	return slices.ContainsFunc(interferenceKernelPrefixes, func(p string) bool { return strings.HasPrefix(stem, p) })
}

func normalizedProcessStem(name, executable string) string {
	cand := strings.TrimSpace(name)
	if executable != "" {
		if base := filepath.Base(strings.ReplaceAll(executable, "\\", "/")); base != "" && base != "." && base != "/" {
			cand = base
		}
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(cand)), ".exe")
}

func isPythonInterpreterStem(stem string) bool {
	return stem == "python" || stem == "python3" || stem == "pythonw" || stem == "py" || strings.HasPrefix(stem, "python3.") || strings.HasPrefix(stem, "python2.")
}

func isScriptInterpreter(name, executable string) bool {
	stem := normalizedProcessStem(name, executable)
	return isPythonInterpreterStem(stem) || stem == "uv" || stem == "node" || stem == "bun" || stem == "deno"
}

func extractMacOSAppBundle(executable string) (string, string) {
	if !strings.Contains(executable, ".app/") {
		return "", ""
	}
	parts := strings.Split(executable, "/")
	for i, seg := range parts {
		if strings.HasSuffix(seg, ".app") && len(seg) > 4 {
			return strings.ToLower(strings.Join(parts[:i+1], "/")), strings.TrimSuffix(seg, ".app")
		}
	}
	return "", ""
}

func detectAIRuntime(s rawProcSample) (string, bool) {
	if _, appName := extractMacOSAppBundle(s.Executable); appName != "" {
		if low := strings.ToLower(appName); low == "jan" {
			return "Jan", true
		} else if disp, ok := aiRuntimeByName[low]; ok {
			return disp, true
		}
	}
	stem := normalizedProcessStem(s.Name, s.Executable)
	if disp, ok := aiRuntimeByName[stem]; ok {
		return disp, true
	}
	if !isScriptInterpreter(s.Name, s.Executable) || len(s.Argv) < 2 {
		return "", false
	}
	switch {
	case isPythonInterpreterStem(stem):
		return detectPythonAIRuntime(s.Argv)
	case stem == "uv":
		i := skipInterpreterFlags(s.Argv, 1, uvValueFlags)
		if i >= len(s.Argv) {
			return "", false
		}
		if sub := strings.ToLower(strings.TrimSpace(s.Argv[i])); sub == "tool" && i+1 < len(s.Argv) && strings.ToLower(strings.TrimSpace(s.Argv[i+1])) == "run" {
			i += 2
		} else if sub == "run" {
			i++
		} else {
			return "", false
		}
		if i = skipInterpreterFlags(s.Argv, i, uvValueFlags); i >= len(s.Argv) {
			return "", false
		}
		if cmd := strings.TrimSpace(s.Argv[i]); isPythonInterpreterStem(normalizedProcessStem(cmd, cmd)) {
			return detectPythonAIRuntime(s.Argv[i:])
		} else {
			return matchAIScriptEntrypoint(cmd)
		}
	case stem == "node" || stem == "bun" || stem == "deno":
		for i := 1; i < len(s.Argv); i++ {
			tok := strings.TrimSpace(s.Argv[i])
			low := strings.ToLower(tok)
			if tok == "" {
				continue
			}
			if tok == "--" {
				if i+1 < len(s.Argv) {
					return matchAIScriptEntrypoint(s.Argv[i+1])
				}
				return "", false
			}
			if low == "-e" || low == "--eval" || low == "-p" || low == "--print" {
				return "", false
			}
			if nodeValueFlags[low] {
				i++
			} else if !strings.HasPrefix(tok, "-") {
				return matchAIScriptEntrypoint(tok)
			}
		}
	}
	return "", false
}

func detectPythonAIRuntime(argv []string) (string, bool) {
	for i := 1; i < len(argv); i++ {
		tok := strings.TrimSpace(argv[i])
		low := strings.ToLower(tok)
		switch {
		case tok == "":
		case tok == "--":
			if i+1 < len(argv) {
				return matchAIScriptEntrypoint(argv[i+1])
			}
			return "", false
		case strings.HasPrefix(low, "-c"):
			return "", false
		case low == "-m":
			if i+1 < len(argv) {
				return matchAIModule(argv[i+1])
			}
			return "", false
		case strings.HasPrefix(low, "-m") && len(low) > 2:
			return matchAIModule(low[2:])
		case low == "-w" || low == "-x" || low == "--check-hash-based-pycs":
			i++
		case !strings.HasPrefix(tok, "-"):
			return matchAIScriptEntrypoint(tok)
		}
	}
	return "", false
}

func skipInterpreterFlags(argv []string, start int, takesValue map[string]bool) int {
	for i := start; i < len(argv); {
		if tok := strings.TrimSpace(argv[i]); tok == "" {
			i++
		} else if tok == "--" {
			return i + 1
		} else if !strings.HasPrefix(tok, "-") {
			return i
		} else if takesValue[strings.ToLower(tok)] {
			i += 2
		} else {
			i++
		}
	}
	return len(argv)
}

func matchAIModule(raw string) (string, bool) {
	if mod := strings.ToLower(strings.TrimSpace(raw)); mod != "" && mod != "pytest" && mod != "unittest" {
		for _, m := range aiModuleMatches {
			if mod == m.prefix || strings.HasPrefix(mod, m.prefix+".") {
				return m.name, true
			}
		}
	}
	return "", false
}

func matchAIScriptEntrypoint(tok string) (string, bool) {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(tok)), "\\", "/")
	base := filepath.Base(norm)
	if norm == "" || base == "pytest" || base == "unittest" {
		return "", false
	}
	if disp, ok := aiRuntimeByName[base]; ok {
		return disp, true
	}
	if disp, ok := matchAIModule(base); ok {
		return disp, true
	}
	if base == "main.py" && strings.Contains(norm, "/comfyui/") {
		return "ComfyUI", true
	}
	if base == "main.py" && strings.Contains(norm, "/tabbyapi/") {
		return "TabbyAPI", true
	}
	if base == "webui.py" && (strings.Contains(norm, "stable-diffusion") || strings.Contains(norm, "sd-webui")) {
		return "Stable Diffusion", true
	}
	return "", false
}

func classifyProcessSample(s rawProcSample) procClassification {
	var bundlePath, appName, bundleKey string
	if !isScriptInterpreter(s.Name, s.Executable) {
		if bundlePath, appName = extractMacOSAppBundle(s.Executable); bundlePath != "" {
			bundleKey = "bundle:" + bundlePath
		}
	}
	if aiName, ok := detectAIRuntime(s); ok {
		return procClassification{"ai:" + strings.ToLower(aiName), aiName, bundleKey, true}
	}
	if appName != "" {
		return procClassification{"app:" + strings.ToLower(appName), appName, bundleKey, false}
	}
	stem := normalizedProcessStem(s.Name, s.Executable)
	if stem == "" {
		return procClassification{}
	}
	if friendly, ok := friendlyDesktopAppAliases[stem]; ok {
		return procClassification{"app:" + strings.ToLower(friendly), friendly, "", false}
	}
	if strings.HasPrefix(stem, "qemu-system-") {
		return procClassification{"app:qemu", "QEMU", "", false}
	}
	display := strings.TrimSuffix(strings.TrimSpace(s.Name), ".exe")
	if display == "" && s.Executable != "" {
		display = strings.TrimSuffix(filepath.Base(strings.ReplaceAll(s.Executable, "\\", "/")), ".exe")
	}
	return procClassification{"proc:" + stem, firstNonBlankText(display, stem), "", false}
}

func resolveProcessGroup(sample rawProcSample, classified map[int]procClassification, byPID map[int]rawProcSample) (string, int, bool) {
	cls := classified[sample.PID]
	if cls.appBundleKey != "" {
		return cls.appBundleKey, sample.PID, true
	}
	rootPID, cur, visited := sample.PID, sample, map[int]bool{sample.PID: true}
	for range 64 {
		ppid := cur.PPID
		if ppid <= 1 || visited[ppid] {
			break
		}
		parent, ok := byPID[ppid]
		pCls, okC := classified[ppid]
		if !ok || !okC || pCls.baseKey != cls.baseKey {
			break
		}
		if pCls.appBundleKey != "" {
			return pCls.appBundleKey, parent.PID, true
		}
		visited[ppid], rootPID, cur = true, ppid, parent
	}
	return cls.baseKey + ":" + strconv.Itoa(rootPID), rootPID, false
}

// --- Safe graceful close for verified interference targets ---

func buildClosableGroupTargets(acc *procGroupAcc, ancestors map[int]bool) []map[string]any {
	if acc.allSystemPath || len(acc.members) == 0 {
		return nil
	}
	var closable []rawProcSample
	closablePIDs := map[int]bool{}
	for _, m := range acc.members {
		if ancestors[m.PID] {
			return nil
		}
		if !m.SystemPath && m.SameUser && m.StartTicks > 0 && m.PID > 1 {
			closable, closablePIDs[m.PID] = append(closable, m), true
		}
	}
	if len(closable) == 0 {
		return nil
	}
	var roots []rawProcSample
	for _, m := range closable {
		if !closablePIDs[m.PPID] {
			roots = append(roots, m)
		}
	}
	if len(roots) == 0 {
		roots = closable
	}
	if !acc.bundleOwned && (len(roots) != 1 || roots[0].PID != acc.rootPID) {
		return nil
	}
	sort.Slice(roots, func(i, j int) bool { return roots[i].PID < roots[j].PID })
	out := make([]map[string]any, len(roots))
	for i, r := range roots {
		out[i] = map[string]any{"pid": r.PID, "start_ticks": r.StartTicks}
	}
	return out
}

// CloseInterferenceProcesses safely requests graceful exit for verified user-owned target processes.
func CloseInterferenceProcesses(ctx context.Context, req ProcessCloseRequest) (ProcessCloseResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(req.Targets) == 0 {
		return ProcessCloseResult{Status: "blocked"}, errors.New("no_close_targets")
	}
	ancestors := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !ancestors[pid] && len(ancestors) < 64; {
		ancestors[pid] = true
		if ppid, err := parentPIDForCloseFunc(pid); err != nil || ppid <= 1 || ppid == pid {
			break
		} else {
			pid = ppid
		}
	}
	seen, skipped, alreadyGone, signaled := make(map[int]bool, len(req.Targets)), map[int]string{}, []int(nil), make([]ProcessCloseTarget, 0, len(req.Targets))
	for _, tgt := range req.Targets {
		if tgt.PID <= 1 || tgt.StartTicks <= 0 {
			if tgt.PID > 0 {
				skipped[tgt.PID] = "invalid_target"
			}
			continue
		}
		if seen[tgt.PID] {
			continue
		}
		seen[tgt.PID] = true
		if ancestors[tgt.PID] {
			skipped[tgt.PID] = "protected_ancestor"
			continue
		}
		live, err := inspectLiveForCloseFunc(tgt.PID)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				alreadyGone = append(alreadyGone, tgt.PID)
			} else if errors.Is(err, os.ErrPermission) {
				skipped[tgt.PID] = "permission_denied"
			} else {
				skipped[tgt.PID] = "process_unavailable"
			}
			continue
		}
		switch {
		case live.StartTicks != tgt.StartTicks:
			skipped[tgt.PID] = "identity_changed"
		case !live.SameUser:
			skipped[tgt.PID] = "other_user"
		case isSystemDaemonPathPlatform(live.Executable) || isProtectedInterferenceProcess("", live.Executable):
			skipped[tgt.PID] = "protected_process"
		default:
			if curTicks, err := startTicksForCloseFunc(tgt.PID); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					alreadyGone = append(alreadyGone, tgt.PID)
				} else {
					skipped[tgt.PID] = "identity_unavailable"
				}
			} else if curTicks != tgt.StartTicks {
				skipped[tgt.PID] = "identity_changed"
			} else if err := gracefulClosePIDFunc(tgt.PID); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					alreadyGone = append(alreadyGone, tgt.PID)
				} else if errors.Is(err, os.ErrPermission) {
					skipped[tgt.PID] = "permission_denied"
				} else if errors.Is(err, errGracefulCloseUnavailable) {
					skipped[tgt.PID] = "graceful_close_unavailable"
				} else {
					skipped[tgt.PID] = "close_failed"
				}
			} else {
				signaled = append(signaled, tgt)
			}
		}
	}
	var nonEmpty map[int]string
	if len(skipped) > 0 {
		nonEmpty = skipped
	}
	if len(signaled) == 0 {
		sort.Ints(alreadyGone)
		status := "blocked"
		if len(alreadyGone) > 0 && len(skipped) == 0 {
			status = "already_exited"
		}
		return ProcessCloseResult{Status: status, ClosedPIDs: alreadyGone, SkippedReasons: nonEmpty}, nil
	}
	remaining, closed, stillRunning := make(map[int]int64, len(signaled)), []int(nil), []int(nil)
	for _, t := range signaled {
		remaining[t.PID] = t.StartTicks
	}
	checkAll := func() {
		for pid, want := range remaining {
			if cur, err := startTicksForCloseFunc(pid); err != nil || cur != want {
				closed = append(closed, pid)
				delete(remaining, pid)
			}
		}
	}
	checkAll()
	if len(remaining) > 0 {
		timeout, interval := closeWaitTimeout, closePollInterval
		if timeout <= 0 {
			timeout = defaultCloseWaitTimeout
		}
		if interval <= 0 {
			interval = defaultClosePollInterval
		}
		deadline, ticker := time.NewTimer(timeout), time.NewTicker(interval)
		defer deadline.Stop()
		defer ticker.Stop()
		for len(remaining) > 0 {
			select {
			case <-ctx.Done():
				goto doneWait
			case <-deadline.C:
				checkAll()
				goto doneWait
			case <-ticker.C:
				checkAll()
			}
		}
	doneWait:
		for pid := range remaining {
			stillRunning = append(stillRunning, pid)
		}
	}
	closed = append(closed, alreadyGone...)
	sort.Ints(closed)
	sort.Ints(stillRunning)
	status := "closed"
	if len(stillRunning) > 0 || len(skipped) > 0 {
		status = "requested"
	}
	return ProcessCloseResult{status, closed, stillRunning, nonEmpty}, nil
}
