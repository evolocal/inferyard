package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/studio/internal/core/version"
	"os"
	"path/filepath"
	"strings"
)

type EngineUpdateAction string

const (
	EngineUpdateActionNone     EngineUpdateAction = ""
	EngineUpdateActionDownload EngineUpdateAction = "download"
	EngineUpdateActionManaged  EngineUpdateAction = "managed"
	EngineUpdateActionVenv     EngineUpdateAction = "venv"
	EngineUpdateActionDrawer   EngineUpdateAction = "drawer"
)

type EngineUpdateInfo struct {
	Engine           string             `json:"engine"`
	Family           string             `json:"family,omitempty"`
	InstalledVersion string             `json:"installed_version"`
	LatestVersion    string             `json:"latest_version"`
	ReleaseID        string             `json:"release_id,omitempty"`
	ReleaseVersion   string             `json:"release_version,omitempty"`
	ReleaseURL       string             `json:"release_url,omitempty"`
	DownloadURL      string             `json:"download_url,omitempty"`
	PrebuiltURL      string             `json:"prebuilt_url,omitempty"`
	PrebuiltSHA256   string             `json:"prebuilt_sha256,omitempty"`
	ArchiveSHA256    string             `json:"archive_sha256,omitempty"`
	WheelURLs         []string           `json:"wheel_urls,omitempty"`
	Packages          []string           `json:"packages,omitempty"`
	AssetName        string             `json:"asset_name,omitempty"`
	AssetBytes       int64              `json:"asset_bytes,omitempty"`
	Distribution     string             `json:"distribution,omitempty"`
	Variant          string             `json:"variant,omitempty"`
	Source           string             `json:"source,omitempty"`
	Action           EngineUpdateAction `json:"action,omitempty"`
	HintCommand       string             `json:"hint_command,omitempty"`
	MissingComponents []string           `json:"missing_components,omitempty"`
	LatestInstalled   bool               `json:"latest_installed,omitempty"`
	HasUpdate         bool               `json:"has_update"`
}

func (u EngineUpdateInfo) CanOneClickUpdate() bool {
	return u.HasUpdate && !u.LatestInstalled && (u.Action == EngineUpdateActionDownload ||
		u.Action == EngineUpdateActionManaged ||
		u.Action == EngineUpdateActionVenv)
}

func (u EngineUpdateInfo) IsComponentRepairOnly() bool {
	return u.HasUpdate && !u.LatestInstalled && len(u.MissingComponents) > 0 && engineUpdateAtLatest(u)
}

func latestComparableCatalogVersion(family EngineFamilyCatalog, installed, dist, platform string) (latest, releaseID string, hasUpdate, comparable bool) {
	releases := catalogReleasesForUpdate(family, dist, platform)
	var bestVer, bestID string
	for _, rel := range releases {
		ver := strings.TrimSpace(rel.Version)
		if ver == "" || installed == "" {
			continue
		}
		if _, ok := version.CompareEngineVersions(installed, ver); !ok {
			continue
		}
		if bestVer == "" {
			bestVer, bestID = ver, rel.ID
		} else if c, ok2 := version.CompareEngineVersions(bestVer, ver); ok2 && c < 0 {
			bestVer, bestID = ver, rel.ID
		}
	}
	if bestVer != "" {
		c, ok := version.CompareEngineVersions(installed, bestVer)
		return bestVer, bestID, ok && c < 0, true
	}
	for _, rel := range releases {
		if ver := strings.TrimSpace(rel.Version); ver != "" {
			return ver, rel.ID, false, false
		}
	}
	return "", "", false, false
}

func installedVersionFromRegistryEntry(entry registryEntry) string {
	if entry.installation != "" {
		if ver := readInstallationVersion(entry.installation); ver != "" {
			return ver
		}
	} else if entry.path != "" {
		for _, dir := range uniqueCleanPaths([]string{filepath.Dir(entry.path), filepath.Dir(filepath.Dir(entry.path))}) {
			if receipt, ok := readManagedEngineReceipt(dir); ok && strings.TrimSpace(receipt.Version) != "" {
				return strings.TrimSpace(receipt.Version)
			}
		}
	}
	if entry.receipt != "" {
		if raw, err := os.ReadFile(entry.receipt); err == nil {
			var doc struct {
				EngineRelease string `json:"engine_release"`
			}
			if json.Unmarshal(raw, &doc) == nil && strings.TrimSpace(doc.EngineRelease) != "" {
				return strings.TrimSpace(doc.EngineRelease)
			}
		}
	}
	for _, candidate := range []string{entry.displayName, entry.engine.Name} {
		for _, part := range strings.Split(candidate, "·") {
			if seg := strings.TrimSpace(part); version.IsKnownEngineVersion(seg) {
				return seg
			}
		}
	}
	return ""
}

