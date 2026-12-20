package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	curationResolveDef            = "model-resolve.v1"
	curationResolveFailed         = "model_resolve_failed"
	curationDefaultHFBase         = "https://huggingface.co"
	curationDefaultMSBase         = "https://modelscope.cn"
	defaultCurationResolveTimeout = 30 * time.Second
	maxCurationJSONBodyBytes      = 16 << 20
	maxCurationRedirects          = 20
)

var (
	curationRevRE          = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	curationOwnerRepoRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	curationEnvNameRE      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	curationDirConfigFiles = map[string]bool{
		"config.json": true, "generation_config.json": true, "special_tokens_map.json": true,
		"added_tokens.json": true, "preprocessor_config.json": true, "processor_config.json": true,
		"video_preprocessor_config.json": true, "audio_tokenizer_config.json": true,
		"quantize_config.json": true, "quantization_config.json": true,
	}
	curationAssetExts = map[string]bool{
		".safetensors": true, ".gguf": true, ".ninfer": true, ".pt": true, ".pth": true,
		".npz": true, ".py": true, ".jinja": true, ".jinja2": true, ".tiktoken": true,
	}
)

type parsedResolvableURL struct {
	Platform, Repository, Ref, Path, Kind string
}

func (p parsedResolvableURL) host() string {
	if p.Platform == "huggingface" {
		return "huggingface.co"
	}
	return "modelscope.cn"
}

func isCleanASCIIURL(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < 33 || s[i] >= 127 {
			return false
		}
	}
	return true
}

func quoteCurationURLPath(s string) string {
	parts := strings.Split(s, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/")
}

func normalizeEndpoint(raw, fallback string, allowHTTP bool) string {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), "/")
	if !isCleanASCIIURL(cleaned) {
		return fallback
	}
	u, err := url.Parse(cleaned)
	if err != nil || u.Host == "" || u.User != nil || strings.Contains(u.Host, "@") ||
		u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return fallback
	}
	if u.Scheme != "https" && !(allowHTTP && u.Scheme == "http") {
		return fallback
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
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
	return h != "" && h != "huggingface.co" && !strings.HasSuffix(h, ".huggingface.co") &&
		h != "hf.co" && !strings.HasSuffix(h, ".hf.co")
}

func validateCurationProxyOrigin(raw string) (*url.URL, error) {
	bad := func() error {
		return newCurationPrepError("invalid_proxy_origin", curationFailureDetails("proxy", "invalid_proxy_origin"))
	}
	if !isCleanASCIIURL(raw) || strings.ContainsAny(raw, "?#") {
		return nil, bad()
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, bad()
	}
	scheme, host := strings.ToLower(u.Scheme), u.Hostname()
	if (scheme != "http" && scheme != "https") || host == "" || u.User != nil || u.Host == "" ||
		strings.Contains(u.Host, "@") || strings.HasSuffix(u.Host, ":") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, bad()
	}
	portSuffix := ""
	if ps := u.Port(); ps != "" {
		p, err := strconv.Atoi(ps)
		if err != nil || p < 1 || p > 65535 {
			return nil, bad()
		}
		portSuffix = ":" + strconv.Itoa(p)
	}
	formatted := strings.ToLower(host)
	if strings.Contains(formatted, ":") {
		formatted = "[" + formatted + "]"
	}
	return url.Parse(scheme + "://" + formatted + portSuffix)
}

