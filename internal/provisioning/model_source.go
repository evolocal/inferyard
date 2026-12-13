package provisioning

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const (
	ModelSourceDefinitionV1 = "remote_model_source.v1"
	ModelSourceDefinitionV2 = "remote_model_source.v2"
	ModelSourceDefinitionV3 = "remote_model_source.v3"
	ModelSourceParser       = "remote-model-source-parser.v1"
	ModelAssetsDefinition   = "model-assets.v3"
	ModelResolveDefinition  = "model-resolve.v1"
	DefaultHFEndpoint       = "https://huggingface.co"
	HFMirrorHost            = "hf-mirror.com"
	modelAcquireIncomplete  = "model_acquire_incomplete"
	modelResolveFailed      = "model_resolve_failed"
)

var (
	revisionRE  = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	sha256RE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ownerRepoRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	envNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

	directoryConfigFiles = map[string]bool{
		"config.json": true, "generation_config.json": true, "special_tokens_map.json": true,
		"added_tokens.json": true, "preprocessor_config.json": true, "processor_config.json": true,
		"video_preprocessor_config.json": true, "audio_tokenizer_config.json": true,
		"quantize_config.json": true, "quantization_config.json": true,
	}
	modelAssetExts = map[string]bool{
		".safetensors": true, ".gguf": true, ".ninfer": true, ".pt": true, ".pth": true,
		".npz": true, ".py": true, ".jinja": true, ".jinja2": true, ".tiktoken": true,
	}
)

// ModelSource describes a pinned remote single-file model URL on HuggingFace or ModelScope.
type ModelSource struct {
	Platform   string
	Repository string
	Revision   string
	Path       string
}

// Host returns the canonical platform host.
func (s ModelSource) Host() string {
	if s.Platform == "huggingface" {
		return "huggingface.co"
	}
	return "modelscope.cn"
}

// DownloadURL returns the resolved file download URL (honoring HF_ENDPOINT for HuggingFace).
func (s ModelSource) DownloadURL() string {
	return BuildFileDownloadURL(s.Platform, s.Repository, s.Revision, s.Path)
}

// ModelDirectorySource describes a pinned remote directory model URL on HuggingFace or ModelScope.
type ModelDirectorySource struct {
	Platform   string
	Repository string
	Revision   string
	Subpath    string
}

// Host returns the canonical platform host.
func (s ModelDirectorySource) Host() string {
	if s.Platform == "huggingface" {
		return "huggingface.co"
	}
	return "modelscope.cn"
}

// PinnedURL returns the canonical pinned tree URL.
func (s ModelDirectorySource) PinnedURL() string {
	suffix := ""
	if s.Subpath != "" {
		suffix = "/" + quoteURLPath(s.Subpath)
	}
	return fmt.Sprintf("https://%s/%s/tree/%s%s", s.Host(), s.Repository, s.Revision, suffix)
}

// HFEndpointBase returns a validated HTTPS HF_ENDPOINT base URL or DefaultHFEndpoint.
func HFEndpointBase() string {
	return normalizeHFEndpoint(os.Getenv("HF_ENDPOINT"))
}

func normalizeHFEndpoint(raw string) string {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), "/")
	if !isCleanASCIIURLText(cleaned) {
		return DefaultHFEndpoint
	}
	parsed, err := url.Parse(cleaned)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		strings.Contains(parsed.Host, "@") || parsed.RawQuery != "" || parsed.Fragment != "" ||
		parsed.Hostname() == "" {
		return DefaultHFEndpoint
	}
	if portStr := parsed.Port(); portStr != "" {
		if _, ok := parsePortSpec(portStr); !ok {
			return DefaultHFEndpoint
		}
	}
	return "https://" + strings.ToLower(parsed.Host) + strings.TrimRight(parsed.Path, "/")
}

func effectiveHFEndpoint(override string) string {
	if strings.TrimSpace(override) != "" {
		return normalizeHFEndpoint(override)
	}
	return HFEndpointBase()
}

// PlatformForHost maps canonical and mirror hosts (including HF_ENDPOINT) to a platform name.
func PlatformForHost(host string) string {
	return platformForHostWithEndpoint(host, "")
}

func platformForHostWithEndpoint(host, hfEndpoint string) string {
	lower := strings.ToLower(host)
	switch lower {
	case "huggingface.co", HFMirrorHost:
		return "huggingface"
	case "modelscope.cn":
		return "modelscope"
	}
	if u, err := url.Parse(effectiveHFEndpoint(hfEndpoint)); err == nil && u.Host != "" && lower == strings.ToLower(u.Host) {
		return "huggingface"
	}
	return ""
}

func isRFC3986Unreserved(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
		b == '-' || b == '.' || b == '_' || b == '~'
}

