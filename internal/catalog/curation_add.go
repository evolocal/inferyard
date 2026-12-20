package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"inferyard/internal/evidence"
)

const dirMirrorToleranceBytes = int64(1 << 20)

// CurationPreparationError carries structured preparation metadata for catalog resolution failures.
type CurationPreparationError struct {
	Reason  string
	Code    int
	Details map[string]any
	Err     error
}

func (e *CurationPreparationError) Error() string {
	if e == nil {
		return ""
	}
	if e.Reason != "" {
		return e.Reason
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("preparation_error (code %d)", e.Code)
}
func (e *CurationPreparationError) Unwrap() error                      { return e.Err }
func (e *CurationPreparationError) PreparationReason() string          { return e.Reason }
func (e *CurationPreparationError) PreparationDetails() map[string]any { return e.Details }
func (e *CurationPreparationError) PreparationCode() int {
	if e.Code == 0 {
		return 2
	}
	return e.Code
}

// PreparationErrorDetailer is implemented by errors carrying structured preparation metadata.
type PreparationErrorDetailer interface {
	error
	PreparationReason() string
	PreparationCode() int
	PreparationDetails() map[string]any
}

func newCurationPrepError(reason string, details map[string]any) *CurationPreparationError {
	return &CurationPreparationError{Reason: reason, Code: 2, Details: details}
}

func curationFailureDetails(stage, cause string) map[string]any {
	return map[string]any{"failure_stage": stage, "failure_cause": cause}
}

// ModelResolveRequest configures URL resolution for catalog add and mirror probing.
type ModelResolveRequest struct {
	URL, Kind, TokenEnv, ProxyOrigin, HFEndpoint, ModelScopeEndpoint string
	Timeout                                                          time.Duration
	HTTPClient                                                       *http.Client
}

// ModelURLResolver resolves a HuggingFace or ModelScope URL into a model-resolve.v1 map.
type ModelURLResolver func(ctx context.Context, req ModelResolveRequest) (map[string]any, error)

// MirrorProbeOptions configures ProbeModelScopeMirror.
type MirrorProbeOptions struct {
	Timeout            time.Duration
	ProxyOrigin        string
	ModelScopeEndpoint string
	HTTPClient         *http.Client
	Resolver           ModelURLResolver
}

// CatalogAddOptions configures AddCatalogEntry.
type CatalogAddOptions struct {
	ArtifactID, Title, Engine, Quantization, SummaryEN, SummaryZH string
	TokenEnv, ProxyOrigin, MirrorSourceURL                        string
	NoMirrorProbe                                                 bool
	Timeout                                                       time.Duration
	HFEndpoint, ModelScopeEndpoint                                string
	HTTPClient                                                    *http.Client
	Resolver                                                      ModelURLResolver
}

// PreferredSource identifies the preferred download source selected by AddCatalogEntry.
type PreferredSource struct {
	Platform    string `json:"platform"`
	PinnedURL   string `json:"pinned_url"`
	DownloadURL string `json:"download_url"`
}

// CatalogAddResult mirrors the return payload of AddCatalogEntry.
type CatalogAddResult struct {
	Status          string          `json:"status"`
	FamilyID        string          `json:"family_id"`
	ArtifactID      string          `json:"artifact_id"`
	Resolved        map[string]any  `json:"resolved"`
	MirrorResolved  map[string]any  `json:"mirror_resolved"`
	MirrorProbe     map[string]any  `json:"mirror_probe"`
	PreferredSource PreferredSource `json:"preferred_source"`
}

// ResolvedKind infers normalized artifact kind ('directory', 'gguf', or 'ninfer').
func ResolvedKind(resolved map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(asString(resolved["kind"]))) {
	case "directory", "gguf", "ninfer":
		return strings.ToLower(strings.TrimSpace(asString(resolved["kind"])))
	}
	p := strings.ToLower(asString(resolved["path"]))
	if strings.HasSuffix(p, ".ninfer") {
		return "ninfer"
	}
	if strings.HasSuffix(p, ".gguf") {
		return "gguf"
	}
	return "directory"
}

