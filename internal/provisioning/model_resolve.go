package provisioning

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const defaultResolveTimeout = 30 * time.Second

// ModelResolveOptions configures ResolveModelURL.
type ModelResolveOptions struct {
	URL         string
	Kind        string // "", "auto", "gguf", "ninfer", "directory"
	TokenEnv    string
	Timeout     time.Duration // default 30s
	ProxyOrigin string
	HFEndpoint  string
	Client      *HTTPClient
}

// ResolvableModelSource is a parsed HF or ModelScope GGUF, NInfer, or directory model URL.
type ResolvableModelSource struct {
	Platform   string
	Repository string
	Ref        string
	Path       string
	Kind       string
}

// Host returns the canonical platform host.
func (r ResolvableModelSource) Host() string {
	if r.Platform == "huggingface" {
		return "huggingface.co"
	}
	return "modelscope.cn"
}

func resolveErr(stage, cause string) *PreparationError {
	return NewPrepError(modelResolveFailed, 2, FailureDetails(stage, cause))
}

func isDirectoryResolvableURL(host string, decoded []string, kind string) bool {
	if kind == "directory" {
		return true
	}
	if kind != "auto" {
		return false
	}
	lastLower := strings.ToLower(decoded[len(decoded)-1])
	if strings.HasSuffix(lastLower, ".gguf") || strings.HasSuffix(lastLower, ".ninfer") {
		return false
	}
	if len(decoded) == 2 || slices.Contains(decoded[2:min(4, len(decoded))], "tree") {
		return true
	}
	return host == "modelscope.cn" && decoded[0] == "models" &&
		(len(decoded) == 3 || (len(decoded) == 4 && (decoded[3] == "files" || decoded[3] == "summary")))
}

// ParseResolvableSource parses an HF or ModelScope GGUF, NInfer, or directory URL (pinned or unpinned).
func ParseResolvableSource(rawURL, kind string) (ResolvableModelSource, error) {
	return parseResolvableSourceWithEndpoint(rawURL, kind, "")
}

// ParseResolvableSourceWithEndpoint parses an HF or ModelScope GGUF, NInfer, or directory URL,
// also accepting the host of hfEndpoint as a Hugging Face source.
func ParseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint string) (ResolvableModelSource, error) {
	return parseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint)
}

func parseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint string) (ResolvableModelSource, error) {
	kind = firstNonEmpty(kind, "auto")
	if (kind != "auto" && kind != "gguf" && kind != "ninfer" && kind != "directory") ||
		!isCleanASCIIURLText(rawURL) || strings.Contains(rawURL, "#") {
		return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || strings.Contains(parsed.Host, "@") {
		return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	host := strings.ToLower(parsed.Host)
	platform := platformForHostWithEndpoint(host, hfEndpoint)
	if platform == "" || (strings.Contains(rawURL, "?") && parsed.RawQuery != "download=true" && parsed.RawQuery != "download=1") {
		return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	decoded, err := DecodeValidatedPathParts(strings.Split(extractRawURLPath(rawURL), "/"), 3)
	if err != nil {
		return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	var owner, repo, ref, targetKind string
	var sub []string
	var ok bool
	if isDirectoryResolvableURL(host, decoded, kind) {
		owner, repo, ref, sub, ok = extractDirectorySegments(host, decoded)
		targetKind = "directory"
	} else {
		owner, repo, ref, sub, ok = extractFileSegments(host, decoded)
		targetKind = "gguf"
		if kind == "ninfer" || (kind == "auto" && strings.HasSuffix(decoded[len(decoded)-1], ".ninfer")) {
			targetKind = "ninfer"
		}
	}
	if !ok || !ownerRepoRE.MatchString(owner) || !ownerRepoRE.MatchString(repo) ||
		!isCleanASCIIURLText(ref) || strings.Contains(ref, "..") || strings.ContainsAny(ref, `/\:`) {
		return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	relPath := strings.Join(sub, "/")
	if targetKind == "gguf" || targetKind == "ninfer" {
		ext := "." + targetKind
		if len(sub) == 0 || !strings.HasSuffix(relPath, ext) || len(sub[len(sub)-1]) <= len(ext) {
			return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
		}
	}
	return ResolvableModelSource{Platform: platform, Repository: owner + "/" + repo, Ref: ref, Path: relPath, Kind: targetKind}, nil
}

func doAPIRequest(ctx context.Context, client *HTTPClient, method, rawURL string, hdrs http.Header, authOrigin *URLOrigin, stage string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		return nil, resolveErr(stage, "transfer_error")
	}
	req.Header = cloneHeaderWith(hdrs, nil)
	resp, err := client.DoWithAuthOrigin(req, authOrigin)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		return nil, resolveErr(stage, ClassifyNetError(err))
	}
	return resp, nil
}

func resolveHuggingFaceRevision(
	ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, hdrs http.Header, authOrigin *URLOrigin, hfEndpoint string,
) (string, error) {
	apiURL := fmt.Sprintf("%s/api/models/%s/revision/%s", effectiveHFEndpoint(hfEndpoint), parsed.Repository, quoteURLSegment(parsed.Ref))
	resp, err := doAPIRequest(ctx, client, http.MethodGet, apiURL, hdrs, authOrigin, "resolve")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resolveErr("resolve", ClassifyHTTPStatus(resp.StatusCode))
	}
	val, err := readStrictJSON(resp.Body)
	if err != nil && isContextCanceled(ctx, err) {
		return "", context.Canceled
	}
	obj, ok := val.(map[string]any)
	sha, sOK := obj["sha"].(string)
	if err != nil || !ok || !sOK || !revisionRE.MatchString(sha) {
		return "", resolveErr("resolve", "upstream_http_error")
	}
	return strings.ToLower(sha), nil
}

func extractModelScopeSHA(data map[string]any, filePath string, directory bool) (string, error) {
	if succ, ok := data["Success"].(bool); ok && !succ {
		if code, cOK := strictJSONInt64(data["Code"]); cOK && code == 404 {
			return "", resolveErr("resolve", "not_found")
		}
		return "", resolveErr("resolve", "upstream_http_error")
	}
	if code, ok := strictJSONInt64(data["Code"]); ok && code != 200 {
		cause := "upstream_http_error"
		if code == 404 {
			cause = "not_found"
		}
		return "", resolveErr("resolve", cause)
	}
	payload := data
	if nested, ok := data["Data"].(map[string]any); ok {
		payload = nested
	}
	if files, ok := extractModelScopeFiles(data); ok {
		prefix := ""
		if directory && filePath != "" {
			prefix = filePath + "/"
		}
		foundMatch := false
		for _, rawItem := range files {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			itemPath, _ := item["Path"].(string)
			if (!directory && itemPath != filePath) || (directory && prefix != "" && !strings.HasPrefix(itemPath, prefix)) {
				continue
			}
			foundMatch = true
			if rev, rOK := item["Revision"].(string); rOK && revisionRE.MatchString(rev) {
				return strings.ToLower(rev), nil
			}
			if !directory {
				break
			}
		}
		if !foundMatch && (!directory || prefix != "") {
			return "", resolveErr("resolve", "not_found")
		}
	}
	var committerID any
	if cm, ok := payload["LatestCommitter"].(map[string]any); ok {
		committerID = cm["Id"]
	}
	for _, cand := range []any{payload["Revision"], payload["sha"], committerID} {
		if s, ok := cand.(string); ok && revisionRE.MatchString(s) {
			return strings.ToLower(s), nil
		}
	}
	return "", resolveErr("resolve", "upstream_http_error")
}

func resolveModelScopeRevision(ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, hdrs http.Header, authOrigin *URLOrigin) (string, error) {
	resp, err := doAPIRequest(ctx, client, http.MethodGet, BuildTreeAPIURL("modelscope", parsed.Repository, parsed.Ref, ""), hdrs, authOrigin, "resolve")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resolveErr("resolve", ClassifyHTTPStatus(resp.StatusCode))
	}
	val, err := readStrictJSON(resp.Body)
	if err != nil && isContextCanceled(ctx, err) {
		return "", context.Canceled
	}
	obj, ok := val.(map[string]any)
	if err != nil || !ok {
		return "", resolveErr("resolve", "upstream_http_error")
	}
	return extractModelScopeSHA(obj, parsed.Path, parsed.Kind == "directory")
}

func probeDirectorySummary(
	ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, revision string, hdrs http.Header, authOrigin *URLOrigin, hfEndpoint string,
) (any, any, error) {
	resp, err := doAPIRequest(ctx, client, http.MethodGet, buildTreeAPIURLWithEndpoint(parsed.Platform, parsed.Repository, revision, parsed.Path, hfEndpoint), hdrs, authOrigin, "probe")
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, nil, resolveErr("probe", ClassifyHTTPStatus(resp.StatusCode))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, nil
	}
	val, err := readStrictJSON(resp.Body)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, nil, context.Canceled
		}
		return nil, nil, nil
	}
	items, ok := extractRawTreeItems(val, parsed.Platform)
	if !ok {
		return nil, nil, nil
	}
	pathKey, sizeKey := "path", "size"
	if parsed.Platform != "huggingface" {
		pathKey, sizeKey = "Path", "Size"
	}
	prefix := ""
	if parsed.Path != "" {
		prefix = parsed.Path + "/"
	}
	var total int64
	assets, assetsComplete := map[string]int64{}, true
	for _, item := range items {
		rawPath, ok := item[pathKey].(string)
		if !ok || rawPath == "" || (prefix != "" && !strings.HasPrefix(rawPath, prefix)) {
			continue
		}
		rel := strings.TrimPrefix(rawPath, prefix)
		sz := extractTreeItemSize(item, parsed.Platform)
		if sz == nil {
			if v, ok := strictJSONInt64(item[sizeKey]); ok && v == 0 {
				zero := int64(0)
				sz = &zero
			}
		}
		if sz != nil {
			total += *sz
		}
		if IsModelAssetPath(rel) {
			if sz == nil {
				assetsComplete = false
			} else {
				assets[rel] = *sz
			}
		}
	}
	var totalOut, assetsOut any
	if total > 0 {
		totalOut = total
	}
	link := strings.ToLower(resp.Header.Get("Link"))
	hasNext := strings.Contains(link, `rel="next"`) || strings.Contains(link, `rel='next'`) || strings.Contains(link, `rel=next`)
	if assetsComplete && len(assets) > 0 && !hasNext {
		assetsOut = assets
	}
	return totalOut, assetsOut, nil
}

