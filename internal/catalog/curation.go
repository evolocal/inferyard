package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

const (
	curationDefaultHFBase    = "https://huggingface.co"
	maxCurationJSONBodyBytes = 16 << 20
	defaultPlanSuite         = "zh-core"
)

var (
	curationRevRE            = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	curationOwnerRepoRE      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	curationEnvNameRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	curationSlugRE           = regexp.MustCompile(`[^a-z0-9._-]+`)
	curationHTTPStatusCauses = map[int]string{401: "auth_required", 403: "auth_required", 404: "not_found", 429: "rate_limited"}
	knownResolveHosts        = map[string]string{"huggingface.co": "huggingface", "hf-mirror.com": "huggingface", "modelscope.cn": "modelscope"}
)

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
func (e *CurationPreparationError) PreparationCode() int               { return cmp.Or(e.Code, 2) }

type PreparationErrorDetailer interface {
	error
	PreparationReason() string
	PreparationCode() int
	PreparationDetails() map[string]any
}

func newCurationPrepError(reason string, details map[string]any) *CurationPreparationError {
	return &CurationPreparationError{Reason: reason, Code: 2, Details: details}
}
func curationResolveErr(stage, cause string) *CurationPreparationError {
	return newCurationPrepError("model_resolve_failed", map[string]any{"failure_stage": stage, "failure_cause": cause})
}
func catalogAddErr(reason string) error {
	return &evidence.ContractError{Field: "catalog_add", Reason: reason}
}

type ModelResolveRequest struct {
	URL, Kind, TokenEnv, ProxyOrigin, HFEndpoint, ModelScopeEndpoint string
	Timeout                                                          time.Duration
	HTTPClient                                                       *http.Client
}
type ModelURLResolver func(ctx context.Context, req ModelResolveRequest) (map[string]any, error)
type MirrorProbeOptions struct {
	Timeout                         time.Duration
	ProxyOrigin, ModelScopeEndpoint string
	HTTPClient                      *http.Client
	Resolver                        ModelURLResolver
}
type CatalogAddOptions struct {
	ArtifactID, Title, Engine, Quantization, SummaryEN, SummaryZH string
	TokenEnv, ProxyOrigin, MirrorSourceURL                        string
	NoMirrorProbe                                                 bool
	Timeout                                                       time.Duration
	HFEndpoint, ModelScopeEndpoint                                string
	HTTPClient                                                    *http.Client
	Resolver                                                      ModelURLResolver
}
type PreferredSource struct {
	Platform    string `json:"platform"`
	PinnedURL   string `json:"pinned_url"`
	DownloadURL string `json:"download_url"`
}
type CatalogAddResult struct {
	Status          string          `json:"status"`
	FamilyID        string          `json:"family_id"`
	ArtifactID      string          `json:"artifact_id"`
	Resolved        map[string]any  `json:"resolved"`
	MirrorResolved  map[string]any  `json:"mirror_resolved"`
	MirrorProbe     map[string]any  `json:"mirror_probe"`
	PreferredSource PreferredSource `json:"preferred_source"`
}
type parsedResolvableURL struct{ Platform, Repository, Ref, Path, Kind string }

func (p parsedResolvableURL) host() string {
	if p.Platform == "huggingface" {
		return "huggingface.co"
	}
	return "modelscope.cn"
}
func isCleanASCIIURL(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < 33 || r >= 127 })
}
func hasAnyPrefix(s string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}
func quoteCurationURLPath(s string) string {
	parts := strings.Split(s, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/")
}
func quotedSubpath(p string) string {
	if p == "" {
		return ""
	}
	return "/" + quoteCurationURLPath(p)
}
func classifyCurationHTTPStatus(code int) string {
	return cmp.Or(curationHTTPStatusCauses[code], "upstream_http_error")
}
func isCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
}

