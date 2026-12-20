package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	ModelSourceDefinitionV1 = "remote_model_source.v1"
	ModelSourceDefinitionV2 = "remote_model_source.v2"
	ModelSourceDefinitionV3 = "remote_model_source.v3"
	ModelSourceParser       = "remote-model-source-parser.v1"
	ModelResolveDefinition  = "model-resolve.v1"
	DefaultHFEndpoint       = "https://huggingface.co"
	HFMirrorHost            = "hf-mirror.com"
	modelAcquireIncomplete  = "model_acquire_incomplete"
	modelResolveFailed      = "model_resolve_failed"
	defaultResolveTimeout   = 30 * time.Second
)

var (
	revisionRE           = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	sha256RE             = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ownerRepoRE          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	envNameRE            = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	errInvalidResolve    = errors.New("invalid model resolve result")
	directoryConfigFiles = map[string]bool{
		"config.json": true, "generation_config.json": true, "special_tokens_map.json": true, "added_tokens.json": true,
		"preprocessor_config.json": true, "processor_config.json": true, "video_preprocessor_config.json": true,
		"audio_tokenizer_config.json": true, "quantize_config.json": true, "quantization_config.json": true,
	}
	modelAssetExts = map[string]bool{
		".safetensors": true, ".gguf": true, ".ninfer": true, ".pt": true, ".pth": true,
		".npz": true, ".py": true, ".jinja": true, ".jinja2": true, ".tiktoken": true,
	}
)

func hostForPlatform(p string) string {
	if p == "huggingface" {
		return "huggingface.co"
	}
	return "modelscope.cn"
}

type ModelSource struct{ Platform, Repository, Revision, Path string }

func (s ModelSource) Host() string { return hostForPlatform(s.Platform) }

type ModelDirectorySource struct{ Platform, Repository, Revision, Subpath string }

func (s ModelDirectorySource) Host() string { return hostForPlatform(s.Platform) }
func (s ModelDirectorySource) PinnedURL() string {
	base := fmt.Sprintf("https://%s/%s/tree/%s", s.Host(), s.Repository, s.Revision)
	if s.Subpath == "" {
		return base
	}
	return base + "/" + quoteURLPath(s.Subpath)
}

type ResolvableModelSource struct{ Platform, Repository, Ref, Path, Kind string }

func (r ResolvableModelSource) Host() string { return hostForPlatform(r.Platform) }

type ModelResolveOptions struct {
	URL, Kind, TokenEnv, ProxyOrigin, HFEndpoint string
	Timeout                                      time.Duration
	Client                                       *HTTPClient
}

type ModelResolve struct {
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

func (r ModelResolve) toMap(dirAssets any) map[string]any {
	var bytesVal any
	if r.Bytes != nil {
		bytesVal = *r.Bytes
	}
	m := map[string]any{
		"definition": r.Definition, "platform": r.Platform, "repository": r.Repository, "revision": r.Revision,
		"path": r.Path, "pinned_url": r.PinnedURL, "download_url": r.DownloadURL, "filename": r.Filename,
		"bytes": bytesVal, "already_pinned": r.AlreadyPinned, "model_requests_sent": r.ModelRequestsSent,
	}
	if r.Kind != "" {
		m["kind"] = r.Kind
	}
	if r.Kind == "directory" {
		m["directory_assets"] = dirAssets
	}
	return m
}

func parseHTTPSHost(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return "", false
	}
	return strings.ToLower(u.Host), true
}

func validResolveSubpath(p string) bool {
	if p == "" {
		return true
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (r ModelResolve) Validate() error {
	parts := strings.Split(r.Repository, "/")
	pinHost, okPin := parseHTTPSHost(r.PinnedURL)
	dlHost, okDL := parseHTTPSHost(r.DownloadURL)
	if r.Definition != ModelResolveDefinition || r.ModelRequestsSent != 0 || (r.Bytes != nil && *r.Bytes < 1) ||
		(r.Kind != "" && r.Kind != "gguf" && r.Kind != "ninfer" && r.Kind != "directory") ||
		len(parts) != 2 || !ownerRepoRE.MatchString(parts[0]) || !ownerRepoRE.MatchString(parts[1]) ||
		len(r.Revision) != 40 || !revisionRE.MatchString(r.Revision) || r.Revision != strings.ToLower(r.Revision) ||
		strings.Contains(r.PinnedURL, "?") || !okPin || !okDL {
		return errInvalidResolve
	}
	switch r.Platform {
	case "modelscope":
		if pinHost != "modelscope.cn" || dlHost != "modelscope.cn" {
			return errInvalidResolve
		}
	case "huggingface":
		envHost, _ := parseHTTPSHost(strings.TrimRight(strings.TrimSpace(os.Getenv("HF_ENDPOINT")), "/"))
		if pinHost != "huggingface.co" || (dlHost != "huggingface.co" && dlHost != HFMirrorHost && (envHost == "" || dlHost != envHost)) {
			return errInvalidResolve
		}
	default:
		return errInvalidResolve
	}
	if r.Kind == "directory" {
		if !validResolveSubpath(r.Path) || strings.TrimSpace(r.Filename) == "" || !strings.Contains(r.PinnedURL, "/"+r.Repository+"/tree/"+r.Revision) {
			return errInvalidResolve
		}
		return nil
	}
	base := path.Base(r.Path)
	extOK := (strings.HasSuffix(base, ".gguf") && len(base) > 5) || (strings.HasSuffix(base, ".ninfer") && len(base) > 7)
	if r.Path == "" || !validResolveSubpath(r.Path) || !extOK || r.Filename != base || !strings.Contains(r.PinnedURL, "/"+r.Repository+"/blob/"+r.Revision+"/") {
		return errInvalidResolve
	}
	return nil
}

func HFEndpointBase() string { return normalizeHFEndpoint(os.Getenv("HF_ENDPOINT")) }

func normalizeHFEndpoint(raw string) string {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), "/")
	if !isCleanASCIIURLText(cleaned) {
		return DefaultHFEndpoint
	}
	u, err := url.Parse(cleaned)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Contains(u.Host, "@") || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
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
	if strings.TrimSpace(override) != "" {
		return normalizeHFEndpoint(override)
	}
	return HFEndpointBase()
}

func PlatformForHost(host string) string { return platformForHostWithEndpoint(host, "") }

func platformForHostWithEndpoint(host, hfEndpoint string) string {
	switch low := strings.ToLower(host); low {
	case "huggingface.co", HFMirrorHost:
		return "huggingface"
	case "modelscope.cn":
		return "modelscope"
	default:
		if u, err := url.Parse(effectiveHFEndpoint(hfEndpoint)); err == nil && u.Host != "" && low == strings.ToLower(u.Host) {
			return "huggingface"
		}
		return ""
	}
}