func parseCurationResolvableURL(rawURL, kind, hfOverride string) (parsedResolvableURL, error) {
	kind = firstNonEmpty(kind, "auto")
	bad := func() (parsedResolvableURL, error) {
		return parsedResolvableURL{}, newCurationPrepError("invalid_model_source", nil)
	}
	if !slices.Contains([]string{"auto", "gguf", "ninfer", "directory"}, kind) || !isCleanASCIIURL(rawURL) || strings.Contains(rawURL, "#") {
		return bad()
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.Contains(u.Host, "@") {
		return bad()
	}
	host := strings.ToLower(u.Host)
	platform := ""
	switch host {
	case "huggingface.co", "hf-mirror.com":
		platform = "huggingface"
	case "modelscope.cn":
		platform = "modelscope"
	default:
		if hfU, err := url.Parse(effectiveCurationHFEndpoint(hfOverride)); err == nil && hfU.Host != "" && host == strings.ToLower(hfU.Host) {
			platform = "huggingface"
		}
	}
	if platform == "" || (strings.Contains(rawURL, "?") && u.RawQuery != "download=true" && u.RawQuery != "download=1") {
		return bad()
	}
	_, rest, _ := strings.Cut(rawURL, "://")
	rest, _, _ = strings.Cut(rest, "?")
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return bad()
	}
	parts := strings.Split(rest[slash:], "/")
	if len(parts) < 3 || parts[0] != "" {
		return bad()
	}
	decoded := make([]string, 0, len(parts)-1)
	for _, rawPart := range parts[1:] {
		part, err := url.PathUnescape(rawPart)
		if err != nil || part == "" || part == "." || part == ".." || part != strings.TrimSpace(part) {
			return bad()
		}
		for i := range len(part) {
			if c := part[i]; c < 32 || c >= 127 || c == '/' || c == '\\' || c == ':' {
				return bad()
			}
		}
		decoded = append(decoded, part)
	}

	lastLower := strings.ToLower(decoded[len(decoded)-1])
	isDir := kind == "directory" || (kind == "auto" &&
		!strings.HasSuffix(lastLower, ".gguf") && !strings.HasSuffix(lastLower, ".ninfer") &&
		(len(decoded) == 2 || slices.Contains(decoded[2:min(4, len(decoded))], "tree") ||
			(host == "modelscope.cn" && decoded[0] == "models" && (len(decoded) == 3 || (len(decoded) == 4 && (decoded[3] == "files" || decoded[3] == "summary"))))))

	var owner, repo, ref, targetKind string
	var sub []string
	var ok bool
	if isDir {
		targetKind = "directory"
		var tail []string
		defRef, allowTabs := "main", false
		if host == "modelscope.cn" && len(decoded) >= 3 && decoded[0] == "models" {
			owner, repo, tail, defRef, allowTabs = decoded[1], decoded[2], decoded[3:], "master", true
		} else if len(decoded) >= 2 {
			owner, repo, tail = decoded[0], decoded[1], decoded[2:]
			if host == "modelscope.cn" {
				defRef = "master"
			}
		}
		if len(tail) == 0 || (allowTabs && len(tail) == 1 && (tail[0] == "files" || tail[0] == "summary")) {
			ref, ok = defRef, true
		} else if len(tail) >= 2 && tail[0] == "tree" {
			ref, sub, ok = tail[1], tail[2:], true
		} else if len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve") {
			ref, sub, ok = tail[1], tail[2:len(tail)-1], true
		}
	} else {
		if host == "modelscope.cn" && len(decoded) >= 6 && decoded[0] == "models" &&
			(decoded[3] == "blob" || decoded[3] == "resolve" || (len(decoded) >= 7 && decoded[3] == "file" && decoded[4] == "view")) {
			idx := 4
			if decoded[3] == "file" {
				idx = 5
			}
			owner, repo, ref, sub, ok = decoded[1], decoded[2], decoded[idx], decoded[idx+1:], true
		} else if len(decoded) >= 5 && (decoded[2] == "blob" || decoded[2] == "resolve") {
			owner, repo, ref, sub, ok = decoded[0], decoded[1], decoded[3], decoded[4:], true
		}
		targetKind = "gguf"
		if kind == "ninfer" || (kind == "auto" && strings.HasSuffix(decoded[len(decoded)-1], ".ninfer")) {
			targetKind = "ninfer"
		}
	}
	if !ok || !curationOwnerRepoRE.MatchString(owner) || !curationOwnerRepoRE.MatchString(repo) ||
		!isCleanASCIIURL(ref) || strings.Contains(ref, "..") || strings.ContainsAny(ref, `/\:`) {
		return bad()
	}
	relPath := strings.Join(sub, "/")
	if targetKind != "directory" {
		ext := "." + targetKind
		if len(sub) == 0 || !strings.HasSuffix(relPath, ext) || len(sub[len(sub)-1]) <= len(ext) {
			return bad()
		}
	}
	return parsedResolvableURL{Platform: platform, Repository: owner + "/" + repo, Ref: ref, Path: relPath, Kind: targetKind}, nil
}