func parseStrictHostURL(raw string, allowHTTP bool) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || strings.Contains(u.Host, "@") || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return nil, false
	}
	scheme := strings.ToLower(u.Scheme)
	return u, scheme == "https" || (allowHTTP && scheme == "http")
}
func normalizeEndpoint(raw, fallback string, allowHTTP bool) string {
	if cleaned := strings.TrimRight(strings.TrimSpace(raw), "/"); isCleanASCIIURL(cleaned) {
		if u, ok := parseStrictHostURL(cleaned, allowHTTP); ok {
			return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
		}
	}
	return fallback
}
func effectiveCurationHFEndpoint(override string) string {
	if strings.TrimSpace(override) != "" {
		return normalizeEndpoint(override, curationDefaultHFBase, true)
	}
	return normalizeEndpoint(os.Getenv("HF_ENDPOINT"), curationDefaultHFBase, false)
}
func isCurationHFMirrorEndpoint(hfBase string) bool {
	u, err := url.Parse(strings.TrimSpace(hfBase))
	if err != nil {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	return h != "" && h != "huggingface.co" && !strings.HasSuffix(h, ".huggingface.co") && h != "hf.co" && !strings.HasSuffix(h, ".hf.co")
}

func validateCurationProxyOrigin(raw string) (*url.URL, error) {
	bad := func() (*url.URL, error) {
		return nil, newCurationPrepError("invalid_proxy_origin", map[string]any{"failure_stage": "proxy", "failure_cause": "invalid_proxy_origin"})
	}
	u, ok := parseStrictHostURL(raw, true)
	if !isCleanASCIIURL(raw) || strings.ContainsAny(raw, "?#") || !ok || strings.HasSuffix(u.Host, ":") || (u.Path != "" && u.Path != "/") {
		return bad()
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if ps := u.Port(); ps != "" {
		p, err := strconv.Atoi(ps)
		if err != nil || p < 1 || p > 65535 {
			return bad()
		}
		host += ":" + strconv.Itoa(p)
	}
	return url.Parse(strings.ToLower(u.Scheme) + "://" + host)
}

func parseCurationResolvableURL(rawURL, kind, hfOverride string) (parsedResolvableURL, error) {
	kind = cmp.Or(kind, "auto")
	bad := func() (parsedResolvableURL, error) {
		return parsedResolvableURL{}, newCurationPrepError("invalid_model_source", nil)
	}
	u, err := url.Parse(rawURL)
	if err != nil || !slices.Contains([]string{"auto", "gguf", "ninfer", "directory"}, kind) ||
		!isCleanASCIIURL(rawURL) || strings.Contains(rawURL, "#") || u.Scheme != "https" || u.User != nil || strings.Contains(u.Host, "@") {
		return bad()
	}
	host := strings.ToLower(u.Host)
	platform := knownResolveHosts[host]
	if platform == "" {
		if hfU, err := url.Parse(effectiveCurationHFEndpoint(hfOverride)); err == nil && hfU.Host != "" && strings.EqualFold(hfU.Host, host) {
			platform = "huggingface"
		}
	}
	_, rest, _ := strings.Cut(rawURL, "://")
	rest, _, _ = strings.Cut(rest, "?")
	_, rawPath, hasSlash := strings.Cut(rest, "/")
	rawParts := strings.Split(rawPath, "/")
	if platform == "" || (strings.Contains(rawURL, "?") && u.RawQuery != "download=true" && u.RawQuery != "download=1") || !hasSlash || len(rawParts) < 2 {
		return bad()
	}
	decoded := make([]string, len(rawParts))
	for i, rawPart := range rawParts {
		part, err := url.PathUnescape(rawPart)
		if err != nil || part == "" || part == "." || part == ".." || part != strings.TrimSpace(part) ||
			strings.ContainsFunc(part, func(r rune) bool { return r < 32 || r >= 127 || r == '/' || r == '\\' || r == ':' }) {
			return bad()
		}
		decoded[i] = part
	}
	lastLower, segs, defRef, isMSModels := strings.ToLower(decoded[len(decoded)-1]), decoded, "main", false
	if host == "modelscope.cn" {
		defRef = "master"
		if len(decoded) >= 3 && decoded[0] == "models" {
			segs, isMSModels = decoded[1:], true
		}
	}
	isDir := kind == "directory" || (kind == "auto" &&
		!strings.HasSuffix(lastLower, ".gguf") && !strings.HasSuffix(lastLower, ".ninfer") &&
		(len(decoded) == 2 || slices.Contains(decoded[2:min(4, len(decoded))], "tree") ||
			(isMSModels && (len(segs) == 2 || (len(segs) == 3 && (segs[2] == "files" || segs[2] == "summary"))))))

	owner, repo, tail, targetKind := segs[0], segs[1], segs[2:], "directory"
	var ref string
	var sub []string
	var ok bool
	switch {
	case isDir && (len(tail) == 0 || (isMSModels && len(tail) == 1 && (tail[0] == "files" || tail[0] == "summary"))):
		ref, ok = defRef, true
	case isDir && len(tail) >= 2 && tail[0] == "tree":
		ref, sub, ok = tail[1], tail[2:], true
	case isDir && len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve"):
		ref, sub, ok = tail[1], tail[2:len(tail)-1], true
	case !isDir && len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve"):
		ref, sub, ok = tail[1], tail[2:], true
	case !isDir && isMSModels && len(tail) >= 4 && tail[0] == "file" && tail[1] == "view":
		ref, sub, ok = tail[2], tail[3:], true
	case !isDir && isMSModels && len(decoded) >= 5 && (decoded[2] == "blob" || decoded[2] == "resolve"):
		owner, repo, ref, sub, ok = decoded[0], decoded[1], decoded[3], decoded[4:], true
	}
	if !isDir {
		targetKind = "gguf"
		if kind == "ninfer" || (kind == "auto" && strings.HasSuffix(decoded[len(decoded)-1], ".ninfer")) {
			targetKind = "ninfer"
		}
	}
	relPath := strings.Join(sub, "/")
	if !ok || !curationOwnerRepoRE.MatchString(owner) || !curationOwnerRepoRE.MatchString(repo) ||
		!isCleanASCIIURL(ref) || strings.Contains(ref, "..") || strings.ContainsAny(ref, `/\:`) ||
		(targetKind != "directory" && (len(sub) == 0 || !strings.HasSuffix(relPath, "."+targetKind) || len(sub[len(sub)-1]) <= len(targetKind)+1)) {
		return bad()
	}
	return parsedResolvableURL{Platform: platform, Repository: owner + "/" + repo, Ref: ref, Path: relPath, Kind: targetKind}, nil
}

func classifyCurationNetErr(err error) string {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return "network_timeout"
	}
	var opErr *net.OpError
	if netErr != nil || errors.As(err, &opErr) {
		return "connection_error"
	}
	return "transfer_error"
}
func urlOriginTuple(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[scheme])
}
func curationTreeAPIURL(platform, repo, rev, subpath, hfBase, msBase string) string {
	if platform == "huggingface" {
		return fmt.Sprintf("%s/api/models/%s/tree/%s%s?recursive=true", hfBase, repo, rev, quotedSubpath(subpath))
	}
	return fmt.Sprintf("%s/api/v1/models/%s/repo/files?Revision=%s&Recursive=True", msBase, repo, url.QueryEscape(rev))
}
func msFilesFromPayload(doc map[string]any) ([]any, map[string]any) {
	payload := doc
	if nested := asMap(doc["Data"]); nested != nil {
		payload = nested
	}
	files, _ := payload["Files"].([]any)
	return files, payload
}

