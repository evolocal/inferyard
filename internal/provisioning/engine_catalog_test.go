package provisioning

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/engines"
)

func TestManagedVenvHelpers(t *testing.T) {
	mlxWheels := ManagedVenvInstallWheelURLs("mlx-lm")
	wantMLX := []string{MLXLMWheelURL, MLXRuntimeWheelURL, MLXVLMWheelURL}
	if !slices.Equal(mlxWheels, wantMLX) {
		t.Fatalf("ManagedVenvInstallWheelURLs(mlx-lm) = %v, want %v", mlxWheels, wantMLX)
	}
	if got := ManagedVenvInstallPackages("mlx-lm"); !slices.Equal(got, []string{"tiktoken"}) {
		t.Fatalf("ManagedVenvInstallPackages(mlx-lm) = %v, want [tiktoken]", got)
	}
	if got := ManagedVenvInstallPackages("vllm"); len(got) != 0 {
		t.Fatalf("ManagedVenvInstallPackages(vllm) = %v, want empty", got)
	}
	if got := MLXVLMRepairWheelURLs(); !slices.Equal(got, []string{MLXVLMWheelURL}) {
		t.Fatalf("MLXVLMRepairWheelURLs() = %v, want [%s]", got, MLXVLMWheelURL)
	}
	if got := MLXVLMRepairPackages(); !slices.Equal(got, []string{"tiktoken"}) {
		t.Fatalf("MLXVLMRepairPackages() = %v, want [tiktoken]", got)
	}

	cases := []struct {
		family, ver string
		want        []string
	}{
		{"mlx-lm", "0.32.2", []string{"mlx-lm==0.32.2", "mlx-vlm>=" + engines.MinMLXVLMVersion, "tiktoken"}},
		{"mlx-lm", "v0.33.0", []string{"mlx-lm==0.33.0", "mlx-vlm>=" + engines.MinMLXVLMVersion, "tiktoken"}},
		{"mlx-lm", "", []string{"mlx-lm", "mlx-vlm>=" + engines.MinMLXVLMVersion, "tiktoken"}},
		{"vllm", "0.31.0", []string{"vllm==0.31.0"}},
		{"vllm", "", []string{"vllm"}},
		{"omlx", "0.8.5", []string{"omlx==0.8.5"}},
	}
	for _, tc := range cases {
		if got := ManagedVenvUpgradePackages(tc.family, tc.ver); !slices.Equal(got, tc.want) {
			t.Errorf("ManagedVenvUpgradePackages(%q, %q) = %v, want %v", tc.family, tc.ver, got, tc.want)
		}
	}
}

