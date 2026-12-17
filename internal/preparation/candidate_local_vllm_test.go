package preparation

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/config"
)

func TestCandidateCreateLocalVLLMLinuxAndPlatformGuards(t *testing.T) {
	if _, _, err := config.CheckFamilyPlatform("vllm"); err != nil {
		t.Skipf("host platform does not run FreezeInstallation(vllm): %v", err)
	}
	tmp := t.TempDir()
	vllmVenv := filepath.Join(tmp, "vllm-venv")
	vllmPy := writeBytes(t, filepath.Join(vllmVenv, "bin", "python3"), []byte("#!/bin/sh\n"), 0o755)
	vllmInst := writeTestInstallation(t, filepath.Join(vllmVenv, "installation.json"), "vllm", vllmPy, vllmVenv, []string{vllmVenv}, "", nil)
	dirModel := writeTestDirModel(t, filepath.Join(tmp, "qwen3-dir"), map[string]any{"max_position_embeddings": 32768}, nil)
	results := filepath.Join(tmp, "results")

	// 1. Linux/x64 with observed NVIDIA GPU -> backend=cuda, no --enforce-eager.
	outCUDA := filepath.Join(tmp, "vllm-linux-cuda")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: vllmInst,
		Model:        dirModel,
		Results:      results,
		Bundle:       "zh-smoke",
		Out:          outCUDA,
		System:       "Linux",
		Arch:         "x64",
		EnvSnapshot:  candStubEnv,
		NVIDIAProbe:  func(context.Context) map[string]any { return map[string]any{"status": "observed"} },
	}); err != nil {
		t.Fatalf("CreateLocalCandidates vllm Linux/x64 CUDA failed: %v", err)
	}
	cfgCUDA, err := config.LoadConfig(filepath.Join(outCUDA, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig CUDA: %v", err)
	}
	engCUDA := cfgCUDA["engine"].(map[string]any)
	if engCUDA["backend"] != "cuda" {
		t.Fatalf("Linux NVIDIA vllm backend = %v, want cuda", engCUDA["backend"])
	}
	argsCUDA, _ := stringSliceFromAny(engCUDA["startup_args"])
	if slices.Contains(argsCUDA, "--enforce-eager") {
		t.Fatalf("Linux CUDA vllm should not force --enforce-eager: %v", argsCUDA)
	}

	// 2. Linux/x64 without NVIDIA GPU -> backend=cpu, enables --enforce-eager.
	outCPU := filepath.Join(tmp, "vllm-linux-cpu")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: vllmInst,
		Model:        dirModel,
		Results:      results,
		Bundle:       "zh-smoke",
		Out:          outCPU,
		System:       "Linux",
		Arch:         "x64",
		EnvSnapshot:  candStubEnv,
		NVIDIAProbe:  func(context.Context) map[string]any { return map[string]any{"status": "unavailable"} },
	}); err != nil {
		t.Fatalf("CreateLocalCandidates vllm Linux/x64 CPU failed: %v", err)
	}
	cfgCPU, err := config.LoadConfig(filepath.Join(outCPU, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig CPU: %v", err)
	}
	engCPU := cfgCPU["engine"].(map[string]any)
	if engCPU["backend"] != "cpu" {
		t.Fatalf("Linux CPU vllm backend = %v, want cpu", engCPU["backend"])
	}
	argsCPU, _ := stringSliceFromAny(engCPU["startup_args"])
	if !slices.Contains(argsCPU, "--enforce-eager") {
		t.Fatalf("Linux CPU vllm should include --enforce-eager: %v", argsCPU)
	}

	// 3. Darwin/arm64 stays metal + --enforce-eager (vllm-metal unchanged).
	outDarwin := filepath.Join(tmp, "vllm-darwin")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: vllmInst,
		Model:        dirModel,
		Results:      results,
		Bundle:       "zh-smoke",
		Out:          outDarwin,
		System:       "Darwin",
		Arch:         "arm64",
		EnvSnapshot:  candStubEnv,
	}); err != nil {
		t.Fatalf("CreateLocalCandidates vllm Darwin/arm64 failed: %v", err)
	}
	cfgDarwin, err := config.LoadConfig(filepath.Join(outDarwin, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig Darwin: %v", err)
	}
	engDarwin := cfgDarwin["engine"].(map[string]any)
	if engDarwin["backend"] != "metal" {
		t.Fatalf("Darwin vllm backend = %v, want metal", engDarwin["backend"])
	}
	argsDarwin, _ := stringSliceFromAny(engDarwin["startup_args"])
	if !slices.Contains(argsDarwin, "--enforce-eager") {
		t.Fatalf("Darwin vllm should keep --enforce-eager: %v", argsDarwin)
	}

	// 4. Windows/x64 and Linux/arm64 remain forbidden for vllm.
	for _, tc := range []struct {
		name string
		sys  string
		arch string
	}{
		{name: "windows-x64", sys: "Windows", arch: "x64"},
		{name: "linux-arm64", sys: "Linux", arch: "arm64"},
	} {
		_, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
			Installation: vllmInst,
			Model:        dirModel,
			Results:      results,
			Bundle:       "zh-smoke",
			Out:          filepath.Join(tmp, "vllm-"+tc.name),
			System:       tc.sys,
			Arch:         tc.arch,
			EnvSnapshot:  candStubEnv,
		})
		candRequirePrepReason(t, err, "unsupported_platform")
	}
}

func TestBindFormatListenerIdentityForOSVLLM(t *testing.T) {
	srcLinux, idLinux := bindFormatListenerIdentityForOS("linux", "vllm", "127.0.0.1", 8000, 4242, "linux:tcp:127.0.0.1:8000:pid:4242")
	if srcLinux != "psutil:TCP:LISTEN:pid" || idLinux != "linux:tcp:127.0.0.1:8000:pid:4242" {
		t.Fatalf("linux vllm listener = (%q, %q), want psutil", srcLinux, idLinux)
	}

	srcDarwin, idDarwin := bindFormatListenerIdentityForOS("darwin", "vllm", "127.0.0.1", 8000, 4242, "ignored")
	if srcDarwin != "lsof:TCP:LISTEN:pid" || idDarwin != "macos:tcp:127.0.0.1:8000:pid:4242" {
		t.Fatalf("darwin vllm listener = (%q, %q), want lsof macos", srcDarwin, idDarwin)
	}

	srcMLX, _ := bindFormatListenerIdentityForOS("linux", "mlx-lm", "127.0.0.1", 8000, 4242, "raw")
	if srcMLX != "lsof:TCP:LISTEN:pid" {
		t.Fatalf("darwin-only mlx-lm listener source = %q, want lsof:TCP:LISTEN:pid", srcMLX)
	}
}