func buildResolveHTTPClient(req ModelResolveRequest, platform, authBase string) (*http.Client, error) {
	timeout := cmp.Or(req.Timeout, 30*time.Second)
	if timeout < 0 {
		return nil, newCurationPrepError("invalid_model_source", nil)
	}
	var proxyURL *url.URL
	if req.ProxyOrigin != "" {
		var err error
		if proxyURL, err = validateCurationProxyOrigin(req.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	allowedOrigin := ""
	if u, err := url.Parse(authBase); err == nil {
		allowedOrigin = urlOriginTuple(u)
	}
	var transport http.RoundTripper
	if req.HTTPClient != nil {
		transport = req.HTTPClient.Transport
	}
	if platform == "huggingface" && isCurationHFMirrorEndpoint(authBase) {
		if req.HTTPClient == nil {
			transport = transportWithProxy(nil, nil)
		}
	} else if proxyURL != nil {
		transport = transportWithProxy(transport, proxyURL)
	}
	return &http.Client{
		Transport: transport, Timeout: timeout,
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if len(via) >= 20 {
				return errors.New("stopped after 20 redirects")
			}
			if allowedOrigin == "" || urlOriginTuple(nextReq.URL) != allowedOrigin {
				nextReq.Header.Del("Authorization")
			}
			return nil
		},
	}, nil
}

func doCurationRequest(ctx context.Context, client *http.Client, method, rawURL string, hdrs http.Header, stage string) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		return nil, curationResolveErr(stage, classifyCurationNetErr(err))
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, curationResolveErr(stage, "transfer_error")
	}
	httpReq.Header = hdrs.Clone()
	resp, err := client.Do(httpReq)
	if err != nil {
		if isCanceled(ctx, err) {
			return nil, context.Canceled
		}
		return nil, curationResolveErr(stage, classifyCurationNetErr(err))
	}
	return resp, nil
}

func fetchCurationJSON(ctx context.Context, client *http.Client, rawURL string, hdrs http.Header, stage string, strict bool) (any, http.Header, error) {
	resp, err := doCurationRequest(ctx, client, http.MethodGet, rawURL, hdrs, stage)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 || (strict && resp.StatusCode != http.StatusOK) {
		return nil, resp.Header, curationResolveErr(stage, classifyCurationHTTPStatus(resp.StatusCode))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.Header, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCurationJSONBodyBytes+1))
	if err != nil && isCanceled(ctx, err) {
		return nil, resp.Header, context.Canceled
	}
	var val any
	if err == nil && len(raw) <= maxCurationJSONBodyBytes {
		val, err = decodeJSONUseNumber(raw)
	} else if err == nil {
		err = errors.New("response too large")
	}
	if err != nil && strict {
		return nil, resp.Header, curationResolveErr(stage, "upstream_http_error")
	}
	return val, resp.Header, nil
}

func resolveUnpinnedRevision(ctx context.Context, client *http.Client, p parsedResolvableURL, hdrs http.Header, hfBase, msBase string) (string, error) {
	fail := func(cause string) (string, error) { return "", curationResolveErr("resolve", cause) }
	reqURL := curationTreeAPIURL("modelscope", p.Repository, p.Ref, "", hfBase, msBase)
	if p.Platform == "huggingface" {
		reqURL = fmt.Sprintf("%s/api/models/%s/revision/%s", hfBase, p.Repository, url.PathEscape(p.Ref))
	}
	val, _, err := fetchCurationJSON(ctx, client, reqURL, hdrs, "resolve", true)
	if err != nil {
		return "", err
	}
	obj := asMap(val)
	if obj == nil {
		return fail("upstream_http_error")
	}
	if p.Platform == "huggingface" {
		if sha := asString(obj["sha"]); curationRevRE.MatchString(sha) {
			return strings.ToLower(sha), nil
		}
		return fail("upstream_http_error")
	}
	if code := optInt64(obj["Code"]); obj["Success"] == false || (code != nil && *code != 200) {
		if derefInt64(code) == 404 {
			return fail("not_found")
		}
		return fail("upstream_http_error")
	}
	files, payload := msFilesFromPayload(obj)
	if files != nil {
		isDir, prefix, found := p.Kind == "directory", "", false
		if isDir && p.Path != "" {
			prefix = p.Path + "/"
		}
		for _, item := range mapSlice(files) {
			if ip := asString(item["Path"]); (!isDir && ip != p.Path) || (isDir && prefix != "" && !strings.HasPrefix(ip, prefix)) {
				continue
			}
			found = true
			if rev := asString(item["Revision"]); curationRevRE.MatchString(rev) {
				return strings.ToLower(rev), nil
			}
			if !isDir {
				break
			}
		}
		if !found && (!isDir || prefix != "") {
			return fail("not_found")
		}
	}
	for _, cand := range []any{payload["Revision"], payload["sha"], asMap(payload["LatestCommitter"])["Id"]} {
		if s := asString(cand); curationRevRE.MatchString(s) {
			return strings.ToLower(s), nil
		}
	}
	return fail("upstream_http_error")
}

func isCurationModelAssetPath(relPath string) bool {
	name := strings.ToLower(path.Base(relPath))
	switch strings.ToLower(path.Ext(name)) {
	case ".safetensors", ".gguf", ".ninfer", ".pt", ".pth", ".npz", ".py", ".jinja", ".jinja2", ".tiktoken":
		return true
	}
	switch name {
	case "config.json", "generation_config.json", "special_tokens_map.json", "added_tokens.json",
		"preprocessor_config.json", "processor_config.json", "video_preprocessor_config.json",
		"audio_tokenizer_config.json", "quantize_config.json", "quantization_config.json":
		return true
	}
	return strings.HasSuffix(name, ".index.json") ||
		hasAnyPrefix(name, "tokenizer", "vocab", "merges", "spiece", "chat_template", "tiktoken") ||
		(strings.HasSuffix(name, ".bin") && hasAnyPrefix(name, "model", "pytorch_model", "weights"))
}

