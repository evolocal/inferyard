package core

import (
	"strings"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/l10n"
)

func polystrataProvider() EngineCatalogProvider {
	sourceArtifact := artifactFromCatalog("engine-polystrata", "source", "PolyStrata v0.2.20-poly.5", "v0.2.20-poly.5")
	build := func(id, platform, variant, outFlag, backend, noteKey string) EnginePlatformBuild {
		arts := []EngineArtifact{sourceArtifact}
		if pb, ok := polystrataPrebuiltArtifact(platform); ok {
			arts = append(arts, pb)
		}
		cmd := "inferyard engine prepare-polystrata --engine-only --out " + outFlag + " --backend " + backend
		if spec, ok := defaultPolystrataPrebuilt(platform); ok {
			cmd += " --prebuilt-source " + spec.URL
		}
		return EnginePlatformBuild{ID: id, Platform: platform, Variant: variant, AcquireMode: EngineAcquireManagedSetup, Artifacts: arts, InstallCommand: cmd, Note: l10n.TR(noteKey)}
	}
	return StaticEngineProvider{Family: EngineFamilyCatalog{
		ID: "polystrata", Name: "PolyStrata", Description: l10n.TR("core.engine_catalog.description.polystrata"),
		ModelFormat: "gguf", HomepageURL: "https://github.com/simplexai-labs/PolyStrata",
		ReleasesURL: "https://github.com/simplexai-labs/PolyStrata/releases", SupportsWizard: true,
		Releases: []EngineRelease{{
			ID: "polystrata-v0.2.20-poly.5", Version: "v0.2.20-poly.5", Revision: "v0.2.20-poly.5",
			Distribution: "simplexai-labs", Channel: ReleaseStable, Recommended: true,
			ReleaseURL: "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.20-poly.5",
			Builds: []EnginePlatformBuild{
				build("engine-polystrata-macos-arm64", "darwin/arm64", "Apple Silicon (Metal)", "./polystrata", "metal", "core.engine_catalog.note.polystrata_macos"),
				build("engine-polystrata-win-x64", "windows/amd64", "NVIDIA CUDA", `.\polystrata`, "cuda", "core.engine_catalog.note.polystrata_win"),
				build("engine-polystrata-linux-x64", "linux/amd64", "NVIDIA CUDA", "./polystrata", "cuda", "core.engine_catalog.note.polystrata_linux"),
			},
		}},
	}}
}

func strataTerminalBuild(platform, variantKey, noteKey string) EnginePlatformBuild {
	var artifacts []EngineArtifact
	if artifact, ok := strataPinnedTerminals[platform]; ok {
		artifact.Label, artifact.URL = l10n.TR("core.engine_catalog.artifact.strata_terminal"), strataCatalogDownload+artifact.Filename
		artifacts = []EngineArtifact{
			artifact,
			{Role: "update_feed", Label: l10n.TR("core.engine_catalog.artifact.strata_feed"), Version: StrataCatalogVersion, Filename: "strata-feed.json", URL: strataCatalogDownload + "strata-feed.json"},
		}
	}
	return EnginePlatformBuild{
		ID: "engine-strata-" + strings.ReplaceAll(platform, "/", "-"), Platform: platform,
		Variant: l10n.TR(variantKey), AcquireMode: EngineAcquireManagedSetup, Artifacts: artifacts,
		InstallCommand: "inferyard engine prepare-strata --out ./strata", Note: l10n.TR(noteKey),
	}
}

func strataProvider() EngineCatalogProvider {
	return StaticEngineProvider{Family: EngineFamilyCatalog{
		ID: "strata", Name: "Strata", Description: l10n.TR("core.engine_catalog.description.strata"),
		ModelFormat: "strata", HomepageURL: strataCatalogHomepage, ReleasesURL: strataCatalogReleases, SupportsWizard: true,
		Releases: []EngineRelease{{
			ID: "strata-v0.2.26", Version: StrataCatalogVersion, Revision: StrataCatalogVersion,
			Distribution: "Niko1221", Channel: ReleaseStable, Recommended: true, ReleaseURL: strataCatalogTagURL,
			Builds: []EnginePlatformBuild{
				strataTerminalBuild("darwin/arm64", "core.engine_catalog.variant.strata_macos", "core.engine_catalog.note.strata_macos"),
				strataTerminalBuild("linux/amd64", "core.engine_catalog.variant.strata_linux", "core.engine_catalog.note.strata_linux"),
				strataTerminalBuild("windows/amd64", "core.engine_catalog.variant.strata_windows", "core.engine_catalog.note.strata_win"),
			},
		}},
	}}
}

