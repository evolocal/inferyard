package core

import (
	"cmp"
	"inferyard/studio/internal/l10n"
	"net/url"
	"path"
)

const (
	StrataCatalogVersion  = "v0.2.26"
	strataCatalogHomepage = "https://github.com/Niko1221/Strata"
	strataCatalogReleases = "https://github.com/Niko1221/Strata/releases"
	strataCatalogTagURL   = "https://github.com/Niko1221/Strata/releases/tag/v0.2.26"
	strataCatalogDownload = "https://github.com/Niko1221/Strata/releases/download/v0.2.26/"
)

var strataPinnedTerminals = map[string]EngineArtifact{
	"darwin/arm64":  {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74-macos-arm64.tar.gz", Bytes: 43619808, SHA256: "2af3bf02d75b07cbc6f9ec0cea8fac41ffafb486ee0f50b91d7567affb8b1bc9"},
	"linux/amd64":   {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74.1-linux-x86_64.tar.gz", Bytes: 96458643, SHA256: "62de4006570bc270df2aae22432e78506812d99f9cfd2062d8d7d6798b12f7bd"},
	"windows/amd64": {Role: "engine", Version: StrataCatalogVersion, Filename: "strata-control-0.1.74.1-windows-x86_64.zip", Bytes: 63424306, SHA256: "ffc4848e65bacccc64487d9a1e0db330e5406edf2dfc8371828b916585f8cc68"},
}

func DefaultEngineCatalog() *EngineCatalogRegistry {
	return cachedDefaultEngineCatalog()
}

func catalogEntryOrPanic(id string) CatalogEntry {
	entry, ok := CatalogEntryByID(id)
	if !ok {
		panic("missing catalog entry: " + id)
	}
	return entry
}

func urlFilename(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Path == "" {
		return ""
	}
	if base := path.Base(u.Path); base != "." && base != "/" {
		return base
	}
	return ""
}

func artifactFromCatalog(id, role, label, version string) EngineArtifact {
	entry := catalogEntryOrPanic(id)
	return EngineArtifact{
		Role: role, Label: label, Version: cmp.Or(version, entry.Revision),
		Filename: urlFilename(entry.URL), URL: entry.URL, Bytes: entry.Bytes, SHA256: entry.SHA256,
	}
}

func trOpt(key string) string {
	if key == "" {
		return ""
	}
	return l10n.TR(key)
}

func catalogBuild(id, platform, variant string, mode EngineAcquireMode, label, version, noteKey string, extra ...EngineArtifact) EnginePlatformBuild {
	entry := catalogEntryOrPanic(id)
	return EnginePlatformBuild{
		ID: id, Platform: platform, Variant: variant, AcquireMode: mode, Profile: entry.Profile,
		Artifacts: append([]EngineArtifact{artifactFromCatalog(id, "engine", label, version)}, extra...), Note: trOpt(noteKey),
	}
}

func releasePageBuild(id, platform, variant, version, releaseURL, installCmd, noteKey string) EnginePlatformBuild {
	return EnginePlatformBuild{
		ID: id, Platform: platform, Variant: variant, AcquireMode: EngineAcquireExternalPage,
		Artifacts:      []EngineArtifact{{Role: "release_page", Label: l10n.TRf("core.engine_catalog.artifact.release_page", "version", version), Version: version, URL: releaseURL}},
		InstallCommand: installCmd, Note: trOpt(noteKey),
	}
}

func linuxCUDARuntimeArtifacts() []EngineArtifact {
	return []EngineArtifact{
		artifactFromCatalog("runtime-linux-cuda-cudart", "runtime", "CUDA 12.8 (cudart)", "12.8.90"),
		artifactFromCatalog("runtime-linux-cuda-cublas", "runtime", "CUDA 12.8 (cuBLAS)", "12.8.5.5"),
	}
}

func llamaCppFamily(releasesURL string, releases ...EngineRelease) EngineCatalogProvider {
	return StaticEngineProvider{Family: EngineFamilyCatalog{
		ID: "llama-cpp", Name: "llama.cpp", Description: l10n.TR("core.engine_catalog.description.llama_cpp"),
		ModelFormat: "gguf", HomepageURL: "https://github.com/ggml-org/llama.cpp", ReleasesURL: releasesURL,
		SupportsWizard: true, Releases: releases,
	}}
}

func prismLlamaCppProvider() EngineCatalogProvider {
	winCUDA := catalogEntryOrPanic("engine-windows-cuda-x64")
	const b12232, b10743 = "prism-b12232-f702476", "prism-b10743-adfffbe"
	return llamaCppFamily("https://github.com/PrismML-Eng/llama.cpp/releases",
		EngineRelease{
			ID: "llama-cpp-prism-b12232", Version: b12232, Revision: b12232, Distribution: "PrismML",
			Channel: ReleaseStable, ReleaseURL: "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + b12232,
			Builds: []EnginePlatformBuild{
				catalogBuild("engine-macos-arm64", "darwin/arm64", "Metal / CPU", EngineAcquireDirect, "llama-server", b12232, ""),
				catalogBuild("engine-macos-x64", "darwin/amd64", "CPU", EngineAcquireDirect, "llama-server", b12232, ""),
				catalogBuild("engine-linux-x64", "linux/amd64", "CPU", EngineAcquireDirect, "llama-server", b12232, ""),
				catalogBuild("engine-linux-cuda-x64", "linux/amd64", "CUDA 12.8", EngineAcquireDirect, "llama-server (CUDA 12.8)", b12232, "core.engine_catalog.note.llama_linux_cuda", linuxCUDARuntimeArtifacts()...),
				catalogBuild("engine-linux-arm64", "linux/arm64", "CPU", EngineAcquireManualArchive, "llama-server", b12232, "core.engine_catalog.note.download_extract_register"),
			},
		},
		EngineRelease{
			ID: "llama-cpp-prism-b10743", Version: b10743, Revision: b10743, Distribution: "PrismML",
			Channel: ReleaseStable, ReleaseURL: "https://github.com/PrismML-Eng/llama.cpp/releases/tag/" + b10743,
			Builds: []EnginePlatformBuild{
				catalogBuild("engine-windows-x64", "windows/amd64", "CPU", EngineAcquireDirect, "llama-server", b10743, ""),
				catalogBuild("engine-windows-cuda-x64", "windows/amd64", "CUDA 12.4", EngineAcquireDirect, "llama-server (CUDA 12.4)", b10743, "core.engine_catalog.note.llama_win_cuda",
					EngineArtifact{Role: "runtime", Label: "CUDA 12.4 (cudart)", Version: "12.4", Filename: urlFilename(winCUDA.RuntimeURL), URL: winCUDA.RuntimeURL, Bytes: winCUDA.RuntimeBytes, SHA256: winCUDA.RuntimeSHA256},
				),
			},
		},
	)
}

func upstreamLlamaCppProvider() EngineCatalogProvider {
	const (
		b12973URL = "https://github.com/ggml-org/llama.cpp/releases/tag/b12973"
		v100URL   = "https://github.com/ggml-org/llama.cpp/releases/tag/v1.0.0"
		b11146URL = "https://github.com/ggml-org/llama.cpp/releases/tag/b11146"
		regNote   = "core.engine_catalog.note.download_extract_register"
		dlNote    = "core.engine_catalog.note.download_and_extract_register"
		gpuNote   = "core.engine_catalog.note.gpu_archive_register"
		brewNote  = "core.engine_catalog.note.homebrew_or_release_register"
		shNote    = "core.engine_catalog.note.script_or_release_register"
	)
	return llamaCppFamily("https://github.com/ggml-org/llama.cpp/releases",
		EngineRelease{
			ID: "llama-cpp-upstream-b12973", Version: "b12973", Revision: "b12973-59b716523", Distribution: "ggml-org",
			Channel: ReleaseSnapshot, Recommended: true, ReleaseURL: b12973URL,
			Builds: []EnginePlatformBuild{
				catalogBuild("engine-upstream-b12973-macos-arm64", "darwin/arm64", "Metal / CPU", EngineAcquireDirect, "llama-server", "b12973", ""),
				catalogBuild("engine-upstream-b12973-macos-x64", "darwin/amd64", "CPU", EngineAcquireManualArchive, "llama-server", "b12973", regNote),
				catalogBuild("engine-upstream-b12973-linux-x64", "linux/amd64", "CPU", EngineAcquireDirect, "llama-server", "b12973", ""),
				catalogBuild("engine-upstream-b12973-linux-cuda-x64", "linux/amd64", "CUDA 12.8", EngineAcquireDirect, "llama-server (CUDA 12.8)", "b12973", "core.engine_catalog.note.llama_linux_cuda", linuxCUDARuntimeArtifacts()...),
				catalogBuild("engine-upstream-b12973-linux-arm64", "linux/arm64", "CPU", EngineAcquireManualArchive, "llama-server", "b12973", regNote),
				catalogBuild("engine-upstream-b12973-win-x64", "windows/amd64", "CPU", EngineAcquireManualArchive, "llama-server", "b12973", regNote),
				releasePageBuild("llama-upstream-b12973-win-cuda-x64", "windows/amd64", "CUDA 12.4", "b12973", b12973URL, "", gpuNote),
			},
		},
		EngineRelease{
			ID: "llama-cpp-upstream-v1.0.0", Version: "v1.0.0", Revision: "v1.0.0", Distribution: "ggml-org",
			Channel: ReleaseStable, ReleaseURL: v100URL,
			Builds: []EnginePlatformBuild{
				releasePageBuild("llama-upstream-v1.0.0-macos-arm64", "darwin/arm64", "Metal / CPU", "v1.0.0", v100URL, "brew install llama.cpp", brewNote),
				releasePageBuild("llama-upstream-v1.0.0-macos-x64", "darwin/amd64", "CPU", "v1.0.0", v100URL, "brew install llama.cpp", brewNote),
				releasePageBuild("llama-upstream-v1.0.0-win-x64", "windows/amd64", "CPU / CUDA", "v1.0.0", v100URL, "irm https://llama.app/install.ps1 | iex", shNote),
				releasePageBuild("llama-upstream-v1.0.0-linux-x64", "linux/amd64", "CPU / CUDA", "v1.0.0", v100URL, "curl -LsSf https://llama.app/install.sh | sh", shNote),
				releasePageBuild("llama-upstream-v1.0.0-linux-arm64", "linux/arm64", "CPU", "v1.0.0", v100URL, "curl -LsSf https://llama.app/install.sh | sh", ""),
			},
		},
		EngineRelease{
			ID: "llama-cpp-upstream-b11146", Version: "b11146", Revision: "b11146-7fe450e19", Distribution: "ggml-org",
			Channel: ReleaseSnapshot, ReleaseURL: b11146URL,
			Builds: []EnginePlatformBuild{
				releasePageBuild("llama-upstream-b11146-macos-arm64", "darwin/arm64", "Metal / CPU", "b11146", b11146URL, "", dlNote),
				releasePageBuild("llama-upstream-b11146-macos-x64", "darwin/amd64", "CPU", "b11146", b11146URL, "", dlNote),
				releasePageBuild("llama-upstream-b11146-win-x64", "windows/amd64", "CPU / CUDA", "b11146", b11146URL, "", gpuNote),
				releasePageBuild("llama-upstream-b11146-linux-x64", "linux/amd64", "CPU", "b11146", b11146URL, "", dlNote),
				releasePageBuild("llama-upstream-b11146-linux-arm64", "linux/arm64", "CPU", "b11146", b11146URL, "", ""),
			},
		},
	)
}