func quoteURLSegment(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
func quoteURLPath(s string) string    { return strings.ReplaceAll(quoteURLSegment(s), "%2F", "/") }

func buildFileDownloadURLWithEndpoint(platform, repository, revision, filePath, hfEndpoint string) string {
	if platform == "huggingface" {
		return fmt.Sprintf("%s/%s/resolve/%s/%s", effectiveHFEndpoint(hfEndpoint), repository, revision, quoteURLPath(filePath))
	}
	return fmt.Sprintf("https://modelscope.cn/api/v1/models/%s/repo?Revision=%s&FilePath=%s", repository, url.QueryEscape(revision), url.QueryEscape(filePath))
}

func buildTreeAPIURLWithEndpoint(platform, repository, revision, subpath, hfEndpoint string) string {
	if platform == "huggingface" {
		base := fmt.Sprintf("%s/api/models/%s/tree/%s", effectiveHFEndpoint(hfEndpoint), repository, revision)
		if subpath != "" {
			base += "/" + quoteURLPath(subpath)
		}
		return base + "?recursive=true"
	}
	return fmt.Sprintf("https://modelscope.cn/api/v1/models/%s/repo/files?Revision=%s&Recursive=True", repository, url.QueryEscape(revision))
}

func isSafeURLPathSegment(part string) bool {
	if part == "" || part == "." || part == ".." || part != strings.TrimSpace(part) {
		return false
	}
	for i := range len(part) {
		if c := part[i]; c < 32 || c >= 127 || c == '/' || c == '\\' || c == ':' {
			return false
		}
	}
	return true
}

func parseModelURLParts(rawURL, hfEndpoint string, allowDownloadQuery bool, minParts int) (platform, host string, rawParts, decoded []string, err error) {
	bad := NewPrepError("invalid_model_source", 2, nil)
	if !isCleanASCIIURLText(rawURL) || strings.Contains(rawURL, "#") || (!allowDownloadQuery && strings.Contains(rawURL, "?")) {
		return "", "", nil, nil, bad
	}
	u, pErr := url.Parse(rawURL)
	if pErr != nil || u.Scheme != "https" || u.User != nil || strings.Contains(u.Host, "@") {
		return "", "", nil, nil, bad
	}
	host = strings.ToLower(u.Host)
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
		if p, uErr := url.PathUnescape(rp); uErr != nil || !isSafeURLPathSegment(p) {
			return "", "", nil, nil, bad
		} else {
			decoded = append(decoded, p)
		}
	}
	return platform, host, rawParts, decoded, nil
}

func ParseSource(rawURL string) (ModelSource, error) { return parseSourceWithEndpoint(rawURL, "") }

func parseSourceWithEndpoint(rawURL, hfEndpoint string) (ModelSource, error) {
	platform, _, rawParts, dec, err := parseModelURLParts(rawURL, hfEndpoint, false, 6)
	if err != nil || rawParts[3] != "blob" || !revisionRE.MatchString(rawParts[4]) || !ownerRepoRE.MatchString(dec[0]) || !ownerRepoRE.MatchString(dec[1]) {
		return ModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	rel := strings.Join(dec[4:], "/")
	if !strings.HasSuffix(rel, ".gguf") && !strings.HasSuffix(rel, ".ninfer") {
		return ModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	return ModelSource{platform, dec[0] + "/" + dec[1], strings.ToLower(rawParts[4]), rel}, nil
}

func parseDirectorySourceWithEndpoint(rawURL string, allowFileParent bool, hfEndpoint string) (ModelDirectorySource, error) {
	platform, _, rawParts, dec, err := parseModelURLParts(rawURL, hfEndpoint, false, 5)
	if err != nil || !revisionRE.MatchString(rawParts[4]) || !ownerRepoRE.MatchString(dec[0]) || !ownerRepoRE.MatchString(dec[1]) ||
		(rawParts[3] != "tree" && !(allowFileParent && rawParts[3] == "blob" && len(rawParts) >= 6)) {
		return ModelDirectorySource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	tail := dec[4:]
	if rawParts[3] == "blob" {
		tail = dec[4 : len(dec)-1]
	}
	return ModelDirectorySource{platform, dec[0] + "/" + dec[1], strings.ToLower(rawParts[4]), strings.Join(tail, "/")}, nil
}

func readTokenEnv(name, missingReason string) (string, error) {
	if name == "" {
		return "", nil
	}
	if !envNameRE.MatchString(name) {
		return "", NewPrepError("invalid_model_source", 2, nil)
	}
	val := os.Getenv(name)
	if !isCleanASCIIURLText(val) {
		return "", NewPrepError(missingReason, 2, FailureDetails("token", "token_env_missing"))
	}
	return val, nil
}

func RewriteModelScopeLegacyURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || strings.ToLower(u.Host) != "modelscope.cn" || u.Fragment != "" {
		return raw
	}
	clean := strings.TrimRight(u.Path, "/")
	if !strings.HasPrefix(clean, "/api/v1/models/") || !strings.HasSuffix(clean, "/repo") {
		return raw
	}
	repo := strings.TrimSuffix(strings.TrimPrefix(clean, "/api/v1/models/"), "/repo")
	q := u.Query()
	refs, files := q["Revision"], q["FilePath"]
	if repo == "" || len(q) != 2 || len(refs) != 1 || len(files) != 1 || refs[0] == "" || files[0] == "" {
		return raw
	}
	return "https://modelscope.cn/" + repo + "/blob/" + quoteURLSegment(refs[0]) + "/" + quoteURLPath(files[0])
}

func isModelAssetPath(relPath string) bool {
	name := strings.ToLower(path.Base(relPath))
	if modelAssetExts[strings.ToLower(path.Ext(name))] || strings.HasSuffix(name, ".index.json") || directoryConfigFiles[name] {
		return true
	}
	for _, pfx := range []string{"tokenizer", "vocab", "merges", "spiece", "chat_template", "tiktoken"} {
		if strings.HasPrefix(name, pfx) {
			return true
		}
	}
	return strings.HasSuffix(name, ".bin") && (strings.HasPrefix(name, "model") || strings.HasPrefix(name, "pytorch_model") || strings.HasPrefix(name, "weights"))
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
			if lfs, ok := item["lfs"].(map[string]any); ok {
				raw = lfs["size"]
			}
		}
	}
	if v, ok := strictJSONInt64(raw); ok && v > 0 {
		return &v
	}
	return nil
}

func extractModelScopeFiles(payload map[string]any) ([]any, bool) {
	if nested, ok := payload["Data"].(map[string]any); ok {
		payload = nested
	}
	files, ok := payload["Files"].([]any)
	return files, ok
}

func readStrictJSON(body io.Reader) (any, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 16*1024*1024+1))
	if err != nil || len(raw) > 16*1024*1024 {
		return nil, firstNonNilErr(err, errors.New("json too large"))
	}
	return canonicaljson.ParseStrict(raw)
}

func firstNonNilErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func extractRawTreeItems(payload any, platform string) ([]map[string]any, bool) {
	if platform == "huggingface" {
		arr, ok := payload.([]any)
		if !ok {
			return nil, false
		}
		items := make([]map[string]any, 0, len(arr))
		for _, el := range arr {
			if m, ok := el.(map[string]any); ok && m["type"] == "file" {
				items = append(items, m)
			}
		}
		return items, true
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return nil, false
	}
	if succ, ok := obj["Success"].(bool); ok && !succ {
		return nil, false
	}
	files, ok := extractModelScopeFiles(obj)
	if !ok {
		return nil, false
	}
	items := make([]map[string]any, 0, len(files))
	for _, el := range files {
		if m, ok := el.(map[string]any); ok && (m["Type"] == nil || m["Type"] == "blob" || m["Type"] == "file") {
			items = append(items, m)
		}
	}
	return items, true
}