func quoteURLBytes(s string, keepSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isRFC3986Unreserved(c) || (keepSlash && c == '/') {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

func quoteURLSegment(s string) string { return quoteURLBytes(s, false) }
func quoteURLPath(s string) string    { return quoteURLBytes(s, true) }

// BuildFileDownloadURL builds the platform-native direct download URL for a pinned file.
func BuildFileDownloadURL(platform, repository, revision, filePath string) string {
	return buildFileDownloadURLWithEndpoint(platform, repository, revision, filePath, "")
}

func buildFileDownloadURLWithEndpoint(platform, repository, revision, filePath, hfEndpoint string) string {
	if platform == "huggingface" {
		return fmt.Sprintf("%s/%s/resolve/%s/%s", effectiveHFEndpoint(hfEndpoint), repository, revision, quoteURLPath(filePath))
	}
	return fmt.Sprintf(
		"https://modelscope.cn/api/v1/models/%s/repo?Revision=%s&FilePath=%s",
		repository, url.QueryEscape(revision), url.QueryEscape(filePath),
	)
}

// BuildTreeAPIURL builds the recursive file-listing API URL for HuggingFace or ModelScope.
func BuildTreeAPIURL(platform, repository, revision, subpath string) string {
	return buildTreeAPIURLWithEndpoint(platform, repository, revision, subpath, "")
}

func buildTreeAPIURLWithEndpoint(platform, repository, revision, subpath, hfEndpoint string) string {
	if platform == "huggingface" {
		suffix := ""
		if subpath != "" {
			suffix = "/" + quoteURLPath(subpath)
		}
		return fmt.Sprintf("%s/api/models/%s/tree/%s%s?recursive=true", effectiveHFEndpoint(hfEndpoint), repository, revision, suffix)
	}
	return fmt.Sprintf(
		"https://modelscope.cn/api/v1/models/%s/repo/files?Revision=%s&Recursive=True",
		repository, url.QueryEscape(revision),
	)
}

func extractRawURLPath(rawURL string) string {
	idx := strings.Index(rawURL, "://")
	if idx < 0 {
		return ""
	}
	rest := rawURL[idx+3:]
	rest, _, _ = strings.Cut(rest, "#")
	rest, _, _ = strings.Cut(rest, "?")
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return ""
	}
	return rest[slash:]
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func hasMalformedPercentEscape(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '%' {
			if i+2 >= len(s) || !isHexByte(s[i+1]) || !isHexByte(s[i+2]) {
				return true
			}
			i += 2
		}
	}
	return false
}

// DecodeValidatedPathParts mirrors model_source.py:decode_validated_path_parts.
func DecodeValidatedPathParts(parts []string, minLen int) ([]string, error) {
	if len(parts) < minLen || parts[0] != "" {
		return nil, NewPrepError("invalid_model_source", 2, nil)
	}
	decoded := make([]string, 0, len(parts)-1)
	for _, rawPart := range parts[1:] {
		if hasMalformedPercentEscape(rawPart) {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		part, err := url.PathUnescape(rawPart)
		if err != nil || part == "" || part == "." || part == ".." || part != strings.TrimSpace(part) {
			return nil, NewPrepError("invalid_model_source", 2, nil)
		}
		for i := 0; i < len(part); i++ {
			c := part[i]
			if c < 32 || c >= 127 || c == '/' || c == '\\' || c == ':' {
				return nil, NewPrepError("invalid_model_source", 2, nil)
			}
		}
		decoded = append(decoded, part)
	}
	return decoded, nil
}

func parsePinnedBaseWithEndpoint(rawURL, hfEndpoint string) (platform, repo, mode, rev string, parts, decoded []string, err error) {
	if !isCleanASCIIURLText(rawURL) || strings.ContainsAny(rawURL, "?#") {
		return "", "", "", "", nil, nil, NewPrepError("invalid_model_source", 2, nil)
	}
	parsed, pErr := url.Parse(rawURL)
	if pErr != nil || parsed.Scheme != "https" || parsed.User != nil {
		return "", "", "", "", nil, nil, NewPrepError("invalid_model_source", 2, nil)
	}
	platform = platformForHostWithEndpoint(parsed.Host, hfEndpoint)
	if platform == "" {
		return "", "", "", "", nil, nil, NewPrepError("invalid_model_source", 2, nil)
	}
	parts = strings.Split(extractRawURLPath(rawURL), "/")
	decoded, err = DecodeValidatedPathParts(parts, 5)
	if err != nil || !revisionRE.MatchString(parts[4]) {
		return "", "", "", "", nil, nil, NewPrepError("invalid_model_source", 2, nil)
	}
	owner, name := decoded[0], decoded[1]
	if !ownerRepoRE.MatchString(owner) || !ownerRepoRE.MatchString(name) {
		return "", "", "", "", nil, nil, NewPrepError("invalid_model_source", 2, nil)
	}
	return platform, owner + "/" + name, parts[3], strings.ToLower(parts[4]), parts, decoded, nil
}

// ParseSource parses a pinned single-file .gguf or .ninfer URL matching model_source.py:parse_source.
func ParseSource(rawURL string) (ModelSource, error) {
	return parseSourceWithEndpoint(rawURL, "")
}

func parseSourceWithEndpoint(rawURL, hfEndpoint string) (ModelSource, error) {
	platform, repo, mode, rev, parts, decoded, err := parsePinnedBaseWithEndpoint(rawURL, hfEndpoint)
	if err != nil || len(parts) < 6 || mode != "blob" {
		return ModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	relPath := strings.Join(decoded[4:], "/")
	if !strings.HasSuffix(relPath, ".gguf") && !strings.HasSuffix(relPath, ".ninfer") {
		return ModelSource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	return ModelSource{Platform: platform, Repository: repo, Revision: rev, Path: relPath}, nil
}

// ParseDirectorySource parses a pinned directory model tree URL matching model_source.py:parse_directory_source.
func ParseDirectorySource(rawURL string, allowFileParent bool) (ModelDirectorySource, error) {
	return parseDirectorySourceWithEndpoint(rawURL, allowFileParent, "")
}

func parseDirectorySourceWithEndpoint(rawURL string, allowFileParent bool, hfEndpoint string) (ModelDirectorySource, error) {
	platform, repo, mode, rev, parts, decoded, err := parsePinnedBaseWithEndpoint(rawURL, hfEndpoint)
	if err != nil {
		return ModelDirectorySource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	if mode != "tree" && !(allowFileParent && mode == "blob" && len(parts) >= 6) {
		return ModelDirectorySource{}, NewPrepError("invalid_model_source", 2, nil)
	}
	tail := decoded[4:]
	if mode == "blob" {
		tail = decoded[4 : len(decoded)-1]
	}
	return ModelDirectorySource{Platform: platform, Repository: repo, Revision: rev, Subpath: strings.Join(tail, "/")}, nil
}

// ValidateTokenEnv verifies name is empty or a valid shell environment variable identifier.
func ValidateTokenEnv(name string) error {
	if name != "" && !envNameRE.MatchString(name) {
		return NewPrepError("invalid_model_source", 2, nil)
	}
	return nil
}

// ReadTokenEnv reads and validates the secret value referenced by token env variable name.
func ReadTokenEnv(name, missingReason string) (string, error) {
	if err := ValidateTokenEnv(name); err != nil {
		return "", err
	}
	if name == "" {
		return "", nil
	}
	val := os.Getenv(name)
	if !isCleanASCIIURLText(val) {
		return "", NewPrepError(missingReason, 2, FailureDetails("token", "token_env_missing"))
	}
	return val, nil
}

// RewriteModelScopeLegacyURL rewrites a legacy ModelScope repo API file URL
// (`https://modelscope.cn/api/v1/models/<repo>/repo?Revision=<ref>&FilePath=<file>`)
// into its canonical blob URL (`https://modelscope.cn/<repo>/blob/<ref>/<file>`).
func RewriteModelScopeLegacyURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || strings.ToLower(parsed.Host) != "modelscope.cn" || parsed.Fragment != "" {
		return raw
	}
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if !strings.HasPrefix(cleanPath, "/api/v1/models/") || !strings.HasSuffix(cleanPath, "/repo") {
		return raw
	}
	repo := strings.TrimSuffix(strings.TrimPrefix(cleanPath, "/api/v1/models/"), "/repo")
	q := parsed.Query()
	refs, files := q["Revision"], q["FilePath"]
	if repo == "" || len(q) != 2 || len(refs) != 1 || len(files) != 1 || refs[0] == "" || files[0] == "" {
		return raw
	}
	return "https://modelscope.cn/" + repo + "/blob/" + quoteURLSegment(refs[0]) + "/" + quoteURLPath(files[0])
}

// IsModelAssetPath reports whether relPath is a tracked model directory asset (matching model_assets.py:is_asset).
func IsModelAssetPath(relPath string) bool {
	name := strings.ToLower(path.Base(relPath))
	ext := strings.ToLower(path.Ext(name))
	if modelAssetExts[ext] || strings.HasSuffix(name, ".index.json") || directoryConfigFiles[name] {
		return true
	}
	for _, pfx := range []string{"tokenizer", "vocab", "merges", "spiece", "chat_template", "tiktoken"} {
		if strings.HasPrefix(name, pfx) {
			return true
		}
	}
	if strings.HasSuffix(name, ".bin") {
		for _, pfx := range []string{"model", "pytorch_model", "weights"} {
			if strings.HasPrefix(name, pfx) {
				return true
			}
		}
	}
	return false
}

func strictJSONInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		iv, err := strconv.ParseInt(s, 10, 64)
		return iv, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	default:
		return 0, false
	}
}

func extractTreeItemSize(item map[string]any, platform string) *int64 {
	var raw any
	if platform == "huggingface" {
		raw = item["size"]
		if raw == nil {
			if lfs, ok := item["lfs"].(map[string]any); ok {
				raw = lfs["size"]
			}
		}
	} else {
		raw = item["Size"]
	}
	if v, ok := strictJSONInt64(raw); ok && v > 0 {
		return &v
	}
	return nil
}

func extractModelScopeFiles(payload map[string]any) ([]any, bool) {
	data := payload
	if nested, ok := payload["Data"].(map[string]any); ok {
		data = nested
	}
	files, ok := data["Files"].([]any)
	return files, ok
}
