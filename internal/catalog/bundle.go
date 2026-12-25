package catalog

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/schemas"
	embeddedmodels "inferyard/internal/embedded/models"
)

const (
	DefaultBundleURL     = "https://updates.evolocal.ai/catalog/v1/catalog.bundle.json"
	BundleMetaDefinition = "catalog-bundle-meta.v1"
	cacheBundleName      = "catalog.bundle.json"
	cacheMetaName        = "catalog.meta.json"
	maxBundleBytes       = 16 << 20
	maxBundleCacheLength = 8

	modelEvidenceSchemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema", "$id": "urn:inferyard:schema:model_evidence",
  "title": "InferYard model_evidence v1", "type": "object", "additionalProperties": false,
  "required": ["schema_version", "definition", "artifact_id", "entries"],
  "properties": {
    "schema_version": {"type": "integer", "const": 1}, "definition": {"type": "string", "const": "model-evidence.v1"},
    "artifact_id": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$"},
    "entries": {"type": "array", "minItems": 0, "items": {
      "type": "object", "additionalProperties": false,
      "required": ["engine", "backends", "suite", "bundle_version", "scorer_version", "passed", "total", "pass_rate", "speed_tps", "speed_metric", "peak_mem_bytes", "hardware_label"],
      "properties": {
        "engine": {"type": "string", "enum": ["llama-cpp", "mlx-lm", "vllm", "omlx", "ninfer", "strata", "strata-poly", "splash"]},
        "backends": {"type": "array", "minItems": 1, "items": {"type": "string", "enum": ["metal", "cuda", "hip", "cpu"]}},
        "suite": {"type": "string", "minLength": 1}, "reasoning_mode": {"type": "string", "enum": ["off", "on"]},
        "bundle_version": {"type": "string", "minLength": 1}, "scorer_version": {"type": "string", "minLength": 1},
        "passed": {"anyOf": [{"type": "integer", "minimum": 0}, {"type": "null"}]}, "total": {"anyOf": [{"type": "integer", "minimum": 1}, {"type": "null"}]},
        "coding_passed": {"type": "integer", "minimum": 0}, "coding_total": {"type": "integer", "minimum": 1},
        "category_scores": {"type": "object", "minProperties": 1, "maxProperties": 16, "additionalProperties": false, "patternProperties": {
          "^[a-z][a-z0-9_]{0,31}$": {"type": "object", "additionalProperties": false, "required": ["passed", "total", "pass_rate"], "properties": {
            "passed": {"type": "integer", "minimum": 0, "maximum": 100000},
            "total": {"type": "integer", "minimum": 1, "maximum": 100000},
            "pass_rate": {"type": "number", "minimum": 0, "maximum": 1}
          }}
        }},
        "pass_rate": {"anyOf": [{"type": "number", "minimum": 0, "maximum": 1}, {"type": "null"}]},
        "speed_tps": {"anyOf": [{"type": "number", "minimum": 0}, {"type": "null"}]},
        "speed_metric": {"anyOf": [{"type": "string", "enum": ["decode_tps", "output_tps"]}, {"type": "null"}]},
        "peak_mem_bytes": {"anyOf": [{"type": "integer", "minimum": 0}, {"type": "null"}]}, "peak_gpu_mem_bytes": {"anyOf": [{"type": "integer", "minimum": 0}, {"type": "null"}]},
        "decode_tps": {"anyOf": [{"type": "number", "exclusiveMinimum": 0}, {"type": "null"}]}, "output_tps": {"anyOf": [{"type": "number", "exclusiveMinimum": 0}, {"type": "null"}]},
        "latency_p50_ms": {"anyOf": [{"type": "number", "minimum": 0}, {"type": "null"}]}, "latency_p95_ms": {"anyOf": [{"type": "number", "minimum": 0}, {"type": "null"}]},
        "context_size": {"anyOf": [{"type": "integer", "minimum": 1}, {"type": "null"}]},
        "hardware_label": {"type": "string"}, "measured_at": {"type": "string", "minLength": 1}, "source_run_id": {"type": "string", "minLength": 1},
        "launch_config": {"anyOf": [{"type": "object", "additionalProperties": false, "properties": {
          "command": {"type": "array", "minItems": 1, "maxItems": 48, "items": {"type": "string", "minLength": 1, "maxLength": 256}},
          "startup_args": {"type": "array", "minItems": 1, "maxItems": 32, "items": {"type": "string", "minLength": 1, "maxLength": 256}},
          "context_size": {"type": "integer", "minimum": 1, "maximum": 10000000},
          "gpu_layers": {"type": "integer", "minimum": -1, "maximum": 9999},
          "threads": {"type": "integer", "minimum": 1, "maximum": 4096},
          "formal": {"type": "boolean"},
          "env": {"type": "object", "minProperties": 1, "maxProperties": 8, "additionalProperties": false, "patternProperties": {
            "^[A-Z][A-Z0-9_]{1,63}$": {"type": "string", "minLength": 1, "maxLength": 128}
          }},
          "request_params": {"type": "object", "minProperties": 1, "maxProperties": 8, "additionalProperties": false, "patternProperties": {
            "^[a-z][a-z0-9_]{0,31}$": {"anyOf": [{"type": "string", "minLength": 1, "maxLength": 64}, {"type": "number"}, {"type": "boolean"}]}
          }},
          "tuning": {"type": "object", "additionalProperties": false, "required": ["source"], "properties": {
            "source": {"type": "string", "enum": ["strata_auto", "splash_auto", "llama_cpp_auto", "mlx_lm_auto", "vllm_auto", "inferyard_sweep", "manual"]},
            "answer_class": {"type": "string", "enum": ["exact", "placement", "nonrepeatable", "quality"]},
            "mode": {"type": "string", "enum": ["quick", "thorough"]},
            "gain_pct": {"type": "number", "minimum": -100, "maximum": 10000},
            "base_tps": {"type": "number", "exclusiveMinimum": 0, "maximum": 100000},
            "tuned_tps": {"type": "number", "exclusiveMinimum": 0, "maximum": 100000},
            "changed_args": {"type": "array", "minItems": 1, "maxItems": 16, "uniqueItems": true, "items": {"type": "string", "pattern": "^--?[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$"}},
            "changed_env": {"type": "array", "minItems": 1, "maxItems": 8, "uniqueItems": true, "items": {"type": "string", "pattern": "^[A-Z][A-Z0-9_]{1,63}$"}},
            "changed_request_params": {"type": "array", "minItems": 1, "maxItems": 8, "uniqueItems": true, "items": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,31}$"}}
          }}
        }}, {"type": "null"}]}
      }
    }}
  }
}`
)

type bundleEnvelope struct {
	Catalog  RawCatalog               `json:"catalog"`
	Evidence map[string][]RawEvidence `json:"evidence"`
}
type cacheMeta struct {
	ETag   string `json:"etag"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}