func resolveErr(stage, cause string) *PreparationError {
	return NewPrepError(modelResolveFailed, 2, FailureDetails(stage, cause))
}

func splitDirectoryTail(tail []string, defaultRef string, allowMSTabs bool) (string, []string, bool) {
	switch {
	case len(tail) == 0 || (allowMSTabs && len(tail) == 1 && (tail[0] == "files" || tail[0] == "summary")):
		return defaultRef, nil, true
	case len(tail) >= 2 && tail[0] == "tree":
		return tail[1], tail[2:], true
	case len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve"):
		return tail[1], tail[2 : len(tail)-1], true
	default:
		return "", nil, false
	}
}

func ParseResolvableSource(rawURL, kind string) (ResolvableModelSource, error) {
	return parseResolvableSourceWithEndpoint(rawURL, kind, "")
}

func ParseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint string) (ResolvableModelSource, error) {
	return parseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint)
}

func parseResolvableSourceWithEndpoint(rawURL, kind, hfEndpoint string) (ResolvableModelSource, error) {
	kind = firstNonEmpty(kind, "auto")
	if kind != "auto" && kind != "gguf" && kind != "ninfer" && kind != "directory" {
		return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	platform, host, _, dec, err := parseModelURLParts(rawURL, hfEndpoint, true, 3)
	if err != nil {
		return ResolvableModelSource{}, err
	}
	lastLow := strings.ToLower(dec[len(dec)-1])
	isDir := kind == "directory" || (kind == "auto" && !strings.HasSuffix(lastLow, ".gguf") && !strings.HasSuffix(lastLow, ".ninfer") &&
		(len(dec) == 2 || slices.Contains(dec[2:min(4, len(dec))], "tree") ||
			(host == "modelscope.cn" && dec[0] == "models" && (len(dec) == 3 || (len(dec) == 4 && (dec[3] == "files" || dec[3] == "summary"))))))

	var owner, repo, ref, targetKind string
	var sub []string
	var ok bool
	if isDir {
		targetKind = "directory"
		if host == "modelscope.cn" && len(dec) >= 3 && dec[0] == "models" {
			owner, repo = dec[1], dec[2]
			ref, sub, ok = splitDirectoryTail(dec[3:], "master", true)
		} else {
			defRef := "main"
			if host == "modelscope.cn" {
				defRef = "master"
			}
			owner, repo = dec[0], dec[1]
			ref, sub, ok = splitDirectoryTail(dec[2:], defRef, false)
		}
	} else {
		targetKind = "gguf"
		if kind == "ninfer" || (kind == "auto" && strings.HasSuffix(dec[len(dec)-1], ".ninfer")) {
			targetKind = "ninfer"
		}
		if host == "modelscope.cn" && len(dec) >= 6 && dec[0] == "models" {
			if dec[3] == "blob" || dec[3] == "resolve" {
				owner, repo, ref, sub, ok = dec[1], dec[2], dec[4], dec[5:], true
			} else if len(dec) >= 7 && dec[3] == "file" && dec[4] == "view" {
				owner, repo, ref, sub, ok = dec[1], dec[2], dec[5], dec[6:], true
			}
		} else if len(dec) >= 5 && (dec[2] == "blob" || dec[2] == "resolve") {
			owner, repo, ref, sub, ok = dec[0], dec[1], dec[3], dec[4:], true
		}
	}
	if !ok || !ownerRepoRE.MatchString(owner) || !ownerRepoRE.MatchString(repo) || !isCleanASCIIURLText(ref) || strings.Contains(ref, "..") || strings.ContainsAny(ref, `/\:`) {
		return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	rel := strings.Join(sub, "/")
	if targetKind != "directory" {
		if ext := "." + targetKind; len(sub) == 0 || !strings.HasSuffix(rel, ext) || len(sub[len(sub)-1]) <= len(ext) {
			return ResolvableModelSource{}, NewPrepError("invalid_model_source", 2, nil)
		}
	}
	return ResolvableModelSource{platform, owner + "/" + repo, ref, rel, targetKind}, nil
}

func doAPIRequest(ctx context.Context, client *HTTPClient, method, rawURL string, hdrs http.Header, authOrigin *URLOrigin, errReason, stage string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, classifyTransferErr(ctx, err, errReason, stage)
	}
	req.Header = cloneHeaderWith(hdrs, nil)
	resp, err := client.DoWithAuthOrigin(req, authOrigin)
	if err != nil {
		return nil, classifyTransferErr(ctx, err, errReason, stage)
	}
	return resp, nil
}

func resolveRemoteRevision(ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, hdrs http.Header, authOrigin *URLOrigin, hfEndpoint string) (string, error) {
	apiURL := buildTreeAPIURLWithEndpoint("modelscope", parsed.Repository, parsed.Ref, "", "")
	if parsed.Platform == "huggingface" {
		apiURL = fmt.Sprintf("%s/api/models/%s/revision/%s", effectiveHFEndpoint(hfEndpoint), parsed.Repository, quoteURLSegment(parsed.Ref))
	}
	resp, err := doAPIRequest(ctx, client, http.MethodGet, apiURL, hdrs, authOrigin, modelResolveFailed, "resolve")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resolveErr("resolve", classifyHTTPStatus(resp.StatusCode))
	}
	val, err := readStrictJSON(resp.Body)
	if err != nil && isContextCanceled(ctx, err) {
		return "", context.Canceled
	}
	obj, ok := val.(map[string]any)
	if err != nil || !ok {
		return "", resolveErr("resolve", "upstream_http_error")
	}
	if parsed.Platform == "huggingface" {
		if sha, ok := obj["sha"].(string); ok && revisionRE.MatchString(sha) {
			return strings.ToLower(sha), nil
		}
		return "", resolveErr("resolve", "upstream_http_error")
	}
	code, hasCode := strictJSONInt64(obj["Code"])
	if succ, ok := obj["Success"].(bool); (ok && !succ) || (hasCode && code != 200) {
		cause := "upstream_http_error"
		if hasCode && code == 404 {
			cause = "not_found"
		}
		return "", resolveErr("resolve", cause)
	}
	payload := obj
	if nested, ok := obj["Data"].(map[string]any); ok {
		payload = nested
	}
	isDir := parsed.Kind == "directory"
	if files, ok := extractModelScopeFiles(obj); ok {
		prefix, found := "", false
		if isDir && parsed.Path != "" {
			prefix = parsed.Path + "/"
		}
		for _, rawItem := range files {
			item, ok := rawItem.(map[string]any)
			itemPath, _ := item["Path"].(string)
			if !ok || (!isDir && itemPath != parsed.Path) || (isDir && prefix != "" && !strings.HasPrefix(itemPath, prefix)) {
				continue
			}
			found = true
			if rev, ok := item["Revision"].(string); ok && revisionRE.MatchString(rev) {
				return strings.ToLower(rev), nil
			}
			if !isDir {
				break
			}
		}
		if !found && (!isDir || prefix != "") {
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

func probeDirectorySummary(ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, revision string, hdrs http.Header, authOrigin *URLOrigin, hfEndpoint string) (*int64, any, error) {
	resp, err := doAPIRequest(ctx, client, http.MethodGet, buildTreeAPIURLWithEndpoint(parsed.Platform, parsed.Repository, revision, parsed.Path, hfEndpoint), hdrs, authOrigin, modelResolveFailed, "probe")
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, nil, resolveErr("probe", classifyHTTPStatus(resp.StatusCode))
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
	pathKey, sizeKey, prefix := "path", "size", ""
	if parsed.Platform != "huggingface" {
		pathKey, sizeKey = "Path", "Size"
	}
	if parsed.Path != "" {
		prefix = parsed.Path + "/"
	}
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
				z := int64(0)
				sz = &z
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
	var totalOut *int64
	if total > 0 {
		totalOut = &total
	}
	link := strings.ToLower(resp.Header.Get("Link"))
	var assetsOut any
	if complete && len(assets) > 0 && !strings.Contains(link, `rel="next"`) && !strings.Contains(link, `rel='next'`) && !strings.Contains(link, `rel=next`) {
		assetsOut = assets
	}
	return totalOut, assetsOut, nil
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
	fb.HFEndpoint = officialHFEndpoint
	if retryURL != "" {
		fb.URL = retryURL
	}
	res, dirAssets, _, _, _, fbErr := resolveModelURLOnce(ctx, fb)
	if fbErr != nil {
		return ModelResolve{}, nil, fbErr
	}
	res.AlreadyPinned = alreadyPinned
	return res, dirAssets, nil
}

func ResolveModelURL(ctx context.Context, opts ModelResolveOptions) (map[string]any, error) {
	res, dirAssets, err := resolveModelURLCore(ctx, opts)
	if err != nil {
		return nil, err
	}
	return res.toMap(dirAssets), nil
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
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return ModelResolve{}, nil, "", fromHF, alreadyPinned, err
		}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultResolveTimeout
	}
	if timeout < 0 {
		return ModelResolve{}, nil, "", fromHF, alreadyPinned, NewPrepError("invalid_model_source", 2, nil)
	}
	token, err := readTokenEnv(opts.TokenEnv, modelResolveFailed)
	if err != nil {
		return ModelResolve{}, nil, "", fromHF, alreadyPinned, err
	}
	client := opts.Client
	if client == nil {
		if client, err = newHTTPClientForHF(opts.ProxyOrigin, opts.HFEndpoint, fromHF, timeout); err != nil {
			return ModelResolve{}, nil, "", fromHF, alreadyPinned, err
		}
		defer client.CloseIdleConnections()
	}
	apiHdrs, headHdrs := http.Header{"Accept": []string{"application/json"}}, http.Header{"Accept-Encoding": []string{"identity"}}
	token = tokenForPlatform(parsed.Platform, token, opts.HFEndpoint)
	authOrigin := authOriginForHost(parsed.Host(), token, opts.HFEndpoint)
	if token != "" {
		apiHdrs.Set("Authorization", "Bearer "+token)
		headHdrs.Set("Authorization", "Bearer "+token)
	}
	revision := strings.ToLower(parsed.Ref)
	if !alreadyPinned {
		if revision, err = resolveRemoteRevision(ctx, client, parsed, apiHdrs, authOrigin, opts.HFEndpoint); err != nil {
			return ModelResolve{}, nil, "", fromHF, alreadyPinned, err
		}
	}
	if parsed.Kind == "directory" {
		src := ModelDirectorySource{parsed.Platform, parsed.Repository, revision, parsed.Path}
		pinnedURL := src.PinnedURL()
		if _, err := parseDirectorySourceWithEndpoint(pinnedURL, false, opts.HFEndpoint); err != nil {
			return ModelResolve{}, nil, pinnedURL, fromHF, alreadyPinned, err
		}
		totalBytes, dirAssets, err := probeDirectorySummary(ctx, client, parsed, revision, apiHdrs, authOrigin, opts.HFEndpoint)
		if err != nil {
			return ModelResolve{}, nil, pinnedURL, fromHF, alreadyPinned, err
		}
		return ModelResolve{
			Definition: ModelResolveDefinition, Kind: "directory", Platform: src.Platform, Repository: src.Repository,
			Revision: src.Revision, Path: src.Subpath, PinnedURL: pinnedURL, DownloadURL: pinnedURL,
			Filename: sourceFilename(firstNonEmpty(src.Subpath, src.Repository)), Bytes: totalBytes, AlreadyPinned: alreadyPinned,
		}, dirAssets, pinnedURL, fromHF, alreadyPinned, nil
	}
	pinnedURL := fmt.Sprintf("https://%s/%s/blob/%s/%s", parsed.Host(), parsed.Repository, revision, quoteURLPath(parsed.Path))
	src, err := parseSourceWithEndpoint(pinnedURL, opts.HFEndpoint)
	if err != nil {
		return ModelResolve{}, nil, pinnedURL, fromHF, alreadyPinned, err
	}
	downloadURL := buildFileDownloadURLWithEndpoint(src.Platform, src.Repository, src.Revision, src.Path, opts.HFEndpoint)
	resp, err := doAPIRequest(ctx, client, http.MethodHead, downloadURL, headHdrs, authOrigin, modelResolveFailed, "probe")
	if err != nil {
		return ModelResolve{}, nil, pinnedURL, fromHF, alreadyPinned, err
	}
	defer resp.Body.Close()
	var sizeBytes *int64
	if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotImplemented {
		if resp.StatusCode >= 400 {
			return ModelResolve{}, nil, pinnedURL, fromHF, alreadyPinned, resolveErr("probe", classifyHTTPStatus(resp.StatusCode))
		}
		sizeBytes = parseContentLength(resp.Header)
	}
	return ModelResolve{
		Definition: ModelResolveDefinition, Platform: src.Platform, Repository: src.Repository, Revision: src.Revision,
		Path: src.Path, PinnedURL: pinnedURL, DownloadURL: downloadURL, Filename: sourceFilename(src.Path),
		Bytes: sizeBytes, AlreadyPinned: alreadyPinned,
	}, nil, pinnedURL, fromHF, alreadyPinned, nil
}

var (
	validAcquireKinds   = map[string]bool{"auto": true, "gguf": true, "ninfer": true, "directory": true}
	validAcquireMirrors = map[string]bool{"": true, "huggingface": true, "modelscope": true}
)

type ModelCompanionSpec struct {
	Role           string `json:"role"`
	Filename       string `json:"filename,omitempty"`
	SourceURL      string `json:"source_url"`
	ExpectedSize   *int64 `json:"expected_size,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

type resolvedModelCompanion struct {
	role, filename, expectedSHA256 string
	source                         ModelSource
	expectedSize                   *int64
}

type stagedBundleItem struct {
	relPath, url, partName, expectedSHA256 string
	expectedSize                           *int64
	authOrigin                             *URLOrigin
	omitToken                              bool
	client                                 *HTTPClient
}

type ModelAcquireOptions struct {
	Source, OutDir, Kind, Mirror, TokenEnv string
	Timeout                                time.Duration
	ProxyOrigin, HFEndpoint                string
	Resume, RestartInPlace, RequirePinned  bool
	ExpectedSHA256                         string
	Companions                             []ModelCompanionSpec
	ProgressStream                         io.Writer
	OnProgress                             ProgressCallback
	Client                                 *HTTPClient
}

func (o ModelAcquireOptions) outDirResume() bool { return o.Resume || o.RestartInPlace }
func utcNowISO() string                          { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }
func sourceFilename(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

func itemHTTPClient(it stagedBundleItem, fallback *HTTPClient) *HTTPClient {
	if it.client != nil {
		return it.client
	}
	return fallback
}

func itemTokenAndAuth(it stagedBundleItem, token string, defaultAuth *URLOrigin) (string, *URLOrigin) {
	if it.omitToken {
		return "", nil
	}
	if it.authOrigin != nil {
		return token, it.authOrigin
	}
	return token, defaultAuth
}

func authOriginForHost(host, token, hfEndpoint string) *URLOrigin {
	if token == "" {
		return nil
	}
	base := "https://" + host
	if host == "huggingface.co" {
		base = effectiveHFEndpoint(hfEndpoint)
	}
	return ptr(OriginOf(base))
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

func resolveCatalogArtifactForAcquire(raw, mirror, hfEndpoint string) (string, *catalog.RawArtifact, error) {
	doc, _, _, err := catalog.LoadBestCatalog()
	if err != nil || doc == nil {
		return raw, nil, nil
	}
	found, ok := findCatalogArtifact(doc, raw, hfEndpoint)
	if !ok || found == nil || strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw, found, nil
	}
	hfURL, _, msURL, _ := catalog.ArtifactURLs(*found)
	if mirror == "modelscope" && msURL != "" {
		return msURL, found, nil
	}
	if chosen := firstNonEmpty(hfURL, msURL); chosen != "" {
		return chosen, found, nil
	}
	if ps := found.Sources.Polystrata; ps != nil && ps.Family != "" && ps.Size != "" {
		return "", nil, &evidence.ContractError{Field: "model_source", Reason: fmt.Sprintf("catalog artifact '%s' uses PolyStrata acquisition; run `inferyard model acquire-polystrata --family %s --model %s --installation <path>`", raw, ps.Family, ps.Size)}
	}
	return raw, found, nil
}

func companionSpecsForArtifact(art catalog.RawArtifact, preferMS bool) []ModelCompanionSpec {
	specs := make([]ModelCompanionSpec, 0, len(art.CompanionFiles))
	for _, cf := range art.CompanionFiles {
		hfURL, msURL := catalog.CompanionURLs(cf)
		chosen := hfURL
		if (preferMS && msURL != "") || chosen == "" {
			chosen = msURL
		}
		if chosen == "" {
			continue
		}
		var expSize *int64
		if cf.Bytes != nil && *cf.Bytes > 0 {
			expSize = ptr(*cf.Bytes)
		}
		specs = append(specs, ModelCompanionSpec{strings.TrimSpace(cf.Role), catalog.CompanionFilename(cf), chosen, expSize, strings.ToLower(strings.TrimSpace(cf.SHA256))})
	}
	return specs
}

func resolveModelCompanions(primaryName string, specs []ModelCompanionSpec, hfEndpoint string) ([]resolvedModelCompanion, error) {
	out, seen, primaryLow := make([]resolvedModelCompanion, 0, len(specs)), map[string]bool{}, strings.ToLower(strings.TrimSpace(primaryName))
	for _, sp := range specs {
		role := strings.ToLower(strings.TrimSpace(sp.Role))
		src, err := parseSourceWithEndpoint(RewriteModelScopeLegacyURL(strings.TrimSpace(sp.SourceURL)), hfEndpoint)
		fname := firstNonEmpty(strings.TrimSpace(sp.Filename), sourceFilename(src.Path))
		low, sha := strings.ToLower(fname), strings.ToLower(strings.TrimSpace(sp.ExpectedSHA256))
		if role != "ple" || err != nil || !strings.HasSuffix(strings.ToLower(sourceFilename(src.Path)), ".gguf") ||
			!config.IsSafeCompanionFilename(fname) || !strings.HasSuffix(low, ".gguf") || (primaryLow != "" && low == primaryLow) || seen[low] ||
			(sha != "" && !sha256RE.MatchString(sha)) {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		seen[low] = true
		var expSize *int64
		if sp.ExpectedSize != nil && *sp.ExpectedSize > 0 {
			expSize = ptr(*sp.ExpectedSize)
		}
		out = append(out, resolvedModelCompanion{role, fname, sha, src, expSize})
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

func isDirectoryAcquireTarget(kind, sourceURL string) bool {
	return kind == "directory" || (kind == "auto" && strings.Contains(sourceURL, "/tree/"))
}

func validateSingleFileKind(sourcePath, kind string) error {
	low := strings.ToLower(sourceFilename(sourcePath))
	if (kind == "gguf" && !strings.HasSuffix(low, ".gguf")) || (kind == "ninfer" && !strings.HasSuffix(low, ".ninfer")) {
		return NewPrepError("invalid_model_source", 2, nil)
	}
	return nil
}

func validatePinnedModelSource(sourceURL, kind, hfEndpoint string) error {
	if isDirectoryAcquireTarget(kind, sourceURL) {
		_, err := parseDirectorySourceWithEndpoint(sourceURL, true, hfEndpoint)
		return err
	}
	src, err := parseSourceWithEndpoint(sourceURL, hfEndpoint)
	if err != nil {
		return err
	}
	return validateSingleFileKind(src.Path, kind)
}

type modelAcquirePreflight struct {
	kind, token, sourceURL, primaryExpectedSHA256 string
	timeout                                       time.Duration
	companions                                    []resolvedModelCompanion
}

func preflightModelAcquire(opts ModelAcquireOptions) (modelAcquirePreflight, error) {
	kind := firstNonEmpty(opts.Kind, "auto")
	if !validAcquireKinds[kind] || !validAcquireMirrors[opts.Mirror] || opts.Timeout < 0 {
		return modelAcquirePreflight{}, NewPrepError("invalid_model_source", 2, nil)
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return modelAcquirePreflight{}, err
		}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultTransferTimeout
	}
	token, err := readTokenEnv(opts.TokenEnv, modelAcquireIncomplete)
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	sourceURL, catalogArt, err := resolveCatalogArtifactForAcquire(opts.Source, opts.Mirror, opts.HFEndpoint)
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	if opts.RequirePinned {
		if err := validatePinnedModelSource(sourceURL, kind, opts.HFEndpoint); err != nil {
			return modelAcquirePreflight{}, err
		}
	} else if rw := RewriteModelScopeLegacyURL(sourceURL); validatePinnedModelSource(rw, kind, opts.HFEndpoint) != nil {
		if _, err := parseResolvableSourceWithEndpoint(strings.TrimRight(rw, "/"), kind, opts.HFEndpoint); err != nil {
			return modelAcquirePreflight{}, err
		}
	}
	primarySHA := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	if primarySHA != "" && !sha256RE.MatchString(primarySHA) {
		return modelAcquirePreflight{}, NewPrepError("invalid_model_source", 2, nil)
	}
	isDir := isDirectoryAcquireTarget(kind, sourceURL)
	if primarySHA == "" && catalogArt != nil && !isDir {
		if cand := strings.ToLower(strings.TrimSpace(catalogArt.SHA256)); sha256RE.MatchString(cand) {
			primarySHA = cand
		}
	}
	finalName := ""
	if !isDir {
		if src, err := parseSourceWithEndpoint(sourceURL, opts.HFEndpoint); err == nil {
			finalName = sourceFilename(src.Path)
		}
	}
	compSpecs := opts.Companions
	if compSpecs == nil && catalogArt != nil && len(catalogArt.CompanionFiles) > 0 {
		compSpecs = companionSpecsForArtifact(*catalogArt, strings.Contains(strings.ToLower(sourceURL), "://modelscope.cn/"))
	}
	if len(compSpecs) > 0 && isDir {
		return modelAcquirePreflight{}, NewPrepError("invalid_model_source", 2, nil)
	}
	companions, err := resolveModelCompanions(finalName, compSpecs, opts.HFEndpoint)
	if err != nil {
		return modelAcquirePreflight{}, err
	}
	finals := make([]string, 0, 1+len(companions))
	if finalName != "" {
		finals = append(finals, finalName)
	}
	for _, c := range companions {
		finals = append(finals, c.filename)
	}
	if err := preflightModelAcquireOutDir(opts.OutDir, opts.outDirResume(), finals...); err != nil {
		return modelAcquirePreflight{}, err
	}
	return modelAcquirePreflight{kind, token, sourceURL, primarySHA, timeout, companions}, nil
}

func PreflightModelAcquire(opts ModelAcquireOptions) error {
	_, err := preflightModelAcquire(opts)
	return err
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
	res, _, _, fbErr := acquireModelOnce(ctx, fb)
	if fbErr != nil {
		return nil, unwrapDownloadOriginError(fbErr)
	}
	if res != nil {
		res["mirror_fallback"], res["mirror_fallback_from"] = true, effectiveHFEndpoint(opts.HFEndpoint)
		res["mirror_fallback_to"], res["mirror_fallback_cause"] = officialHFEndpoint, cause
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
		mode, suffix := "blob", ""
		if resolvable.Kind == "directory" {
			mode = "tree"
		}
		if resolvable.Path != "" {
			suffix = "/" + quoteURLPath(resolvable.Path)
		}
		return fmt.Sprintf("https://%s/%s/%s/%s%s", resolvable.Host(), resolvable.Repository, mode, strings.ToLower(resolvable.Ref), suffix), resolvable.Kind, nil
	}
	resolved, _, err := resolveModelURLCore(ctx, ModelResolveOptions{trimmed, resolvable.Kind, opts.TokenEnv, opts.ProxyOrigin, opts.HFEndpoint, opts.Timeout, client})
	if err != nil {
		return "", "", err
	}
	if resolved.PinnedURL == "" {
		return "", "", resolveErr("resolve", "upstream_http_error")
	}
	return resolved.PinnedURL, resolvable.Kind, nil
}

func stageAndExecuteModelBundle(
	ctx context.Context, client *HTTPClient, items []stagedBundleItem, opts ModelAcquireOptions,
	token string, authOrigin *URLOrigin, emitter *ProgressEmitter, recordFields map[string]any,
	singleFile, includeShards, probeSizes bool, companions []resolvedModelCompanion, primaryRelPath string,
) (string, []map[string]any, int64, string, error) {
	usedParts, allowedParts, finalNames := map[string]bool{}, map[string]bool{"source.json.part": true}, map[string]bool{"source.json": true}
	for i := range items {
		part := items[i].relPath + ".part"
		if strings.Contains(items[i].relPath, "/") || usedParts[part] {
			part = fmt.Sprintf("part_%04d_%s.part", i, path.Base(items[i].relPath))
		}
		usedParts[part], items[i].partName, allowedParts[part] = true, part, true
		top, _, _ := strings.Cut(items[i].relPath, "/")
		finalNames[top] = true
	}
	outPath, err := openOutputDirectoryChecked(opts.OutDir, opts.outDirResume(), allowedParts, finalNames)
	if err != nil {
		return "", nil, 0, "", err
	}
	if probeSizes {
		if err := probeBundleItemSizes(ctx, client, items, token, authOrigin); err != nil {
			return "", nil, 0, "", err
		}
	}
	entries, totalBytes, sha, err := executeModelBundle(ctx, client, outPath, items, allowedParts, opts, token, authOrigin, emitter, recordFields, singleFile, includeShards, companions, primaryRelPath)
	return outPath, entries, totalBytes, sha, err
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
	client := opts.Client
	if client == nil {
		if client, err = newHTTPClientForHF(opts.ProxyOrigin, opts.HFEndpoint, isHF, pre.timeout); err != nil {
			return nil, sourceURL, isHF, err
		}
		defer client.CloseIdleConnections()
	}
	if !opts.RequirePinned {
		resolvedURL, resolvedKind, err := maybeResolveUnpinnedURL(ctx, sourceURL, kind, opts, client)
		if err != nil {
			return nil, sourceURL, isHF, err
		}
		sourceURL, kind, isHF = resolvedURL, resolvedKind, sourceURLIsHuggingFace(resolvedURL, opts.HFEndpoint)
	}
	emitter := NewProgressEmitter(opts.ProgressStream, opts.OnProgress)
	if isDirectoryAcquireTarget(kind, sourceURL) {
		dirSource, err := parseDirectorySourceWithEndpoint(sourceURL, true, opts.HFEndpoint)
		if err != nil {
			return nil, sourceURL, isHF, err
		}
		authOrigin := authOriginForHost(dirSource.Host(), token, opts.HFEndpoint)
		items, err := listDirectoryTree(ctx, client, dirSource, token, authOrigin, opts.HFEndpoint)
		if err != nil {
			return nil, sourceURL, isHF, err
		}
		outPath, entries, totalBytes, manifestSHA, err := stageAndExecuteModelBundle(
			ctx, client, items, opts, token, authOrigin, emitter,
			map[string]any{"kind": "directory", "platform": dirSource.Platform, "repository": dirSource.Repository, "revision": dirSource.Revision, "path": dirSource.Subpath},
			false, false, false, nil, "",
		)
		if err != nil {
			return nil, sourceURL, isHF, err
		}
		return map[string]any{"out": outPath, "model": outPath, "kind": "directory", "source_record": filepath.Join(outPath, "source.json"), "bytes": totalBytes, "sha256": manifestSHA, "files": len(entries), "ready_to_run": false, "model_requests_sent": 0}, sourceURL, isHF, nil
	}
	source, err := parseSourceWithEndpoint(sourceURL, opts.HFEndpoint)
	if err != nil {
		return nil, sourceURL, isHF, err
	}
	if err := validateSingleFileKind(source.Path, kind); err != nil {
		return nil, sourceURL, isHF, err
	}
	_, _, _, isShard := platforms.ParseGGUFShardFilename(sourceFilename(source.Path))
	if isShard || len(pre.companions) > 0 {
		res, err := acquireMultiFileGGUF(ctx, source, pre.companions, isShard, opts, token, client, emitter)
		return res, sourceURL, isHF, err
	}
	name, dlURL := sourceFilename(source.Path), buildFileDownloadURLWithEndpoint(source.Platform, source.Repository, source.Revision, source.Path, opts.HFEndpoint)
	var authOrigin *URLOrigin
	if token != "" {
		authOrigin = ptr(OriginOf(dlURL))
	}
	outPath, _, totalBytes, sha, err := stageAndExecuteModelBundle(
		ctx, client, []stagedBundleItem{{relPath: name, url: dlURL, expectedSHA256: opts.ExpectedSHA256, authOrigin: authOrigin}},
		opts, token, authOrigin, emitter,
		map[string]any{"platform": source.Platform, "repository": source.Repository, "revision": source.Revision, "path": source.Path},
		true, false, false, nil, "",
	)
	if err != nil {
		return nil, sourceURL, isHF, err
	}
	return map[string]any{"out": outPath, "model": filepath.Join(outPath, name), "source_record": filepath.Join(outPath, "source.json"), "bytes": totalBytes, "sha256": sha, "ready_to_run": false, "model_requests_sent": 0}, sourceURL, isHF, nil
}

func probeBundleItemSizes(ctx context.Context, client *HTTPClient, items []stagedBundleItem, token string, defaultAuth *URLOrigin) error {
	if isContextCanceled(ctx, nil) {
		return context.Canceled
	}
	var pending []int
	for i := range items {
		if items[i].expectedSize == nil {
			pending = append(pending, i)
		}
	}
	_ = runBoundedConcurrent(ctx, probeOptionalSizeConcurrency, len(pending), func(dlCtx context.Context, pos int) error {
		it := &items[pending[pos]]
		tok, auth := itemTokenAndAuth(*it, token, defaultAuth)
		req, err := http.NewRequestWithContext(dlCtx, http.MethodHead, it.url, nil)
		if err != nil {
			return nil
		}
		req.Header.Set("Accept-Encoding", "identity")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if resp, err := itemHTTPClient(*it, client).DoWithAuthOrigin(req, auth); err == nil {
			if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
				it.expectedSize = parseContentLength(resp.Header)
			}
			_ = resp.Body.Close()
		}
		return nil
	})
	if isContextCanceled(ctx, nil) {
		return context.Canceled
	}
	return nil
}

func executeModelBundle(
	ctx context.Context, client *HTTPClient, outPath string, items []stagedBundleItem,
	allowedParts map[string]bool, opts ModelAcquireOptions, token string, authOrigin *URLOrigin,
	emitter *ProgressEmitter, recordFields map[string]any, singleFile, includeShards bool,
	companions []resolvedModelCompanion, primaryRelPath string,
) (entries []map[string]any, offset int64, sha string, retErr error) {
	var publishedFiles []string
	defer func() {
		if retErr == nil {
			return
		}
		if opts.Resume {
			cleanupParts(outPath, "source.json.part")
		} else {
			for k := range allowedParts {
				cleanupParts(outPath, k)
			}
		}
		for i := len(publishedFiles) - 1; i >= 0; i-- {
			_ = os.Remove(filepath.Join(outPath, filepath.FromSlash(publishedFiles[i])))
		}
	}()
	var combinedTotal *int64
	if !singleFile {
		var sum int64
		allKnown := len(items) > 0
		for _, it := range items {
			if it.expectedSize != nil && *it.expectedSize > 0 {
				sum += *it.expectedSize
			} else {
				allKnown = false
			}
		}
		if allKnown && sum > 0 {
			combinedTotal = &sum
		}
	}
	downloaded, totalOff, err := downloadBundleItems(ctx, client, outPath, items, opts, token, authOrigin, emitter, combinedTotal, recordFields["kind"] == "directory")
	if err != nil {
		return nil, 0, "", err
	}
	offset = totalOff
	prepTotal := offset
	if combinedTotal != nil && *combinedTotal > 0 {
		prepTotal = *combinedTotal
	}
	emitter.Emit("preparing", offset, &prepTotal, nil, nil, nil, "", false)

	root, err := os.OpenRoot(outPath)
	if err != nil {
		return nil, 0, "", diskErr(err)
	}
	defer root.Close()
	entries = make([]map[string]any, 0, len(downloaded))
	for _, item := range downloaded {
		if dir := path.Dir(item.relPath); dir != "" && dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return nil, 0, "", mapOutputTreeErr(err)
			}
		}
		if err := renamePathWithRetry(filepath.Join(outPath, item.partName), filepath.Join(outPath, filepath.FromSlash(item.relPath)), false); err != nil {
			return nil, 0, "", diskErr(err)
		}
		publishedFiles = append(publishedFiles, item.relPath)
		entries = append(entries, map[string]any{"path": item.relPath, "sha256": item.sha256, "size": item.size})
	}
	if err := SyncDirectory(outPath); err != nil {
		return nil, 0, "", diskErr(err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i]["path"].(string) < entries[j]["path"].(string) })
	sha = downloaded[0].sha256
	if !singleFile {
		if sha, err = canonicaljson.Digest(entries, true); err != nil {
			return nil, 0, "", diskErr(err)
		}
	}
	record := map[string]any{"definition": ModelSourceDefinitionV3, "parser": ModelSourceParser, "bytes": offset, "sha256": sha, "retrieved_at": utcNowISO()}
	for k, v := range recordFields {
		record[k] = v
	}
	if includeShards {
		record["shards"] = entries
	}
	if compRecords := companionRecordMaps(companions, entries); len(compRecords) > 0 {
		record["companions"] = compRecords
	}
	if primaryRelPath != "" {
		for _, e := range entries {
			if e["path"] == primaryRelPath {
				if psha, _ := e["sha256"].(string); psha != "" {
					record["primary_sha256"] = psha
				}
				break
			}
		}
	}
	raw, err := marshalIndentedJSON(record)
	if err != nil {
		return nil, 0, "", diskErr(err)
	}
	partPath := filepath.Join(outPath, "source.json.part")
	if info, sErr := os.Lstat(partPath); sErr == nil && isSymlinkOrNonRegular(info) {
		return nil, 0, "", NewPrepError("output_exists", 2, nil)
	}
	if err := atomicWriteFile(partPath, raw); err != nil {
		return nil, 0, "", diskErr(err)
	}
	if err := PublishFile(outPath, "source.json.part", "source.json"); err != nil {
		return nil, 0, "", err
	}
	return entries, offset, sha, nil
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
	makeCompItem := func(relPath string, comp resolvedModelCompanion) (stagedBundleItem, error) {
		omitTok, compAuth, compClient := comp.source.Platform != source.Platform, authOrigin, client
		if omitTok {
			compAuth = nil
			if opts.Client == nil && isHFMirrorEndpoint(opts.HFEndpoint) {
				if altClient == nil {
					var err error
					if altClient, err = newHTTPClientForHF(opts.ProxyOrigin, opts.HFEndpoint, comp.source.Platform == "huggingface", opts.Timeout); err != nil {
						return stagedBundleItem{}, err
					}
				}
				compClient = altClient
			}
		}
		return stagedBundleItem{
			relPath: relPath, url: buildFileDownloadURLWithEndpoint(comp.source.Platform, comp.source.Repository, comp.source.Revision, comp.source.Path, opts.HFEndpoint),
			expectedSHA256: comp.expectedSHA256, expectedSize: comp.expectedSize, authOrigin: compAuth, omitToken: omitTok, client: compClient,
		}, nil
	}
	primaryNames := []string{filename}
	if sharded {
		prefix, _, total, ok := platforms.ParseGGUFShardFilename(filename)
		if !ok {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		primaryNames = make([]string, total)
		for i := range total {
			primaryNames[i] = fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, i+1, total)
		}
	}
	items := make([]stagedBundleItem, 0, len(primaryNames)+len(companions))
	for i, name := range primaryNames {
		if sharded {
			if comp, ok := compByName[strings.ToLower(name)]; ok {
				usedComp[strings.ToLower(name)] = true
				it, err := makeCompItem(name, comp)
				if err != nil {
					return nil, err
				}
				items = append(items, it)
				continue
			}
		}
		remotePath, expSHA := name, ""
		if remoteDir != "" {
			remotePath = remoteDir + "/" + name
		}
		if i == 0 {
			expSHA = opts.ExpectedSHA256
		}
		items = append(items, stagedBundleItem{
			relPath: name, url: buildFileDownloadURLWithEndpoint(source.Platform, source.Repository, source.Revision, remotePath, opts.HFEndpoint),
			expectedSHA256: expSHA, authOrigin: authOrigin,
		})
	}
	for _, comp := range companions {
		if !usedComp[strings.ToLower(comp.filename)] {
			it, err := makeCompItem(comp.filename, comp)
			if err != nil {
				return nil, err
			}
			items = append(items, it)
		}
	}
	firstRemote, recKind := primaryNames[0], "gguf_bundle"
	if remoteDir != "" {
		firstRemote = remoteDir + "/" + primaryNames[0]
	}
	if sharded {
		recKind = "gguf_sharded"
	}
	outPath, entries, totalBytes, manifestSHA, err := stageAndExecuteModelBundle(
		ctx, client, items, opts, token, authOrigin, emitter,
		map[string]any{"kind": recKind, "platform": source.Platform, "repository": source.Repository, "revision": source.Revision, "path": firstRemote},
		false, sharded, true, companions, primaryNames[0],
	)
	if err != nil {
		return nil, err
	}
	res := map[string]any{
		"out": outPath, "model": filepath.Join(outPath, primaryNames[0]), "kind": "gguf", "source_record": filepath.Join(outPath, "source.json"),
		"bytes": totalBytes, "sha256": manifestSHA, "ready_to_run": false, "model_requests_sent": 0,
	}
	if sharded {
		res["shards"] = entries
	}
	if compRecords := companionRecordMaps(companions, entries); len(compRecords) > 0 {
		res["companions"] = compRecords
	}
	for _, e := range entries {
		if e["path"] == primaryNames[0] {
			if psha, _ := e["sha256"].(string); psha != "" {
				res["primary_sha256"] = psha
			}
			break
		}
	}
	return res, nil
}

func safeRelPath(rawPath, prefix string) (string, bool) {
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\\") || strings.HasPrefix(rawPath, "/") || strings.HasSuffix(rawPath, "/") {
		return "", false
	}
	parts := strings.Split(rawPath, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.Contains(p, ":") || strings.HasPrefix(p, ".") {
			return "", false
		}
	}
	if prefix != "" {
		pfx := strings.Split(prefix, "/")
		if len(parts) <= len(pfx) || !slices.Equal(parts[:len(pfx)], pfx) {
			return "", false
		}
		parts = parts[len(pfx):]
	}
	return strings.Join(parts, "/"), true
}

func listDirectoryTree(ctx context.Context, client *HTTPClient, dirSource ModelDirectorySource, token string, authOrigin *URLOrigin, hfEndpoint string) ([]stagedBundleItem, error) {
	hdrs := http.Header{"Accept": []string{"application/json"}}
	if token != "" {
		hdrs.Set("Authorization", "Bearer "+token)
	}
	resp, err := doAPIRequest(ctx, client, http.MethodGet, buildTreeAPIURLWithEndpoint(dirSource.Platform, dirSource.Repository, dirSource.Revision, dirSource.Subpath, hfEndpoint), hdrs, authOrigin, modelAcquireIncomplete, "listing")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, dlErr(modelAcquireIncomplete, "listing", classifyHTTPStatus(resp.StatusCode))
	}
	payload, err := readStrictJSON(resp.Body)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		}
		return nil, dlErr(modelAcquireIncomplete, "listing", "upstream_http_error")
	}
	rawItems, ok := extractRawTreeItems(payload, dirSource.Platform)
	if !ok {
		return nil, dlErr(modelAcquireIncomplete, "listing", "upstream_http_error")
	}
	pathKey := "path"
	if dirSource.Platform != "huggingface" {
		pathKey = "Path"
	}
	seenRel := map[string]bool{}
	var selected []stagedBundleItem
	for _, item := range rawItems {
		repoPath, ok := item[pathKey].(string)
		if !ok {
			continue
		}
		if strings.Contains(repoPath, `\`) || strings.HasPrefix(repoPath, "/") || slices.Contains(strings.Split(repoPath, "/"), "..") {
			return nil, dlErr(modelAcquireIncomplete, "listing", "invalid_directory_entry")
		}
		relPath, ok := safeRelPath(repoPath, dirSource.Subpath)
		if !ok || seenRel[relPath] || !isModelAssetPath(relPath) {
			continue
		}
		seenRel[relPath] = true
		var rawSHA string
		if dirSource.Platform == "huggingface" {
			if lfs, ok := item["lfs"].(map[string]any); ok {
				rawSHA, _ = lfs["oid"].(string)
			}
		} else {
			rawSHA, _ = item["Sha256"].(string)
		}
		sha := ""
		if cand := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(rawSHA, "sha256:"))); sha256RE.MatchString(cand) {
			sha = cand
		}
		selected = append(selected, stagedBundleItem{
			relPath: relPath, url: buildFileDownloadURLWithEndpoint(dirSource.Platform, dirSource.Repository, dirSource.Revision, repoPath, hfEndpoint),
			expectedSize: extractTreeItemSize(item, dirSource.Platform), expectedSHA256: sha,
		})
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