func mlxLMProvider() EngineCatalogProvider {
	extraPkgs := provisioning.ManagedVenvInstallPackages("mlx-lm")
	installCmd := "uv venv ~/.venvs/mlx-lm --python " + provisioning.DefaultManagedVenvPython +
		" && uv pip install --python ~/.venvs/mlx-lm/bin/python mlx-lm==" + provisioning.MLXLMVersion +
		" mlx==" + provisioning.MLXRuntimeVersion +
		" mlx-vlm==" + provisioning.MLXVLMVersion
	if len(extraPkgs) > 0 {
		installCmd += " " + strings.Join(extraPkgs, " ")
	}
	return StaticEngineProvider{Family: EngineFamilyCatalog{
		ID: "mlx-lm", Name: "mlx-lm", Description: l10n.TR("core.engine_catalog.description.mlx_lm"),
		ModelFormat: "directory", HomepageURL: "https://github.com/ml-explore/mlx-lm",
		ReleasesURL: "https://pypi.org/project/mlx-lm/#history", SupportsWizard: true,
		Releases: []EngineRelease{{
			ID: "mlx-lm-0.32.2", Version: provisioning.MLXLMVersion, Revision: provisioning.MLXLMVersion, Distribution: "PyPI",
			Channel: ReleaseStable, Recommended: true, ReleaseURL: "https://pypi.org/project/mlx-lm/" + provisioning.MLXLMVersion + "/",
			Builds: []EnginePlatformBuild{{
				ID: "engine-mlx-lm-macos-arm64", Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv,
				Artifacts: []EngineArtifact{
					artifactFromCatalog("engine-mlx-lm", "engine", "mlx-lm", provisioning.MLXLMVersion),
					artifactFromCatalog("runtime-mlx", "runtime", "mlx", provisioning.MLXRuntimeVersion),
					artifactFromCatalog("runtime-mlx-vlm", "runtime", "mlx-vlm", provisioning.MLXVLMVersion),
				},
				ManagedSpec:    &EngineManagedVenvSpec{Python: provisioning.DefaultManagedVenvPython, WheelURLs: provisioning.ManagedVenvInstallWheelURLs("mlx-lm"), Packages: extraPkgs},
				InstallCommand: installCmd,
				Note:           l10n.TR("core.engine_catalog.note.python_venv_register"),
			}},
		}},
	}}
}

func vllmProvider() EngineCatalogProvider {
	tagURL := "https://github.com/vllm-project/vllm/releases/tag/v0.31.0"
	linuxCmd := "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python vllm==0.31.0"
	relArt := []EngineArtifact{{Role: "release_page", Label: l10n.TRf("core.engine_catalog.artifact.release_page", "version", "vLLM v0.31.0"), Version: "v0.31.0", URL: tagURL}}
	return StaticEngineProvider{Family: EngineFamilyCatalog{
		ID: "vllm", Name: "vLLM", Description: l10n.TR("core.engine_catalog.description.vllm"),
		ModelFormat: "directory", HomepageURL: "https://github.com/vllm-project/vllm",
		ReleasesURL: "https://github.com/vllm-project/vllm/releases", SupportsWizard: true,
		Releases: []EngineRelease{{
			ID: "vllm-0.31.0", Version: "0.31.0", Revision: "v0.31.0", Distribution: "GitHub",
			Channel: ReleaseStable, Recommended: true, ReleaseURL: tagURL,
			Builds: []EnginePlatformBuild{
				{
					ID: "engine-vllm-macos-arm64", Platform: "darwin/arm64", Variant: "CPU + vllm-metal", AcquireMode: EngineAcquireManagedVenv,
					Artifacts:      []EngineArtifact{artifactFromCatalog("engine-vllm", "engine", "vLLM (CPU)", "v0.31.0"), artifactFromCatalog("engine-vllm-metal", "plugin", "vllm-metal", "0.31.0")},
					ManagedSpec:    &EngineManagedVenvSpec{Python: "3.12", WheelURLs: []string{catalogEntryOrPanic("engine-vllm").URL, catalogEntryOrPanic("engine-vllm-metal").URL}},
					InstallCommand: "uv venv ~/.venvs/vllm --python 3.12 && uv pip install --python ~/.venvs/vllm/bin/python vllm-0.31.0+cpu-cp312-cp312-macosx_11_0_arm64.whl vllm_metal-0.31.0-cp312-cp312-macosx_15_0_arm64.whl",
					Note:           l10n.TR("core.engine_catalog.note.python_venv_register"),
				},
				{ID: "engine-vllm-linux-x64", Platform: "linux/amd64", Variant: "CUDA", AcquireMode: EngineAcquireManagedVenv, Artifacts: relArt, ManagedSpec: &EngineManagedVenvSpec{Python: "3.12", Packages: []string{"vllm==0.31.0"}}, InstallCommand: linuxCmd},
				{ID: "engine-vllm-linux-arm64", Platform: "linux/arm64", Variant: "CUDA / CPU", AcquireMode: EngineAcquireExternalPage, Artifacts: relArt, InstallCommand: linuxCmd},
			},
		}},
	}}
}

