package provisioning

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/evidence"
)

// ModelCompanionSpec declares an external companion file (such as a PLE/engram GGUF)
// to download alongside a primary GGUF artifact.
type ModelCompanionSpec struct {
	Role           string `json:"role"`
	Filename       string `json:"filename,omitempty"`
	SourceURL      string `json:"source_url"`
	ExpectedSize   *int64 `json:"expected_size,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

type resolvedModelCompanion struct {
	role           string
	filename       string
	source         ModelSource
	expectedSize   *int64
	expectedSHA256 string
}

var validCompanionRoles = map[string]bool{"ple": true}

// ResolveCatalogArtifactURL resolves a catalog artifact ID (with optional mirror="huggingface"|"modelscope")
// into its pinned download URL, returning a ContractError for PolyStrata-only catalog artifacts.
func ResolveCatalogArtifactURL(raw, mirror string) (string, error) {
	urlStr, _, err := resolveCatalogArtifactForAcquire(raw, mirror)
	return urlStr, err
}

func resolveCatalogArtifactForAcquire(raw, mirror string) (string, *catalog.RawArtifact, error) {
	doc, _, _, err := catalog.LoadBestCatalog()
	if err != nil || doc == nil {
		return raw, nil, nil
	}
	found, ok := catalog.FindArtifactByIDOrURL(doc, raw)
	if !ok || found == nil {
		return raw, nil, nil
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw, found, nil
	}
	hfURL, _, msURL, _ := catalog.ArtifactURLs(*found)
	if mirror == "modelscope" && msURL != "" {
		return msURL, found, nil
	}
	if hfURL != "" {
		return hfURL, found, nil
	}
	if msURL != "" {
		return msURL, found, nil
	}
	if ps := found.Sources.Polystrata; ps != nil && ps.Family != "" && ps.Size != "" {
		return "", nil, &evidence.ContractError{
			Field: "model_source",
			Reason: fmt.Sprintf(
				"catalog artifact '%s' uses PolyStrata acquisition; run `inferyard model acquire-polystrata --family %s --model %s --installation <path>`",
				raw, ps.Family, ps.Size,
			),
		}
	}
	return raw, found, nil
}

// CompanionSpecsForCatalogArtifact builds ModelCompanionSpec entries for a catalog artifact,
// preferring ModelScope URLs when preferModelScope is true.
func CompanionSpecsForCatalogArtifact(art catalog.RawArtifact, preferModelScope bool) []ModelCompanionSpec {
	if len(art.CompanionFiles) == 0 {
		return nil
	}
	specs := make([]ModelCompanionSpec, 0, len(art.CompanionFiles))
	for _, cf := range art.CompanionFiles {
		hfURL, msURL := catalog.CompanionURLs(cf)
		chosen := hfURL
		if preferModelScope && msURL != "" {
			chosen = msURL
		} else if chosen == "" {
			chosen = msURL
		}
		if chosen == "" {
			continue
		}
		var expSize *int64
		if cf.Bytes != nil && *cf.Bytes > 0 {
			sz := *cf.Bytes
			expSize = &sz
		}
		specs = append(specs, ModelCompanionSpec{
			Role:           strings.TrimSpace(cf.Role),
			Filename:       catalog.CompanionFilename(cf),
			SourceURL:      chosen,
			ExpectedSize:   expSize,
			ExpectedSHA256: strings.ToLower(strings.TrimSpace(cf.SHA256)),
		})
	}
	return specs
}

func isSafeCompanionFilename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	return !strings.ContainsAny(name, `/\:`+"\x00")
}

func resolveModelCompanions(primaryName string, specs []ModelCompanionSpec, hfEndpoint string) ([]resolvedModelCompanion, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	out := make([]resolvedModelCompanion, 0, len(specs))
	seen := map[string]bool{}
	primaryLower := strings.ToLower(strings.TrimSpace(primaryName))
	for _, sp := range specs {
		role := strings.ToLower(strings.TrimSpace(sp.Role))
		if !validCompanionRoles[role] {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		rewritten := RewriteModelScopeLegacyURL(strings.TrimSpace(sp.SourceURL))
		src, err := parseSourceWithEndpoint(rewritten, hfEndpoint)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(strings.ToLower(sourceFilename(src.Path)), ".gguf") {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		fname := strings.TrimSpace(sp.Filename)
		if fname == "" {
			fname = sourceFilename(src.Path)
		}
		if !isSafeCompanionFilename(fname) || !strings.HasSuffix(strings.ToLower(fname), ".gguf") {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		lower := strings.ToLower(fname)
		if (primaryLower != "" && lower == primaryLower) || seen[lower] {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		seen[lower] = true
		sha := strings.ToLower(strings.TrimSpace(sp.ExpectedSHA256))
		if sha != "" && !sha256RE.MatchString(sha) {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		var expSize *int64
		if sp.ExpectedSize != nil && *sp.ExpectedSize > 0 {
			sz := *sp.ExpectedSize
			expSize = &sz
		}
		out = append(out, resolvedModelCompanion{
			role:           role,
			filename:       fname,
			source:         src,
			expectedSize:   expSize,
			expectedSHA256: sha,
		})
	}
	return out, nil
}

func companionRecordMaps(companions []resolvedModelCompanion, entries []map[string]any) []map[string]any {
	if len(companions) == 0 {
		return nil
	}
	byPath := make(map[string]map[string]any, len(entries))
	for _, e := range entries {
		if p, ok := e["path"].(string); ok {
			byPath[p] = e
		}
	}
	out := make([]map[string]any, 0, len(companions))
	for _, c := range companions {
		rec := map[string]any{
			"role":        c.role,
			"path":        c.filename,
			"platform":    c.source.Platform,
			"repository":  c.source.Repository,
			"revision":    c.source.Revision,
			"remote_path": c.source.Path,
		}
		if entry := byPath[c.filename]; entry != nil {
			if sz, ok := entry["size"]; ok {
				rec["bytes"] = sz
			}
			if sha, ok := entry["sha256"]; ok {
				rec["sha256"] = sha
			}
		}
		out = append(out, rec)
	}
	return out
}

func primarySHAFromEntries(entries []map[string]any, primaryRelPath string) string {
	for _, e := range entries {
		if p, _ := e["path"].(string); p == primaryRelPath {
			if sha, _ := e["sha256"].(string); sha != "" {
				return sha
			}
		}
	}
	return ""
}

func acquireBundledGGUFWithCompanions(
	ctx context.Context, source ModelSource, companions []resolvedModelCompanion,
	opts ModelAcquireOptions, token string, client *HTTPClient, emitter *ProgressEmitter,
) (map[string]any, error) {
	mainName := sourceFilename(source.Path)
	usedParts := map[string]bool{}
	allowedParts := map[string]bool{"source.json.part": true, "model-assets.json.part": true}
	finalNames := map[string]bool{"source.json": true, "model-assets.json": true, mainName: true}

	items := make([]stagedBundleItem, 0, 1+len(companions))
	mainPart := partNameForRelPath(mainName, 0, usedParts)
	allowedParts[mainPart] = true
	mainAuth := authOriginForHost(source.Host(), token, opts.HFEndpoint)
	items = append(items, stagedBundleItem{
		relPath:    mainName,
		url:        buildFileDownloadURLWithEndpoint(source.Platform, source.Repository, source.Revision, source.Path, opts.HFEndpoint),
		partName:   mainPart,
		authOrigin: mainAuth,
	})
	for i, comp := range companions {
		finalNames[comp.filename] = true
		compPart := partNameForRelPath(comp.filename, i+1, usedParts)
		allowedParts[compPart] = true
		items = append(items, stagedBundleItem{
			relPath:        comp.filename,
			url:            buildFileDownloadURLWithEndpoint(comp.source.Platform, comp.source.Repository, comp.source.Revision, comp.source.Path, opts.HFEndpoint),
			partName:       compPart,
			expectedSize:   comp.expectedSize,
			expectedSHA256: comp.expectedSHA256,
			authOrigin:     authOriginForHost(comp.source.Host(), token, opts.HFEndpoint),
		})
	}
	outPath, err := openOutputDirectoryChecked(opts.OutDir, opts.Resume, allowedParts, finalNames)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if isContextCanceled(ctx, nil) {
			return nil, context.Canceled
		}
		if items[i].expectedSize == nil {
			items[i].expectedSize = probeOptionalSize(ctx, client, items[i].url, token, items[i].authOrigin)
		}
	}
	if isContextCanceled(ctx, nil) {
		return nil, context.Canceled
	}
	recordFields := map[string]any{
		"kind":       "gguf_bundle",
		"platform":   source.Platform,
		"repository": source.Repository,
		"revision":   source.Revision,
		"path":       source.Path,
	}
	entries, totalBytes, manifestSHA, err := finalizeBundleDownloadWithCompanions(
		ctx, client, outPath, items, allowedParts, opts, token, mainAuth, emitter,
		recordFields, false, companions, mainName,
	)
	if err != nil {
		return nil, err
	}
	extra := map[string]any{"companions": companionRecordMaps(companions, entries)}
	if psha := primarySHAFromEntries(entries, mainName); psha != "" {
		extra["primary_sha256"] = psha
	}
	return bundleResponse(outPath, filepath.Join(outPath, mainName), "gguf", totalBytes, manifestSHA, extra), nil
}

func preflightCompanionFinalNames(primaryName string, companions []resolvedModelCompanion) []string {
	names := make([]string, 0, 1+len(companions))
	if primaryName != "" {
		names = append(names, primaryName)
	}
	for _, c := range companions {
		names = append(names, c.filename)
	}
	return names
}

func sourceURLIsModelScope(rawURL string) bool {
	return strings.Contains(strings.ToLower(rawURL), "://modelscope.cn/")
}