func probeCurationDirectorySummary(ctx context.Context, client *http.Client, p parsedResolvableURL, rev string, hdrs http.Header, hfBase, msBase string) (any, any, error) {
	val, hdr, err := fetchCurationJSON(ctx, client, curationTreeAPIURL(p.Platform, p.Repository, rev, p.Path, hfBase, msBase), hdrs, "probe", false)
	if err != nil || val == nil {
		return nil, nil, err
	}
	var rawItems []map[string]any
	isHF, pathKey, prefix := p.Platform == "huggingface", "Path", ""
	if isHF {
		rawItems, pathKey = mapSlice(val), "path"
	} else if obj := asMap(val); obj != nil {
		files, _ := msFilesFromPayload(obj)
		rawItems = mapSlice(files)
	}
	if p.Path != "" {
		prefix = p.Path + "/"
	}
	var total int64
	assets, complete := map[string]int64{}, true
	for _, item := range rawItems {
		rawPath := asString(item[pathKey])
		if rawPath == "" || (prefix != "" && !strings.HasPrefix(rawPath, prefix)) ||
			(isHF && asString(item["type"]) != "file") || (!isHF && !slices.Contains([]string{"", "blob", "file"}, asString(item["Type"]))) {
			continue
		}
		rawSz := item["Size"]
		if isHF {
			rawSz = cmp.Or(item["size"], asMap(item["lfs"])["size"])
		}
		sz, ok := validBytes(rawSz)
		if ok {
			total += sz
		}
		if rel := strings.TrimPrefix(rawPath, prefix); isCurationModelAssetPath(rel) {
			if ok {
				assets[rel] = sz
			} else {
				complete = false
			}
		}
	}
	var totalOut, assetsOut any
	if total > 0 {
		totalOut = total
	}
	if link := strings.ToLower(hdr.Get("Link")); complete && len(assets) > 0 && !strings.Contains(link, `rel="next"`) && !strings.Contains(link, `rel='next'`) && !strings.Contains(link, `rel=next`) {
		assetsOut = assets
	}
	return totalOut, assetsOut, nil
}

func ResolveModelURL(ctx context.Context, req ModelResolveRequest) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p, err := parseCurationResolvableURL(req.URL, req.Kind, req.HFEndpoint)
	if err != nil {
		return nil, err
	}
	token := ""
	if req.TokenEnv != "" {
		if !curationEnvNameRE.MatchString(req.TokenEnv) {
			return nil, newCurationPrepError("invalid_model_source", nil)
		}
		if token = os.Getenv(req.TokenEnv); !isCleanASCIIURL(token) {
			return nil, curationResolveErr("token", "token_env_missing")
		}
	}
	hfBase, msBase := effectiveCurationHFEndpoint(req.HFEndpoint), normalizeEndpoint(req.ModelScopeEndpoint, "https://modelscope.cn", true)
	authBase := msBase
	if p.Platform == "huggingface" {
		authBase = hfBase
	}
	client, err := buildResolveHTTPClient(req, p.Platform, authBase)
	if err != nil {
		return nil, err
	}
	if req.HTTPClient == nil && client.Transport != nil {
		defer client.CloseIdleConnections()
	}
	apiHdrs, headHdrs := http.Header{"Accept": {"application/json"}}, http.Header{"Accept-Encoding": {"identity"}}
	if token != "" {
		apiHdrs.Set("Authorization", "Bearer "+token)
		headHdrs.Set("Authorization", "Bearer "+token)
	}
	alreadyPinned, rev := curationRevRE.MatchString(p.Ref), strings.ToLower(p.Ref)
	if !alreadyPinned {
		if rev, err = resolveUnpinnedRevision(ctx, client, p, apiHdrs, hfBase, msBase); err != nil {
			return nil, err
		}
	}
	out := map[string]any{
		"definition": "model-resolve.v1", "platform": p.Platform, "repository": p.Repository,
		"revision": rev, "path": p.Path, "already_pinned": alreadyPinned, "model_requests_sent": 0,
	}
	if p.Kind == "directory" {
		pinnedURL := fmt.Sprintf("https://%s/%s/tree/%s%s", p.host(), p.Repository, rev, quotedSubpath(p.Path))
		totalBytes, dirAssets, err := probeCurationDirectorySummary(ctx, client, p, rev, apiHdrs, hfBase, msBase)
		if err != nil {
			return nil, err
		}
		out["kind"], out["pinned_url"], out["download_url"] = "directory", pinnedURL, pinnedURL
		out["filename"], out["bytes"], out["directory_assets"] = path.Base(cmp.Or(p.Path, p.Repository)), totalBytes, dirAssets
		return out, nil
	}
	quoted := quoteCurationURLPath(p.Path)
	downloadURL, probeURL := fmt.Sprintf("%s/%s/resolve/%s/%s", hfBase, p.Repository, rev, quoted), ""
	if p.Platform == "huggingface" {
		probeURL = downloadURL
	} else {
		q := fmt.Sprintf("/api/v1/models/%s/repo?Revision=%s&FilePath=%s", p.Repository, url.QueryEscape(rev), url.QueryEscape(p.Path))
		downloadURL, probeURL = "https://modelscope.cn"+q, msBase+q
	}
	resp, err := doCurationRequest(ctx, client, http.MethodHead, probeURL, headHdrs, "probe")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var sizeBytes any
	if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotImplemented {
		if resp.StatusCode >= 400 {
			return nil, curationResolveErr("probe", classifyCurationHTTPStatus(resp.StatusCode))
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Content-Length")), 10, 64); err == nil && n > 0 {
			sizeBytes = n
		}
	}
	out["pinned_url"] = fmt.Sprintf("https://%s/%s/blob/%s/%s", p.host(), p.Repository, rev, quoted)
	out["download_url"], out["filename"], out["bytes"] = downloadURL, path.Base(p.Path), sizeBytes
	return out, nil
}

