package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	embeddedmodels "inferyard/internal/embedded/models"
)

const cacheBundleName = "catalog.bundle.json"

// CacheDir resolves the user catalog cache directory.
func CacheDir() string {
	if envDir := strings.TrimSpace(os.Getenv("INFERYARD_CATALOG_CACHE_DIR")); envDir != "" {
		return envDir
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" && home != "" {
			base = filepath.Join(home, "AppData", "Local")
		}
		if base == "" {
			return ""
		}
		return filepath.Join(base, "InferYard", "catalog")
	}
	base := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME"))
	if base == "" && home != "" {
		base = filepath.Join(home, ".cache")
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, "inferyard", "catalog")
}

// CachedBundleFingerprint returns "size:mtime_ns" when a regular catalog.bundle.json exists in CacheDir.
func CachedBundleFingerprint() string {
	dir := CacheDir()
	if dir == "" {
		return ""
	}
	info, err := os.Stat(filepath.Join(dir, cacheBundleName))
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

// HasCachedBundle reports whether a refreshed regular catalog.bundle.json file exists in CacheDir.
func HasCachedBundle() bool { return CachedBundleFingerprint() != "" }

func hasCatalogFile(modelsDir string) bool {
	if modelsDir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(modelsDir, "catalog.json"))
	return err == nil && !info.IsDir()
}

func walkUpForModelsDir(startDir string, maxDepth int) string {
	dir := filepath.Clean(startDir)
	if dir == "" || dir == "." {
		return ""
	}
	for range maxDepth {
		if cand := filepath.Join(dir, "models"); hasCatalogFile(cand) {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func exeCandidateDirs(exePath string) []string {
	if exePath == "" {
		return nil
	}
	dirs := []string{filepath.Dir(exePath)}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && resolved != "" {
		if rDir := filepath.Dir(resolved); rDir != dirs[0] {
			dirs = append([]string{rDir}, dirs...)
		}
	}
	return dirs
}

// FindRepoModelsDir locates models/catalog.json from working directory ancestors,
// app bundle Resources, distribution directories, or executable ancestors.
func FindRepoModelsDir() string {
	if cwd, _ := os.Getwd(); cwd != "" {
		if found := walkUpForModelsDir(cwd, 12); found != "" {
			return found
		}
	}
	exe, _ := os.Executable()
	for _, exeDir := range exeCandidateDirs(exe) {
		for _, cand := range []string{filepath.Join(exeDir, "..", "Resources", "models"), filepath.Join(exeDir, "models")} {
			if clean := filepath.Clean(cand); hasCatalogFile(clean) {
				return clean
			}
		}
		if found := walkUpForModelsDir(exeDir, 12); found != "" {
			return found
		}
	}
	return ""
}

// LoadFromDir loads catalog.json and evidence/*.json from modelsDir.
func LoadFromDir(modelsDir string) (*RawCatalog, map[string][]RawEvidence, error) {
	doc, evMap, err := LoadFromFS(os.DirFS(modelsDir))
	if err != nil {
		return nil, nil, fmt.Errorf("read model catalog %s: %w", filepath.Join(modelsDir, "catalog.json"), err)
	}
	doc.SourceKind = "dir"
	return doc, evMap, nil
}

// LoadFromFS loads catalog.json and evidence/*.json from an io/fs.FS rooted either
// directly at catalog.json or at models/catalog.json.
func LoadFromFS(fsys fs.FS) (*RawCatalog, map[string][]RawEvidence, error) {
	if fsys == nil {
		return nil, nil, fmt.Errorf("nil catalog filesystem")
	}
	prefix := ""
	if info, err := fs.Stat(fsys, "catalog.json"); err == nil && !info.IsDir() {
		prefix = ""
	} else if info, err := fs.Stat(fsys, "models/catalog.json"); err == nil && !info.IsDir() {
		prefix = "models"
	} else {
		return nil, nil, fmt.Errorf("model catalog not found in fs")
	}
	catalogPath := path.Join(prefix, "catalog.json")
	raw, err := fs.ReadFile(fsys, catalogPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read model catalog %s: %w", catalogPath, err)
	}
	var doc RawCatalog
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse model catalog %s: %w", catalogPath, err)
	}
	doc.SourceKind = "bundled"
	evMap, err := loadEvidenceMapFS(fsys, path.Join(prefix, "evidence"))
	if err != nil {
		return nil, nil, err
	}
	return &doc, evMap, nil
}

// LoadEmbedded loads the compile-time embedded models catalog and evidence files.
func LoadEmbedded() (*RawCatalog, map[string][]RawEvidence, error) {
	return LoadFromFS(embeddedmodels.FS())
}

func loadCatalogSource(modelsDir string) (*RawCatalog, map[string][]RawEvidence, error) {
	if strings.TrimSpace(modelsDir) != "" {
		return LoadFromDir(modelsDir)
	}
	cat, evMap, _, err := LoadBestCatalog()
	return cat, evMap, err
}

func loadEvidenceMapFS(fsys fs.FS, evidenceDir string) (map[string][]RawEvidence, error) {
	evMap := map[string][]RawEvidence{}
	entries, err := fs.ReadDir(fsys, evidenceDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return evMap, nil
		}
		return nil, fmt.Errorf("read evidence dir %s: %w", evidenceDir, err)
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := fs.ReadFile(fsys, path.Join(evidenceDir, ent.Name()))
		if err != nil {
			return nil, fmt.Errorf("read evidence file %s: %w", ent.Name(), err)
		}
		var doc RawEvidenceDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("parse evidence file %s: %w", ent.Name(), err)
		}
		if doc.ArtifactID != "" && doc.Entries != nil {
			evMap[doc.ArtifactID] = doc.Entries
		}
	}
	return evMap, nil
}

