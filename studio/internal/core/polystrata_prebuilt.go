package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"inferyard/studio/internal/core/version"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	polystrataPinnedTag          = "v0.2.20-poly.5"
	polystrataLegacyPinnedTag    = "v0.1.45-poly.10"
	polystrataLegacyPinnedCommit = "3e1642161198c50ff1abed4046f4e4f476099dbb"
)

var polystrataArchiveTagPattern = regexp.MustCompile(`(?i)/archive/(?:refs/tags/)?([^/]+?)(?:\.tar\.gz|\.tgz|\.zip)$`)

type polystrataPrebuiltSpec struct {
	Platform, Backend, Filename, URL, SHA256 string
	Bytes                                    int64
}

var polystrataPinnedPrebuilts = map[string]polystrataPrebuiltSpec{
	"darwin/arm64": {
		Platform: "darwin/arm64", Backend: "metal", Filename: "strata-poly-macos-arm64-f05645dc3b8f77a0.tar.gz",
		URL:   "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-macos-arm64-f05645dc3b8f77a0.tar.gz",
		Bytes: 1221526, SHA256: "8d71039a152699770d402d32f94925a0b9e00d50479c92689f3ed8d9ff5505b5",
	},
	"linux/amd64": {
		Platform: "linux/amd64", Backend: "cuda", Filename: "strata-poly-linux-x64-cuda13-f05645dc3b8f77a0.tar.gz",
		URL:   "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-linux-x64-cuda13-f05645dc3b8f77a0.tar.gz",
		Bytes: 81212258, SHA256: "780bf3d2314dae06e9f42d459e7dfe2a2e476a0459a766fc8ac2410932df98bc",
	},
	"windows/amd64": {
		Platform: "windows/amd64", Backend: "cuda", Filename: "strata-poly-windows-x64-adf95bbb55348db7.zip",
		URL:   "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-windows-x64-adf95bbb55348db7.zip",
		Bytes: 81166456, SHA256: "e019563d6945737b75228b6e04d5cde5a33730c7ebfbd791a0d8f368688f5724",
	},
}

func defaultPolystrataPrebuilt(platform string) (polystrataPrebuiltSpec, bool) {
	spec, ok := polystrataPinnedPrebuilts[strings.TrimSpace(platform)]
	return spec, ok
}

func polystrataPrebuiltArtifact(platform string) (EngineArtifact, bool) {
	spec, ok := defaultPolystrataPrebuilt(platform)
	if !ok {
		return EngineArtifact{}, false
	}
	return EngineArtifact{
		Role: "engine", Label: "PolyStrata (" + PlatformLabel(platform) + ")", Version: polystrataPinnedTag,
		Filename: spec.Filename, URL: spec.URL, Bytes: spec.Bytes, SHA256: spec.SHA256,
	}, true
}