func resolveWith(ctx context.Context, resolver ModelURLResolver, req ModelResolveRequest) (map[string]any, error) {
	if resolver == nil {
		resolver = ResolveModelURL
	}
	return resolver(ctx, req)
}
func ResolvedKind(resolved map[string]any) string {
	if k := strings.ToLower(strings.TrimSpace(asString(resolved["kind"]))); k == "directory" || k == "gguf" || k == "ninfer" {
		return k
	}
	if p := strings.ToLower(asString(resolved["path"])); strings.HasSuffix(p, ".ninfer") {
		return "ninfer"
	} else if strings.HasSuffix(p, ".gguf") {
		return "gguf"
	}
	return "directory"
}
func MirrorSizesCompatible(kind string, primaryBytes, mirrorBytes *int64) bool {
	if primaryBytes == nil || mirrorBytes == nil || *primaryBytes <= 0 || *mirrorBytes <= 0 {
		return false
	}
	if kind == "directory" {
		tol, diff := max(int64(1<<20), int64(float64(*primaryBytes)*0.001)), *mirrorBytes-*primaryBytes
		return diff >= -tol && diff <= tol
	}
	return *mirrorBytes == *primaryBytes
}
func BuildModelScopeMirrorURL(resolved map[string]any) string {
	repo := strings.Trim(asString(resolved["repository"]), "/")
	if asString(resolved["platform"]) != "huggingface" || repo == "" || !strings.Contains(repo, "/") {
		return ""
	}
	relPath, base := strings.Trim(asString(resolved["path"]), "/"), "https://modelscope.cn/models/"+repo
	if ResolvedKind(resolved) == "directory" {
		if relPath != "" {
			return base + "/tree/master/" + quoteCurationURLPath(relPath)
		}
		return base
	}
	if relPath == "" {
		return ""
	}
	return base + "/resolve/master/" + quoteCurationURLPath(relPath)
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
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func VerifyMirrorEquivalence(resolved, mirror map[string]any, checkedURL string) map[string]any {
	fail := func(status string) map[string]any { return map[string]any{"status": status, "checked_url": checkedURL} }
	kind := ResolvedKind(resolved)
	if ResolvedKind(mirror) != kind {
		return fail("kind_mismatch")
	}
	_, hasP := resolved["directory_assets"]
	_, hasM := mirror["directory_assets"]
	if kind == "directory" && (hasP || hasM) {
		pa, ma := parseDirectoryAssetSizeMap(resolved["directory_assets"]), parseDirectoryAssetSizeMap(mirror["directory_assets"])
		if pa == nil || ma == nil {
			return fail("assets_unverified")
		}
		var hasCfg, hasTok, hasW bool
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
			slices.Sort(mismatched)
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

func ProbeModelScopeMirror(ctx context.Context, resolved map[string]any, opts MirrorProbeOptions) (map[string]any, map[string]any, error) {
	if asString(resolved["platform"]) != "huggingface" {
		return nil, map[string]any{"status": "skipped", "reason": "primary_not_huggingface"}, nil
	}
	candURL := BuildModelScopeMirrorURL(resolved)
	if candURL == "" {
		return nil, map[string]any{"status": "skipped", "reason": "unmappable_source"}, nil
	}
	mirror, err := resolveWith(ctx, opts.Resolver, ModelResolveRequest{
		URL: candURL, Kind: ResolvedKind(resolved), Timeout: opts.Timeout,
		ProxyOrigin: opts.ProxyOrigin, ModelScopeEndpoint: opts.ModelScopeEndpoint, HTTPClient: opts.HTTPClient,
	})
	if err != nil {
		if ctx != nil && isCanceled(ctx, err) {
			return nil, nil, err
		}
		var det PreparationErrorDetailer
		if errors.As(err, &det) {
			details, status := det.PreparationDetails(), "probe_failed"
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
			return nil, catalogAddErr("mirror source must use the complementary platform (hf vs modelscope)")
		}
		sources[mKey] = mObj
	}
	var sizeBytes int64
	if b := optInt64(resolved["bytes"]); b != nil && *b > 0 {
		sizeBytes = *b
	} else if mb := optInt64(mirrorResolved["bytes"]); mb != nil && *mb > 0 {
		sizeBytes = *mb
	}
	rawEngine := cmp.Or(opts.Engine, "llama-cpp")
	canonEngine := engine.CanonicalID(rawEngine)
	hw, _ := engine.HardwareOf(canonEngine)
	isAppleOnly := hw.AppleSiliconOnly || (hw.SupportsAppleMetalVenv && engine.NormalizeID(rawEngine) != canonEngine)
	engName := rawEngine
	if hw.SupportsAppleMetalVenv && engine.NormalizeID(rawEngine) != canonEngine {
		engName = canonEngine
	}
	estMem, platform := 4*GiB, "any"
	if sizeBytes > 0 {
		estMem = EstimateMemoryBytes(sizeBytes)
	}
	profile := map[string]any{
		"engine": engName, "min_ram_bytes": max(estMem, 2*GiB), "min_disk_bytes": DefaultMinDiskBytes(sizeBytes),
		"estimated_mem_bytes": estMem, "recommended_context": defaultRecommendedContext, "quality_rank": 50,
	}
	if isAppleOnly {
		profile["platforms"], platform = map[string][]string{"Darwin": {"metal"}}, "darwin/arm64"
	}
	disp, aid := cmp.Or(opts.Title, modelID), opts.ArtifactID
	if aid == "" {
		aid = fmt.Sprintf("model-%s-%s", curationSlugRE.ReplaceAllString(strings.ToLower(modelID), "-"),
			curationSlugRE.ReplaceAllString(strings.ToLower(cmp.Or(opts.Quantization, opts.Engine, "llama-cpp")), "-"))
	}
	publisher, _, hasSlash := strings.Cut(cmp.Or(asString(asMap(sources["hf"])["repo"]), pRepo), "/")
	if !hasSlash {
		publisher = "community"
	}
	return map[string]any{
		"id": aid, "title": map[string]string{"en": disp, "zh-Hans": disp},
		"summary": map[string]string{
			"en":      cmp.Or(opts.SummaryEN, fmt.Sprintf("%s (L1 listed, pending benchmark verification).", disp)),
			"zh-Hans": cmp.Or(opts.SummaryZH, fmt.Sprintf("%s（L1 新收录，待批量测评验证）。", disp)),
		},
		"format": ResolvedKind(resolved), "quantization": cmp.Or(opts.Quantization, "default"),
		"publisher": publisher, "platform": platform, "download_bytes": sizeBytes,
		"sources": sources, "profiles": []any{profile},
	}, nil
}

func AddCatalogEntry(ctx context.Context, sourceURL, modelID, modelsDir string, opts CatalogAddOptions) (CatalogAddResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CatalogAddResult{}, err
	}
	if sourceURL == "" || modelID == "" {
		return CatalogAddResult{}, catalogAddErr("add requires --source and --model")
	}
	targetDir, err := resolveModelsDir(modelsDir)
	if err != nil {
		return CatalogAddResult{}, err
	}
	resolveURL := func(u, tokenEnv string) (map[string]any, error) {
		return resolveWith(ctx, opts.Resolver, ModelResolveRequest{
			URL: u, Kind: "auto", TokenEnv: tokenEnv, Timeout: opts.Timeout, ProxyOrigin: opts.ProxyOrigin,
			HFEndpoint: opts.HFEndpoint, ModelScopeEndpoint: opts.ModelScopeEndpoint, HTTPClient: opts.HTTPClient,
		})
	}
	resolved, err := resolveURL(sourceURL, opts.TokenEnv)
	if err != nil {
		return CatalogAddResult{}, err
	}
	var mirrorResolved, mirrorProbe map[string]any
	switch {
	case opts.MirrorSourceURL != "":
		if mirrorResolved, err = resolveURL(opts.MirrorSourceURL, ""); err != nil {
			return CatalogAddResult{}, err
		}
		if asString(mirrorResolved["platform"]) == asString(resolved["platform"]) {
			return CatalogAddResult{}, catalogAddErr("mirror source must use the complementary platform (hf vs modelscope)")
		}
		if mismatch := VerifyMirrorEquivalence(resolved, mirrorResolved, opts.MirrorSourceURL); mismatch != nil {
			detailJSON, _ := json.Marshal(mismatch)
			return CatalogAddResult{}, catalogAddErr(fmt.Sprintf("mirror verification failed (%s): %s", asString(mismatch["status"]), detailJSON))
		}
		mirrorProbe = map[string]any{"status": "explicit", "checked_url": opts.MirrorSourceURL, "pinned_url": mirrorResolved["pinned_url"]}
	case opts.NoMirrorProbe:
		mirrorProbe = map[string]any{"status": "disabled"}
	default:
		if mirrorResolved, mirrorProbe, err = ProbeModelScopeMirror(ctx, resolved, MirrorProbeOptions{
			Timeout: opts.Timeout, ProxyOrigin: opts.ProxyOrigin, ModelScopeEndpoint: opts.ModelScopeEndpoint, HTTPClient: opts.HTTPClient, Resolver: opts.Resolver,
		}); err != nil {
			return CatalogAddResult{}, err
		}
	}

	catPath := filepath.Join(targetDir, "catalog.json")
	doc, err := readJSONObject(catPath)
	if err != nil {
		return CatalogAddResult{}, fmt.Errorf("parse %s: %w", catPath, err)
	}
	newArtifact, err := BuildNewCatalogArtifact(resolved, modelID, opts, mirrorResolved)
	if err != nil {
		return CatalogAddResult{}, err
	}
	aid := asString(newArtifact["id"])
	if catalogHasArtifact(doc, aid) {
		return CatalogAddResult{}, catalogAddErr("artifact already exists in catalog: " + aid)
	}
	models, _ := doc["models"].([]any)
	if idx := slices.IndexFunc(models, func(r any) bool { return asString(asMap(r)["id"]) == modelID }); idx >= 0 {
		if fam := asMap(models[idx]); fam != nil {
			if arts, ok := fam["artifacts"].([]any); ok {
				fam["artifacts"] = append(arts, newArtifact)
			}
		}
	} else {
		disp := cmp.Or(opts.Title, modelID)
		models = append(models, map[string]any{
			"id": modelID, "title": disp, "publisher": newArtifact["publisher"], "architecture": disp,
			"params": cmp.Or(opts.Quantization, "custom"), "max_context": 32768,
			"intents": []string{"balanced"}, "capabilities": []string{}, "featured_rank": 50,
			"status": "active", "summary": newArtifact["summary"], "artifacts": []any{newArtifact},
		})
	}
	doc["models"] = models
	if err := writeJSONAtomic(catPath, doc); err != nil {
		return CatalogAddResult{}, err
	}
	preferred := resolved
	if asString(resolved["platform"]) != "modelscope" && asString(mirrorResolved["platform"]) == "modelscope" {
		preferred = mirrorResolved
	}
	return CatalogAddResult{
		Status: "added", FamilyID: modelID, ArtifactID: aid, Resolved: resolved, MirrorResolved: mirrorResolved, MirrorProbe: mirrorProbe,
		PreferredSource: PreferredSource{Platform: asString(preferred["platform"]), PinnedURL: asString(preferred["pinned_url"]), DownloadURL: asString(preferred["download_url"])},
	}, nil
}

type PendingCatalogItem struct {
	FamilyID      string `json:"family_id"`
	FamilyTitle   string `json:"family_title"`
	ArtifactID    string `json:"artifact_id"`
	Format        string `json:"format"`
	Quantization  string `json:"quantization"`
	Engine        string `json:"engine"`
	DownloadBytes int64  `json:"download_bytes"`
	QualityRank   int    `json:"quality_rank"`
	URL           string `json:"url"`
	MirrorURL     string `json:"mirror_url"`
	SHA256        string `json:"sha256"`
}
type PendingReport struct {
	Suite   string               `json:"suite"`
	Count   int                  `json:"count"`
	Pending []PendingCatalogItem `json:"pending"`
}
type MatrixPlanOptions struct {
	Suite, SmokeSuite, ReasoningMode, RunID, ExpectedVersion string
	SmokeMinPassRate                                         *float64
	DiskBudgetBytes                                          *int64
	MaxModels                                                int
	Now                                                      func() time.Time
}
type MatrixPlanSmoke struct {
	Suite       string  `json:"suite"`
	MinPassRate float64 `json:"min_pass_rate"`
}
type MatrixPlanEngine struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Family string `json:"family"`
}
type MatrixPlanModel struct {
	Name string `json:"name"`
	Path string `json:"path"`
}
type MatrixPlanGroup struct {
	ID           string             `json:"id"`
	Engines      []MatrixPlanEngine `json:"engines"`
	Models       []MatrixPlanModel  `json:"models"`
	ContextSizes []int64            `json:"context_sizes"`
}
type MatrixPlan struct {
	SchemaVersion   int               `json:"schema_version"`
	RunID           string            `json:"run_id"`
	Node            string            `json:"node"`
	ExpectedVersion string            `json:"expected_version"`
	Suite           string            `json:"suite"`
	ReasoningMode   string            `json:"reasoning_mode"`
	Smoke           MatrixPlanSmoke   `json:"smoke"`
	Groups          []MatrixPlanGroup `json:"groups"`
}
type AcquireItem struct {
	ArtifactID    string `json:"artifact_id"`
	Format        string `json:"format"`
	DownloadBytes int64  `json:"download_bytes"`
	URL           string `json:"url"`
	MirrorURL     string `json:"mirror_url"`
	SHA256        string `json:"sha256"`
}
type SkippedArtifact struct {
	ArtifactID string `json:"artifact_id"`
	Reason     string `json:"reason"`
}
type MatrixPlanBundle struct {
	MatrixPlan           MatrixPlan        `json:"matrix_plan"`
	AcquireList          []AcquireItem     `json:"acquire_list"`
	PlannedDownloadBytes int64             `json:"planned_download_bytes"`
	Skipped              []SkippedArtifact `json:"skipped"`
	Hardware             HardwareProfile   `json:"hardware"`
	WrittenPlanPath      string            `json:"written_plan_path,omitempty"`
}
type PlanMatrixCommandOptions struct {
	ModelsDir, HardwareJSON, AssetsJSON, Node, Suite, ReasoningMode, ExpectedVersion, OutPath string
	Now                                                                                       func() time.Time
}

func forEachPendingArtifact(cat *RawCatalog, evMap map[string][]RawEvidence, suite, mode string, fn func(RawModel, RawArtifact, RawProfile) bool) {
	if cat == nil {
		return
	}
	for _, fam := range cat.Models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		for _, art := range fam.Artifacts {
			if slices.ContainsFunc(evMap[art.ID], func(ev RawEvidence) bool {
				return ev.Suite == suite && ev.ReasoningMode == mode && IsValidEvidenceEntry(ev)
			}) {
				continue
			}
			var profile RawProfile
			if len(art.Profiles) > 0 {
				profile = art.Profiles[0]
			}
			if !fn(fam, art, profile) {
				return
			}
		}
	}
}