func ninferProvider() EngineCatalogProvider {
	builds := make([]EnginePlatformBuild, 0, 4)
	for _, g := range []struct{ series, sm string }{{"40", "sm_89"}, {"50", "sm_120"}, {"30", "sm_86"}, {"20", "sm_75"}} {
		builds = append(builds, catalogBuild(
			"engine-ninfer-win-cuda-rtx"+g.series+"-x64", "windows/amd64", "CUDA 13.2 · RTX "+g.series+" ("+g.sm+")",
			EngineAcquireDirect, "ninfer-kvmem-server (RTX "+g.series+")", "0.19.ninfer1", "core.engine_catalog.note.ninfer_win_cuda",
		))
	}
	return StaticEngineProvider{Family: EngineFamilyCatalog{
		ID: "ninfer", Name: "NInfer", Description: l10n.TR("core.engine_catalog.description.ninfer"),
		ModelFormat: "ninfer", HomepageURL: "https://github.com/kvmem/kvmem",
		ReleasesURL: "https://github.com/kvmem/kvmem/releases", SupportsWizard: true,
		Releases: []EngineRelease{{
			ID: "ninfer-0.19.ninfer1", Version: "0.19.ninfer1", Revision: "v0.19.1", Distribution: "KVMem",
			Channel: ReleaseStable, Recommended: true, ReleaseURL: "https://github.com/kvmem/kvmem/releases/tag/v0.19.1", Builds: builds,
		}},
	}}
}

func omlxProvider() EngineCatalogProvider {
	entry := catalogEntryOrPanic("engine-omlx")
	return StaticEngineProvider{Family: EngineFamilyCatalog{
		ID: "omlx", Name: "oMLX", Description: l10n.TR("core.engine_catalog.description.omlx"),
		ModelFormat: "directory", HomepageURL: "https://github.com/jundot/omlx",
		ReleasesURL: "https://github.com/jundot/omlx/releases", SupportsWizard: true,
		Releases: []EngineRelease{{
			ID: "omlx-0.8.5", Version: "0.8.5", Revision: "0.8.5", Distribution: "GitHub",
			Channel: ReleaseStable, Recommended: true, ReleaseURL: "https://github.com/jundot/omlx/releases/tag/v0.8.5",
			Builds: []EnginePlatformBuild{{
				ID: "engine-omlx-macos-arm64", Platform: "darwin/arm64", Variant: "Python venv", AcquireMode: EngineAcquireManagedVenv,
				Artifacts:      []EngineArtifact{artifactFromCatalog("engine-omlx", "engine", "oMLX", "0.8.5")},
				ManagedSpec:    &EngineManagedVenvSpec{Python: "3.12", WheelURLs: []string{entry.URL}},
				InstallCommand: "uv venv ~/.venvs/omlx --python 3.12 && uv pip install --python ~/.venvs/omlx/bin/python " + entry.URL,
				Note:           l10n.TR("core.engine_catalog.note.python_venv_register"),
			}},
		}},
	}}
}