func TestResolveAutoInstallEngineMatrix(t *testing.T) {
	t.Run("Qwen4 GGUF platform matrix", func(t *testing.T) {
		mac := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			CatalogID: "model-qwen4-35b-a3b-q4km", Format: "gguf", Architecture: "Qwen4-MoE",
			GOOS: "darwin", GOARCH: "arm64", HasMetal: true,
		})
		if mac.Family != "llama-cpp" || !mac.RequiresQwen4 || mac.Build.ManualOnly ||
			mac.Build.InstallMode != AutoEngineInstallDirect || mac.Build.BuildID != "engine-upstream-b12973-macos-arm64" {
			t.Fatalf("unexpected mac Qwen4 GGUF resolution: %+v", mac)
		}

		linCUDA := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			CatalogID: "model-qwen4-35b-a3b-q4km", Format: "gguf", Architecture: "Qwen4-MoE",
			GOOS: "linux", GOARCH: "amd64", HasCUDA: true,
		})
		if linCUDA.Build.ManualOnly || linCUDA.Build.BuildID != "engine-upstream-b12973-linux-cuda-x64" || len(linCUDA.Build.RuntimeSources) != 2 {
			t.Fatalf("unexpected linux CUDA Qwen4 GGUF resolution: %+v", linCUDA)
		}

		linCPU := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			CatalogID: "model-qwen4-35b-a3b-q4km", Format: "gguf", Architecture: "Qwen4-MoE",
			GOOS: "linux", GOARCH: "amd64",
		})
		if linCPU.Build.ManualOnly || linCPU.Build.BuildID != "engine-upstream-b12973-linux-x64" || len(linCPU.Build.RuntimeSources) != 0 {
			t.Fatalf("unexpected linux CPU Qwen4 GGUF resolution: %+v", linCPU)
		}

		win := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			CatalogID: "model-qwen4-35b-a3b-q4km", Format: "gguf", Architecture: "Qwen4-MoE",
			GOOS: "windows", GOARCH: "amd64", HasCUDA: true,
		})
		if !win.Build.ManualOnly || win.Build.InstallMode != AutoEngineInstallManual || win.Build.ReleaseID != UpstreamLlamaB12973ReleaseID {
			t.Fatalf("expected manual_only for Windows Qwen4 GGUF, got %+v", win)
		}
	})

	t.Run("Standard and Prism GGUF builds", func(t *testing.T) {
		winCUDA := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			CatalogID: "model-qwen3-8b-q4km", Format: "gguf", GOOS: "windows", GOARCH: "amd64", HasCUDA: true,
		})
		if winCUDA.Build.ManualOnly || winCUDA.Build.BuildID != "engine-windows-cuda-x64" ||
			winCUDA.Build.Profile != pinnedWinRelease+"-win-cuda-12.4-x64" || len(winCUDA.Build.RuntimeSources) != 1 {
			t.Fatalf("unexpected Windows CUDA standard GGUF resolution: %+v", winCUDA)
		}

		winCPU := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "gguf", Name: "Qwen3-4B-Q4_K_M.gguf", GOOS: "windows", GOARCH: "amd64",
		})
		if winCPU.Build.ManualOnly || winCPU.Build.BuildID != "engine-windows-x64" ||
			winCPU.Build.Profile != pinnedWinRelease+"-win-cpu-x64" {
			t.Fatalf("unexpected Windows CPU standard GGUF resolution: %+v", winCPU)
		}

		macIntel := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "gguf", Name: "Qwen3-4B.gguf", GOOS: "darwin", GOARCH: "amd64",
		})
		if macIntel.Build.ManualOnly || macIntel.Build.BuildID != "engine-macos-x64" {
			t.Fatalf("unexpected darwin/amd64 GGUF resolution: %+v", macIntel)
		}

		prismMac := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "gguf", Name: "Bonsai-8B-PTQ1_0.gguf", GOOS: "darwin", GOARCH: "arm64",
		})
		if !prismMac.RequiresPrism || prismMac.Build.BuildID != "engine-macos-arm64" || prismMac.Build.Distribution != "PrismML" {
			t.Fatalf("unexpected PrismML GGUF resolution: %+v", prismMac)
		}
	})

	t.Run("MLX and Qwen4 MLX directory models", func(t *testing.T) {
		qwen4MLX := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			CatalogID: "model-qwen4-35b-a3b-mlx-4bit", Format: "directory", Architecture: "Qwen4-MoE",
			PreferredEngine: "mlx-lm", GOOS: "darwin", GOARCH: "arm64", HasMetal: true,
		})
		if qwen4MLX.Family != "mlx-lm" || !qwen4MLX.RequiresMLXVLM || qwen4MLX.MinMLXVLMVersion != engines.MinMLXVLMVersion ||
			qwen4MLX.Build.InstallMode != AutoEngineInstallManagedVenv ||
			!slices.Contains(qwen4MLX.Build.WheelURLs, MLXVLMWheelURL) ||
			!slices.Equal(qwen4MLX.Build.Packages, ManagedVenvInstallPackages("mlx-lm")) {
			t.Fatalf("unexpected Qwen4 MLX resolution: %+v", qwen4MLX)
		}

		qwen3MLX := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			CatalogID: "model-qwen3.5-9b-mlx-4bit", Format: "directory", Architecture: "Qwen3.5",
			PreferredEngine: "mlx-lm", GOOS: "darwin", GOARCH: "arm64", HasMetal: true,
		})
		if qwen3MLX.Family != "mlx-lm" || qwen3MLX.RequiresMLXVLM || len(qwen3MLX.Build.WheelURLs) != 3 ||
			!slices.Equal(qwen3MLX.Build.Packages, ManagedVenvInstallPackages("mlx-lm")) {
			t.Fatalf("unexpected Qwen3.5 MLX resolution: %+v", qwen3MLX)
		}

		mlxOnLinux := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "directory", PreferredEngine: "mlx-lm", GOOS: "linux", GOARCH: "amd64",
		})
		if !mlxOnLinux.Build.ManualOnly {
			t.Fatalf("expected manual_only for mlx-lm on linux, got %+v", mlxOnLinux)
		}
	})

	t.Run("vLLM, NInfer, PolyStrata, Strata", func(t *testing.T) {
		vllmLinux := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "directory", PreferredEngine: "vllm", GOOS: "linux", GOARCH: "amd64", HasCUDA: true,
		})
		if vllmLinux.Build.ManualOnly || vllmLinux.Build.InstallMode != AutoEngineInstallManagedVenv ||
			!slices.Equal(vllmLinux.Build.Packages, []string{"vllm==" + VLLMVersion}) {
			t.Fatalf("unexpected vLLM linux CUDA resolution: %+v", vllmLinux)
		}

		vllmLinuxCPU := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "directory", PreferredEngine: "vllm", GOOS: "linux", GOARCH: "amd64",
		})
		if !vllmLinuxCPU.Build.ManualOnly {
			t.Fatalf("expected manual_only for vLLM linux without CUDA: %+v", vllmLinuxCPU)
		}

		ninfer40 := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "ninfer", GOOS: "windows", GOARCH: "amd64", HasCUDA: true, GPUName: "NVIDIA GeForce RTX 4090",
		})
		if ninfer40.Family != "ninfer" || ninfer40.Build.ManualOnly || ninfer40.Build.BuildID != "engine-ninfer-win-cuda-rtx40-x64" {
			t.Fatalf("unexpected NInfer RTX 40 resolution: %+v", ninfer40)
		}
		ninferUnknown := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "ninfer", GOOS: "windows", GOARCH: "amd64", HasCUDA: true, GPUName: "NVIDIA GTX 1080",
		})
		if !ninferUnknown.Build.ManualOnly {
			t.Fatalf("expected manual_only for unsupported NInfer GPU: %+v", ninferUnknown)
		}

		polyMac := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "strata_pack", PreferredEngine: "polystrata", GOOS: "darwin", GOARCH: "arm64",
		})
		if polyMac.Family != "polystrata" || polyMac.Build.InstallMode != AutoEngineInstallManagedSetup || polyMac.Build.Backend != "metal" {
			t.Fatalf("unexpected PolyStrata macOS resolution: %+v", polyMac)
		}

		strataWin := ResolveAutoInstallEngine(AutoEngineResolveRequest{
			Format: "strata_pack", PreferredEngine: "strata", GOOS: "windows", GOARCH: "amd64",
		})
		if strataWin.Family != "strata" || strataWin.Build.InstallMode != AutoEngineInstallManagedSetup || !strings.Contains(strataWin.Build.SourceURL, "strata-control") {
			t.Fatalf("unexpected Strata Windows resolution: %+v", strataWin)
		}
	})
}