func readInstallationVersion(instPath string) string {
	decl, ok := readInstallationDecl(instPath)
	if !ok {
		return ""
	}
	if v := strings.TrimSpace(decl.Version); v != "" {
		return v
	}
	roots := uniqueCleanPaths([]string{strings.TrimSpace(decl.WorkingDirectory), filepath.Dir(instPath)})
	if decl.Family == "strata" {
		return strataInstalledVersion(roots)
	}
	if decl.Family == "polystrata" {
		for _, root := range roots {
			if ver := readPolystrataReceiptVersion(root); ver != "" {
				return ver
			}
		}
		for _, root := range roots {
			for _, sub := range polystrataBuildJSONSubpaths() {
				if ver := readBuildJSONVersion(filepath.Join(root, sub)); ver != "" {
					return ver
				}
			}
		}
	}
	return ""
}

func venvUpgradeSupported(familyID, platform string) bool {
	return familyID == "mlx-lm" || (familyID == "vllm" && platform != "darwin/arm64" && platform != "darwin/amd64")
}

func catalogDirectArtifactFor(family EngineFamilyCatalog, releaseID, platform string, wantCUDA bool) (string, string, int64, string) {
	for _, rel := range family.Releases {
		if releaseID != "" && rel.ID != releaseID {
			continue
		}
		for i := range rel.Builds {
			b := &rel.Builds[i]
			if (!b.CanDirectDownloadOn(platform) && b.AcquireMode != EngineAcquireManagedSetup) || (b.Platform != platform && b.Platform != "any") {
				continue
			}
			isCUDA := strings.Contains(strings.ToLower(b.Variant), "cuda") || strings.Contains(strings.ToLower(b.Profile), "cuda")
			if family.ID == "llama-cpp" && wantCUDA != isCUDA {
				continue
			}
			if len(b.Artifacts) > 0 {
				a := b.Artifacts[0]
				return a.URL, a.Filename, b.TotalBytes(), rel.ReleaseURL
			}
		}
		return "", "", 0, rel.ReleaseURL
	}
	return "", "", 0, family.ReleasesURL
}

func (s *Service) EngineUpdates() map[string]EngineUpdateInfo {
	checks, regEngines := s.EngineChecks(), s.registryEngines()
	versionByName := make(map[string]string, len(regEngines))
	probeCtx := cmp.Or[context.Context](s.ctx, context.Background())
	for _, entry := range regEngines {
		fam := version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path)
		if ver := s.extractInstalledVersion(probeCtx, entry, fam, false); ver != "" {
			versionByName[entry.engine.Name] = ver
		}
	}
	var remote map[string]remoteEngineRelease
	platform := CurrentPlatform()
	if s != nil && s.engineUpdater != nil {
		remote = s.engineUpdater.remoteSnapshot()
		platform = cmp.Or(strings.TrimSpace(s.engineUpdater.opts.Platform), platform)
	}
	updates := evaluateEngineUpdates(engineUpdateEvalInput{
		engines: regEngines, versionByName: versionByName, checks: checks, remote: remote,
		platform:           platform,
		defaultVLLMPyMinor: detectInstalledVenvPythonMinorFromEntries(regEngines, "vllm"),
		defaultPyMinors: map[string]string{
			"vllm": detectInstalledVenvPythonMinorFromEntries(regEngines, "vllm"),
			"omlx": detectInstalledVenvPythonMinorFromEntries(regEngines, "omlx"),
		},
	})
	if s.paths != nil && len(s.paths.ReadOnlyEngines) > 0 {
		for _, entry := range regEngines {
			if !isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
				continue
			}
			if info, ok := updates[entry.engine.Name]; ok && info.Action == EngineUpdateActionVenv {
				info.Action = EngineUpdateActionDrawer
				updates[entry.engine.Name] = info
			}
		}
	}
	return updates
}

func resolveVLLMRemoteRelease(remote map[string]remoteEngineRelease, platform, pyMinor string) (remoteEngineRelease, bool) {
	canonRem, hasCanon := remote[version.VLLMCacheKey(platform, pyMinor)]
	legacyRem, hasLegacy := remote["vllm"]
	legacyOK := hasLegacy && ((platform == "darwin/arm64" && len(legacyRem.WheelURLs) > 0 && version.WheelsMatchPythonMinor(legacyRem.WheelURLs, pyMinor)) || (platform != "darwin/arm64" && len(legacyRem.WheelURLs) == 0))
	switch {
	case hasCanon && legacyOK && legacyRem.FetchedAt.After(canonRem.FetchedAt):
		return legacyRem, true
	case hasCanon:
		return canonRem, true
	case legacyOK:
		return legacyRem, true
	default:
		return remoteEngineRelease{}, false
	}
}

func matchingCatalogReleaseID(family EngineFamilyCatalog, version, platform string) string {
	want := strings.TrimSpace(version)
	if want == "" {
		return ""
	}
	releases := family.Releases
	if strings.TrimSpace(platform) != "" {
		releases = family.ReleasesForPlatform(platform, false)
	}
	for _, rel := range releases {
		if strings.EqualFold(strings.TrimSpace(rel.Version), want) {
			return rel.ID
		}
	}
	return ""
}
