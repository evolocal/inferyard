package platforms

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestAnalyzeProcessInterferenceCategoriesGroupingAndExclusions(t *testing.T) {
	wallNS := int64(200 * time.Millisecond)
	pass1 := []rawProcSample{
		// Excluded: self-like inferyard binary & core OS processes.
		{PID: 10, StartTicks: 100, Name: "inferyard", Executable: "/usr/local/bin/inferyard", RSSBytes: 5 * GIB, CPUTimeNS: 0, HasCPU: true},
		{PID: 11, StartTicks: 101, Name: "WindowServer", Executable: "/System/Library/PrivateFrameworks/SkyLight.framework/WindowServer", RSSBytes: 6 * GIB, CPUTimeNS: 0, HasCPU: true, SystemPath: true},
		{PID: 12, StartTicks: 102, Name: "kworker/u16:1", RSSBytes: 0, CPUTimeNS: 0, HasCPU: true, SystemPath: true},
		// System daemon with high RAM but low CPU -> suppressed for high_memory.
		{PID: 13, StartTicks: 103, Name: "mds_stores", Executable: "/System/Library/Frameworks/CoreServices.framework/mds_stores", RSSBytes: 3 * GIB, CPUTimeNS: 100, HasCPU: true, SystemPath: true},
		// System daemon actively burning 1.4 cores -> surfaced as high_cpu.
		{PID: 14, StartTicks: 104, Name: "corespotlightd", Executable: "/System/Library/Frameworks/CoreServices.framework/corespotlightd", RSSBytes: 120 * MIB, CPUTimeNS: 1_000_000, HasCPU: true, SystemPath: true},
		// AI runtime via python -m mlx_lm.server (low RAM, still flagged as ai_runtime).
		{PID: 20, StartTicks: 200, Name: "python3", Executable: "/opt/venv/bin/python3", Argv: []string{"python3", "-m", "mlx_lm.server", "--port", "8080"}, RSSBytes: 256 * MIB, CPUTimeNS: 100, HasCPU: true},
		// Pytest mentioning vllm should NOT be flagged as AI runtime.
		{PID: 21, StartTicks: 201, Name: "python3", Executable: "/opt/venv/bin/python3", Argv: []string{"python3", "-m", "pytest", "test_vllm.py"}, RSSBytes: 80 * MIB, CPUTimeNS: 100, HasCPU: true},
		// Ollama app + child runner collapsed into one "Ollama" group.
		{PID: 30, PPID: 1, StartTicks: 300, Name: "Ollama", Executable: "/Applications/Ollama.app/Contents/MacOS/Ollama", RSSBytes: 200 * MIB, CPUTimeNS: 100, HasCPU: true},
		{PID: 31, PPID: 30, StartTicks: 301, Name: "ollama-runner", Executable: "/usr/local/bin/ollama-runner", RSSBytes: 4 * GIB, CPUTimeNS: 100, HasCPU: true},
		// Multi-process Chrome grouped via outermost .app bundle.
		{PID: 40, StartTicks: 400, Name: "Google Chrome", Executable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", RSSBytes: 900 * MIB, CPUTimeNS: 100, HasCPU: true},
		{PID: 41, StartTicks: 401, Name: "Google Chrome Helper (Renderer)", Executable: "/Applications/Google Chrome.app/Contents/Frameworks/Google Chrome Framework.framework/Helpers/Google Chrome Helper (Renderer).app/Contents/MacOS/Google Chrome Helper (Renderer)", RSSBytes: 1500 * MIB, CPUTimeNS: 100, HasCPU: true},
		// Non-AI process using NVIDIA VRAM.
		{PID: 50, StartTicks: 500, Name: "blender", Executable: "/usr/bin/blender", RSSBytes: 400 * MIB, CPUTimeNS: 100, HasCPU: true},
		// Recycled PID (StartTicks changes between pass1 and pass2) must not trigger false CPU spike.
		{PID: 60, StartTicks: 600, Name: "shortcmd", Executable: "/usr/local/bin/shortcmd", RSSBytes: 50 * MIB, CPUTimeNS: 0, HasCPU: true},
		// Explicitly excluded PID.
		{PID: 70, StartTicks: 700, Name: "llama-server", Executable: "/usr/local/bin/llama-server", RSSBytes: 4 * GIB, CPUTimeNS: 0, HasCPU: true},
	}

	pass2 := make([]rawProcSample, len(pass1))
	copy(pass2, pass1)
	for i := range pass2 {
		switch pass2[i].PID {
		case 14:
			// 280ms CPU over 200ms wall = 140% of 1 core (14% on 10 cores) -> high_cpu.
			pass2[i].CPUTimeNS += int64(280 * time.Millisecond)
		case 60:
			pass2[i].StartTicks = 999 // different process reused PID 60
			pass2[i].CPUTimeNS += int64(500 * time.Millisecond)
		}
	}

	gpuMem := map[int]int64{
		31: 6 * GIB,
		50: 2 * GIB,
	}

	opts := ProcessInterferenceOptions{
		TotalMemoryBytes:     32 * GIB,
		AvailableMemoryBytes: 20 * GIB, // normal headroom -> threshold ~1.92 GiB
		LogicalCPUs:          10,
		ExcludePIDs:          []int{70},
	}
	report := analyzeProcessInterference(pass1, pass2, wallNS, gpuMem, opts, 200*time.Millisecond)
	if report["status"] != "ok" {
		t.Fatalf("status=%v want ok", report["status"])
	}
	procs := asMapSlice(report["processes"])
	if len(procs) != 5 {
		t.Fatalf("expected 5 matched groups, got %d: %+v", len(procs), procs)
	}

	// Order: AI runtimes first (Ollama with GPU mem before mlx-lm), then GPU mem (Blender), then remaining by impact.
	if procs[0]["name"] != "Ollama" {
		t.Fatalf("procs[0]=%v want Ollama", procs[0]["name"])
	}
	ollamaReasons := asStringSlice(procs[0]["reasons"])
	for _, want := range []string{"ai_runtime", "gpu_memory", "high_memory"} {
		if !slices.Contains(ollamaReasons, want) {
			t.Fatalf("Ollama reasons=%v missing %q", ollamaReasons, want)
		}
	}
	if procs[0]["process_count"] != 2 {
		t.Fatalf("Ollama process_count=%v want 2", procs[0]["process_count"])
	}

	if procs[1]["name"] != "mlx-lm" {
		t.Fatalf("procs[1]=%v want mlx-lm", procs[1]["name"])
	}
	if procs[2]["name"] != "Blender" {
		t.Fatalf("procs[2]=%v want Blender (gpu_memory)", procs[2]["name"])
	}

	byName := map[string]map[string]any{}
	for _, p := range procs {
		byName[asString(p["name"])] = p
	}
	if chrome, ok := byName["Google Chrome"]; !ok || chrome["process_count"] != 2 || !slices.Contains(asStringSlice(chrome["reasons"]), "high_memory") {
		t.Fatalf("expected grouped Google Chrome with high_memory, got %+v", chrome)
	}
	if spot, ok := byName["corespotlightd"]; !ok || !slices.Contains(asStringSlice(spot["reasons"]), "high_cpu") {
		t.Fatalf("expected corespotlightd with high_cpu, got %+v", spot)
	}
	for _, forbidden := range []string{"inferyard", "WindowServer", "mds_stores", "shortcmd", "llama.cpp", "python3"} {
		if _, found := byName[forbidden]; found {
			t.Fatalf("unexpected excluded/benign process %q in %+v", forbidden, procs)
		}
	}
}

func TestAdaptiveMemoryThresholdAndTruncation(t *testing.T) {
	// Normal 16 GiB host with 10 GiB free -> threshold 1 GiB (700 MiB not flagged).
	// Tight 16 GiB host with 3 GiB free -> threshold 512 MiB (700 MiB flagged).
	sample := []rawProcSample{
		{PID: 100, StartTicks: 1, Name: "Edge", Executable: "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge", RSSBytes: 700 * MIB},
	}
	normal := analyzeProcessInterference(sample, sample, int64(200*time.Millisecond), nil, ProcessInterferenceOptions{
		TotalMemoryBytes:     16 * GIB,
		AvailableMemoryBytes: 10 * GIB,
		LogicalCPUs:          8,
	}, 200*time.Millisecond)
	if len(asMapSlice(normal["processes"])) != 0 {
		t.Fatalf("expected 0 items when memory has headroom, got %+v", normal["processes"])
	}

	tight := analyzeProcessInterference(sample, sample, int64(200*time.Millisecond), nil, ProcessInterferenceOptions{
		TotalMemoryBytes:     16 * GIB,
		AvailableMemoryBytes: 3 * GIB,
		LogicalCPUs:          8,
	}, 200*time.Millisecond)
	if len(asMapSlice(tight["processes"])) != 1 {
		t.Fatalf("expected 1 item when memory is tight, got %+v", tight["processes"])
	}

	// Verify top-8 cap & truncated flag.
	many := make([]rawProcSample, 0, 12)
	for i := range 12 {
		many = append(many, rawProcSample{
			PID:        200 + i,
			StartTicks: int64(200 + i),
			Name:       fmt.Sprintf("heavy-%02d", i),
			Executable: fmt.Sprintf("/usr/local/bin/heavy-%02d", i),
			RSSBytes:   int64(2+i) * GIB,
		})
	}
	capped := analyzeProcessInterference(many, many, int64(200*time.Millisecond), nil, ProcessInterferenceOptions{
		TotalMemoryBytes: 32 * GIB,
		LogicalCPUs:      8,
	}, 200*time.Millisecond)
	if len(asMapSlice(capped["processes"])) != processInterferenceMaxItems {
		t.Fatalf("len(processes)=%d want %d", len(asMapSlice(capped["processes"])), processInterferenceMaxItems)
	}
	if capped["total_matched"] != 12 || capped["truncated"] != true {
		t.Fatalf("expected total_matched=12 truncated=true, got %+v", capped)
	}
}

func TestParseNVIDIAComputeAppsByPIDAndUnavailableFallback(t *testing.T) {
	parsed := parseNVIDIAComputeAppsByPID("100, 1024\n100, 512\n200, 2048\nbad, line\n300, [N/A]\n")
	if parsed[100] != 1536*MIB || parsed[200] != 2048*MIB || len(parsed) != 2 {
		t.Fatalf("unexpected parsed GPU map: %+v", parsed)
	}

	prevSample := sampleProcessesPlatformFunc
	prevGPU := sampleGPUComputeAppsFunc
	t.Cleanup(func() {
		sampleProcessesPlatformFunc = prevSample
		sampleGPUComputeAppsFunc = prevGPU
	})
	sampleProcessesPlatformFunc = func(context.Context, bool) ([]rawProcSample, error) {
		return nil, errors.New("denied")
	}
	sampleGPUComputeAppsFunc = func(context.Context) map[int]int64 { return nil }

	res := InspectProcessInterference(context.Background(), ProcessInterferenceOptions{SampleWindow: 5 * time.Millisecond})
	if res["status"] != "unavailable" || len(asMapSlice(res["processes"])) != 0 {
		t.Fatalf("expected unavailable empty report, got %+v", res)
	}
}

func TestInspectProcessInterferenceRealHostSmoke(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("unsupported OS")
	}
	res := InspectProcessInterference(context.Background(), ProcessInterferenceOptions{
		SampleWindow:     30 * time.Millisecond,
		TotalMemoryBytes: 16 * GIB,
	})
	if res["status"] != "ok" {
		t.Fatalf("expected ok status on supported host, got %+v", res)
	}
}