func ListPending(modelsDir, platform, suite string) (PendingReport, error) {
	cat, evMap, err := loadCatalogSource(modelsDir)
	if err != nil {
		return PendingReport{}, err
	}
	return ListPendingFromCatalog(cat, evMap, platform, suite), nil
}
func PlanPendingMatrix(cat *RawCatalog, evMap map[string][]RawEvidence, hardware map[string]any, nodeName string, assetsScan map[string]any, opts MatrixPlanOptions) MatrixPlanBundle {
	return PlanPendingMatrixFromProfile(cat, evMap, ExtractHardwareProfileFromMap(hardware), nodeName, assetsScan, opts)
}
func WriteMatrixPlan(outPath string, plan MatrixPlan) error { return writeJSONAtomic(outPath, plan) }
func baseNameCrossOS(raw string) string {
	if norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/"); norm != "" {
		return strings.ToLower(path.Base(norm))
	}
	return ""
}
func matchScannedEngine(engineFamily string, assetsScan map[string]any) MatrixPlanEngine {
	for _, eng := range mapSlice(assetsScan["engines"]) {
		if p := asString(eng["path"]); asString(eng["family"]) == engineFamily && p != "" {
			return MatrixPlanEngine{Name: cmp.Or(asString(eng["name"]), engineFamily), Path: p, Family: engineFamily}
		}
	}
	return MatrixPlanEngine{Name: engineFamily, Path: "<install:" + engineFamily + ">", Family: engineFamily}
}