func curationResolveErr(stage, cause string) *CurationPreparationError {
	return newCurationPrepError(curationResolveFailed, curationFailureDetails(stage, cause))
}

func classifyCurationHTTPStatus(code int) string {
	switch code {
	case 401, 403:
		return "auth_required"
	case 404:
		return "not_found"
	case 429:
		return "rate_limited"
	default:
		return "upstream_http_error"
	}
}

func classifyCurationNetErr(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "network_timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return "network_timeout"
		}
		return "connection_error"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return "connection_error"
	}
	return "transfer_error"
}

func urlOriginTuple(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme, port := strings.ToLower(u.Scheme), u.Port()
	if port == "" {
		if scheme == "http" {
			port = "80"
		} else if scheme == "https" {
			port = "443"
		}
	}
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

func buildResolveHTTPClient(req ModelResolveRequest, platform, authBase string) (*http.Client, error) {
	timeout := req.Timeout
	if timeout == 0 {
		timeout = defaultCurationResolveTimeout
	}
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
			tr := cloneHTTPTransport(nil)
			tr.Proxy = nil
			transport = tr
		}
	} else if proxyURL != nil {
		tr := cloneHTTPTransport(transport)
		tr.Proxy = http.ProxyURL(proxyURL)
		transport = tr
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(nextReq *http.Request, via []*http.Request) error {
			if len(via) >= maxCurationRedirects {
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
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil, context.Canceled
		}
		return nil, curationResolveErr(stage, classifyCurationNetErr(err))
	}
	return resp, nil
}

func readCurationJSON(ctx context.Context, r io.Reader) (any, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxCurationJSONBodyBytes+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil, context.Canceled
		}
		return nil, err
	}
	if len(raw) > maxCurationJSONBodyBytes {
		return nil, errors.New("response too large")
	}
	return decodeJSONUseNumber(raw)
}

func curationTreeAPIURL(platform, repo, rev, subpath, hfBase, msBase string) string {
	if platform == "huggingface" {
		suffix := ""
		if subpath != "" {
			suffix = "/" + quoteCurationURLPath(subpath)
		}
		return fmt.Sprintf("%s/api/models/%s/tree/%s%s?recursive=true", hfBase, repo, rev, suffix)
	}
	return fmt.Sprintf("%s/api/v1/models/%s/repo/files?Revision=%s&Recursive=True", msBase, repo, url.QueryEscape(rev))
}

func msFilesFromPayload(doc map[string]any) ([]any, map[string]any) {
	payload := doc
	if nested, ok := doc["Data"].(map[string]any); ok {
		payload = nested
	}
	files, _ := payload["Files"].([]any)
	return files, payload
}