func TestLlamaVersionSupportsQwen4AndRTXMatch(t *testing.T) {
	if !LlamaVersionSupportsQwen4("b12973") || !LlamaVersionSupportsQwen4("/engines/llama-cpp-b12969/llama-server") || !LlamaVersionSupportsQwen4("v1.2.0") {
		t.Fatal("expected Qwen4 support for b12973, b12969, and v1.2.0")
	}
	if LlamaVersionSupportsQwen4("prism-b12232-f702476") || LlamaVersionSupportsQwen4("b11146") || LlamaVersionSupportsQwen4("v1.0.0") || LlamaVersionSupportsQwen4("") {
		t.Fatal("expected older builds to not satisfy Qwen4")
	}
	for gpu, want := range map[string]string{
		"NVIDIA GeForce RTX 5090": "50",
		"NVIDIA GeForce RTX 4060": "40",
		"RTX 3080 Ti":             "30",
		"NVIDIA GeForce RTX 2060": "20",
		"Apple M3 Max":            "",
	} {
		if got := MatchNVIDIARTXSeries(gpu); got != want {
			t.Errorf("MatchNVIDIARTXSeries(%q) = %q, want %q", gpu, got, want)
		}
	}
}

func TestManagedVenvMLXVLMRepairPreservesReceiptMetadata(t *testing.T) {
	uvPath := writeFakeUVScript(t, `
if [ "$1" = "venv" ]; then
  venv_dir="$4"
  mkdir -p "$venv_dir/bin" "$venv_dir/lib/python3.12/site-packages"
  printf '#!/bin/sh\nexit 0\n' > "$venv_dir/bin/python3"
  chmod +x "$venv_dir/bin/python3"
  printf 'version = 3.12.7\n' > "$venv_dir/pyvenv.cfg"
  exit 0
fi
if [ "$1" = "pip" ] && [ "$2" = "install" ]; then
  py=""
  while [ $# -gt 0 ]; do
    if [ "$1" = "--python" ]; then py="$2"; shift 2; continue; fi
    case "$1" in
      *mlx_lm*)
        venv_dir="$(dirname "$(dirname "$py")")"
        mkdir -p "$venv_dir/lib/python3.12/site-packages/mlx_lm-0.32.2.dist-info"
        printf 'Metadata-Version: 2.1\nName: mlx-lm\nVersion: 0.32.2\n' > "$venv_dir/lib/python3.12/site-packages/mlx_lm-0.32.2.dist-info/METADATA"
        ;;
      *mlx_vlm*)
        venv_dir="$(dirname "$(dirname "$py")")"
        mkdir -p "$venv_dir/lib/python3.12/site-packages/mlx_vlm-0.8.4.dist-info"
        printf 'Metadata-Version: 2.1\nName: mlx-vlm\nVersion: 0.8.4\n' > "$venv_dir/lib/python3.12/site-packages/mlx_vlm-0.8.4.dist-info/METADATA"
        ;;
    esac
    shift
  done
  exit 0
fi
exit 1`)

	dest := filepath.Join(t.TempDir(), "engines", "mlx-lm-0.32.2")
	res, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: dest, Family: "mlx-lm",
		WheelURLs: []string{MLXLMWheelURL, MLXRuntimeWheelURL},
		Python:    "3.12", ReleaseID: "mlx-lm-0.32.2", BuildID: "engine-mlx-lm-macos-arm64",
		UVPath: uvPath,
	})
	if err != nil {
		t.Fatalf("fresh mlx-lm install failed: %v", err)
	}
	outDir := res["out"].(string)
	if got := engines.VenvPackageVersion(filepath.Join(outDir, "venv"), "mlx-vlm"); got != "" {
		t.Fatalf("expected no mlx-vlm before repair, got %q", got)
	}

	resRep, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: outDir, Family: "mlx-lm",
		WheelURLs: MLXVLMRepairWheelURLs(),
		Packages:  MLXVLMRepairPackages(),
		Upgrade:   true, UVPath: uvPath,
	})
	if err != nil {
		t.Fatalf("mlx-vlm repair failed: %v", err)
	}
	if resRep["version"] != "0.32.2" {
		t.Fatalf("repair changed mlx-lm version to %v, want 0.32.2", resRep["version"])
	}
	if got := engines.VenvPackageVersion(filepath.Join(outDir, "venv"), "mlx-vlm"); got != MLXVLMVersion {
		t.Fatalf("expected mlx-vlm %s after repair, got %q", MLXVLMVersion, got)
	}
	rcpt := ReadManagedEngineReceipt(outDir)
	if rcpt["source_url"] != MLXLMWheelURL || rcpt["version"] != "0.32.2" || rcpt["release_id"] != "mlx-lm-0.32.2" {
		t.Fatalf("repair corrupted receipt metadata: %+v", rcpt)
	}
	if _, err := os.Stat(filepath.Join(outDir, "installation.json")); err != nil {
		t.Fatalf("expected installation.json intact: %v", err)
	}
}