func probeDownloadBytes(ctx context.Context, client *HTTPClient, downloadURL string, hdrs http.Header, authOrigin *URLOrigin) (any, error) {
	resp, err := doAPIRequest(ctx, client, http.MethodHead, downloadURL, hdrs, authOrigin, "probe")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		return nil, nil
	}
	if resp.StatusCode >= 400 {
		return nil, resolveErr("probe", ClassifyHTTPStatus(resp.StatusCode))
	}
	if sz := parseContentLength(resp.Header); sz != nil {
		return *sz, nil
	}
	return nil, nil
}

// ResolveModelURL resolves a HuggingFace or ModelScope GGUF, NInfer, or directory URL to a pinned commit revision.
//
// When resolving against the bundled hf-mirror endpoint, mirror-side failures (including
// auth_required for gated repositories whose credentials were withheld from the mirror) fall
// back once to the official Hugging Face endpoint.
func ResolveModelURL(ctx context.Context, opts ModelResolveOptions) (map[string]any, error) {
	res, retryURL, fromHF, alreadyPinned, err := resolveModelURLOnce(ctx, opts)
	if err == nil {
		return res, nil
	}
	if _, ok := shouldFallbackToOfficial(ctx, ModelAcquireOptions{HFEndpoint: opts.HFEndpoint}, opts.URL, fromHF, err); !ok {
		return nil, err
	}
	fallback := opts
	fallback.HFEndpoint = officialHFEndpoint
	if retryURL != "" {
		fallback.URL = retryURL
	}
	res, _, _, _, fbErr := resolveModelURLOnce(ctx, fallback)
	if fbErr != nil {
		return nil, fbErr
	}
	if res != nil {
		res["already_pinned"] = alreadyPinned
	}
	return res, nil
}