func TestAIRuntimeArgvIgnoresClientFlagsAndSeparatesIndependentTrees(t *testing.T) {
	wallNS := int64(200 * time.Millisecond)
	pass1 := []rawProcSample{
		// Ordinary client script with --provider ollama must NOT be flagged as Ollama.
		{PID: 40001, PPID: 1000, StartTicks: 100, Name: "python3", Executable: "/usr/bin/python3", Argv: []string{"python3", "client.py", "--provider", "ollama"}, RSSBytes: 40 * MIB, SameUser: true},
		// Heavy training job + its own worker child share one process tree -> one group targeting root 41001.
		{PID: 41001, PPID: 1000, StartTicks: 101, Name: "python3", Executable: "/usr/bin/python3", Argv: []string{"python3", "train.py"}, RSSBytes: 3 * GIB, SameUser: true},
		{PID: 41003, PPID: 41001, StartTicks: 103, Name: "python3", Executable: "/usr/bin/python3", Argv: []string{"python3", "train.py", "--worker"}, RSSBytes: 2 * GIB, SameUser: true},
		// Unrelated low-memory backup job must NOT be merged into 41001's group or targets.
		{PID: 41002, PPID: 1000, StartTicks: 102, Name: "python3", Executable: "/usr/bin/python3", Argv: []string{"python3", "backup.py"}, RSSBytes: 10 * MIB, SameUser: true},
	}
	report := analyzeProcessInterference(pass1, pass1, wallNS, nil, ProcessInterferenceOptions{
		TotalMemoryBytes:     32 * GIB,
		AvailableMemoryBytes: 20 * GIB,
		LogicalCPUs:          8,
	}, 200*time.Millisecond)
	procs := asMapSlice(report["processes"])
	if len(procs) != 1 {
		t.Fatalf("expected only train.py tree to be matched, got %+v", procs)
	}
	if procs[0]["name"] != "python3" || procs[0]["group_key"] != "proc:python3:41001" {
		t.Fatalf("unexpected matched process: %+v", procs[0])
	}
	if slices.Contains(asStringSlice(procs[0]["reasons"]), "ai_runtime") {
		t.Fatalf("ordinary python3 client/trainer should not be marked ai_runtime: %+v", procs[0])
	}
	targets := asMapSlice(procs[0]["targets"])
	if len(targets) != 1 || targets[0]["pid"] != 41001 || targets[0]["start_ticks"] != int64(101) {
		t.Fatalf("expected only tree root 41001 in targets (must exclude 41002), got %+v", targets)
	}
}