func TestManagedVenvMLXLMEnsuresTiktokenCompanionWithoutDuplicates(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "uv.log")
	uvPath := writeFakeUVScript(t, `
echo "$*" >> "`+logFile+`"
if [ "$1" = "venv" ]; then
  venv_dir="$4"
  mkdir -p "$venv_dir/bin" "$venv_dir/lib/python3.12/site-packages"
  printf '#!/bin/sh\nexit 0\n' > "$venv_dir/bin/python3"
  chmod +x "$venv_dir/bin/python3"
  printf 'version = 3.12.7\n' > "$venv_dir/pyvenv.cfg"
  exit 0
fi
if [ "$1" = "pip" ] && [ "$2" = "install" ]; then
  py=""
  while [ $# -gt 0 ]; do
    if [ "$1" = "--python" ]; then py="$2"; shift 2; continue; fi
    shift
  done
  venv_dir="$(dirname "$(dirname "$py")")"
  mkdir -p "$venv_dir/lib/python3.12/site-packages/mlx_lm-0.32.2.dist-info"
  printf 'Metadata-Version: 2.1\nName: mlx-lm\nVersion: 0.32.2\n' > "$venv_dir/lib/python3.12/site-packages/mlx_lm-0.32.2.dist-info/METADATA"
  exit 0
fi
exit 1`)

	// 1. Direct prepare-venv with only mlx-lm automatically appends tiktoken.
	destAuto := filepath.Join(t.TempDir(), "mlx-auto")
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: destAuto, Family: "mlx-lm", Packages: []string{"mlx-lm==0.32.2"}, UVPath: uvPath,
	}); err != nil {
		t.Fatalf("PrepareManagedVenv auto tiktoken failed: %v", err)
	}

	// 2. Explicit pinned tiktoken package is preserved without appending a duplicate.
	destPinned := filepath.Join(t.TempDir(), "mlx-pinned")
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: destPinned, Family: "mlx-lm", Packages: []string{"mlx-lm==0.32.2", "tiktoken==0.9.0"}, UVPath: uvPath,
	}); err != nil {
		t.Fatalf("PrepareManagedVenv pinned tiktoken failed: %v", err)
	}

	// 3. Explicit tiktoken wheel URL is preserved without appending a duplicate.
	tiktokenWheelURL := "https://example.invalid/wheels/tiktoken-0.9.0-cp312-cp312-macosx_11_0_arm64.whl"
	destWheel := filepath.Join(t.TempDir(), "mlx-wheel")
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: destWheel, Family: "mlx-lm",
		WheelURLs: []string{MLXLMWheelURL, tiktokenWheelURL},
		UVPath:    uvPath,
	}); err != nil {
		t.Fatalf("PrepareManagedVenv wheel tiktoken failed: %v", err)
	}

	// 4. Conditional PEP 508 marker requirement must not suppress unconditional companion tiktoken.
	markerReq := "tiktoken==0.9.0; python_version < '3.12'"
	destMarker := filepath.Join(t.TempDir(), "mlx-marker")
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: destMarker, Family: "mlx-lm",
		Packages: []string{"mlx-lm==0.32.2", markerReq},
		UVPath:   uvPath,
	}); err != nil {
		t.Fatalf("PrepareManagedVenv marker tiktoken failed: %v", err)
	}

	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read uv log: %v", err)
	}
	var pipLines []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.HasPrefix(line, "pip install ") {
			pipLines = append(pipLines, line)
		}
	}
	if len(pipLines) != 4 {
		t.Fatalf("expected 4 pip install calls, got %v", pipLines)
	}
	if fields := strings.Fields(pipLines[0]); !slices.Contains(fields, "tiktoken") {
		t.Fatalf("expected tiktoken auto-added to direct mlx-lm prepare-venv: %q", pipLines[0])
	}
	if fields := strings.Fields(pipLines[1]); !slices.Contains(fields, "tiktoken==0.9.0") || slices.Contains(fields, "tiktoken") {
		t.Fatalf("expected explicit tiktoken==0.9.0 without duplicate bare tiktoken: %q", pipLines[1])
	}
	if fields := strings.Fields(pipLines[2]); !slices.Contains(fields, tiktokenWheelURL) || slices.Contains(fields, "tiktoken") {
		t.Fatalf("expected explicit tiktoken wheel %q without duplicate bare tiktoken: %q", tiktokenWheelURL, pipLines[2])
	}
	if !strings.Contains(pipLines[3], markerReq) || !slices.Contains(strings.Fields(pipLines[3]), "tiktoken") {
		t.Fatalf("expected conditional marker req %q and unconditional tiktoken both passed to uv: %q", markerReq, pipLines[3])
	}
}