func resolveUnpinnedRevision(ctx context.Context, client *http.Client, p parsedResolvableURL, hdrs http.Header, hfBase, msBase string) (string, error) {
	reqURL := curationTreeAPIURL("modelscope", p.Repository, p.Ref, "", hfBase, msBase)
	if p.Platform == "huggingface" {
		reqURL = fmt.Sprintf("%s/api/models/%s/revision/%s", hfBase, p.Repository, url.PathEscape(p.Ref))
	}
	resp, err := doCurationRequest(ctx, client, http.MethodGet, reqURL, hdrs, "resolve")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", curationResolveErr("resolve", classifyCurationHTTPStatus(resp.StatusCode))
	}
	val, err := readCurationJSON(ctx, resp.Body)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return "", context.Canceled
		}
		return "", curationResolveErr("resolve", "upstream_http_error")
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return "", curationResolveErr("resolve", "upstream_http_error")
	}
	if p.Platform == "huggingface" {
		if sha := asString(obj["sha"]); curationRevRE.MatchString(sha) {
			return strings.ToLower(sha), nil
		}
		return "", curationResolveErr("resolve", "upstream_http_error")
	}
	if succ, has := obj["Success"].(bool); (has && !succ) || (optInt64(obj["Code"]) != nil && *optInt64(obj["Code"]) != 200) {
		if code := optInt64(obj["Code"]); code != nil && *code == 404 {
			return "", curationResolveErr("resolve", "not_found")
		}
		return "", curationResolveErr("resolve", "upstream_http_error")
	}
	files, payload := msFilesFromPayload(obj)
	if files != nil {
		prefix, found := "", false
		if p.Kind == "directory" && p.Path != "" {
			prefix = p.Path + "/"
		}
		for _, item := range mapSlice(files) {
			ip := asString(item["Path"])
			if (p.Kind != "directory" && ip != p.Path) || (p.Kind == "directory" && prefix != "" && !strings.HasPrefix(ip, prefix)) {
				continue
			}
			found = true
			if rev := asString(item["Revision"]); curationRevRE.MatchString(rev) {
				return strings.ToLower(rev), nil
			}
			if p.Kind != "directory" {
				break
			}
		}
		if !found && (p.Kind != "directory" || prefix != "") {
			return "", curationResolveErr("resolve", "not_found")
		}
	}
	for _, cand := range []any{payload["Revision"], payload["sha"], asMap(payload["LatestCommitter"])["Id"]} {
		if s := asString(cand); curationRevRE.MatchString(s) {
			return strings.ToLower(s), nil
		}
	}
	return "", curationResolveErr("resolve", "upstream_http_error")
}

func isCurationModelAssetPath(relPath string) bool {
	name := strings.ToLower(path.Base(relPath))
	if curationAssetExts[strings.ToLower(path.Ext(name))] || strings.HasSuffix(name, ".index.json") || curationDirConfigFiles[name] {
		return true
	}
	for _, pfx := range []string{"tokenizer", "vocab", "merges", "spiece", "chat_template", "tiktoken"} {
		if strings.HasPrefix(name, pfx) {
			return true
		}
	}
	if strings.HasSuffix(name, ".bin") {
		return strings.HasPrefix(name, "model") || strings.HasPrefix(name, "pytorch_model") || strings.HasPrefix(name, "weights")
	}
	return false
}

func probeCurationDirectorySummary(ctx context.Context, client *http.Client, p parsedResolvableURL, rev string, hdrs http.Header, hfBase, msBase string) (any, any, error) {
	resp, err := doCurationRequest(ctx, client, http.MethodGet, curationTreeAPIURL(p.Platform, p.Repository, rev, p.Path, hfBase, msBase), hdrs, "probe")
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, nil, curationResolveErr("probe", classifyCurationHTTPStatus(resp.StatusCode))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, nil
	}
	val, err := readCurationJSON(ctx, resp.Body)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, nil, context.Canceled
		}
		return nil, nil, nil
	}
	var items []map[string]any
	if p.Platform == "huggingface" {
		for _, m := range mapSlice(val) {
			if asString(m["type"]) == "file" {
				items = append(items, m)
			}
		}
	} else if obj, ok := val.(map[string]any); ok {
		files, _ := msFilesFromPayload(obj)
		for _, m := range mapSlice(files) {
			if t := asString(m["Type"]); t == "" || t == "blob" || t == "file" {
				items = append(items, m)
			}
		}
	}
	pathKey, prefix := "path", ""
	if p.Platform != "huggingface" {
		pathKey = "Path"
	}
	if p.Path != "" {
		prefix = p.Path + "/"
	}
	var total int64
	assets, complete := map[string]int64{}, true
	for _, item := range items {
		rawPath := asString(item[pathKey])
		if rawPath == "" || (prefix != "" && !strings.HasPrefix(rawPath, prefix)) {
			continue
		}
		rawSz := item["Size"]
		if p.Platform == "huggingface" {
			rawSz = item["size"]
			if rawSz == nil {
				rawSz = asMap(item["lfs"])["size"]
			}
		}
		sz, ok := validBytes(rawSz)
		if ok {
			total += sz
		}
		if rel := strings.TrimPrefix(rawPath, prefix); isCurationModelAssetPath(rel) {
			if !ok {
				complete = false
			} else {
				assets[rel] = sz
			}
		}
	}
	var totalOut, assetsOut any
	if total > 0 {
		totalOut = total
	}
	link := strings.ToLower(resp.Header.Get("Link"))
	if complete && len(assets) > 0 && !strings.Contains(link, `rel="next"`) && !strings.Contains(link, `rel='next'`) && !strings.Contains(link, `rel=next`) {
		assetsOut = assets
	}
	return totalOut, assetsOut, nil
}