func TestMacOSPythonAppFrameworkScriptsStayIsolated(t *testing.T) {
	const pyAppExe = "/Library/Frameworks/Python.framework/Versions/3.12/Resources/Python.app/Contents/MacOS/Python"
	wallNS := int64(200 * time.Millisecond)
	pass1 := []rawProcSample{
		{PID: 3029, PPID: 1000, StartTicks: 301, Name: "Python", Executable: pyAppExe, Argv: []string{pyAppExe, "-m", "mlx_lm.server"}, RSSBytes: 200 * MIB, SameUser: true},
		{PID: 3030, PPID: 1000, StartTicks: 302, Name: "Python", Executable: pyAppExe, Argv: []string{pyAppExe, "backup.py"}, RSSBytes: 10 * MIB, SameUser: true},
		{PID: 3031, PPID: 1000, StartTicks: 303, Name: "Python", Executable: pyAppExe, Argv: []string{pyAppExe, "client.py", "--provider", "ollama"}, RSSBytes: 10 * MIB, SameUser: true},
	}
	report := analyzeProcessInterference(pass1, pass1, wallNS, nil, ProcessInterferenceOptions{
		TotalMemoryBytes:     32 * GIB,
		AvailableMemoryBytes: 20 * GIB,
		LogicalCPUs:          8,
	}, 200*time.Millisecond)
	procs := asMapSlice(report["processes"])
	if len(procs) != 1 {
		t.Fatalf("expected only mlx-lm server to match, got %+v", procs)
	}
	if procs[0]["name"] != "mlx-lm" || procs[0]["group_key"] != "ai:mlx-lm:3029" {
		t.Fatalf("expected isolated mlx-lm tree group, got %+v", procs[0])
	}
	targets := asMapSlice(procs[0]["targets"])
	if len(targets) != 1 || targets[0]["pid"] != 3029 || targets[0]["start_ticks"] != int64(301) {
		t.Fatalf("expected only PID 3029 in targets (must never include backup.py 3030), got %+v", targets)
	}
}