// MirrorSizesCompatible verifies primary and mirror byte sizes are known and match.
func MirrorSizesCompatible(kind string, primaryBytes, mirrorBytes *int64) bool {
	if primaryBytes == nil || mirrorBytes == nil || *primaryBytes <= 0 || *mirrorBytes <= 0 {
		return false
	}
	if kind == "directory" {
		tol := max(dirMirrorToleranceBytes, int64(float64(*primaryBytes)*0.001))
		diff := *mirrorBytes - *primaryBytes
		return diff >= -tol && diff <= tol
	}
	return *mirrorBytes == *primaryBytes
}

// BuildModelScopeMirrorURL builds the canonical same-repo ModelScope mirror URL for a resolved HF source.
func BuildModelScopeMirrorURL(resolved map[string]any) string {
	if asString(resolved["platform"]) != "huggingface" {
		return ""
	}
	repo := strings.Trim(asString(resolved["repository"]), "/")
	if repo == "" || !strings.Contains(repo, "/") {
		return ""
	}
	relPath := strings.Trim(asString(resolved["path"]), "/")
	if ResolvedKind(resolved) == "directory" {
		if relPath == "" {
			return "https://modelscope.cn/models/" + repo
		}
		return "https://modelscope.cn/models/" + repo + "/tree/master/" + quoteCurationURLPath(relPath)
	}
	if relPath == "" {
		return ""
	}
	return "https://modelscope.cn/models/" + repo + "/resolve/master/" + quoteCurationURLPath(relPath)
}