type RefreshOptions struct {
	URL, CacheDir, ExpectedSHA256, ProxyOrigin string
	Timeout                                    time.Duration
	Client                                     *http.Client
}
type RefreshResult struct {
	Status      string   `json:"status"`
	ETag        string   `json:"etag,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	URL         string   `json:"url,omitempty"`
	CachePath   string   `json:"cache_path,omitempty"`
	FamilyCount int      `json:"family_count,omitempty"`
	Error       string   `json:"error,omitempty"`
	Expected    string   `json:"expected,omitempty"`
	Actual      string   `json:"actual,omitempty"`
	Details     []string `json:"details,omitempty"`
}
type BuildBundleOptions struct {
	OutPath, SHA256Out, MetaOut, SourceCommit string
	Now                                       func() time.Time
}
type BuildBundleMeta struct {
	SchemaVersion         int    `json:"schema_version"`
	Definition            string `json:"definition"`
	SHA256                string `json:"sha256"`
	Bytes                 int    `json:"bytes"`
	FamilyCount           int    `json:"family_count"`
	EvidenceArtifactCount int    `json:"evidence_artifact_count"`
	GeneratedAt           string `json:"generated_at"`
	SourceCommit          string `json:"source_commit,omitempty"`
}
type BuildBundleResult struct {
	OutPath   string          `json:"out,omitempty"`
	Raw       []byte          `json:"-"`
	Meta      BuildBundleMeta `json:"meta"`
	SHA256Out string          `json:"sha256_out,omitempty"`
	MetaOut   string          `json:"meta_out,omitempty"`
}
type VerifyReport struct {
	ModelsDir     string   `json:"models_dir"`
	FamilyCount   int      `json:"family_count"`
	EvidenceCount int      `json:"evidence_count"`
	Errors        []string `json:"errors"`
}
type rawEvidenceFile struct {
	FileName, Key string
	Doc           map[string]any
}
type bundleFileCacheEntry struct {
	size, modTimeNs int64
	catalog         RawCatalog
	evidence        map[string][]RawEvidence
}
type errList []string

var (
	bundleFileCacheMu       sync.RWMutex
	bundleFileCache         = make(map[string]bundleFileCacheEntry, 4)
	pinnedRevRE             = regexp.MustCompile(`^[a-f0-9]{40}$`)
	trustedSourceHosts      = map[string]bool{"huggingface.co": true, "modelscope.cn": true}
	supportedScorerVersions = map[string]bool{"phase2.v3": true, "phase2.v2": true, "phase2.v1": true}
	jsonPointerToPath       = strings.NewReplacer("/", ".", "~1", "/", "~0", "~")

	loadSuiteMajors = sync.OnceValue(func() map[string]string {
		raw := bundles.SuiteMajorVersions()
		majors := make(map[string]string, len(raw)+1)
		for k, v := range raw {
			majors[k] = strconv.Itoa(v)
		}
		majors["agent-interaction"] = "1"
		return majors
	})
	compiledCatalogSchema  = sync.OnceValues(func() (*jsonschema.Schema, error) { return schemas.Compile("model_catalog") })
	compiledEvidenceSchema = sync.OnceValues(func() (*jsonschema.Schema, error) {
		return schemas.CompileBytes("urn:inferyard:schema:model_evidence", []byte(modelEvidenceSchemaJSON))
	})
)

func BundleURL() string {
	return cmp.Or(strings.TrimSpace(os.Getenv("INFERYARD_CATALOG_URL")), DefaultBundleURL)
}
func SupportedSuiteMajors() map[string]string { return maps.Clone(loadSuiteMajors()) }
func sha256Hex(raw []byte) string             { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func HasCachedBundle() bool                   { return CachedBundleFingerprint() != "" }
func LoadEmbedded() (*RawCatalog, map[string][]RawEvidence, error) {
	return LoadFromFS(embeddedmodels.FS())
}
func LoadEvidenceMap(evidenceDir string) (map[string][]RawEvidence, error) {
	return loadEvidenceMapFS(os.DirFS(evidenceDir), ".")
}
func IsValidEvidenceEntry(ev RawEvidence) bool {
	return ev.Passed != nil && ev.Total != nil && *ev.Total > 0 && *ev.Passed >= 0 && *ev.Passed <= *ev.Total && positive(ev.SpeedTPS)
}
func (e *errList) addf(format string, args ...any) { *e = append(*e, fmt.Sprintf(format, args...)) }
func (e *errList) checkf(cond bool, format string, args ...any) {
	if cond {
		e.addf(format, args...)
	}
}
func resolveModelsDir(modelsDir string) (string, error) {
	if dir := cmp.Or(strings.TrimSpace(modelsDir), FindRepoModelsDir()); dir != "" {
		return dir, nil
	}
	return "", fmt.Errorf("model catalog directory not found")
}
func isRegularFile(filePath string) bool {
	if filePath == "" {
		return false
	}
	info, err := os.Stat(filePath)
	return err == nil && info.Mode().IsRegular()
}
func hasCatalogFile(modelsDir string) bool {
	if modelsDir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(modelsDir, "catalog.json"))
	return err == nil && !info.IsDir()
}

func CacheDir() string {
	if envDir := strings.TrimSpace(os.Getenv("INFERYARD_CATALOG_CACHE_DIR")); envDir != "" {
		return envDir
	}
	home, _ := os.UserHomeDir()
	base, fallback, sub := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")), ".cache", "inferyard"
	if runtime.GOOS == "windows" {
		base, fallback, sub = os.Getenv("LOCALAPPDATA"), filepath.Join("AppData", "Local"), "InferYard"
	}
	if base == "" && home != "" {
		base = filepath.Join(home, fallback)
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, sub, "catalog")
}

func CachedBundleFingerprint() string {
	if dir := CacheDir(); dir != "" {
		if info, err := os.Stat(filepath.Join(dir, cacheBundleName)); err == nil && info.Mode().IsRegular() {
			return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
		}
	}
	return ""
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

func exeCandidateDirs() []string {
	exePath, _ := os.Executable()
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

func findExeResource(exeDir, rel string, check func(string) bool) string {
	for _, cand := range []string{filepath.Join(exeDir, "..", "Resources", rel), filepath.Join(exeDir, rel)} {
		if clean := filepath.Clean(cand); check(clean) {
			return clean
		}
	}
	return ""
}

func FindRepoModelsDir() string {
	if cwd, _ := os.Getwd(); cwd != "" {
		if found := walkUpForModelsDir(cwd, 12); found != "" {
			return found
		}
	}
	for _, exeDir := range exeCandidateDirs() {
		if found := cmp.Or(findExeResource(exeDir, "models", hasCatalogFile), walkUpForModelsDir(exeDir, 12)); found != "" {
			return found
		}
	}
	return ""
}
func FindBundledBundleFile() string {
	if envPath := strings.TrimSpace(os.Getenv("INFERYARD_BUNDLED_CATALOG_PATH")); isRegularFile(envPath) {
		return envPath
	}
	for _, exeDir := range exeCandidateDirs() {
		if found := findExeResource(exeDir, cacheBundleName, isRegularFile); found != "" {
			return found
		}
	}
	return ""
}

func readJSONFromFS(fsys fs.FS, relPath, label string, dst any) error {
	raw, err := fs.ReadFile(fsys, relPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", label, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("parse %s: %w", label, err)
	}
	return nil
}
func LoadFromDir(modelsDir string) (*RawCatalog, map[string][]RawEvidence, error) {
	doc, evMap, err := LoadFromFS(os.DirFS(modelsDir))
	if err != nil {
		return nil, nil, fmt.Errorf("read model catalog %s: %w", filepath.Join(modelsDir, "catalog.json"), err)
	}
	doc.SourceKind = "dir"
	return doc, evMap, nil
}
func loadCatalogSource(modelsDir string) (*RawCatalog, map[string][]RawEvidence, error) {
	if strings.TrimSpace(modelsDir) != "" {
		return LoadFromDir(modelsDir)
	}
	cat, evMap, _, err := LoadBestCatalog()
	return cat, evMap, err
}

func LoadFromFS(fsys fs.FS) (*RawCatalog, map[string][]RawEvidence, error) {
	if fsys == nil {
		return nil, nil, fmt.Errorf("nil catalog filesystem")
	}
	prefix, found := "", false
	for _, p := range []string{"", "models"} {
		if info, err := fs.Stat(fsys, path.Join(p, "catalog.json")); err == nil && !info.IsDir() {
			prefix, found = p, true
			break
		}
	}
	if !found {
		return nil, nil, fmt.Errorf("model catalog not found in fs")
	}
	catalogPath := path.Join(prefix, "catalog.json")
	var doc RawCatalog
	if err := readJSONFromFS(fsys, catalogPath, "model catalog "+catalogPath, &doc); err != nil {
		return nil, nil, err
	}
	doc.SourceKind = "bundled"
	evMap, err := loadEvidenceMapFS(fsys, path.Join(prefix, "evidence"))
	if err != nil {
		return nil, nil, err
	}
	return &doc, evMap, nil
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
		var doc RawEvidenceDoc
		if err := readJSONFromFS(fsys, path.Join(evidenceDir, ent.Name()), "evidence file "+ent.Name(), &doc); err != nil {
			return nil, err
		}
		if doc.ArtifactID != "" && doc.Entries != nil {
			evMap[doc.ArtifactID] = doc.Entries
		}
	}
	return evMap, nil
}

func formatPinnedURL(host, repo, seg, rev, relPath string) string {
	if repo == "" || rev == "" {
		return ""
	}
	if relPath != "" {
		return "https://" + host + "/" + repo + seg + rev + "/" + relPath
	}
	return "https://" + host + "/" + repo + seg + rev
}
func buildSourceURL(src *RawSource, host, seg, homepagePrefix string) (string, string) {
	if src == nil || src.Repo == "" || src.Revision == "" {
		return "", ""
	}
	return formatPinnedURL(host, src.Repo, seg, src.Revision, src.Path), "https://" + host + "/" + homepagePrefix + src.Repo
}
func CompanionURLs(comp RawCompanionFile) (hfURL, msURL string) {
	hfURL, _ = buildSourceURL(comp.Sources.HF, "huggingface.co", "/blob/", "")
	msURL, _ = buildSourceURL(comp.Sources.ModelScope, "modelscope.cn", "/blob/", "models/")
	return hfURL, msURL
}

func ArtifactURLs(art RawArtifact) (urlStr, mirrorLabel, mirrorURL, homepage string) {
	seg := "/blob/"
	if art.Format == "directory" {
		seg = "/tree/"
	}
	hfURL, hfHome := buildSourceURL(art.Sources.HF, "huggingface.co", seg, "")
	msURL, msHome := buildSourceURL(art.Sources.ModelScope, "modelscope.cn", seg, "models/")
	homepage = cmp.Or(hfHome, msHome)
	if homepage == "" && art.Sources.Polystrata != nil && art.Sources.Polystrata.GGUFSources != nil {
		if g := art.Sources.Polystrata.GGUFSources; g.HuggingFaceRepo != "" {
			homepage = "https://huggingface.co/" + g.HuggingFaceRepo
		} else if g.ModelScopeRepo != "" {
			homepage = "https://modelscope.cn/models/" + g.ModelScopeRepo
		}
	}
	if msURL != "" {
		mirrorLabel = "ModelScope"
	}
	return hfURL, mirrorLabel, msURL, homepage
}

func CompanionFilename(comp RawCompanionFile) string {
	if name := strings.TrimSpace(comp.Filename); name != "" {
		return name
	}
	for _, src := range []*RawSource{comp.Sources.HF, comp.Sources.ModelScope} {
		if src != nil {
			if p := strings.TrimRight(strings.TrimSpace(src.Path), "/"); p != "" {
				return path.Base(p)
			}
		}
	}
	return ""
}

func findArtifact(doc *RawCatalog, match func(*RawArtifact) bool) (*RawArtifact, bool) {
	if doc == nil {
		return nil, false
	}
	for i := range doc.Models {
		for j := range doc.Models[i].Artifacts {
			if art := &doc.Models[i].Artifacts[j]; match(art) {
				return art, true
			}
		}
	}
	return nil, false
}

func FindArtifactBySource(doc *RawCatalog, platform, repo, revision, filePath string) (*RawArtifact, bool) {
	trim := func(s string) string { return strings.Trim(strings.TrimSpace(s), "/") }
	wantRepo, wantRev, wantPath := trim(repo), strings.TrimSpace(revision), trim(filePath)
	if wantRepo == "" || wantRev == "" || wantPath == "" {
		return nil, false
	}
	plat := strings.ToLower(strings.TrimSpace(platform))
	return findArtifact(doc, func(art *RawArtifact) bool {
		var src *RawSource
		if plat == "huggingface" {
			src = art.Sources.HF
		} else if plat == "modelscope" {
			src = art.Sources.ModelScope
		}
		return src != nil && strings.EqualFold(trim(src.Repo), wantRepo) && strings.EqualFold(strings.TrimSpace(src.Revision), wantRev) && trim(src.Path) == wantPath
	})
}

func FindArtifactByIDOrURL(doc *RawCatalog, raw string) (*RawArtifact, bool) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return nil, false
	}
	return findArtifact(doc, func(art *RawArtifact) bool {
		if art.ID == target {
			return true
		}
		hfURL, _, msURL, _ := ArtifactURLs(*art)
		return (hfURL != "" && target == hfURL) || (msURL != "" && target == msURL)
	})
}

func ParseBundle(raw []byte) (*RawCatalog, map[string][]RawEvidence, error) {
	bad := func(format string, args ...any) (*RawCatalog, map[string][]RawEvidence, error) {
		return nil, nil, fmt.Errorf("invalid catalog bundle: "+format, args...)
	}
	root, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		if errors.Is(err, errNotJSONObject) {
			return bad("expected JSON object")
		}
		return nil, nil, fmt.Errorf("parse catalog bundle: %w", err)
	}
	rawCat := asMap(root["catalog"])
	if rawCat == nil {
		return bad("missing catalog envelope")
	}
	rawEvDocs := map[string]map[string]any{}
	if root["evidence"] != nil {
		evMap := asMap(root["evidence"])
		if evMap == nil {
			return bad("evidence must be a JSON object")
		}
		for artID, rawEntries := range evMap {
			if rawEntries == nil {
				continue
			}
			entries, ok := rawEntries.([]any)
			if !ok {
				return bad("evidence[%s] must be an array", artID)
			}
			rawEvDocs[artID] = map[string]any{"schema_version": json.Number("1"), "definition": "model-evidence.v1", "artifact_id": artID, "entries": entries}
		}
	}
	if errs := ValidateCatalogRaw(rawCat, rawEvDocs); len(errs) > 0 {
		return bad("%s", strings.Join(errs[:min(len(errs), 5)], "; "))
	}
	var env bundleEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, fmt.Errorf("decode catalog bundle: %w", err)
	}
	if env.Evidence == nil {
		env.Evidence = map[string][]RawEvidence{}
	}
	return &env.Catalog, env.Evidence, nil
}

func LoadBundleFile(filePath string) (*RawCatalog, map[string][]RawEvidence, error) {
	info, statErr := os.Stat(filePath)
	cacheable, cleanPath := statErr == nil && info.Mode().IsRegular(), filepath.Clean(filePath)
	if cacheable {
		bundleFileCacheMu.RLock()
		entry, hit := bundleFileCache[cleanPath]
		bundleFileCacheMu.RUnlock()
		if hit && entry.size == info.Size() && entry.modTimeNs == info.ModTime().UnixNano() {
			catCopy := entry.catalog
			return &catCopy, maps.Clone(entry.evidence), nil
		}
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, nil, err
	}
	doc, evMap, err := ParseBundle(raw)
	if err != nil {
		return nil, nil, err
	}
	if cacheable {
		bundleFileCacheMu.Lock()
		if len(bundleFileCache) >= maxBundleCacheLength {
			clear(bundleFileCache)
		}
		bundleFileCache[cleanPath] = bundleFileCacheEntry{size: info.Size(), modTimeNs: info.ModTime().UnixNano(), catalog: *doc, evidence: maps.Clone(evMap)}
		bundleFileCacheMu.Unlock()
	}
	return doc, evMap, nil
}

func LoadBestCatalog() (*RawCatalog, map[string][]RawEvidence, string, error) {
	cachePath := ""
	if dir := CacheDir(); dir != "" {
		if p := filepath.Join(dir, cacheBundleName); isRegularFile(p) {
			cachePath = p
		}
	}
	for _, cand := range []struct {
		kind, path string
		load       func(string) (*RawCatalog, map[string][]RawEvidence, error)
	}{
		{"cache", cachePath, LoadBundleFile},
		{"bundled", FindBundledBundleFile(), LoadBundleFile},
		{"bundled", FindRepoModelsDir(), LoadFromDir},
	} {
		if cand.path != "" {
			if doc, ev, err := cand.load(cand.path); err == nil {
				if cand.kind == "cache" {
					backfillEmbeddedMetadata(doc)
				}
				doc.SourceKind = cand.kind
				return doc, ev, cand.kind, nil
			}
		}
	}
	if doc, ev, err := LoadFromFS(embeddedmodels.FS()); err == nil {
		doc.SourceKind = "bundled"
		return doc, ev, "bundled", nil
	}
	return nil, nil, "", fmt.Errorf("no valid model catalog found")
}

func backfillEmbeddedMetadata(doc *RawCatalog) {
	if doc == nil {
		return
	}
	emb, _, err := LoadFromFS(embeddedmodels.FS())
	if err != nil || emb == nil {
		return
	}
	embModels := make(map[string]RawModel, len(emb.Models))
	embArtPub := make(map[string]string)
	for _, em := range emb.Models {
		embModels[em.ID] = em
		for _, ea := range em.Artifacts {
			if pub := strings.TrimSpace(ea.Publisher); pub != "" {
				embArtPub[ea.ID] = pub
			}
		}
	}
	if len(embModels) == 0 && len(embArtPub) == 0 {
		return
	}
	models := slices.Clone(doc.Models)
	for i := range models {
		origModelPub := strings.TrimSpace(models[i].Publisher)
		if em, ok := embModels[models[i].ID]; ok {
			if strings.TrimSpace(models[i].BaseModel) == "" && strings.TrimSpace(em.BaseModel) != "" {
				models[i].BaseModel = strings.TrimSpace(em.BaseModel)
				if embPub := strings.TrimSpace(em.Publisher); embPub != "" && !strings.EqualFold(origModelPub, embPub) {
					models[i].Publisher = embPub
				}
			} else if origModelPub == "" && strings.TrimSpace(em.Publisher) != "" {
				models[i].Publisher = strings.TrimSpace(em.Publisher)
			}
		}
		var clonedArts []RawArtifact
		for j := range models[i].Artifacts {
			a := models[i].Artifacts[j]
			embPub, ok := embArtPub[a.ID]
			if !ok {
				continue
			}
			curPub := strings.TrimSpace(a.Publisher)
			if curPub == embPub {
				continue
			}
			// Sync stale cached artifact publishers that were empty, case-only mismatches
			// (e.g. "unsloth" -> "Unsloth"), or carried the legacy base-model org placeholder.
			if curPub == "" || strings.EqualFold(curPub, embPub) || (origModelPub != "" && strings.EqualFold(curPub, origModelPub)) {
				if clonedArts == nil {
					clonedArts = slices.Clone(models[i].Artifacts)
				}
				clonedArts[j].Publisher = embPub
			}
		}
		if clonedArts != nil {
			models[i].Artifacts = clonedArts
		}
	}
	doc.Models = models
}

func readValidCachedETag(cacheDir, targetURL string) (string, bool) {
	return readValidCachedETagWithSHA(cacheDir, targetURL, "")
}
func readValidCachedETagWithSHA(cacheDir, targetURL, expectedSHA string) (string, bool) {
	metaBytes, err := os.ReadFile(filepath.Join(cacheDir, cacheMetaName))
	var meta cacheMeta
	if err != nil || json.Unmarshal(metaBytes, &meta) != nil || meta.URL != targetURL || meta.ETag == "" || meta.SHA256 == "" {
		return "", false
	}
	raw, err := os.ReadFile(filepath.Join(cacheDir, cacheBundleName))
	if err != nil {
		return "", false
	}
	if actual := sha256Hex(raw); actual != meta.SHA256 || (expectedSHA != "" && actual != strings.ToLower(expectedSHA)) {
		return "", false
	}
	if _, _, err := ParseBundle(raw); err != nil {
		return "", false
	}
	return meta.ETag, true
}

func writeFileAtomic(dest string, data []byte) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(dest)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_, wErr := tmp.Write(data)
	if err := cmp.Or(wErr, tmp.Close()); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func transportWithProxy(base http.RoundTripper, proxyURL *url.URL) *http.Transport {
	t, _ := base.(*http.Transport)
	if t == nil {
		t, _ = http.DefaultTransport.(*http.Transport)
	}
	tr := &http.Transport{}
	if t != nil {
		tr = t.Clone()
	}
	tr.Proxy = nil
	if proxyURL != nil {
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	return tr
}

func buildRefreshHTTPClient(opts RefreshOptions) (*http.Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	proxyStr := strings.TrimSpace(opts.ProxyOrigin)
	if proxyStr == "" {
		return cmp.Or(opts.Client, &http.Client{Timeout: timeout}), nil
	}
	proxyURL, err := url.Parse(proxyStr)
	if err != nil || proxyURL.Scheme == "" || proxyURL.Host == "" {
		return nil, fmt.Errorf("invalid proxy_origin %q", proxyStr)
	}
	cp := http.Client{Timeout: timeout}
	if opts.Client != nil {
		cp = *opts.Client
		if opts.Timeout > 0 {
			cp.Timeout = opts.Timeout
		}
	}
	cp.Transport = transportWithProxy(cp.Transport, proxyURL)
	return &cp, nil
}

func RefreshRemote(ctx context.Context, targetURL string, client *http.Client) RefreshResult {
	return RefreshRemoteWithOptions(ctx, RefreshOptions{URL: targetURL, Client: client})
}
func RefreshRemoteWithOptions(ctx context.Context, opts RefreshOptions) RefreshResult {
	urlStr, dir, expectedSHA := cmp.Or(strings.TrimSpace(opts.URL), BundleURL()), cmp.Or(strings.TrimSpace(opts.CacheDir), CacheDir()), strings.TrimSpace(opts.ExpectedSHA256)
	if dir == "" {
		return RefreshResult{Status: "offline_fallback", URL: urlStr, Error: "cache_dir_unavailable"}
	}
	bundlePath, metaPath := filepath.Join(dir, cacheBundleName), filepath.Join(dir, cacheMetaName)
	fail := func(status, msg string) RefreshResult {
		return RefreshResult{Status: status, URL: urlStr, CachePath: bundlePath, Error: msg}
	}
	etag, validCache := readValidCachedETagWithSHA(dir, urlStr, expectedSHA)
	client, err := buildRefreshHTTPClient(opts)
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	req.Header = http.Header{"Accept": {"application/json"}, "User-Agent": {"InferYard-Catalog/1"}}
	if validCache && etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		if validCache {
			return RefreshResult{Status: "not_modified", ETag: etag, URL: urlStr, CachePath: bundlePath}
		}
		return fail("rejected", "unexpected_304_without_valid_cache")
	case http.StatusOK:
	default:
		return fail("offline_fallback", fmt.Sprintf("http_%d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleBytes+1))
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	if len(raw) > maxBundleBytes {
		return fail("rejected", "bundle_too_large")
	}
	actualSHA := sha256Hex(raw)
	if expectedSHA != "" && actualSHA != strings.ToLower(expectedSHA) {
		return RefreshResult{Status: "rejected", URL: urlStr, CachePath: bundlePath, Error: "sha256_mismatch", Expected: expectedSHA, Actual: actualSHA}
	}
	doc, _, err := ParseBundle(raw)
	if err != nil {
		return fail("rejected", err.Error())
	}
	if err := writeFileAtomic(bundlePath, raw); err != nil {
		return fail("offline_fallback", err.Error())
	}
	newETag := strings.TrimSpace(resp.Header.Get("ETag"))
	_ = writeJSONAtomic(metaPath, cacheMeta{ETag: newETag, SHA256: actualSHA, URL: urlStr})
	return RefreshResult{Status: "updated", ETag: newETag, SHA256: actualSHA, URL: urlStr, CachePath: bundlePath, FamilyCount: len(doc.Models)}
}

func BuildCatalogBundle(modelsDir string, opts BuildBundleOptions) (BuildBundleResult, error) {
	report, catDoc, evFiles, err := verifyModelsDirData(cmp.Or(strings.TrimSpace(modelsDir), FindRepoModelsDir()))
	if err != nil {
		return BuildBundleResult{}, err
	}
	if len(report.Errors) > 0 {
		return BuildBundleResult{}, fmt.Errorf("catalog validation failed:\n%s", strings.Join(report.Errors[:min(len(report.Errors), 20)], "\n"))
	}
	evMap := make(map[string][]map[string]any, len(evFiles))
	for _, ef := range evFiles {
		if artID := asString(ef.Doc["artifact_id"]); artID != "" {
			if _, ok := ef.Doc["entries"].([]any); ok {
				evMap[artID] = mapSlice(ef.Doc["entries"])
			}
		}
	}
	raw, err := marshalIndentedJSON(struct {
		Catalog  map[string]any              `json:"catalog"`
		Evidence map[string][]map[string]any `json:"evidence"`
	}{Catalog: catDoc, Evidence: evMap})
	if err != nil {
		return BuildBundleResult{}, fmt.Errorf("encode catalog bundle: %w", err)
	}
	meta := BuildBundleMeta{
		SchemaVersion: 1, Definition: BundleMetaDefinition, SHA256: sha256Hex(raw), Bytes: len(raw),
		FamilyCount: report.FamilyCount, EvidenceArtifactCount: len(evMap),
		GeneratedAt: nowUTC(opts.Now).Format("2006-01-02T15:04:05.000000+00:00"), SourceCommit: strings.TrimSpace(opts.SourceCommit),
	}
	writeOut := func(dst, label string, data []byte) error {
		if dst == "" {
			return nil
		}
		if err := writeFileAtomic(dst, data); err != nil {
			return fmt.Errorf("write %s %s: %w", label, dst, err)
		}
		return nil
	}
	outName := cacheBundleName
	if opts.OutPath != "" {
		outName = filepath.Base(opts.OutPath)
	}
	var metaBytes []byte
	if opts.MetaOut != "" {
		if metaBytes, err = marshalIndentedJSON(meta); err != nil {
			return BuildBundleResult{}, fmt.Errorf("encode meta: %w", err)
		}
	}
	for _, out := range []struct {
		dst, label string
		data       []byte
	}{
		{opts.OutPath, "bundle", raw},
		{opts.SHA256Out, "sha256", []byte(fmt.Sprintf("%s  %s\n", meta.SHA256, outName))},
		{opts.MetaOut, "meta", metaBytes},
	} {
		if err := writeOut(out.dst, out.label, out.data); err != nil {
			return BuildBundleResult{}, err
		}
	}
	return BuildBundleResult{OutPath: opts.OutPath, Raw: raw, Meta: meta, SHA256Out: opts.SHA256Out, MetaOut: opts.MetaOut}, nil
}

func decodeRawJSONObject(raw []byte, label string) (map[string]any, error) {
	obj, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", label, err)
	}
	return obj, nil
}
func readRawJSONFile(filePath, readLabel string) (map[string]any, error) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", readLabel, err)
	}
	return decodeRawJSONObject(raw, filePath)
}
func normalizeJSONValue(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return decodeJSONUseNumber(raw)
}

func VerifyModelsDir(modelsDir string) (VerifyReport, error) {
	report, _, _, err := verifyModelsDirData(modelsDir)
	return report, err
}

func verifyModelsDirData(modelsDir string) (VerifyReport, map[string]any, []rawEvidenceFile, error) {
	dir, err := resolveModelsDir(modelsDir)
	if err != nil {
		return VerifyReport{}, nil, nil, err
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != "" {
		dir = resolved
	}
	catPath := filepath.Join(dir, "catalog.json")
	rawCat, err := readRawJSONFile(catPath, "model catalog "+catPath)
	if err != nil {
		return VerifyReport{}, nil, nil, err
	}
	evDir := filepath.Join(dir, "evidence")
	var evFiles []rawEvidenceFile
	if entries, err := os.ReadDir(evDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			doc, err := readRawJSONFile(filepath.Join(evDir, ent.Name()), "evidence file "+ent.Name())
			if err != nil {
				return VerifyReport{}, nil, nil, err
			}
			evFiles = append(evFiles, rawEvidenceFile{
				FileName: ent.Name(), Key: cmp.Or(asString(doc["artifact_id"]), strings.TrimSuffix(ent.Name(), ".json")), Doc: doc,
			})
		}
	} else if !os.IsNotExist(err) {
		return VerifyReport{}, nil, nil, fmt.Errorf("read evidence dir %s: %w", evDir, err)
	}
	errs, seenArtifacts := validateCatalogCore(rawCat)
	errs = append(errs, validateEvidenceDocs(evFiles, seenArtifacts, true)...)
	models, _ := rawCat["models"].([]any)
	return VerifyReport{ModelsDir: dir, FamilyCount: len(models), EvidenceCount: len(evFiles), Errors: errs}, rawCat, evFiles, nil
}

func ValidateCatalogRaw(rawCatalog map[string]any, rawEvidence map[string]map[string]any) []string {
	errs, seenArtifacts := validateCatalogCore(rawCatalog)
	if rawEvidence == nil {
		return errs
	}
	evFiles := make([]rawEvidenceFile, 0, len(rawEvidence))
	for _, key := range slices.Sorted(maps.Keys(rawEvidence)) {
		evFiles = append(evFiles, rawEvidenceFile{Key: key, Doc: rawEvidence[key]})
	}
	return append(errs, validateEvidenceDocs(evFiles, seenArtifacts, false)...)
}

func validateEvidenceDocs(evFiles []rawEvidenceFile, seenArtifacts map[string]bool, checkDupes bool) []string {
	if len(evFiles) == 0 {
		return nil
	}
	evSchema, err := compiledEvidenceSchema()
	if err != nil {
		return []string{fmt.Sprintf("evidence schema compiler error: %v", err)}
	}
	majors, seenByKey := loadSuiteMajors(), map[string]string{}
	var errs errList
	for _, ef := range evFiles {
		if checkDupes {
			if prev, dup := seenByKey[ef.Key]; dup {
				errs.addf("evidence[%s]: duplicate artifact_id across %s and %s", ef.Key, prev, ef.FileName)
			} else {
				seenByKey[ef.Key] = ef.FileName
			}
		}
		errs = append(errs, validateSingleEvidenceDoc(ef.Key, ef.Doc, seenArtifacts, evSchema, majors)...)
	}
	return errs
}

func validateCatalogCore(rawCatalog map[string]any) ([]string, map[string]bool) {
	errs := errList{}
	if rawCatalog == nil {
		return append(errs, "catalog schema error at <root>: expected JSON object"), nil
	}
	normCat, err := normalizeJSONValue(rawCatalog)
	if err != nil {
		errs.addf("catalog schema error at <root>: %v", err)
		return errs, nil
	}
	stripped := stripDerivedFields(asMap(normCat))
	if sch, schErr := compiledCatalogSchema(); schErr != nil {
		errs.addf("catalog schema compiler error: %v", schErr)
	} else {
		errs = append(errs, collectSchemaErrors(sch, stripped, "catalog")...)
	}
	seenFamilies, seenArtifacts := map[string]bool{}, map[string]bool{}
	for _, fam := range mapSlice(stripped["models"]) {
		fid := asString(fam["id"])
		errs.checkf(seenFamilies[fid], "duplicate family id: %s", fid)
		seenFamilies[fid] = true
		for _, art := range mapSlice(fam["artifacts"]) {
			errs = append(errs, validateRawArtifact(art, seenArtifacts)...)
		}
	}
	return errs, seenArtifacts
}

func stripDerivedFields(doc map[string]any) map[string]any {
	out := maps.Clone(doc)
	maps.DeleteFunc(out, func(k string, _ any) bool { return strings.HasPrefix(k, "_") })
	cloneItems := func(raw any, fn func(map[string]any)) any {
		list, ok := raw.([]any)
		if !ok {
			return raw
		}
		cp := slices.Clone(list)
		for i, item := range cp {
			if m := asMap(item); m != nil {
				mc := maps.Clone(m)
				fn(mc)
				cp[i] = mc
			}
		}
		return cp
	}
	out["models"] = cloneItems(out["models"], func(fam map[string]any) {
		delete(fam, "curation_tier")
		if _, ok := fam["artifacts"].([]any); ok {
			fam["artifacts"] = cloneItems(fam["artifacts"], func(art map[string]any) {
				delete(art, "evidence")
				delete(art, "curation_tier")
			})
		}
	})
	return out
}

func collectSchemaErrors(sch *jsonschema.Schema, doc any, prefix string) []string {
	err := sch.Validate(doc)
	if err == nil {
		return nil
	}
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []string{fmt.Sprintf("%s schema error at <root>: %v", prefix, err)}
	}
	var out errList
	for _, unit := range ve.BasicOutput().Errors {
		if unit.Error == nil || unit.KeywordLocation == "" {
			continue
		}
		loc := "<root>"
		if trimmed := strings.TrimPrefix(unit.InstanceLocation, "/"); trimmed != "" {
			loc = jsonPointerToPath.Replace(trimmed)
		}
		out.addf("%s schema error at %s: %s", prefix, loc, unit.Error.String())
	}
	if len(out) == 0 {
		out.addf("%s schema error at <root>: %s", prefix, ve.Error())
	}
	slices.Sort(out)
	return out
}

func isTrustedSourceURL(rawURL string) bool {
	if rawURL == "" {
		return true
	}
	u, err := url.Parse(rawURL)
	return err == nil && u.Scheme == "https" && u.User == nil && trustedSourceHosts[u.Host] && strings.HasPrefix(rawURL, "https://"+u.Host+"/")
}
func firstSourceBasename(sources map[string]any) string {
	for _, key := range []string{"hf", "modelscope"} {
		if p := strings.TrimSpace(asString(asMap(sources[key])["path"])); p != "" {
			return path.Base(p)
		}
	}
	return ""
}
func validatePinnedSources(prefix string, sources map[string]any, requirePath bool) ([]string, bool) {
	var errs errList
	hasSource := false
	for _, key := range []string{"hf", "modelscope"} {
		src, ok := sources[key].(map[string]any)
		if !ok {
			continue
		}
		hasSource = true
		errs.checkf(!pinnedRevRE.MatchString(asString(src["revision"])), "%s.%s: revision must be 40-char lowercase hex", prefix, key)
		repo := asString(src["repo"])
		errs.checkf(strings.Contains(repo, "://") && !isTrustedSourceURL(repo), "%s.%s: untrusted host in %s", prefix, key, repo)
		errs.checkf(requirePath && strings.TrimSpace(asString(src["path"])) == "", "%s.%s: path is required for companion file", prefix, key)
	}
	return errs, hasSource
}

func validateRawArtifact(art map[string]any, seenArtifacts map[string]bool) []string {
	var errs errList
	aid, sources := asString(art["id"]), asMap(art["sources"])
	errs.checkf(seenArtifacts[aid], "duplicate artifact id: %s", aid)
	seenArtifacts[aid] = true
	srcErrs, _ := validatePinnedSources(aid, sources, false)
	errs = append(errs, srcErrs...)

	seg := "/blob/"
	if asString(art["format"]) == "directory" {
		seg = "/tree/"
	}
	hf, ms := asMap(sources["hf"]), asMap(sources["modelscope"])
	for _, pair := range [][2]string{
		{"url", formatPinnedURL("huggingface.co", asString(hf["repo"]), seg, asString(hf["revision"]), asString(hf["path"]))},
		{"mirror_url", formatPinnedURL("modelscope.cn", asString(ms["repo"]), seg, asString(ms["revision"]), asString(ms["path"]))},
		{"url", asString(art["url"])}, {"mirror_url", asString(art["mirror_url"])},
	} {
		errs.checkf(pair[1] != "" && !isTrustedSourceURL(pair[1]), "%s.%s: untrusted host in %s", aid, pair[0], pair[1])
	}

	primaryName, seenComp := strings.ToLower(firstSourceBasename(sources)), map[string]bool{}
	for idx, comp := range mapSlice(art["companion_files"]) {
		prefix, cSrcs := fmt.Sprintf("%s.companion_files[%d]", aid, idx), asMap(comp["sources"])
		cErrs, hasSrc := validatePinnedSources(prefix, cSrcs, true)
		errs = append(errs, cErrs...)
		errs.checkf(!hasSrc, "%s.sources: at least one of hf or modelscope is required", prefix)
		fname := cmp.Or(strings.TrimSpace(asString(comp["filename"])), firstSourceBasename(cSrcs))
		if !config.IsSafeCompanionFilename(fname) {
			errs.addf("%s.filename: invalid companion filename %q", prefix, fname)
			continue
		}
		lower := strings.ToLower(fname)
		errs.checkf(primaryName != "" && lower == primaryName, "%s.filename: %q collides with primary artifact filename", prefix, fname)
		errs.checkf(seenComp[lower], "%s.filename: duplicate companion filename %q", prefix, fname)
		seenComp[lower] = true
	}
	return errs
}

func validateSingleEvidenceDoc(key string, doc map[string]any, seenArtifacts map[string]bool, evSchema *jsonschema.Schema, majors map[string]string) []string {
	var errs errList
	artID := cmp.Or(asString(doc["artifact_id"]), key)
	errs.checkf(!seenArtifacts[artID], "evidence references unknown artifact_id: %s", artID)
	normDoc, err := normalizeJSONValue(doc)
	if err != nil {
		errs.addf("evidence[%s] schema error at <root>: %v", artID, err)
		return errs
	}
	errs = append(errs, collectSchemaErrors(evSchema, normDoc, fmt.Sprintf("evidence[%s]", artID))...)
	for i, entry := range mapSlice(asMap(normDoc)["entries"]) {
		p := fmt.Sprintf("evidence[%s].entries.%d", artID, i)
		_, hasLegacy := entry["inferyard_version"]
		errs.checkf(hasLegacy, "%s.inferyard_version: legacy inferyard_version field not allowed", p)
		if suite, ok := entry["suite"].(string); ok {
			if wantMajor, supported := majors[suite]; !supported {
				errs.addf("%s.suite: unsupported suite %q", p, suite)
			} else if bver, ok := entry["bundle_version"].(string); ok {
				major, _, _ := strings.Cut(bver, ".")
				errs.checkf(major != wantMajor, "%s.bundle_version: incompatible version %q", p, bver)
			}
		}
		if sver, ok := entry["scorer_version"].(string); ok {
			errs.checkf(!supportedScorerVersions[sver], "%s.scorer_version: unsupported scorer %q", p, sver)
		}
		if cats := asMap(entry["category_scores"]); len(cats) > 0 {
			for _, k := range slices.Sorted(maps.Keys(cats)) {
				obj := asMap(cats[k])
				if passed, tot := optInt64(obj["passed"]), optInt64(obj["total"]); passed != nil && tot != nil && *passed > *tot {
					errs.addf("%s.category_scores.%s: passed (%d) exceeds total (%d)", p, k, *passed, *tot)
				}
			}
		}
		if lc := asMap(entry["launch_config"]); len(lc) > 0 {
			validateEvidenceLaunchConfigSemantics(p+".launch_config", lc, &errs)
		}
	}
	return errs
}