func ListPendingFromCatalog(cat *RawCatalog, evidence map[string][]RawEvidence, platform, suite string) PendingReport {
	targetSuite, targetPlatform := cmp.Or(strings.TrimSpace(suite), defaultPlanSuite), strings.TrimSpace(platform)
	items := []PendingCatalogItem{}
	forEachPendingArtifact(cat, evidence, targetSuite, RecommendationReasoningMode, func(fam RawModel, art RawArtifact, profile RawProfile) bool {
		if targetPlatform != "" {
			plats := profile.Platforms
			if len(plats) == 0 {
				plats = inferDefaultPlatforms(art.Platform)
			}
			if len(plats) > 0 && plats[targetPlatform] == nil {
				return true
			}
		}
		urlStr, _, mirrorURL, _ := ArtifactURLs(art)
		items = append(items, PendingCatalogItem{
			FamilyID: fam.ID, FamilyTitle: fam.Title, ArtifactID: art.ID, Format: art.Format, Quantization: art.Quantization,
			Engine: cmp.Or(profile.Engine, "llama-cpp"), DownloadBytes: art.DownloadBytes, QualityRank: profile.QualityRank,
			URL: urlStr, MirrorURL: mirrorURL, SHA256: art.SHA256,
		})
		return true
	})
	slices.SortStableFunc(items, func(a, b PendingCatalogItem) int { return cmp.Compare(b.QualityRank, a.QualityRank) })
	return PendingReport{Suite: targetSuite, Count: len(items), Pending: items}
}