// LoadEvidenceMap loads all *.json evidence files from evidenceDir (missing dir yields empty map).
func LoadEvidenceMap(evidenceDir string) (map[string][]RawEvidence, error) {
	if _, err := os.Stat(evidenceDir); os.IsNotExist(err) {
		return map[string][]RawEvidence{}, nil
	}
	return loadEvidenceMapFS(os.DirFS(evidenceDir), ".")
}

// IsValidEvidenceEntry requires both a valid score and a measured speed.
func IsValidEvidenceEntry(ev RawEvidence) bool {
	return ev.Passed != nil && ev.Total != nil && *ev.Total > 0 && *ev.Passed >= 0 && *ev.Passed <= *ev.Total && positive(ev.SpeedTPS)
}

func buildSourceURL(src *RawSource, host, seg, homepagePrefix string) (string, string) {
	if src == nil || src.Repo == "" || src.Revision == "" {
		return "", ""
	}
	suffix := ""
	if src.Path != "" {
		suffix = "/" + src.Path
	}
	return "https://" + host + "/" + src.Repo + seg + src.Revision + suffix,
		"https://" + host + "/" + homepagePrefix + src.Repo
}

// ArtifactURLs builds pinned HuggingFace/ModelScope URLs.
func ArtifactURLs(art RawArtifact) (urlStr, mirrorLabel, mirrorURL, homepage string) {
	seg := "/blob/"
	if art.Format == "directory" {
		seg = "/tree/"
	}
	hfURL, hfHome := buildSourceURL(art.Sources.HF, "huggingface.co", seg, "")
	msURL, msHome := buildSourceURL(art.Sources.ModelScope, "modelscope.cn", seg, "models/")
	homepage = firstNonEmpty(hfHome, msHome)
	if homepage == "" && art.Sources.Polystrata != nil && art.Sources.Polystrata.GGUFSources != nil {
		gguf := art.Sources.Polystrata.GGUFSources
		if gguf.HuggingFaceRepo != "" {
			homepage = "https://huggingface.co/" + gguf.HuggingFaceRepo
		} else if gguf.ModelScopeRepo != "" {
			homepage = "https://modelscope.cn/models/" + gguf.ModelScopeRepo
		}
	}
	if msURL != "" {
		mirrorLabel = "ModelScope"
	}
	return hfURL, mirrorLabel, msURL, homepage
}

// CompanionURLs builds pinned HuggingFace and ModelScope blob URLs for a companion file.
func CompanionURLs(comp RawCompanionFile) (hfURL, msURL string) {
	hfURL, _ = buildSourceURL(comp.Sources.HF, "huggingface.co", "/blob/", "")
	msURL, _ = buildSourceURL(comp.Sources.ModelScope, "modelscope.cn", "/blob/", "models/")
	return hfURL, msURL
}

// CompanionFilename returns the local filename for a companion file.
func CompanionFilename(comp RawCompanionFile) string {
	if name := strings.TrimSpace(comp.Filename); name != "" {
		return name
	}
	for _, src := range []*RawSource{comp.Sources.HF, comp.Sources.ModelScope} {
		if src == nil {
			continue
		}
		if p := strings.TrimRight(strings.TrimSpace(src.Path), "/"); p != "" {
			return path.Base(p)
		}
	}
	return ""
}

// FindArtifactBySource matches a catalog artifact by normalized platform, repository, pinned revision, and file path.
func FindArtifactBySource(doc *RawCatalog, platform, repo, revision, filePath string) (*RawArtifact, bool) {
	wantRepo, wantRev, wantPath := strings.Trim(strings.TrimSpace(repo), "/"), strings.TrimSpace(revision), strings.Trim(strings.TrimSpace(filePath), "/")
	if doc == nil || wantRepo == "" || wantRev == "" || wantPath == "" {
		return nil, false
	}
	plat := strings.ToLower(strings.TrimSpace(platform))
	for i := range doc.Models {
		for j := range doc.Models[i].Artifacts {
			art := &doc.Models[i].Artifacts[j]
			var src *RawSource
			if plat == "huggingface" {
				src = art.Sources.HF
			} else if plat == "modelscope" {
				src = art.Sources.ModelScope
			}
			if src != nil &&
				strings.EqualFold(strings.Trim(strings.TrimSpace(src.Repo), "/"), wantRepo) &&
				strings.EqualFold(strings.TrimSpace(src.Revision), wantRev) &&
				strings.Trim(strings.TrimSpace(src.Path), "/") == wantPath {
				return art, true
			}
		}
	}
	return nil, false
}

// FindArtifactByIDOrURL finds an artifact matching a catalog artifact ID or pinned HF/ModelScope URL.
func FindArtifactByIDOrURL(doc *RawCatalog, raw string) (*RawArtifact, bool) {
	target := strings.TrimSpace(raw)
	if doc == nil || target == "" {
		return nil, false
	}
	for i := range doc.Models {
		for j := range doc.Models[i].Artifacts {
			art := &doc.Models[i].Artifacts[j]
			if art.ID == target {
				return art, true
			}
			hfURL, _, msURL, _ := ArtifactURLs(*art)
			if (hfURL != "" && target == hfURL) || (msURL != "" && target == msURL) {
				return art, true
			}
		}
	}
	return nil, false
}
