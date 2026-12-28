package provisioning

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const (
	ModelSourceDefinitionV1, ModelSourceDefinitionV2, ModelSourceDefinitionV3 = "remote_model_source.v1", "remote_model_source.v2", "remote_model_source.v3"
	ModelSourceParser, ModelResolveDefinition                                 = "remote-model-source-parser.v1", "model-resolve.v1"
	DefaultHFEndpoint, HFMirrorHost                                           = "https://huggingface.co", "hf-mirror.com"
	modelAcquireIncomplete, modelResolveFailed                                = "model_acquire_incomplete", "model_resolve_failed"
	defaultResolveTimeout                                                     = 30 * time.Second
)

var (
	revisionRE, sha256RE   = regexp.MustCompile(`^[0-9a-fA-F]{40}$`), regexp.MustCompile(`^[0-9a-f]{64}$`)
	ownerRepoRE, envNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`), regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	errInvalidResolve      = errors.New("invalid model resolve result")
	validAcquireKinds      = stringSet("auto", "gguf", "ninfer", "directory")
	validAcquireMirrors    = stringSet("", "huggingface", "modelscope")
	directoryConfigFiles   = stringSet("config.json", "generation_config.json", "special_tokens_map.json", "added_tokens.json", "preprocessor_config.json", "processor_config.json", "video_preprocessor_config.json", "audio_tokenizer_config.json", "quantize_config.json", "quantization_config.json")
	modelAssetExts         = stringSet(".safetensors", ".gguf", ".ninfer", ".pt", ".pth", ".npz", ".py", ".jinja", ".jinja2", ".tiktoken")
	modelAssetPrefixes     = []string{"tokenizer", "vocab", "merges", "spiece", "chat_template", "tiktoken"}
)

type (
	ModelSource           struct{ Platform, Repository, Revision, Path string }
	ModelDirectorySource  struct{ Platform, Repository, Revision, Subpath string }
	ResolvableModelSource struct{ Platform, Repository, Ref, Path, Kind string }
	ModelResolveOptions   struct {
		URL, Kind, TokenEnv, ProxyOrigin, HFEndpoint string
		Timeout                                      time.Duration
		Client                                       *HTTPClient
	}
	ModelResolve struct {
		Definition        string `json:"definition"`
		Kind              string `json:"kind,omitempty"`
		Platform          string `json:"platform"`
		Repository        string `json:"repository"`
		Revision          string `json:"revision"`
		Path              string `json:"path" strict:"empty"`
		PinnedURL         string `json:"pinned_url"`
		DownloadURL       string `json:"download_url"`
		Filename          string `json:"filename"`
		Bytes             *int64 `json:"bytes" strict:"pos"`
		AlreadyPinned     bool   `json:"already_pinned"`
		ModelRequestsSent int    `json:"model_requests_sent"`
	}
	ModelCompanionSpec struct {
		Role           string `json:"role"`
		Filename       string `json:"filename,omitempty"`
		SourceURL      string `json:"source_url"`
		ExpectedSize   *int64 `json:"expected_size,omitempty"`
		ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	}
	resolvedModelCompanion struct {
		role, filename, expectedSHA256 string
		source                         ModelSource
		expectedSize                   *int64
	}
	stagedBundleItem struct {
		relPath, url, partName, expectedSHA256 string
		expectedSize                           *int64
		authOrigin                             *URLOrigin
		omitToken                              bool
		client                                 *HTTPClient
	}
	ModelAcquireOptions struct {
		Source, OutDir, Kind, Mirror, TokenEnv, ProxyOrigin, HFEndpoint, ExpectedSHA256 string
		Timeout                                                                         time.Duration
		Resume, RestartInPlace, RequirePinned, AllowUnsafeModel                         bool
		Companions                                                                      []ModelCompanionSpec
		ProgressStream                                                                  io.Writer
		OnProgress                                                                      ProgressCallback
		Client                                                                          *HTTPClient
	}
	modelAcquirePreflight struct {
		kind, token, sourceURL, primaryExpectedSHA256 string
		timeout                                       time.Duration
		companions                                    []resolvedModelCompanion
	}
)

func firstNonNilErr(a, b error) error { return cmp.Or(a, b) }
func hostForPlatform(p string) string {
	return pick(p == "huggingface", "huggingface.co", "modelscope.cn")
}
func (s ModelSource) Host() string                   { return hostForPlatform(s.Platform) }
func (s ModelDirectorySource) Host() string          { return hostForPlatform(s.Platform) }
func (r ResolvableModelSource) Host() string         { return hostForPlatform(r.Platform) }
func (o ModelAcquireOptions) outDirResume() bool     { return o.Resume || o.RestartInPlace }
func utcNowISO() string                              { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }
func quoteURLSegment(s string) string                { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
func quoteURLPath(s string) string                   { return strings.ReplaceAll(quoteURLSegment(s), "%2F", "/") }
func HFEndpointBase() string                         { return normalizeHFEndpoint(os.Getenv("HF_ENDPOINT")) }
func PlatformForHost(host string) string             { return platformForHostWithEndpoint(host, "") }
func ParseSource(rawURL string) (ModelSource, error) { return parseSourceWithEndpoint(rawURL, "") }
func PreflightModelAcquire(opts ModelAcquireOptions) error {
	_, err := preflightModelAcquire(opts)
	return err
}
func isDirectoryAcquireTarget(kind, sourceURL string) bool {
	return kind == "directory" || (kind == "auto" && strings.Contains(sourceURL, "/tree/"))
}
func itemHTTPClient(it stagedBundleItem, fb *HTTPClient) *HTTPClient { return cmp.Or(it.client, fb) }
func ParseResolvableSource(rawURL, kind string) (ResolvableModelSource, error) {
	return parseResolvableSourceWithEndpoint(rawURL, kind, "")
}
func ParseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint string) (ResolvableModelSource, error) {
	return parseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint)
}
func IsPinnedModelURL(rawURL string) bool {
	_, err := parseSourceWithEndpoint(strings.TrimSpace(rawURL), "")
	return err == nil
}
func IsPinnedDirectoryURL(rawURL string) bool {
	_, err := parseDirectorySourceWithEndpoint(strings.TrimSpace(rawURL), false, "")
	return err == nil
}
func PinnedModelRevision(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if src, err := parseSourceWithEndpoint(trimmed, ""); err == nil {
		return src.Revision
	}
	if dir, err := parseDirectorySourceWithEndpoint(trimmed, false, ""); err == nil {
		return dir.Revision
	}
	return ""
}
func IsResolvableModelURL(rawURL string) bool {
	_, err := ParseResolvableSource(strings.TrimRight(RewriteModelScopeLegacyURL(strings.TrimSpace(rawURL)), "/"), "auto")
	return err == nil
}
func IsSupportedModelURL(rawURL string) bool {
	return IsPinnedModelURL(rawURL) || IsPinnedDirectoryURL(rawURL) || IsResolvableModelURL(rawURL)
}
func sourceFilename(p string) string { return p[strings.LastIndexByte(p, '/')+1:] }
func (s ModelDirectorySource) PinnedURL() string {
	return fmt.Sprintf("https://%s/%s/tree/%s%s", s.Host(), s.Repository, s.Revision, pick(s.Subpath == "", "", "/"+quoteURLPath(s.Subpath)))
}
func authHeaders(k, v, token string) http.Header {
	h := http.Header{k: []string{v}}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	return h
}
func modelAcquireResult(outPath, modelPath string, totalBytes int64, sha string) map[string]any {
	return map[string]any{"out": outPath, "model": modelPath, "source_record": filepath.Join(outPath, "source.json"), "bytes": totalBytes, "sha256": sha, "ready_to_run": false, "model_requests_sent": 0}
}
func parseHTTPSHost(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	return strings.ToLower(u.Host), err == nil && u.Scheme == "https" && u.User == nil && u.Fragment == ""
}
func (r ModelResolve) Validate() error {
	parts := strings.Split(r.Repository, "/")
	pinHost, okPin := parseHTTPSHost(r.PinnedURL)
	dlHost, okDL := parseHTTPSHost(r.DownloadURL)
	envHost, _ := parseHTTPSHost(strings.TrimRight(strings.TrimSpace(os.Getenv("HF_ENDPOINT")), "/"))
	validSub := r.Path == "" || (!strings.HasPrefix(r.Path, "/") && !strings.HasSuffix(r.Path, "/") && !strings.Contains(r.Path, "\\") && !hasBadPathSegs(r.Path))
	hostOK := (r.Platform == "modelscope" && pinHost == "modelscope.cn" && dlHost == "modelscope.cn") ||
		(r.Platform == "huggingface" && pinHost == "huggingface.co" && (dlHost == "huggingface.co" || dlHost == HFMirrorHost || (envHost != "" && dlHost == envHost)))
	if r.Definition != ModelResolveDefinition || r.ModelRequestsSent != 0 || (r.Bytes != nil && *r.Bytes < 1) ||
		!slices.Contains([]string{"", "gguf", "ninfer", "directory"}, r.Kind) ||
		len(parts) != 2 || !ownerRepoRE.MatchString(parts[0]) || !ownerRepoRE.MatchString(parts[1]) ||
		len(r.Revision) != 40 || !revisionRE.MatchString(r.Revision) || r.Revision != strings.ToLower(r.Revision) ||
		strings.Contains(r.PinnedURL, "?") || !okPin || !okDL || !validSub || !hostOK {
		return errInvalidResolve
	}
	if r.Kind == "directory" {
		return pick(strings.TrimSpace(r.Filename) != "" && strings.Contains(r.PinnedURL, "/"+r.Repository+"/tree/"+r.Revision), nil, errInvalidResolve)
	}
	base := path.Base(r.Path)
	extOK := (strings.HasSuffix(base, ".gguf") && len(base) > 5) || (strings.HasSuffix(base, ".ninfer") && len(base) > 7)
	return pick(r.Path != "" && extOK && r.Filename == base && strings.Contains(r.PinnedURL, "/"+r.Repository+"/blob/"+r.Revision+"/"), nil, errInvalidResolve)
}
func normalizeHFEndpoint(raw string) string {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(cleaned)
	if !isCleanASCIIURLText(cleaned) || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		strings.Contains(u.Host, "@") || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return DefaultHFEndpoint
	}
	if p := u.Port(); p != "" {
		if _, ok := parsePortSpec(p); !ok {
			return DefaultHFEndpoint
		}
	}
	return "https://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
}
func effectiveHFEndpoint(override string) string {
	return pick(strings.TrimSpace(override) != "", normalizeHFEndpoint(override), HFEndpointBase())
}
func platformForHostWithEndpoint(host, hfEndpoint string) string {
	switch low := strings.ToLower(host); low {
	case "huggingface.co", HFMirrorHost:
		return "huggingface"
	case "modelscope.cn":
		return "modelscope"
	default:
		u, err := url.Parse(effectiveHFEndpoint(hfEndpoint))
		return pick(err == nil && u.Host != "" && low == strings.ToLower(u.Host), "huggingface", "")
	}
}
func canonicalModelHost(host string) string {
	switch low := strings.ToLower(host); low {
	case "www.huggingface.co", "hf.co", "www.hf.co":
		return "huggingface.co"
	case "www." + HFMirrorHost:
		return HFMirrorHost
	case "www.modelscope.cn":
		return "modelscope.cn"
	default:
		return low
	}
}
func buildFileDownloadURLWithEndpoint(platform, repository, revision, filePath, hfEndpoint string) string {
	if platform == "huggingface" {
		return fmt.Sprintf("%s/%s/resolve/%s/%s", effectiveHFEndpoint(hfEndpoint), repository, revision, quoteURLPath(filePath))
	}
	return fmt.Sprintf("https://modelscope.cn/api/v1/models/%s/repo?Revision=%s&FilePath=%s", repository, url.QueryEscape(revision), url.QueryEscape(filePath))
}
func buildTreeAPIURLWithEndpoint(platform, repository, revision, subpath, hfEndpoint string) string {
	if platform == "huggingface" {
		return fmt.Sprintf("%s/api/models/%s/tree/%s%s?recursive=true", effectiveHFEndpoint(hfEndpoint), repository, revision, pick(subpath != "", "/"+quoteURLPath(subpath), ""))
	}
	return fmt.Sprintf("https://modelscope.cn/api/v1/models/%s/repo/files?Revision=%s&Recursive=True", repository, url.QueryEscape(revision))
}
func isSafeURLPathSegment(part string) bool {
	return part != "" && part != "." && part != ".." && part == strings.TrimSpace(part) &&
		!strings.ContainsFunc(part, func(r rune) bool { return r < 32 || r >= 127 || r == '/' || r == '\\' || r == ':' })
}
func parseModelURLParts(rawURL, hfEndpoint string, allowDownloadQuery bool, minParts int, relaxHost bool) (platform, host string, rawParts, decoded []string, err error) {
	bad := prepErr("invalid_model_source")
	u, pErr := url.Parse(rawURL)
	if !isCleanASCIIURLText(rawURL) || strings.Contains(rawURL, "#") || (!allowDownloadQuery && strings.Contains(rawURL, "?")) ||
		pErr != nil || u.Scheme != "https" || u.User != nil || strings.Contains(u.Host, "@") {
		return "", "", nil, nil, bad
	}
	host = strings.ToLower(u.Host)
	if relaxHost {
		host = canonicalModelHost(host)
	}
	platform = platformForHostWithEndpoint(host, hfEndpoint)
	if platform == "" || (allowDownloadQuery && strings.Contains(rawURL, "?") && u.RawQuery != "download=true" && u.RawQuery != "download=1") {
		return "", "", nil, nil, bad
	}
	_, rest, _ := strings.Cut(rawURL, "://")
	rest, _, _ = strings.Cut(rest, "?")
	rawPath := ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rawPath = rest[i:]
	}
	rawParts = strings.Split(rawPath, "/")
	if len(rawParts) < minParts || rawParts[0] != "" {
		return "", "", nil, nil, bad
	}
	decoded = make([]string, 0, len(rawParts)-1)
	for _, rp := range rawParts[1:] {
		p, uErr := url.PathUnescape(rp)
		if uErr != nil || !isSafeURLPathSegment(p) {
			return "", "", nil, nil, bad
		}
		decoded = append(decoded, p)
	}
	return platform, host, rawParts, decoded, nil
}
func parsePinnedRepoParts(rawURL, hfEndpoint string, minParts int) (platform, repo, rev string, rawParts, dec []string, err error) {
	platform, _, rawParts, dec, err = parseModelURLParts(rawURL, hfEndpoint, false, minParts, false)
	if err != nil || !revisionRE.MatchString(rawParts[4]) || !ownerRepoRE.MatchString(dec[0]) || !ownerRepoRE.MatchString(dec[1]) {
		return "", "", "", nil, nil, prepErr("invalid_model_source")
	}
	return platform, dec[0] + "/" + dec[1], strings.ToLower(rawParts[4]), rawParts, dec, nil
}
func parseSourceWithEndpoint(rawURL, hfEndpoint string) (ModelSource, error) {
	platform, repo, rev, rawParts, dec, err := parsePinnedRepoParts(rawURL, hfEndpoint, 6)
	if err != nil || rawParts[3] != "blob" {
		return ModelSource{}, prepErr("invalid_model_source")
	}
	rel := strings.Join(dec[4:], "/")
	if !strings.HasSuffix(rel, ".gguf") && !strings.HasSuffix(rel, ".ninfer") {
		return ModelSource{}, prepErr("invalid_model_source")
	}
	return ModelSource{platform, repo, rev, rel}, nil
}
func parseDirectorySourceWithEndpoint(rawURL string, allowFileParent bool, hfEndpoint string) (ModelDirectorySource, error) {
	platform, repo, rev, rawParts, dec, err := parsePinnedRepoParts(rawURL, hfEndpoint, 5)
	if err != nil || (rawParts[3] != "tree" && !(allowFileParent && rawParts[3] == "blob" && len(rawParts) >= 6)) {
		return ModelDirectorySource{}, prepErr("invalid_model_source")
	}
	end := len(dec) - pick(rawParts[3] == "blob", 1, 0)
	return ModelDirectorySource{platform, repo, rev, strings.Join(dec[4:end], "/")}, nil
}
func readTokenEnv(name, missingReason string) (string, error) {
	if name == "" {
		return "", nil
	}
	if !envNameRE.MatchString(name) {
		return "", prepErr("invalid_model_source")
	}
	if val := os.Getenv(name); isCleanASCIIURLText(val) {
		return val, nil
	}
	return "", dlErr(missingReason, "token", "token_env_missing")
}
func RewriteModelScopeLegacyURL(raw string) string {
	u, err := url.Parse(raw)
	clean := ""
	if err == nil {
		clean = strings.TrimRight(u.Path, "/")
	}
	if err != nil || u.Scheme != "https" || strings.ToLower(u.Host) != "modelscope.cn" || u.Fragment != "" ||
		!strings.HasPrefix(clean, "/api/v1/models/") || !strings.HasSuffix(clean, "/repo") {
		return raw
	}
	repo, q := strings.TrimSuffix(strings.TrimPrefix(clean, "/api/v1/models/"), "/repo"), u.Query()
	refs, files := q["Revision"], q["FilePath"]
	if repo == "" || len(q) != 2 || len(refs) != 1 || len(files) != 1 || refs[0] == "" || files[0] == "" {
		return raw
	}
	return "https://modelscope.cn/" + repo + "/blob/" + quoteURLSegment(refs[0]) + "/" + quoteURLPath(files[0])
}
func isModelAssetPath(relPath string) bool {
	name := strings.ToLower(path.Base(relPath))
	return modelAssetExts[strings.ToLower(path.Ext(name))] || strings.HasSuffix(name, ".index.json") || directoryConfigFiles[name] ||
		slices.ContainsFunc(modelAssetPrefixes, func(p string) bool { return strings.HasPrefix(name, p) }) ||
		(strings.HasSuffix(name, ".bin") && (strings.HasPrefix(name, "model") || strings.HasPrefix(name, "pytorch_model") || strings.HasPrefix(name, "weights")))
}
func strictJSONInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if s := string(n); !strings.ContainsAny(s, ".eE") {
			iv, err := strconv.ParseInt(s, 10, 64)
			return iv, err == nil
		}
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}
func extractTreeItemSize(item map[string]any, platform string) *int64 {
	raw := item["Size"]
	if platform == "huggingface" {
		if raw = item["size"]; raw == nil {
			lfs, _ := item["lfs"].(map[string]any)
			raw = lfs["size"]
		}
	}
	v, ok := strictJSONInt64(raw)
	return pick(ok && v > 0, &v, nil)
}
func extractModelScopeFiles(payload map[string]any) ([]any, bool) {
	if nested, ok := payload["Data"].(map[string]any); ok {
		payload = nested
	}
	files, ok := payload["Files"].([]any)
	return files, ok
}
func extractRawTreeItems(payload any, platform string) ([]map[string]any, bool) {
	var raw []any
	var ok bool
	if platform == "huggingface" {
		raw, ok = payload.([]any)
	} else if obj, isObj := payload.(map[string]any); isObj {
		if succ, hasSucc := obj["Success"].(bool); !hasSucc || succ {
			raw, ok = extractModelScopeFiles(obj)
		}
	}
	if !ok {
		return nil, false
	}
	items := make([]map[string]any, 0, len(raw))
	for _, el := range raw {
		if m, ok := el.(map[string]any); ok && ((platform == "huggingface" && m["type"] == "file") || (platform != "huggingface" && (m["Type"] == nil || m["Type"] == "blob" || m["Type"] == "file"))) {
			items = append(items, m)
		}
	}
	return items, true
}
func parseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint string) (ResolvableModelSource, error) {
	if kind = cmp.Or(kind, "auto"); !validAcquireKinds[kind] {
		return ResolvableModelSource{}, prepErr("invalid_model_source")
	}
	platform, host, _, dec, err := parseModelURLParts(strings.TrimRight(rawURL, "/"), hfEndpoint, true, 3, true)
	if err != nil {
		return ResolvableModelSource{}, err
	}
	lastLow := strings.ToLower(dec[len(dec)-1])
	isDir := kind == "directory" || (kind == "auto" && !strings.HasSuffix(lastLow, ".gguf") && !strings.HasSuffix(lastLow, ".ninfer") &&
		(len(dec) == 2 || slices.Contains(dec[2:min(4, len(dec))], "tree") ||
			(host == "modelscope.cn" && dec[0] == "models" && (len(dec) == 3 || (len(dec) == 4 && (dec[3] == "files" || dec[3] == "summary"))))))
	isMSModels := host == "modelscope.cn" && dec[0] == "models" && ((isDir && len(dec) >= 3) || (!isDir && len(dec) >= 6))
	segs := pick(isMSModels, dec[1:], dec)
	owner, repo, ref, targetKind, ok := segs[0], segs[1], "", "directory", false
	var sub []string
	if isDir {
		tail := segs[2:]
		switch {
		case len(tail) == 0 || (isMSModels && len(tail) == 1 && (tail[0] == "files" || tail[0] == "summary")):
			ref, ok = pick(host == "modelscope.cn", "master", "main"), true
		case len(tail) >= 2 && tail[0] == "tree":
			ref, sub, ok = tail[1], tail[2:], true
		case len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve"):
			ref, sub, ok = tail[1], tail[2:len(tail)-1], true
		}
	} else {
		targetKind = pick(kind == "ninfer" || (kind == "auto" && strings.HasSuffix(dec[len(dec)-1], ".ninfer")), "ninfer", "gguf")
		if len(segs) >= 5 && (segs[2] == "blob" || segs[2] == "resolve") {
			ref, sub, ok = segs[3], segs[4:], true
		} else if isMSModels && len(segs) >= 6 && segs[2] == "file" && segs[3] == "view" {
			ref, sub, ok = segs[4], segs[5:], true
		}
	}
	rel, ext := strings.Join(sub, "/"), "."+targetKind
	if !ok || !ownerRepoRE.MatchString(owner) || !ownerRepoRE.MatchString(repo) || !isCleanASCIIURLText(ref) || strings.Contains(ref, "..") || strings.ContainsAny(ref, `/\:`) ||
		(targetKind != "directory" && (len(sub) == 0 || !strings.HasSuffix(rel, ext) || len(sub[len(sub)-1]) <= len(ext))) {
		return ResolvableModelSource{}, prepErr("invalid_model_source")
	}
	return ResolvableModelSource{platform, owner + "/" + repo, ref, rel, targetKind}, nil
}
func doAPIRequest(ctx context.Context, client *HTTPClient, method, rawURL string, hdrs http.Header, authOrigin *URLOrigin, errReason, stage string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err == nil {
		req.Header = cloneHeaderWith(hdrs, nil)
		var resp *http.Response
		if resp, err = client.DoWithAuthOrigin(req, authOrigin); err == nil {
			return resp, nil
		}
	}
	return nil, classifyTransferErr(ctx, err, errReason, stage)
}
func fetchAPIJSON(ctx context.Context, client *HTTPClient, rawURL string, hdrs http.Header, authOrigin *URLOrigin, errReason, stage string, lenient bool) (any, http.Header, error) {
	resp, err := doAPIRequest(ctx, client, http.MethodGet, rawURL, hdrs, authOrigin, errReason, stage)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if lenient && resp.StatusCode < 400 {
			return nil, resp.Header, nil
		}
		return nil, nil, dlErr(errReason, stage, classifyHTTPStatus(resp.StatusCode))
	}
	raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024+1))
	var val any
	if rErr == nil && len(raw) <= 16*1024*1024 {
		val, rErr = canonicaljson.ParseStrict(raw)
	} else if rErr == nil {
		rErr = errors.New("json too large")
	}
	if rErr != nil {
		if isContextCanceled(ctx, rErr) {
			return nil, nil, context.Canceled
		}
		if lenient {
			return nil, resp.Header, nil
		}
		return nil, resp.Header, dlErr(errReason, stage, "upstream_http_error")
	}
	return val, resp.Header, nil
}
func resolveRemoteRevision(ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, hdrs http.Header, authOrigin *URLOrigin, hfEndpoint string) (string, error) {
	apiURL := pick(parsed.Platform == "huggingface", fmt.Sprintf("%s/api/models/%s/revision/%s", effectiveHFEndpoint(hfEndpoint), parsed.Repository, quoteURLSegment(parsed.Ref)), buildTreeAPIURLWithEndpoint("modelscope", parsed.Repository, parsed.Ref, "", ""))
	val, _, err := fetchAPIJSON(ctx, client, apiURL, hdrs, authOrigin, modelResolveFailed, "resolve", false)
	if err != nil {
		return "", err
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return "", dlErr(modelResolveFailed, "resolve", "upstream_http_error")
	}
	if parsed.Platform == "huggingface" {
		if sha := strVal(obj, "sha"); revisionRE.MatchString(sha) {
			return strings.ToLower(sha), nil
		}
		return "", dlErr(modelResolveFailed, "resolve", "upstream_http_error")
	}
	code, hasCode := strictJSONInt64(obj["Code"])
	if succ, ok := obj["Success"].(bool); (ok && !succ) || (hasCode && code != 200) {
		return "", dlErr(modelResolveFailed, "resolve", pick(hasCode && code == 404, "not_found", "upstream_http_error"))
	}
	payload := obj
	if nested, ok := obj["Data"].(map[string]any); ok {
		payload = nested
	}
	if files, ok := extractModelScopeFiles(obj); ok {
		isDir, found := parsed.Kind == "directory", false
		prefix := pick(isDir && parsed.Path != "", parsed.Path+"/", "")
		for _, rawItem := range files {
			item, ok := rawItem.(map[string]any)
			itemPath := strVal(item, "Path")
			if !ok || (!isDir && itemPath != parsed.Path) || (isDir && prefix != "" && !strings.HasPrefix(itemPath, prefix)) {
				continue
			}
			found = true
			if rev := strVal(item, "Revision"); revisionRE.MatchString(rev) {
				return strings.ToLower(rev), nil
			}
			if !isDir {
				break
			}
		}
		if !found && (!isDir || prefix != "") {
			return "", dlErr(modelResolveFailed, "resolve", "not_found")
		}
	}
	cm, _ := payload["LatestCommitter"].(map[string]any)
	for _, cand := range []any{payload["Revision"], payload["sha"], cm["Id"]} {
		if s, ok := cand.(string); ok && revisionRE.MatchString(s) {
			return strings.ToLower(s), nil
		}
	}
	return "", dlErr(modelResolveFailed, "resolve", "upstream_http_error")
}
func probeDirectorySummary(ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, revision string, hdrs http.Header, authOrigin *URLOrigin, hfEndpoint string) (*int64, any, error) {
	val, hdr, err := fetchAPIJSON(ctx, client, buildTreeAPIURLWithEndpoint(parsed.Platform, parsed.Repository, revision, parsed.Path, hfEndpoint), hdrs, authOrigin, modelResolveFailed, "probe", true)
	if err != nil || val == nil {
		return nil, nil, err
	}
	items, ok := extractRawTreeItems(val, parsed.Platform)
	if !ok {
		return nil, nil, nil
	}
	pathKey, sizeKey, prefix := pick(parsed.Platform == "huggingface", "path", "Path"), pick(parsed.Platform == "huggingface", "size", "Size"), pick(parsed.Path != "", parsed.Path+"/", "")
	var total int64
	assets, complete := map[string]int64{}, true
	for _, item := range items {
		rawPath, ok := item[pathKey].(string)
		if !ok || rawPath == "" || (prefix != "" && !strings.HasPrefix(rawPath, prefix)) {
			continue
		}
		sz := extractTreeItemSize(item, parsed.Platform)
		if sz == nil {
			if v, ok := strictJSONInt64(item[sizeKey]); ok && v == 0 {
				sz = ptr(int64(0))
			}
		}
		if sz != nil {
			total += *sz
		}
		if rel := strings.TrimPrefix(rawPath, prefix); isModelAssetPath(rel) {
			if sz == nil {
				complete = false
			} else {
				assets[rel] = *sz
			}
		}
	}
	link, assetsOut := strings.ToLower(hdr.Get("Link")), any(nil)
	if complete && len(assets) > 0 && !strings.Contains(link, `rel="next"`) && !strings.Contains(link, `rel='next'`) && !strings.Contains(link, `rel=next`) {
		assetsOut = assets
	}
	return pick(total > 0, &total, nil), assetsOut, nil
}
func resolveModelURLCore(ctx context.Context, opts ModelResolveOptions) (ModelResolve, any, error) {
	res, dirAssets, retryURL, fromHF, alreadyPinned, err := resolveModelURLOnce(ctx, opts)
	if err == nil {
		return res, dirAssets, nil
	}
	if _, ok := shouldFallbackToOfficial(ctx, ModelAcquireOptions{HFEndpoint: opts.HFEndpoint}, opts.URL, fromHF, err); !ok {
		return ModelResolve{}, nil, err
	}
	fb := opts
	fb.HFEndpoint, fb.URL = officialHFEndpoint, cmp.Or(retryURL, opts.URL)
	if res, dirAssets, _, _, _, err = resolveModelURLOnce(ctx, fb); err != nil {
		return ModelResolve{}, nil, err
	}
	res.AlreadyPinned = alreadyPinned
	return res, dirAssets, nil
}
func ResolveModelURL(ctx context.Context, opts ModelResolveOptions) (map[string]any, error) {
	r, dirAssets, err := resolveModelURLCore(ctx, opts)
	if err != nil {
		return nil, err
	}
	var bytesVal any
	if r.Bytes != nil {
		bytesVal = *r.Bytes
	}
	m := map[string]any{"definition": r.Definition, "platform": r.Platform, "repository": r.Repository, "revision": r.Revision, "path": r.Path, "pinned_url": r.PinnedURL, "download_url": r.DownloadURL, "filename": r.Filename, "bytes": bytesVal, "already_pinned": r.AlreadyPinned, "model_requests_sent": r.ModelRequestsSent}
	setNonEmpty(m, "kind", r.Kind)
	setIf(m, r.Kind == "directory", "directory_assets", dirAssets)
	return m, nil
}
func ResolveModelURLTyped(ctx context.Context, opts ModelResolveOptions) (ModelResolve, error) {
	res, _, err := resolveModelURLCore(ctx, opts)
	if err != nil {
		return ModelResolve{}, err
	}
	return res, res.Validate()
}
func resolveModelURLOnce(ctx context.Context, opts ModelResolveOptions) (ModelResolve, any, string, bool, bool, error) {
	parsed, err := parseResolvableSourceWithEndpoint(opts.URL, opts.Kind, opts.HFEndpoint)
	if err != nil {
		return ModelResolve{}, nil, "", false, false, err
	}
	fromHF, alreadyPinned := parsed.Platform == "huggingface", revisionRE.MatchString(parsed.Ref)
	timeout := tryGet(&err, func() (time.Duration, error) {
		return resolveTimeoutProxy(opts.ProxyOrigin, opts.Timeout, defaultResolveTimeout, "invalid_model_source")
	})
	token := tryGet(&err, func() (string, error) { return readTokenEnv(opts.TokenEnv, modelResolveFailed) })
	client, closeClient := tryGet2(&err, func() (*HTTPClient, func(), error) {
		return acquireHTTPClient(opts.Client, opts.ProxyOrigin, opts.HFEndpoint, fromHF, timeout)
	})
	if err != nil {
		return ModelResolve{}, nil, "", fromHF, alreadyPinned, err
	}
	defer closeClient()
	token = tokenForPlatform(parsed.Platform, token, opts.HFEndpoint)
	apiHdrs, headHdrs, authOrigin := authHeaders("Accept", "application/json", token), authHeaders("Accept-Encoding", "identity", token), authOriginForHost(parsed.Host(), token, opts.HFEndpoint)
	revision := strings.ToLower(parsed.Ref)
	if !alreadyPinned {
		if revision, err = resolveRemoteRevision(ctx, client, parsed, apiHdrs, authOrigin, opts.HFEndpoint); err != nil {
			return ModelResolve{}, nil, "", fromHF, alreadyPinned, err
		}
	}
	if parsed.Kind == "directory" {
		src := ModelDirectorySource{parsed.Platform, parsed.Repository, revision, parsed.Path}
		retryURL := src.PinnedURL()
		_, err = parseDirectorySourceWithEndpoint(retryURL, false, opts.HFEndpoint)
		totalBytes, dirAssets := tryGet2(&err, func() (*int64, any, error) {
			return probeDirectorySummary(ctx, client, parsed, revision, apiHdrs, authOrigin, opts.HFEndpoint)
		})
		if err != nil {
			return ModelResolve{}, nil, retryURL, fromHF, alreadyPinned, err
		}
		return ModelResolve{ModelResolveDefinition, "directory", src.Platform, src.Repository, src.Revision, src.Subpath, retryURL, retryURL, sourceFilename(cmp.Or(src.Subpath, src.Repository)), totalBytes, alreadyPinned, 0}, dirAssets, retryURL, fromHF, alreadyPinned, nil
	}
	retryURL := fmt.Sprintf("https://%s/%s/blob/%s/%s", parsed.Host(), parsed.Repository, revision, quoteURLPath(parsed.Path))
	src, err := parseSourceWithEndpoint(retryURL, opts.HFEndpoint)
	dlURL := buildFileDownloadURLWithEndpoint(src.Platform, src.Repository, src.Revision, src.Path, opts.HFEndpoint)
	resp := tryGet(&err, func() (*http.Response, error) {
		return doAPIRequest(ctx, client, http.MethodHead, dlURL, headHdrs, authOrigin, modelResolveFailed, "probe")
	})
	if err != nil {
		return ModelResolve{}, nil, retryURL, fromHF, alreadyPinned, err
	}
	defer resp.Body.Close()
	var sizeBytes *int64
	if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotImplemented {
		if resp.StatusCode >= 400 {
			return ModelResolve{}, nil, retryURL, fromHF, alreadyPinned, dlErr(modelResolveFailed, "probe", classifyHTTPStatus(resp.StatusCode))
		}
		sizeBytes = parseContentLength(resp.Header)
	}
	return ModelResolve{ModelResolveDefinition, "", src.Platform, src.Repository, src.Revision, src.Path, retryURL, dlURL, sourceFilename(src.Path), sizeBytes, alreadyPinned, 0}, nil, retryURL, fromHF, alreadyPinned, nil
}
func itemTokenAndAuth(it stagedBundleItem, token string, defaultAuth *URLOrigin) (string, *URLOrigin) {
	if it.omitToken {
		return "", nil
	}
	return token, cmp.Or(it.authOrigin, defaultAuth)
}
func authOriginForHost(host, token, hfEndpoint string) *URLOrigin {
	if token == "" {
		return nil
	}
	return ptr(OriginOf(pick(host == "huggingface.co", effectiveHFEndpoint(hfEndpoint), "https://"+host)))
}
func findCatalogArtifact(doc *catalog.RawCatalog, raw, hfEndpoint string) (*catalog.RawArtifact, bool) {
	if doc == nil {
		return nil, false
	}
	if found, ok := catalog.FindArtifactByIDOrURL(doc, raw); ok && found != nil {
		return found, true
	}
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "https://") {
		return nil, false
	}
	rw := RewriteModelScopeLegacyURL(trimmed)
	if src, err := parseSourceWithEndpoint(rw, hfEndpoint); err == nil {
		return catalog.FindArtifactBySource(doc, src.Platform, src.Repository, src.Revision, src.Path)
	}
	if res, err := parseResolvableSourceWithEndpoint(strings.TrimRight(rw, "/"), "auto", hfEndpoint); err == nil && res.Kind != "directory" && revisionRE.MatchString(res.Ref) {
		return catalog.FindArtifactBySource(doc, res.Platform, res.Repository, res.Ref, res.Path)
	}
	return nil, false
}
func ResolveCatalogCompanions(doc *catalog.RawCatalog, rawURL, hfEndpoint string) []ModelCompanionSpec {
	if art, ok := findCatalogArtifact(doc, rawURL, hfEndpoint); ok && art != nil && len(art.CompanionFiles) > 0 {
		return companionSpecsForArtifact(*art, strings.Contains(strings.ToLower(rawURL), "://modelscope.cn/"))
	}
	return nil
}
func companionSpecsForArtifact(art catalog.RawArtifact, preferMS bool) []ModelCompanionSpec {
	specs := make([]ModelCompanionSpec, 0, len(art.CompanionFiles))
	for _, cf := range art.CompanionFiles {
		hfURL, msURL := catalog.CompanionURLs(cf)
		if chosen := pick(preferMS && msURL != "", msURL, cmp.Or(hfURL, msURL)); chosen != "" {
			var expSize *int64
			if cf.Bytes != nil && *cf.Bytes > 0 {
				expSize = ptr(*cf.Bytes)
			}
			specs = append(specs, ModelCompanionSpec{strings.TrimSpace(cf.Role), catalog.CompanionFilename(cf), chosen, expSize, normLower(cf.SHA256)})
		}
	}
	return specs
}
func resolveModelCompanions(primaryName string, specs []ModelCompanionSpec, hfEndpoint string) ([]resolvedModelCompanion, error) {
	out, seen, primaryLow := make([]resolvedModelCompanion, 0, len(specs)), map[string]bool{}, normLower(primaryName)
	for _, sp := range specs {
		role, sha := normLower(sp.Role), normLower(sp.ExpectedSHA256)
		src, err := parseSourceWithEndpoint(RewriteModelScopeLegacyURL(strings.TrimSpace(sp.SourceURL)), hfEndpoint)
		fname := cmp.Or(strings.TrimSpace(sp.Filename), sourceFilename(src.Path))
		low := strings.ToLower(fname)
		if role != "ple" || err != nil || !strings.HasSuffix(strings.ToLower(sourceFilename(src.Path)), ".gguf") ||
			!config.IsSafeCompanionFilename(fname) || !strings.HasSuffix(low, ".gguf") || (primaryLow != "" && low == primaryLow) || seen[low] ||
			(sha != "" && !sha256RE.MatchString(sha)) {
			return nil, prepErr("invalid_model_source")
		}
		var expSize *int64
		if sp.ExpectedSize != nil && *sp.ExpectedSize > 0 {
			expSize = ptr(*sp.ExpectedSize)
		}
		seen[low], out = true, append(out, resolvedModelCompanion{role, fname, sha, src, expSize})
	}
	return out, nil
}
func companionRecordMaps(companions []resolvedModelCompanion, entries []map[string]any) []map[string]any {
	if len(companions) == 0 {
		return nil
	}
	byPath := make(map[string]map[string]any, len(entries))
	for _, e := range entries {
		if p := strVal(e, "path"); p != "" {
			byPath[p] = e
		}
	}
	out := make([]map[string]any, 0, len(companions))
	for _, c := range companions {
		rec := map[string]any{"role": c.role, "path": c.filename, "platform": c.source.Platform, "repository": c.source.Repository, "revision": c.source.Revision, "remote_path": c.source.Path}
		if e := byPath[c.filename]; e != nil {
			if sz, ok := e["size"]; ok {
				rec["bytes"] = sz
			}
			if sha, ok := e["sha256"]; ok {
				rec["sha256"] = sha
			}
		}
		out = append(out, rec)
	}
	return out
}
func setBundleExtras(m map[string]any, companions []resolvedModelCompanion, entries []map[string]any, primaryRelPath string) {
	compRecords := companionRecordMaps(companions, entries)
	setIf(m, len(compRecords) > 0, "companions", compRecords)
	for _, e := range entries {
		if primaryRelPath != "" && e["path"] == primaryRelPath {
			setNonEmpty(m, "primary_sha256", strVal(e, "sha256"))
			return
		}
	}
}
func validateSingleFileKind(sourcePath, kind string) error {
	low := strings.ToLower(sourceFilename(sourcePath))
	return errIf((kind == "gguf" && !strings.HasSuffix(low, ".gguf")) || (kind == "ninfer" && !strings.HasSuffix(low, ".ninfer")), "invalid_model_source")
}
func validatePinnedModelSource(sourceURL, kind, hfEndpoint string) error {
	if isDirectoryAcquireTarget(kind, sourceURL) {
		_, err := parseDirectorySourceWithEndpoint(sourceURL, true, hfEndpoint)
		return err
	}
	src, err := parseSourceWithEndpoint(sourceURL, hfEndpoint)
	return cmp.Or(err, validateSingleFileKind(src.Path, kind))
}
func preflightModelAcquire(opts ModelAcquireOptions) (modelAcquirePreflight, error) {
	kind := cmp.Or(opts.Kind, "auto")
	err := errIf(!validAcquireKinds[kind] || !validAcquireMirrors[opts.Mirror], "invalid_model_source")
	timeout := tryGet(&err, func() (time.Duration, error) {
		return resolveTimeoutProxy(opts.ProxyOrigin, opts.Timeout, defaultTransferTimeout, "invalid_model_source")
	})
	token := tryGet(&err, func() (string, error) { return readTokenEnv(opts.TokenEnv, modelAcquireIncomplete) })
	sourceURL, catalogArt := opts.Source, (*catalog.RawArtifact)(nil)
	if err == nil {
		if doc, _, _, dErr := catalog.LoadBestCatalog(); dErr == nil && doc != nil {
			if found, ok := findCatalogArtifact(doc, opts.Source, opts.HFEndpoint); ok && found != nil {
				catalogArt = found
				if !strings.HasPrefix(opts.Source, "http://") && !strings.HasPrefix(opts.Source, "https://") {
					hfURL, _, msURL, _ := catalog.ArtifactURLs(*found)
					if chosen := pick(opts.Mirror == "modelscope" && msURL != "", msURL, cmp.Or(hfURL, msURL)); chosen != "" {
						sourceURL = chosen
					} else if ps := found.Sources.Polystrata; ps != nil && ps.Family != "" && ps.Size != "" {
						err = &evidence.ContractError{Field: "model_source", Reason: fmt.Sprintf("catalog artifact '%s' uses PolyStrata acquisition; run `inferyard model acquire-polystrata --family %s --model %s --installation <path>`", opts.Source, ps.Family, ps.Size)}
					}
				}
			}
		}
	}
	tryDo(&err, func() error {
		if opts.RequirePinned {
			return validatePinnedModelSource(sourceURL, kind, opts.HFEndpoint)
		}
		if rw := RewriteModelScopeLegacyURL(sourceURL); validatePinnedModelSource(rw, kind, opts.HFEndpoint) != nil {
			_, e := parseResolvableSourceWithEndpoint(strings.TrimRight(rw, "/"), kind, opts.HFEndpoint)
			return e
		}
		return nil
	})
	primarySHA := normLower(opts.ExpectedSHA256)
	failIf(&err, primarySHA != "" && !sha256RE.MatchString(primarySHA), "invalid_model_source")
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	isDir, finalName := isDirectoryAcquireTarget(kind, sourceURL), ""
	if !isDir {
		if primarySHA == "" && catalogArt != nil && sha256RE.MatchString(normLower(catalogArt.SHA256)) {
			primarySHA = normLower(catalogArt.SHA256)
		}
		if src, e := parseSourceWithEndpoint(sourceURL, opts.HFEndpoint); e == nil {
			finalName = sourceFilename(src.Path)
		}
	}
	if secErr := checkAcquireSourceAdvisory(sourceURL, opts.Source, primarySHA, opts.HFEndpoint); secErr != nil {
		return modelAcquirePreflight{}, secErr
	}
	compSpecs := opts.Companions
	if compSpecs == nil && catalogArt != nil && len(catalogArt.CompanionFiles) > 0 {
		compSpecs = companionSpecsForArtifact(*catalogArt, strings.Contains(strings.ToLower(sourceURL), "://modelscope.cn/"))
	}
	failIf(&err, len(compSpecs) > 0 && isDir, "invalid_model_source")
	companions := tryGet(&err, func() ([]resolvedModelCompanion, error) {
		return resolveModelCompanions(finalName, compSpecs, opts.HFEndpoint)
	})
	if err == nil {
		finals := appendIf(make([]string, 0, 1+len(companions)), finalName != "", finalName)
		for _, c := range companions {
			finals = append(finals, c.filename)
		}
		err = preflightModelAcquireOutDir(opts.OutDir, opts.outDirResume(), finals...)
	}
	return modelAcquirePreflight{kind, token, sourceURL, primarySHA, timeout, companions}, err
}
func AcquireModel(ctx context.Context, opts ModelAcquireOptions) (map[string]any, error) {
	res, sourceURL, fromHF, err := acquireModelOnce(ctx, opts)
	if err == nil {
		return res, nil
	}
	cause, ok := shouldFallbackToOfficial(ctx, opts, sourceURL, fromHF, err)
	if !ok {
		return nil, unwrapDownloadOriginError(err)
	}
	fb := opts
	fb.HFEndpoint, fb.Resume, fb.RestartInPlace = officialHFEndpoint, false, true
	if res, _, _, err = acquireModelOnce(ctx, fb); err != nil {
		return nil, unwrapDownloadOriginError(err)
	}
	if res != nil {
		maps.Copy(res, map[string]any{"mirror_fallback": true, "mirror_fallback_from": effectiveHFEndpoint(opts.HFEndpoint), "mirror_fallback_to": officialHFEndpoint, "mirror_fallback_cause": cause})
	}
	return res, nil
}
func maybeResolveUnpinnedURL(ctx context.Context, rawURL, kind string, opts ModelAcquireOptions, client *HTTPClient) (string, string, error) {
	rw := RewriteModelScopeLegacyURL(rawURL)
	if isDirectoryAcquireTarget(kind, rw) {
		if _, err := parseDirectorySourceWithEndpoint(rw, true, opts.HFEndpoint); err == nil {
			return rw, "directory", nil
		}
	} else if _, err := parseSourceWithEndpoint(rw, opts.HFEndpoint); err == nil {
		return rw, kind, nil
	}
	trimmed := strings.TrimRight(rw, "/")
	resolvable, err := parseResolvableSourceWithEndpoint(trimmed, kind, opts.HFEndpoint)
	if err != nil {
		return "", "", err
	}
	if revisionRE.MatchString(resolvable.Ref) {
		return fmt.Sprintf("https://%s/%s/%s/%s%s", resolvable.Host(), resolvable.Repository, pick(resolvable.Kind == "directory", "tree", "blob"), strings.ToLower(resolvable.Ref), pick(resolvable.Path != "", "/"+quoteURLPath(resolvable.Path), "")), resolvable.Kind, nil
	}
	resolved, _, err := resolveModelURLCore(ctx, ModelResolveOptions{trimmed, resolvable.Kind, opts.TokenEnv, opts.ProxyOrigin, opts.HFEndpoint, opts.Timeout, client})
	return resolved.PinnedURL, resolvable.Kind, cmp.Or(err, pick(resolved.PinnedURL == "", error(dlErr(modelResolveFailed, "resolve", "upstream_http_error")), nil))
}
func acquireModelOnce(ctx context.Context, opts ModelAcquireOptions) (map[string]any, string, bool, error) {
	pre, err := preflightModelAcquire(opts)
	if err != nil {
		return nil, "", false, err
	}
	kind, token, sourceURL := pre.kind, pre.token, pre.sourceURL
	opts.Timeout, opts.ExpectedSHA256 = pre.timeout, pre.primaryExpectedSHA256
	isHF := sourceURLIsHuggingFace(sourceURL, opts.HFEndpoint)
	if isHF {
		token = tokenForPlatform("huggingface", token, opts.HFEndpoint)
	}
	client, closeClient, err := acquireHTTPClient(opts.Client, opts.ProxyOrigin, opts.HFEndpoint, isHF, pre.timeout)
	if err != nil {
		return nil, sourceURL, isHF, err
	}
	defer closeClient()
	if !opts.RequirePinned {
		if sourceURL, kind, err = maybeResolveUnpinnedURL(ctx, sourceURL, kind, opts, client); err != nil {
			return nil, pre.sourceURL, isHF, err
		}
		if secErr := checkAcquireSourceAdvisory(sourceURL, opts.Source, opts.ExpectedSHA256, opts.HFEndpoint); secErr != nil {
			return nil, sourceURL, isHF, secErr
		}
		isHF = sourceURLIsHuggingFace(sourceURL, opts.HFEndpoint)
	}
	emitter := NewProgressEmitter(opts.ProgressStream, opts.OnProgress)
	if isDirectoryAcquireTarget(kind, sourceURL) {
		dirSource, err := parseDirectorySourceWithEndpoint(sourceURL, true, opts.HFEndpoint)
		authOrigin := authOriginForHost(dirSource.Host(), token, opts.HFEndpoint)
		items := tryGet(&err, func() ([]stagedBundleItem, error) {
			return listDirectoryTree(ctx, client, dirSource, token, authOrigin, opts.HFEndpoint)
		})
		outPath, entries, totalBytes, manifestSHA := "", []map[string]any(nil), int64(0), ""
		if err == nil {
			outPath, entries, totalBytes, manifestSHA, err = executeModelBundle(ctx, client, items, opts, token, authOrigin, emitter,
				map[string]any{"kind": "directory", "platform": dirSource.Platform, "repository": dirSource.Repository, "revision": dirSource.Revision, "path": dirSource.Subpath}, false, false, false, nil, "")
		}
		if err != nil {
			return nil, sourceURL, isHF, err
		}
		res := modelAcquireResult(outPath, outPath, totalBytes, manifestSHA)
		res["kind"], res["files"] = "directory", len(entries)
		return res, sourceURL, isHF, nil
	}
	source, err := parseSourceWithEndpoint(sourceURL, opts.HFEndpoint)
	if err = cmp.Or(err, validateSingleFileKind(source.Path, kind)); err != nil {
		return nil, sourceURL, isHF, err
	}
	if _, _, _, isShard := platforms.ParseGGUFShardFilename(sourceFilename(source.Path)); isShard || len(pre.companions) > 0 {
		res, err := acquireMultiFileGGUF(ctx, source, pre.companions, isShard, opts, token, client, emitter)
		return res, sourceURL, isHF, err
	}
	name, dlURL := sourceFilename(source.Path), buildFileDownloadURLWithEndpoint(source.Platform, source.Repository, source.Revision, source.Path, opts.HFEndpoint)
	authOrigin := pick(token != "", ptr(OriginOf(dlURL)), nil)
	outPath, _, totalBytes, sha, err := executeModelBundle(ctx, client, []stagedBundleItem{{relPath: name, url: dlURL, expectedSHA256: opts.ExpectedSHA256, authOrigin: authOrigin}},
		opts, token, authOrigin, emitter, map[string]any{"platform": source.Platform, "repository": source.Repository, "revision": source.Revision, "path": source.Path}, true, false, false, nil, "")
	if err != nil {
		return nil, sourceURL, isHF, err
	}
	return modelAcquireResult(outPath, filepath.Join(outPath, name), totalBytes, sha), sourceURL, isHF, nil
}
func executeModelBundle(ctx context.Context, client *HTTPClient, items []stagedBundleItem, opts ModelAcquireOptions, token string, authOrigin *URLOrigin, emitter *ProgressEmitter, recordFields map[string]any, singleFile, includeShards, probeSizes bool, companions []resolvedModelCompanion, primaryRelPath string) (outPath string, entries []map[string]any, offset int64, sha string, retErr error) {
	usedParts, allowedParts, finalNames := map[string]bool{}, map[string]bool{"source.json.part": true}, map[string]bool{"source.json": true}
	for i := range items {
		part := items[i].relPath + ".part"
		if strings.Contains(items[i].relPath, "/") || usedParts[part] {
			part = fmt.Sprintf("part_%04d_%s.part", i, path.Base(items[i].relPath))
		}
		top, _, _ := strings.Cut(items[i].relPath, "/")
		usedParts[part], items[i].partName, allowedParts[part], finalNames[top] = true, part, true, true
	}
	var err error
	if outPath, err = openOutputDirectoryChecked(opts.OutDir, opts.outDirResume(), allowedParts, finalNames); err != nil {
		return "", nil, 0, "", err
	}
	if probeSizes {
		_ = runBoundedConcurrent(ctx, probeOptionalSizeConcurrency, len(items), func(dlCtx context.Context, pos int) error {
			if it := &items[pos]; it.expectedSize == nil {
				tok, auth := itemTokenAndAuth(*it, token, authOrigin)
				if resp, rErr := doAPIRequest(dlCtx, itemHTTPClient(*it, client), http.MethodHead, it.url, authHeaders("Accept-Encoding", "identity", tok), auth, modelAcquireIncomplete, "probe"); rErr == nil {
					if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
						it.expectedSize = parseContentLength(resp.Header)
					}
					_ = resp.Body.Close()
				}
			}
			return nil
		})
		if isContextCanceled(ctx, nil) {
			return "", nil, 0, "", context.Canceled
		}
	}
	var publishedFiles []string
	defer func() {
		if retErr != nil {
			cleanupFailedBundle(outPath, opts.Resume, allowedParts, publishedFiles)
		}
	}()
	var combinedTotal *int64
	if !singleFile && len(items) > 0 {
		var sum int64
		for _, it := range items {
			if it.expectedSize == nil || *it.expectedSize <= 0 {
				sum = 0
				break
			}
			sum += *it.expectedSize
		}
		combinedTotal = pick(sum > 0, &sum, nil)
	}
	downloaded, totalOff, err := downloadBundleItems(ctx, client, outPath, items, opts, token, authOrigin, emitter, combinedTotal, recordFields["kind"] == "directory")
	if err != nil {
		return "", nil, 0, "", err
	}
	if secErr := auditStagedBundleDownload(ctx, outPath, downloaded, recordFields, opts.AllowUnsafeModel); secErr != nil {
		return "", nil, 0, "", secErr
	}
	offset = totalOff
	prepTotal := pick(combinedTotal != nil && *combinedTotal > 0, derefOr(combinedTotal, offset), offset)
	emitter.Emit("preparing", offset, &prepTotal, nil, nil, nil, "", false)
	root, err := os.OpenRoot(outPath)
	if err != nil {
		return "", nil, 0, "", diskErr(err)
	}
	defer root.Close()
	entries = make([]map[string]any, 0, len(downloaded))
	for _, item := range downloaded {
		if dir := path.Dir(item.relPath); dir != "" && dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return "", nil, 0, "", mapOutputTreeErr(err)
			}
		}
		if err := renamePathWithRetry(filepath.Join(outPath, item.partName), filepath.Join(outPath, filepath.FromSlash(item.relPath)), false); err != nil {
			return "", nil, 0, "", diskErr(err)
		}
		publishedFiles, entries = append(publishedFiles, item.relPath), append(entries, map[string]any{"path": item.relPath, "sha256": item.sha256, "size": item.size})
	}
	err = syncDirDisk(outPath)
	sort.Slice(entries, func(i, j int) bool { return entries[i]["path"].(string) < entries[j]["path"].(string) })
	sha = downloaded[0].sha256
	if !singleFile && err == nil {
		var dErr error
		sha, dErr = canonicaljson.Digest(entries, true)
		err = wrapDiskErr(dErr)
	}
	record := map[string]any{"definition": ModelSourceDefinitionV3, "parser": ModelSourceParser, "bytes": offset, "sha256": sha, "retrieved_at": utcNowISO()}
	maps.Copy(record, recordFields)
	setIf(record, includeShards, "shards", entries)
	setBundleExtras(record, companions, entries, primaryRelPath)
	partPath := filepath.Join(outPath, "source.json.part")
	if info, lErr := os.Lstat(partPath); err == nil && lErr == nil && isSymlinkOrNonRegular(info) {
		err = prepErr("output_exists")
	}
	tryDo(&err, func() error { return wrapDiskErr(writeJSONAtomic(partPath, record)) })
	tryDo(&err, func() error { return PublishFile(outPath, "source.json.part", "source.json") })
	return outPath, entries, offset, sha, err
}
func acquireMultiFileGGUF(ctx context.Context, source ModelSource, companions []resolvedModelCompanion, sharded bool, opts ModelAcquireOptions, token string, client *HTTPClient, emitter *ProgressEmitter) (map[string]any, error) {
	filename, remoteDir := source.Path, ""
	if idx := strings.LastIndexByte(source.Path, '/'); idx >= 0 {
		remoteDir, filename = source.Path[:idx], source.Path[idx+1:]
	}
	compByName, usedComp := make(map[string]resolvedModelCompanion, len(companions)), map[string]bool{}
	for _, c := range companions {
		compByName[strings.ToLower(c.filename)] = c
	}
	authOrigin := authOriginForHost(source.Host(), token, opts.HFEndpoint)
	var altClient *HTTPClient
	defer func() {
		if altClient != nil {
			altClient.CloseIdleConnections()
		}
	}()
	primaryNames := []string{filename}
	if sharded {
		prefix, _, total, ok := platforms.ParseGGUFShardFilename(filename)
		if !ok {
			return nil, prepErr("invalid_model_source")
		}
		primaryNames = make([]string, total)
		for i := range total {
			primaryNames[i] = fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, i+1, total)
		}
	}
	items := make([]stagedBundleItem, 0, len(primaryNames)+len(companions))
	addComp := func(relPath string, comp resolvedModelCompanion) error {
		omitTok, compAuth, compClient := comp.source.Platform != source.Platform, authOrigin, client
		if omitTok {
			compAuth = nil
			if opts.Client == nil && isHFMirrorEndpoint(opts.HFEndpoint) {
				if altClient == nil {
					var err error
					if altClient, err = newHTTPClientForHF(opts.ProxyOrigin, opts.HFEndpoint, comp.source.Platform == "huggingface", opts.Timeout); err != nil {
						return err
					}
				}
				compClient = altClient
			}
		}
		items = append(items, stagedBundleItem{relPath, buildFileDownloadURLWithEndpoint(comp.source.Platform, comp.source.Repository, comp.source.Revision, comp.source.Path, opts.HFEndpoint), "", comp.expectedSHA256, comp.expectedSize, compAuth, omitTok, compClient})
		return nil
	}
	for i, name := range primaryNames {
		if comp, ok := compByName[strings.ToLower(name)]; sharded && ok {
			if err := addComp(name, comp); err != nil {
				return nil, err
			}
			usedComp[strings.ToLower(name)] = true
			continue
		}
		remotePath := pick(remoteDir != "", remoteDir+"/"+name, name)
		items = append(items, stagedBundleItem{relPath: name, url: buildFileDownloadURLWithEndpoint(source.Platform, source.Repository, source.Revision, remotePath, opts.HFEndpoint), expectedSHA256: pick(i == 0, opts.ExpectedSHA256, ""), authOrigin: authOrigin})
	}
	for _, comp := range companions {
		if !usedComp[strings.ToLower(comp.filename)] {
			if err := addComp(comp.filename, comp); err != nil {
				return nil, err
			}
		}
	}
	firstRemote := pick(remoteDir != "", remoteDir+"/"+primaryNames[0], primaryNames[0])
	outPath, entries, totalBytes, manifestSHA, err := executeModelBundle(ctx, client, items, opts, token, authOrigin, emitter,
		map[string]any{"kind": pick(sharded, "gguf_sharded", "gguf_bundle"), "platform": source.Platform, "repository": source.Repository, "revision": source.Revision, "path": firstRemote},
		false, sharded, true, companions, primaryNames[0])
	if err != nil {
		return nil, err
	}
	res := modelAcquireResult(outPath, filepath.Join(outPath, primaryNames[0]), totalBytes, manifestSHA)
	res["kind"] = "gguf"
	setIf(res, sharded, "shards", entries)
	setBundleExtras(res, companions, entries, primaryNames[0])
	return res, nil
}
func listDirectoryTree(ctx context.Context, client *HTTPClient, dirSource ModelDirectorySource, token string, authOrigin *URLOrigin, hfEndpoint string) ([]stagedBundleItem, error) {
	payload, _, err := fetchAPIJSON(ctx, client, buildTreeAPIURLWithEndpoint(dirSource.Platform, dirSource.Repository, dirSource.Revision, dirSource.Subpath, hfEndpoint), authHeaders("Accept", "application/json", token), authOrigin, modelAcquireIncomplete, "listing", false)
	if err != nil {
		return nil, err
	}
	rawItems, ok := extractRawTreeItems(payload, dirSource.Platform)
	if !ok {
		return nil, dlErr(modelAcquireIncomplete, "listing", "upstream_http_error")
	}
	pathKey, seenRel, pfxParts := pick(dirSource.Platform == "huggingface", "path", "Path"), map[string]bool{}, []string(nil)
	if dirSource.Subpath != "" {
		pfxParts = strings.Split(dirSource.Subpath, "/")
	}
	var selected []stagedBundleItem
	for _, item := range rawItems {
		repoPath, ok := item[pathKey].(string)
		if !ok {
			continue
		}
		if strings.Contains(repoPath, `\`) || strings.HasPrefix(repoPath, "/") || slices.Contains(strings.Split(repoPath, "/"), "..") {
			return nil, dlErr(modelAcquireIncomplete, "listing", "invalid_directory_entry")
		}
		parts := strings.Split(repoPath, "/")
		if repoPath == "" || strings.ContainsAny(repoPath, "\x00\\") || strings.HasSuffix(repoPath, "/") ||
			slices.ContainsFunc(parts, func(p string) bool {
				return p == "" || p == "." || p == ".." || strings.Contains(p, ":") || strings.HasPrefix(p, ".")
			}) ||
			(len(pfxParts) > 0 && (len(parts) <= len(pfxParts) || !slices.Equal(parts[:len(pfxParts)], pfxParts))) {
			continue
		}
		relPath := strings.Join(parts[len(pfxParts):], "/")
		if seenRel[relPath] || !isModelAssetPath(relPath) {
			continue
		}
		seenRel[relPath] = true
		rawSHA := strVal(item, "Sha256")
		if dirSource.Platform == "huggingface" {
			lfs, _ := item["lfs"].(map[string]any)
			rawSHA = strVal(lfs, "oid")
		}
		cand := normLower(strings.TrimPrefix(rawSHA, "sha256:"))
		selected = append(selected, stagedBundleItem{relPath: relPath, url: buildFileDownloadURLWithEndpoint(dirSource.Platform, dirSource.Repository, dirSource.Revision, repoPath, hfEndpoint), expectedSize: extractTreeItemSize(item, dirSource.Platform), expectedSHA256: pick(sha256RE.MatchString(cand), cand, "")})
	}
	var hasConfig, hasTokenizer, hasWeights bool
	for _, it := range selected {
		low := strings.ToLower(it.relPath)
		hasConfig = hasConfig || low == "config.json"
		hasTokenizer = hasTokenizer || low == "tokenizer.json" || low == "tokenizer.model" || low == "tokenizer_config.json" || strings.HasSuffix(low, "/tokenizer.json")
		hasWeights = hasWeights || strings.HasSuffix(low, ".safetensors") || (strings.HasPrefix(path.Base(low), "pytorch_model") && strings.HasSuffix(low, ".bin"))
	}
	if !hasConfig || !hasTokenizer || !hasWeights {
		return nil, dlErr(modelAcquireIncomplete, "listing", "incomplete_model_directory")
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].relPath < selected[j].relPath })
	return selected, nil
}
