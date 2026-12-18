package core

import (
	"inferyard/studio/internal/l10n"
	"runtime"
	"strings"
)

type CatalogKind string

const (
	CatalogEngine CatalogKind = "engine"
	CatalogModel  CatalogKind = "model"

	catalogEngineBase               = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/"
	catalogEngineWindowsBase        = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b10743-adfffbe/"
	catalogEngineUpstreamB12973Base = "https://github.com/ggml-org/llama.cpp/releases/download/b12973/"
	giB                             = int64(1 << 30)
)

type CatalogRuntimeArchive struct {
	URL    string
	Bytes  int64
	SHA256 string
}

type CatalogEntry struct {
	ID, Format, Title, Family, Publisher, Architecture, Parameters, Quantization string
	Kind                                                                         CatalogKind
	RecommendedContext, MinRAMBytes, Bytes, RuntimeBytes                         int64
	HomepageURL, Summary, URL, MirrorLabel, MirrorURL, SHA256, Profile           string
	RuntimeURL, RuntimeSHA256, Revision, Platform, PolystrataFamily              string
	PolystrataModel, Reason, Note                                                string
	RuntimeArchives                                                              []CatalogRuntimeArchive
}

func (e CatalogEntry) AllRuntimeArchives() []CatalogRuntimeArchive {
	if len(e.RuntimeArchives) > 0 {
		out := make([]CatalogRuntimeArchive, len(e.RuntimeArchives))
		copy(out, e.RuntimeArchives)
		return out
	}
	if e.RuntimeURL != "" {
		return []CatalogRuntimeArchive{{URL: e.RuntimeURL, Bytes: e.RuntimeBytes, SHA256: e.RuntimeSHA256}}
	}
	return nil
}

// ModelScopeOnly reports a catalog model with no Hugging Face source, so it can only be
// downloaded from ModelScope. Exclusivity is decided from the catalog alone — a mirror 404
// never implies a model is ModelScope-only.
func (e CatalogEntry) ModelScopeOnly() bool {
	return e.Kind == CatalogModel && e.Format != "strata_pack" &&
		strings.TrimSpace(e.URL) == "" && strings.TrimSpace(e.MirrorURL) != ""
}

func (e CatalogEntry) Downloadable() bool {
	if e.Reason != "" {
		return false
	}
	switch e.Kind {
	case CatalogEngine:
		return isSupportedCatalogEngineArchive(e.URL) && validEngineSource(e.URL)
	case CatalogModel:
		if e.Format == "strata_pack" {
			return strings.TrimSpace(e.PolystrataFamily) != "" && strings.TrimSpace(e.PolystrataModel) != ""
		}
		if e.ModelScopeOnly() {
			return validSource(e.MirrorURL) || (e.Format == "directory" && validDirectorySource(e.MirrorURL))
		}
		return validSource(e.URL) || (e.Format == "directory" && validDirectorySource(e.URL))
	}
	return false
}

func isSupportedCatalogEngineArchive(source string) bool {
	lower := strings.ToLower(source)
	return (strings.Contains(lower, "/llama.cpp/releases/") || strings.Contains(lower, "/kvmem/kvmem/releases/")) && isEngineArchive(lower)
}

func Catalog() []CatalogEntry { return cachedCatalogEntriesClone() }

func CatalogEntryByID(id string) (CatalogEntry, bool) {
	entry, ok := cachedCatalogSnapshot().byID[id]
	if !ok {
		return CatalogEntry{}, false
	}
	return cloneCatalogEntry(entry), true
}

func CatalogEntryByURL(u string) (CatalogEntry, bool) {
	if u == "" {
		return CatalogEntry{}, false
	}
	entry, ok := cachedCatalogSnapshot().byURL[u]
	if !ok {
		return CatalogEntry{}, false
	}
	return cloneCatalogEntry(entry), true
}

func CatalogEngineForPlatform(goos, goarch string) string {
	wanted := goos + "/" + goarch
	for _, entry := range cachedCatalogSnapshot().engines {
		if entry.Kind == CatalogEngine && entry.Downloadable() && (entry.Family == "" || entry.Family == "llama-cpp") && entry.Platform == wanted {
			return entry.ID
		}
	}
	return ""
}

func CatalogEngineForCurrentPlatform() string { return CatalogEngineForPlatform(runtime.GOOS, runtime.GOARCH) }
func CurrentPlatform() string                 { return runtime.GOOS + "/" + runtime.GOARCH }

func PlatformLabel(platform string) string {
	if platform == "any" {
		return l10n.TR("core.catalog.platform.any")
	}
	osName, arch, ok := strings.Cut(platform, "/")
	if !ok {
		return platform
	}
	labels := map[string]string{"darwin": "macOS", "linux": "Linux", "windows": "Windows"}
	if mapped, ok := labels[osName]; ok {
		osName = mapped
	}
	if arch == "amd64" {
		arch = "x64"
	}
	return osName + " " + arch
}

func (e CatalogEntry) DisplayName() string {
	if e.SharesTitle() {
		return e.Title + " · " + PlatformLabel(e.Platform)
	}
	return e.Title
}

func (e CatalogEntry) SharesTitle() bool {
	return cachedCatalogSnapshot().titleCounts[catalogTitleKey{kind: e.Kind, title: e.Title}] > 1
}

func DefaultModelURL() string {
	for _, id := range []string{"model-qwen3-0.6b-q8", "model-smollm2-135m"} {
		if entry, ok := CatalogEntryByID(id); ok && entry.Downloadable() {
			if entry.ModelScopeOnly() {
				return entry.MirrorURL
			}
			return entry.URL
		}
	}
	return ""
}

func DefaultEngineURL() string {
	if id := CatalogEngineForCurrentPlatform(); id != "" {
		entry, _ := CatalogEntryByID(id)
		return entry.URL
	}
	return ""
}

func catalogModelEntries() []CatalogEntry {
	return unifiedModelCatalogEntries()
}