func PlanPendingMatrixFromProfile(cat *RawCatalog, evMap map[string][]RawEvidence, hw HardwareProfile, nodeName string, assetsScan map[string]any, opts MatrixPlanOptions) MatrixPlanBundle {
	maxModels, smokeMin := opts.MaxModels, 0.6
	if maxModels <= 0 {
		maxModels = 8
	}
	if opts.SmokeMinPassRate != nil {
		smokeMin = *opts.SmokeMinPassRate
	}
	var budget *int64
	if opts.DiskBudgetBytes != nil {
		b := max(int64(0), *opts.DiskBudgetBytes)
		budget = &b
	} else if hw.DiskFreeBytes != nil {
		b := max(int64(0), *hw.DiskFreeBytes-10*GiB)
		budget = &b
	}
	plan := MatrixPlan{
		SchemaVersion: 3, RunID: cmp.Or(opts.RunID, "catalog-pending-"+nowUTC(opts.Now).Format("20060102-1504")),
		Node: nodeName, ExpectedVersion: cmp.Or(opts.ExpectedVersion, embedded.ToolVersion()),
		Suite: cmp.Or(opts.Suite, defaultPlanSuite), ReasoningMode: cmp.Or(opts.ReasoningMode, RecommendationReasoningMode),
		Smoke: MatrixPlanSmoke{Suite: cmp.Or(opts.SmokeSuite, "zh-smoke"), MinPassRate: smokeMin}, Groups: []MatrixPlanGroup{},
	}
	acquireList, skipped := []AcquireItem{}, []SkippedArtifact{}
	var plannedBytes int64
	forEachPendingArtifact(cat, evMap, plan.Suite, plan.ReasoningMode, func(_ RawModel, art RawArtifact, profile RawProfile) bool {
		if len(plan.Groups) >= maxModels {
			return false
		}
		engineFamily := engine.CanonicalID(cmp.Or(profile.Engine, "llama-cpp"))
		if fit := EvaluateArtifactFit(art, profile, hw); fit.Level == FitIncompatible {
			skipped = append(skipped, SkippedArtifact{ArtifactID: art.ID, Reason: fit.ReasonCode})
			return true
		}
		localPath := matchScannedModel(art, assetsScan)
		if localPath == "" {
			if budget != nil && plannedBytes+art.DownloadBytes > *budget {
				skipped = append(skipped, SkippedArtifact{ArtifactID: art.ID, Reason: "disk_budget_exceeded"})
				return true
			}
			plannedBytes += art.DownloadBytes
			urlStr, _, mirrorURL, _ := ArtifactURLs(art)
			acquireList = append(acquireList, AcquireItem{
				ArtifactID: art.ID, Format: art.Format, DownloadBytes: art.DownloadBytes, URL: urlStr, MirrorURL: mirrorURL, SHA256: art.SHA256,
			})
			localPath = "<acquire:" + art.ID + ">"
		}
		gid, ctxSize := curationSlugRE.ReplaceAllString(strings.ToLower(art.ID), "-"), profile.EffectiveRecommendedContext()
		if ctxSize <= 0 {
			ctxSize = defaultRecommendedContext
		}
		plan.Groups = append(plan.Groups, MatrixPlanGroup{
			ID: gid[:min(len(gid), 64)], Engines: []MatrixPlanEngine{matchScannedEngine(engineFamily, assetsScan)},
			Models: []MatrixPlanModel{{Name: art.ID, Path: localPath}}, ContextSizes: []int64{ctxSize},
		})
		return true
	})
	return MatrixPlanBundle{MatrixPlan: plan, AcquireList: acquireList, PlannedDownloadBytes: plannedBytes, Skipped: skipped, Hardware: hw}
}

func matchScannedModel(art RawArtifact, assetsScan map[string]any) string {
	if assetsScan == nil {
		return ""
	}
	sha, wanted := strings.ToLower(art.SHA256), map[string]bool{}
	urlStr, _, mirrorURL, _ := ArtifactURLs(art)
	for _, s := range []*RawSource{art.Sources.HF, art.Sources.ModelScope} {
		if s != nil {
			wanted[baseNameCrossOS(s.Path)] = true
		}
	}
	if art.Sources.Polystrata != nil && art.Sources.Polystrata.GGUFSources != nil {
		wanted[baseNameCrossOS(art.Sources.Polystrata.GGUFSources.Filename)] = true
	}
	delete(wanted, "")
	for _, model := range mapSlice(assetsScan["models"]) {
		rawPath, srcURL := asString(model["path"]), asString(model["source_url"])
		if avail, ok := model["available"].(bool); (ok && !avail) || rawPath == "" {
			continue
		}
		if (sha != "" && strings.ToLower(asString(model["sha256"])) == sha) || (srcURL != "" && (srcURL == urlStr || srcURL == mirrorURL)) {
			return rawPath
		}
		if art.DownloadBytes > 0 && (wanted[baseNameCrossOS(rawPath)] || wanted[baseNameCrossOS(asString(model["name"]))]) {
			if sz := optInt64(model["size_bytes"]); sz != nil && *sz == art.DownloadBytes {
				return rawPath
			}
		}
	}
	return ""
}

func PlanPendingMatrixCommand(opts PlanMatrixCommandOptions) (MatrixPlanBundle, string, error) {
	cat, evMap, err := loadCatalogSource(opts.ModelsDir)
	if err != nil {
		return MatrixPlanBundle{}, "", err
	}
	var hw HardwareProfile
	var rawPlat string
	if opts.HardwareJSON != "" {
		hwDoc, err := readJSONObject(opts.HardwareJSON)
		if err != nil {
			if errors.Is(err, errNotJSONObject) {
				return MatrixPlanBundle{}, "", &evidence.ContractError{Field: "hardware_json", Reason: "expected a JSON object"}
			}
			return MatrixPlanBundle{}, "", err
		}
		rawPlat, hw = asString(unwrapHardwareDoc(hwDoc)["platform"]), ExtractHardwareProfileFromMap(hwDoc)
	} else {
		hw = DetectLocalHardware("")
		rawPlat = hw.Platform
	}
	var assetsScan map[string]any
	if opts.AssetsJSON != "" {
		doc, err := readJSONObject(opts.AssetsJSON)
		if err != nil {
			return MatrixPlanBundle{}, "", err
		}
		if assetsScan = asMap(doc["details"]); len(assetsScan) == 0 {
			assetsScan = doc
		}
	}
	bundle := PlanPendingMatrixFromProfile(cat, evMap, hw, cmp.Or(opts.Node, rawPlat, "local"), assetsScan, MatrixPlanOptions{
		Suite: opts.Suite, ReasoningMode: opts.ReasoningMode, ExpectedVersion: opts.ExpectedVersion, Now: opts.Now,
	})
	if len(bundle.MatrixPlan.Groups) == 0 {
		return bundle, "empty", nil
	}
	if opts.OutPath != "" {
		if err := WriteMatrixPlan(opts.OutPath, bundle.MatrixPlan); err != nil {
			return MatrixPlanBundle{}, "", err
		}
		bundle.WrittenPlanPath = opts.OutPath
	}
	return bundle, "planned", nil
}