func isHex64(value string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(value))
	if len(trimmed) != 64 {
		return false
	}
	for _, r := range trimmed {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func parseGitHubAssetSHA256(digest string) string {
	if hexPart, ok := strings.CutPrefix(strings.TrimSpace(strings.ToLower(digest)), "sha256:"); ok && isHex64(hexPart) {
		return hexPart
	}
	return ""
}

func matchPolystrataPrebuiltAsset(assets []remoteReleaseAsset, platform, backend string) (remoteReleaseAsset, bool) {
	plat, normBackend := strings.TrimSpace(platform), strings.ToLower(strings.TrimSpace(backend))
	if normBackend == "hip" || normBackend == "rocm" {
		return remoteReleaseAsset{}, false
	}
	for _, a := range assets {
		name := strings.ToLower(cmp.Or(strings.TrimSpace(a.Name), path.Base(strings.TrimSpace(a.URL))))
		if !strings.HasPrefix(name, "strata-poly-") || strings.TrimSpace(a.URL) == "" {
			continue
		}
		isTar := strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz")
		switch plat {
		case "darwin/arm64":
			if strings.HasPrefix(name, "strata-poly-macos-arm64-") && isTar {
				return a, true
			}
		case "linux/amd64":
			if strings.HasPrefix(name, "strata-poly-linux-x64-cuda") && !containsAnySub(name, "-hip-", "-rocm-") && isTar {
				return a, true
			}
		case "windows/amd64":
			if strings.HasPrefix(name, "strata-poly-windows-x64-") && !containsAnySub(name, "-hip-", "-rocm-") && strings.HasSuffix(name, ".zip") {
				return a, true
			}
		}
	}
	return remoteReleaseAsset{}, false
}

func remotePolystrataHasPrebuiltDigest(rel remoteEngineRelease, platform string) bool {
	asset, ok := matchPolystrataPrebuiltAsset(rel.Assets, platform, "")
	return ok && isHex64(asset.SHA256)
}

func detectPolystrataBackendFromSnapshot(snapshot json.RawMessage) string {
	if rec, ok := ParseStarterRecommendation(snapshot); ok {
		valid := func(b string) string {
			if b = strings.ToLower(strings.TrimSpace(b)); b == "metal" || b == "cuda" || b == "hip" {
				return b
			}
			return ""
		}
		if rec.Engine == "polystrata" {
			if b := valid(rec.Backend); b != "" {
				return b
			}
		}
		for _, alt := range rec.Alternatives {
			if alt.Engine == "polystrata" {
				if b := valid(alt.Backend); b != "" {
					return b
				}
			}
		}
		if rec.GPU != nil {
			if b, ok := map[string]string{"apple": "metal", "nvidia": "cuda", "amd": "hip"}[strings.ToLower(strings.TrimSpace(rec.GPU.Vendor))]; ok {
				return b
			}
		}
	}
	trimmed := bytes.TrimSpace(snapshot)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var doc struct {
		Hardware struct {
			Platform     string `json:"platform"`
			AppleSilicon bool   `json:"apple_silicon"`
			GPU          struct {
				Source  string `json:"source"`
				Devices []struct {
					Vendor            string `json:"vendor"`
					MetalSupported    bool   `json:"metal_supported"`
					ComputeCapability string `json:"compute_capability"`
				} `json:"devices"`
			} `json:"gpu"`
		} `json:"hardware"`
	}
	if json.Unmarshal(trimmed, &doc) != nil {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(doc.Hardware.Platform), "Darwin") && doc.Hardware.AppleSilicon {
		return "metal"
	}
	hasAMD := false
	for _, g := range doc.Hardware.GPU.Devices {
		vendor := strings.ToLower(strings.TrimSpace(g.Vendor))
		switch {
		case vendor == "apple" || g.MetalSupported:
			return "metal"
		case vendor == "nvidia" || (vendor == "" && (g.ComputeCapability != "" || strings.EqualFold(strings.TrimSpace(doc.Hardware.GPU.Source), "nvidia-smi"))):
			return "cuda"
		case vendor == "amd":
			hasAMD = true
		}
	}
	if hasAMD {
		return "hip"
	}
	return ""
}

func isRegularNonSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func existingPolystrataDataDir(dir string) string {
	for _, rel := range []string{
		filepath.Join(".inferyard-config", "polystrata", "settings.json"),
		filepath.Join(".inferyard-config", "PolyStrata", "settings.json"),
		"installation.json",
	} {
		candidate := filepath.Join(dir, rel)
		if !isRegularNonSymlink(candidate) {
			continue
		}
		raw, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var payload struct {
			DataDir string `json:"data_dir"`
		}
		if json.Unmarshal(raw, &payload) == nil {
			if trimmed := strings.TrimSpace(payload.DataDir); trimmed != "" && filepath.IsAbs(trimmed) {
				return trimmed
			}
		}
	}
	return ""
}

func isManagedPolystrataDir(root string, u UserSettings, dir, sourceURL string) bool {
	if sourceURL != polystrataDefaultSourceURL || len(u.EngineInstallations) == 0 || !isNonSymlinkDir(dir) {
		return false
	}
	canonicalRoot, targetDir := cleanOrCanonical(root), cleanOrCanonical(dir)
	if filepath.Dir(targetDir) != canonicalRoot || !isNonSymlinkDir(targetDir) {
		return false
	}
	registered := false
	for _, rawInst := range u.EngineInstallations {
		if filepath.Dir(cleanOrCanonical(rawInst)) == targetDir {
			registered = true
			break
		}
	}
	if !registered || !hasExtractedPolystrataFiles(targetDir) || !isRegularNonSymlink(filepath.Join(targetDir, "installation.json")) {
		return false
	}
	receiptPath := filepath.Join(targetDir, ".inferyard-runtime.json")
	if !isRegularNonSymlink(receiptPath) {
		return false
	}
	rawReceipt, err := os.ReadFile(receiptPath)
	if err != nil {
		return false
	}
	var receipt struct {
		Definition    string `json:"definition"`
		Source        string `json:"source"`
		ArchiveSHA256 string `json:"archive_sha256"`
	}
	return json.Unmarshal(rawReceipt, &receipt) == nil && receipt.Definition == polystrataRuntimeDefinition &&
		receipt.Source == sourceURL && receipt.ArchiveSHA256 == polystrataDefaultSourceSHA256
}

func existingManagedPolystrataDir(root string, u UserSettings, sourceURL string) (string, string, bool) {
	if sourceURL != polystrataDefaultSourceURL || len(u.EngineInstallations) == 0 {
		return "", "", false
	}
	for _, rawInst := range u.EngineInstallations {
		if dir := filepath.Dir(rawInst); isManagedPolystrataDir(root, u, dir, sourceURL) {
			canonicalDir := cleanOrCanonical(dir)
			return filepath.Base(canonicalDir), canonicalDir, true
		}
	}
	return "", "", false
}

func hasExtractedPolystrataFiles(dir string) bool {
	hasPair := func(d string) bool {
		return isRegularNonSymlink(filepath.Join(d, "setup.py")) && isRegularNonSymlink(filepath.Join(d, "serve", "server.py"))
	}
	if hasPair(dir) {
		return true
	}
	termDir := filepath.Join(dir, "terminal")
	return isNonSymlinkDir(termDir) && hasPair(termDir)
}

func polystrataBuildJSONSubpaths() []string {
	dirs := []string{
		filepath.Join("terminal", "engine-poly"), filepath.Join("terminal", "engine"),
		filepath.Join("terminal", "engine-cuda12"), filepath.Join("engine", "build-metal"),
		"engine-poly", "engine", "build-metal", "",
	}
	names := []string{"BUILD.json", "BUILD-poly.json", "BUILD-q36.json"}
	out := make([]string, 0, len(dirs)*len(names))
	for _, d := range dirs {
		for _, n := range names {
			out = append(out, filepath.Join(d, n))
		}
	}
	return out
}

func readPolystrataReceiptVersion(dir string) string {
	receiptPath := filepath.Join(dir, ".inferyard-runtime.json")
	if !isRegularNonSymlink(receiptPath) {
		return ""
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		return ""
	}
	var doc struct {
		Definition string `json:"definition"`
		Source     string `json:"source"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Definition != polystrataRuntimeDefinition {
		return ""
	}
	src := strings.TrimSpace(doc.Source)
	switch {
	case src == "":
		return ""
	case src == polystrataDefaultSourceURL || strings.Contains(src, polystrataPinnedCommit):
		return polystrataPinnedTag
	case strings.Contains(src, polystrataLegacyPinnedCommit):
		return polystrataLegacyPinnedTag
	}
	if m := polystrataArchiveTagPattern.FindStringSubmatch(src); len(m) >= 2 {
		if tag := strings.TrimSpace(m[1]); func() bool { _, ok := version.ParseSemverVersion(tag); return ok }() {
			return tag
		}
	}
	return ""
}

func (m *engineUpdateManager) fetchPolystrataRelease(ctx context.Context, client *http.Client, target engineCheckUpstreamTarget) (remoteEngineRelease, error) {
	rel, err := m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
		key: target.key, family: target.family, dist: "simplexai-labs", repo: "simplexai-labs/PolyStrata", platform: target.platform, pyMinor: target.pyMinor,
	}, true)
	if err != nil {
		return remoteEngineRelease{}, err
	}
	if tag := strings.TrimSpace(rel.Version); tag != "" && !strings.ContainsAny(tag, "/\\ \t\r\n?#") && tag != "." && tag != ".." {
		rel.DownloadURL = "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tag + ".tar.gz"
	}
	return rel, nil
}