func parseDirectoryAssetSizeMap(raw any) map[string]int64 {
	out := map[string]int64{}
	switch m := raw.(type) {
	case map[string]int64:
		for k, v := range m {
			if v < 0 {
				return nil
			}
			out[k] = v
		}
	case map[string]int:
		for k, v := range m {
			if v < 0 {
				return nil
			}
			out[k] = int64(v)
		}
	case map[string]any:
		for k, v := range m {
			sz, ok := validBytes(v)
			if !ok {
				return nil
			}
			out[k] = sz
		}
	default:
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// VerifyMirrorEquivalence verifies that mirror matches resolved in kind and runtime file sizes.
func VerifyMirrorEquivalence(resolved, mirror map[string]any, checkedURL string) map[string]any {
	kind := ResolvedKind(resolved)
	if ResolvedKind(mirror) != kind {
		return map[string]any{"status": "kind_mismatch", "checked_url": checkedURL}
	}
	_, hasP := resolved["directory_assets"]
	_, hasM := mirror["directory_assets"]
	if kind == "directory" && (hasP || hasM) {
		pa, ma := parseDirectoryAssetSizeMap(resolved["directory_assets"]), parseDirectoryAssetSizeMap(mirror["directory_assets"])
		if pa == nil || ma == nil {
			return map[string]any{"status": "assets_unverified", "checked_url": checkedURL}
		}
		hasCfg, hasTok, hasW := false, false, false
		for rel := range ma {
			n := strings.ToLower(rel)
			hasCfg = hasCfg || n == "config.json"
			hasTok = hasTok || n == "tokenizer.json" || n == "tokenizer.model" || n == "tokenizer_config.json" || strings.HasSuffix(n, "/tokenizer.json")
			hasW = hasW || strings.HasSuffix(n, ".safetensors") || (strings.HasPrefix(path.Base(n), "pytorch_model") && strings.HasSuffix(n, ".bin"))
		}
		if !hasCfg || !hasTok || !hasW {
			return map[string]any{"status": "assets_mismatch", "checked_url": checkedURL, "reason": "incomplete_model_directory"}
		}
		var mismatched []string
		for rel, sz := range pa {
			if mSz, ok := ma[rel]; !ok || mSz != sz {
				mismatched = append(mismatched, rel)
			}
		}
		if len(mismatched) > 0 {
			sort.Strings(mismatched)
			return map[string]any{"status": "assets_mismatch", "checked_url": checkedURL, "mismatched_assets": mismatched[:min(len(mismatched), 10)]}
		}
		return nil
	}
	pBytes, pOK := validBytes(resolved["bytes"])
	mBytes, mOK := validBytes(mirror["bytes"])
	if !pOK || !mOK || pBytes <= 0 || mBytes <= 0 {
		return map[string]any{"status": "size_unverified", "checked_url": checkedURL, "primary_bytes": resolved["bytes"], "mirror_bytes": mirror["bytes"]}
	}
	if !MirrorSizesCompatible(kind, &pBytes, &mBytes) {
		return map[string]any{"status": "size_mismatch", "checked_url": checkedURL, "primary_bytes": pBytes, "mirror_bytes": mBytes}
	}
	return nil
}

// ProbeModelScopeMirror probes the canonical same-repo ModelScope mirror for a resolved HuggingFace source.
func ProbeModelScopeMirror(ctx context.Context, resolved map[string]any, opts MirrorProbeOptions) (map[string]any, map[string]any, error) {
	if asString(resolved["platform"]) != "huggingface" {
		return nil, map[string]any{"status": "skipped", "reason": "primary_not_huggingface"}, nil
	}
	candURL := BuildModelScopeMirrorURL(resolved)
	if candURL == "" {
		return nil, map[string]any{"status": "skipped", "reason": "unmappable_source"}, nil
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = ResolveModelURL
	}
	mirror, err := resolver(ctx, ModelResolveRequest{
		URL: candURL, Kind: ResolvedKind(resolved), Timeout: opts.Timeout,
		ProxyOrigin: opts.ProxyOrigin, ModelScopeEndpoint: opts.ModelScopeEndpoint, HTTPClient: opts.HTTPClient,
	})
	if err != nil {
		if ctx != nil && ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return nil, nil, err
		}
		var det PreparationErrorDetailer
		if errors.As(err, &det) {
			details := det.PreparationDetails()
			status := "probe_failed"
			if asString(details["failure_cause"]) == "not_found" {
				status = "not_found"
			}
			return nil, map[string]any{"status": status, "checked_url": candURL, "reason": det.PreparationReason(), "details": details}, nil
		}
		return nil, map[string]any{"status": "probe_failed", "checked_url": candURL, "reason": err.Error()}, nil
	}
	if mismatch := VerifyMirrorEquivalence(resolved, mirror, candURL); mismatch != nil {
		return nil, mismatch, nil
	}
	return mirror, map[string]any{"status": "matched", "checked_url": candURL, "pinned_url": mirror["pinned_url"]}, nil
}

// BuildNewCatalogArtifact builds the L1 catalog artifact map from resolved primary and optional mirror payloads.
func BuildNewCatalogArtifact(resolved map[string]any, modelID string, opts CatalogAddOptions, mirrorResolved map[string]any) (map[string]any, error) {
	srcEntry := func(r map[string]any) (string, string, map[string]any) {
		key := "hf"
		if asString(r["platform"]) == "modelscope" {
			key = "modelscope"
		}
		obj := map[string]any{"repo": asString(r["repository"]), "revision": asString(r["revision"])}
		if p := asString(r["path"]); p != "" {
			obj["path"] = p
		}
		return key, asString(r["repository"]), obj
	}
	pKey, pRepo, pObj := srcEntry(resolved)
	sources := map[string]any{pKey: pObj}
	if mirrorResolved != nil {
		mKey, _, mObj := srcEntry(mirrorResolved)
		if mKey == pKey {
			return nil, &evidence.ContractError{Field: "catalog_add", Reason: "mirror source must use the complementary platform (hf vs modelscope)"}
		}
		sources[mKey] = mObj
	}
	repo := firstNonEmpty(asString(asMap(sources["hf"])["repo"]), pRepo)
	var sizeBytes int64
	if b := optInt64(resolved["bytes"]); b != nil && *b > 0 {
		sizeBytes = *b
	} else if mirrorResolved != nil {
		if mb := optInt64(mirrorResolved["bytes"]); mb != nil && *mb > 0 {
			sizeBytes = *mb
		}
	}
	engine := firstNonEmpty(opts.Engine, "llama-cpp")
	isAppleOnly := engine == "vllm-metal" || engine == "mlx-lm" || engine == "omlx"
	if engine == "vllm-metal" {
		engine = "vllm"
	}
	estMem := 4 * GiB
	if sizeBytes > 0 {
		estMem = EstimateMemoryBytes(sizeBytes)
	}
	profile := map[string]any{
		"engine": engine, "min_ram_bytes": max(estMem, 2*GiB), "min_disk_bytes": DefaultMinDiskBytes(sizeBytes),
		"estimated_mem_bytes": estMem, "recommended_context": int64(8192), "quality_rank": 50,
	}
	if isAppleOnly {
		profile["platforms"] = map[string][]string{"Darwin": {"metal"}}
	}
	disp := firstNonEmpty(opts.Title, modelID)
	aid := opts.ArtifactID
	if aid == "" {
		tail := firstNonEmpty(opts.Quantization, opts.Engine, "llama-cpp")
		aid = fmt.Sprintf("model-%s-%s", curationSlugRE.ReplaceAllString(strings.ToLower(modelID), "-"), curationSlugRE.ReplaceAllString(strings.ToLower(tail), "-"))
	}
	publisher, _, hasSlash := strings.Cut(repo, "/")
	if !hasSlash {
		publisher = "community"
	}
	platform := "any"
	if isAppleOnly {
		platform = "darwin/arm64"
	}
	return map[string]any{
		"id": aid, "title": map[string]string{"en": disp, "zh-Hans": disp},
		"summary": map[string]string{
			"en":      firstNonEmpty(opts.SummaryEN, fmt.Sprintf("%s (L1 listed, pending benchmark verification).", disp)),
			"zh-Hans": firstNonEmpty(opts.SummaryZH, fmt.Sprintf("%s（L1 新收录，待批量测评验证）。", disp)),
		},
		"format": ResolvedKind(resolved), "quantization": firstNonEmpty(opts.Quantization, "default"),
		"publisher": publisher, "platform": platform, "download_bytes": sizeBytes,
		"sources": sources, "profiles": []any{profile},
	}, nil
}

// AddCatalogEntry resolves a HuggingFace or ModelScope URL and atomically appends an L1 entry to catalog.json.
func AddCatalogEntry(ctx context.Context, sourceURL, modelID, modelsDir string, opts CatalogAddOptions) (CatalogAddResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CatalogAddResult{}, err
	}
	if sourceURL == "" || modelID == "" {
		return CatalogAddResult{}, &evidence.ContractError{Field: "catalog_add", Reason: "add requires --source and --model"}
	}
	targetDir := firstNonEmpty(modelsDir, FindRepoModelsDir())
	if targetDir == "" {
		return CatalogAddResult{}, fmt.Errorf("model catalog directory not found")
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = ResolveModelURL
	}
	resolved, err := resolver(ctx, ModelResolveRequest{
		URL: sourceURL, Kind: "auto", TokenEnv: opts.TokenEnv, Timeout: opts.Timeout,
		ProxyOrigin: opts.ProxyOrigin, HFEndpoint: opts.HFEndpoint, ModelScopeEndpoint: opts.ModelScopeEndpoint, HTTPClient: opts.HTTPClient,
	})
	if err != nil {
		return CatalogAddResult{}, err
	}
	var mirrorResolved, mirrorProbe map[string]any
	if opts.MirrorSourceURL != "" {
		mirrorResolved, err = resolver(ctx, ModelResolveRequest{
			URL: opts.MirrorSourceURL, Kind: "auto", Timeout: opts.Timeout, ProxyOrigin: opts.ProxyOrigin,
			HFEndpoint: opts.HFEndpoint, ModelScopeEndpoint: opts.ModelScopeEndpoint, HTTPClient: opts.HTTPClient,
		})
		if err != nil {
			return CatalogAddResult{}, err
		}
		if asString(mirrorResolved["platform"]) == asString(resolved["platform"]) {
			return CatalogAddResult{}, &evidence.ContractError{Field: "catalog_add", Reason: "mirror source must use the complementary platform (hf vs modelscope)"}
		}
		if mismatch := VerifyMirrorEquivalence(resolved, mirrorResolved, opts.MirrorSourceURL); mismatch != nil {
			detailJSON, _ := json.Marshal(mismatch)
			return CatalogAddResult{}, &evidence.ContractError{Field: "catalog_add", Reason: fmt.Sprintf("mirror verification failed (%s): %s", asString(mismatch["status"]), detailJSON)}
		}
		mirrorProbe = map[string]any{"status": "explicit", "checked_url": opts.MirrorSourceURL, "pinned_url": mirrorResolved["pinned_url"]}
	} else if opts.NoMirrorProbe {
		mirrorProbe = map[string]any{"status": "disabled"}
	} else if mirrorResolved, mirrorProbe, err = ProbeModelScopeMirror(ctx, resolved, MirrorProbeOptions{
		Timeout: opts.Timeout, ProxyOrigin: opts.ProxyOrigin, ModelScopeEndpoint: opts.ModelScopeEndpoint, HTTPClient: opts.HTTPClient, Resolver: resolver,
	}); err != nil {
		return CatalogAddResult{}, err
	}

	catPath := filepath.Join(targetDir, "catalog.json")
	rawCat, err := os.ReadFile(catPath)
	if err != nil {
		return CatalogAddResult{}, err
	}
	doc, err := decodeJSONObjectUseNumber(rawCat)
	if err != nil {
		return CatalogAddResult{}, fmt.Errorf("parse %s: %w", catPath, err)
	}
	newArtifact, err := BuildNewCatalogArtifact(resolved, modelID, opts, mirrorResolved)
	if err != nil {
		return CatalogAddResult{}, err
	}
	aid := asString(newArtifact["id"])
	if catalogHasArtifact(doc, aid) {
		return CatalogAddResult{}, &evidence.ContractError{Field: "catalog_add", Reason: "artifact already exists in catalog: " + aid}
	}
	models, _ := doc["models"].([]any)
	appended := false
	for _, rawFam := range models {
		if fam, ok := rawFam.(map[string]any); ok && asString(fam["id"]) == modelID {
			if arts, ok := fam["artifacts"].([]any); ok {
				fam["artifacts"] = append(arts, newArtifact)
			}
			appended = true
			break
		}
	}
	if !appended {
		disp := firstNonEmpty(opts.Title, modelID)
		models = append(models, map[string]any{
			"id": modelID, "title": disp, "publisher": newArtifact["publisher"], "architecture": disp,
			"params": firstNonEmpty(opts.Quantization, "custom"), "max_context": 32768,
			"intents": []string{"balanced"}, "capabilities": []string{}, "featured_rank": 50,
			"status": "active", "summary": newArtifact["summary"], "artifacts": []any{newArtifact},
		})
	}
	doc["models"] = models
	encoded, err := marshalIndentedJSON(doc)
	if err != nil {
		return CatalogAddResult{}, err
	}
	if err := writeFileAtomic(catPath, encoded); err != nil {
		return CatalogAddResult{}, err
	}
	preferred := resolved
	if asString(resolved["platform"]) != "modelscope" && mirrorResolved != nil && asString(mirrorResolved["platform"]) == "modelscope" {
		preferred = mirrorResolved
	}
	return CatalogAddResult{
		Status: "added", FamilyID: modelID, ArtifactID: aid,
		Resolved: resolved, MirrorResolved: mirrorResolved, MirrorProbe: mirrorProbe,
		PreferredSource: PreferredSource{Platform: asString(preferred["platform"]), PinnedURL: asString(preferred["pinned_url"]), DownloadURL: asString(preferred["download_url"])},
	}, nil
}