func resolveModelURLOnce(ctx context.Context, opts ModelResolveOptions) (map[string]any, string, bool, bool, error) {
	parsed, err := parseResolvableSourceWithEndpoint(opts.URL, opts.Kind, opts.HFEndpoint)
	if err != nil {
		return nil, "", false, false, err
	}
	fromHF := parsed.Platform == "huggingface"
	alreadyPinned := revisionRE.MatchString(parsed.Ref)
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, "", fromHF, alreadyPinned, err
		}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultResolveTimeout
	}
	if timeout < 0 {
		return nil, "", fromHF, alreadyPinned, NewPrepError("invalid_model_source", 2, nil)
	}
	token, err := ReadTokenEnv(opts.TokenEnv, modelResolveFailed)
	if err != nil {
		return nil, "", fromHF, alreadyPinned, err
	}
	client := opts.Client
	if client == nil {
		if client, err = newHTTPClientForHF(opts.ProxyOrigin, opts.HFEndpoint, fromHF, timeout); err != nil {
			return nil, "", fromHF, alreadyPinned, err
		}
		defer client.CloseIdleConnections()
	}
	apiHdrs := http.Header{"Accept": []string{"application/json"}}
	headHdrs := http.Header{"Accept-Encoding": []string{"identity"}}
	token = tokenForPlatform(parsed.Platform, token, opts.HFEndpoint)
	authOrigin := authOriginForHost(parsed.Host(), token, opts.HFEndpoint)
	if token != "" {
		apiHdrs.Set("Authorization", "Bearer "+token)
		headHdrs.Set("Authorization", "Bearer "+token)
	}
	revision := strings.ToLower(parsed.Ref)
	if !alreadyPinned {
		if fromHF {
			revision, err = resolveHuggingFaceRevision(ctx, client, parsed, apiHdrs, authOrigin, opts.HFEndpoint)
		} else {
			revision, err = resolveModelScopeRevision(ctx, client, parsed, apiHdrs, authOrigin)
		}
		if err != nil {
			return nil, "", fromHF, alreadyPinned, err
		}
	}
	if parsed.Kind == "directory" {
		suffix := ""
		if parsed.Path != "" {
			suffix = "/" + quoteURLPath(parsed.Path)
		}
		pinnedURL := fmt.Sprintf("https://%s/%s/tree/%s%s", parsed.Host(), parsed.Repository, revision, suffix)
		src, err := parseDirectorySourceWithEndpoint(pinnedURL, false, opts.HFEndpoint)
		if err != nil {
			return nil, pinnedURL, fromHF, alreadyPinned, err
		}
		totalBytes, dirAssets, err := probeDirectorySummary(ctx, client, parsed, revision, apiHdrs, authOrigin, opts.HFEndpoint)
		if err != nil {
			return nil, pinnedURL, fromHF, alreadyPinned, err
		}
		nameBase := firstNonEmpty(src.Subpath, src.Repository)
		if idx := strings.LastIndexByte(nameBase, '/'); idx >= 0 {
			nameBase = nameBase[idx+1:]
		}
		return map[string]any{
			"definition": ModelResolveDefinition, "kind": "directory", "platform": src.Platform,
			"repository": src.Repository, "revision": src.Revision, "path": src.Subpath,
			"pinned_url": src.PinnedURL(), "download_url": src.PinnedURL(), "filename": nameBase,
			"bytes": totalBytes, "directory_assets": dirAssets,
			"already_pinned": alreadyPinned, "model_requests_sent": 0,
		}, pinnedURL, fromHF, alreadyPinned, nil
	}
	pinnedURL := fmt.Sprintf("https://%s/%s/blob/%s/%s", parsed.Host(), parsed.Repository, revision, quoteURLPath(parsed.Path))
	src, err := parseSourceWithEndpoint(pinnedURL, opts.HFEndpoint)
	if err != nil {
		return nil, pinnedURL, fromHF, alreadyPinned, err
	}
	downloadURL := buildFileDownloadURLWithEndpoint(src.Platform, src.Repository, src.Revision, src.Path, opts.HFEndpoint)
	sizeBytes, err := probeDownloadBytes(ctx, client, downloadURL, headHdrs, authOrigin)
	if err != nil {
		return nil, pinnedURL, fromHF, alreadyPinned, err
	}
	filename := src.Path
	if idx := strings.LastIndexByte(filename, '/'); idx >= 0 {
		filename = filename[idx+1:]
	}
	return map[string]any{
		"definition": ModelResolveDefinition, "platform": src.Platform, "repository": src.Repository,
		"revision": src.Revision, "path": src.Path, "pinned_url": pinnedURL,
		"download_url": downloadURL, "filename": filename, "bytes": sizeBytes,
		"already_pinned": alreadyPinned, "model_requests_sent": 0,
	}, pinnedURL, fromHF, alreadyPinned, nil
}