// ResolveModelURL resolves a HuggingFace or ModelScope GGUF, NInfer, or directory URL to a pinned commit revision.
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
		token = os.Getenv(req.TokenEnv)
		if !isCleanASCIIURL(token) {
			return nil, curationResolveErr("token", "token_env_missing")
		}
	}
	hfBase := effectiveCurationHFEndpoint(req.HFEndpoint)
	msBase := normalizeEndpoint(req.ModelScopeEndpoint, curationDefaultMSBase, true)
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
	apiHdrs, headHdrs := http.Header{"Accept": []string{"application/json"}}, http.Header{"Accept-Encoding": []string{"identity"}}
	if token != "" {
		apiHdrs.Set("Authorization", "Bearer "+token)
		headHdrs.Set("Authorization", "Bearer "+token)
	}
	alreadyPinned := curationRevRE.MatchString(p.Ref)
	rev := strings.ToLower(p.Ref)
	if !alreadyPinned {
		if rev, err = resolveUnpinnedRevision(ctx, client, p, apiHdrs, hfBase, msBase); err != nil {
			return nil, err
		}
	}
	if p.Kind == "directory" {
		suffix := ""
		if p.Path != "" {
			suffix = "/" + quoteCurationURLPath(p.Path)
		}
		pinnedURL := fmt.Sprintf("https://%s/%s/tree/%s%s", p.host(), p.Repository, rev, suffix)
		totalBytes, dirAssets, err := probeCurationDirectorySummary(ctx, client, p, rev, apiHdrs, hfBase, msBase)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"definition": curationResolveDef, "kind": "directory", "platform": p.Platform,
			"repository": p.Repository, "revision": rev, "path": p.Path,
			"pinned_url": pinnedURL, "download_url": pinnedURL, "filename": path.Base(firstNonEmpty(p.Path, p.Repository)),
			"bytes": totalBytes, "directory_assets": dirAssets,
			"already_pinned": alreadyPinned, "model_requests_sent": 0,
		}, nil
	}
	pinnedURL := fmt.Sprintf("https://%s/%s/blob/%s/%s", p.host(), p.Repository, rev, quoteCurationURLPath(p.Path))
	downloadURL, probeURL := fmt.Sprintf("%s/%s/resolve/%s/%s", hfBase, p.Repository, rev, quoteCurationURLPath(p.Path)), ""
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
	return map[string]any{
		"definition": curationResolveDef, "platform": p.Platform, "repository": p.Repository,
		"revision": rev, "path": p.Path, "pinned_url": pinnedURL, "download_url": downloadURL,
		"filename": path.Base(p.Path), "bytes": sizeBytes, "already_pinned": alreadyPinned, "model_requests_sent": 0,
	}, nil
}
