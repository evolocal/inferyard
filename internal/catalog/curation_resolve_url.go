package catalog

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	curationResolveDef     = "model-resolve.v1"
	curationResolveFailed  = "model_resolve_failed"
	curationDefaultHFBase  = "https://huggingface.co"
	curationDefaultMSBase  = "https://modelscope.cn"
	curationHFMirrorHost   = "hf-mirror.com"
)

var (
	curationRevRE       = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	curationOwnerRepoRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	curationEnvNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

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
	Platform   string
	Repository string
	Ref        string
	Path       string
	Kind       string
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
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] >= 127 {
			return false
		}
	}
	return true
}

func quoteCurationURLBytes(s string, keepSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		unreserved := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~'
		if unreserved || (keepSlash && c == '/') {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

func quoteCurationURLSegment(s string) string { return quoteCurationURLBytes(s, false) }
func quoteCurationURLPath(s string) string    { return quoteCurationURLBytes(s, true) }

func normalizeCurationHFEndpoint(raw string, allowHTTP bool) string {
	cleaned := strings.TrimRight(strings.TrimSpace(raw), "/")
	if !isCleanASCIIURL(cleaned) {
		return curationDefaultHFBase
	}
	u, err := url.Parse(cleaned)
	if err != nil || u.Host == "" || u.User != nil || strings.Contains(u.Host, "@") ||
		u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return curationDefaultHFBase
	}
	if u.Scheme != "https" && !(allowHTTP && u.Scheme == "http") {
		return curationDefaultHFBase
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
}

func effectiveCurationHFEndpoint(override string) string {
	if strings.TrimSpace(override) != "" {
		return normalizeCurationHFEndpoint(override, true)
	}
	return normalizeCurationHFEndpoint(os.Getenv("HF_ENDPOINT"), false)
}

func isCurationHFOriginHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co") ||
		h == "hf.co" || strings.HasSuffix(h, ".hf.co")
}

func isCurationHFMirrorEndpoint(hfBase string) bool {
	u, err := url.Parse(strings.TrimSpace(hfBase))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host != "" && !isCurationHFOriginHost(host)
}

func effectiveCurationMSEndpoint(override string) string {
	cleaned := strings.TrimRight(strings.TrimSpace(override), "/")
	if cleaned == "" || !isCleanASCIIURL(cleaned) {
		return curationDefaultMSBase
	}
	u, err := url.Parse(cleaned)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return curationDefaultMSBase
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
}

func curationPlatformForHost(host, hfOverride string) string {
	lower := strings.ToLower(host)
	switch lower {
	case "huggingface.co", curationHFMirrorHost:
		return "huggingface"
	case "modelscope.cn":
		return "modelscope"
	}
	if u, err := url.Parse(effectiveCurationHFEndpoint(hfOverride)); err == nil && u.Host != "" && lower == strings.ToLower(u.Host) {
		return "huggingface"
	}
	return ""
}

func validateCurationProxyOrigin(raw string) (string, error) {
	bad := func() error {
		return newCurationPrepError("invalid_proxy_origin", curationFailureDetails("proxy", "invalid_proxy_origin"))
	}
	if !isCleanASCIIURL(raw) || strings.ContainsAny(raw, "?#") {
		return "", bad()
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", bad()
	}
	scheme, host := strings.ToLower(u.Scheme), u.Hostname()
	if (scheme != "http" && scheme != "https") || host == "" || u.User != nil || u.Host == "" ||
		strings.Contains(u.Host, "@") || strings.HasSuffix(u.Host, ":") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", bad()
	}
	portNum := 0
	if ps := u.Port(); ps != "" {
		p, pErr := strconv.Atoi(ps)
		if pErr != nil || p < 1 || p > 65535 {
			return "", bad()
		}
		portNum = p
	}
	formatted := strings.ToLower(host)
	if strings.Contains(formatted, ":") {
		formatted = "[" + formatted + "]"
	}
	if portNum > 0 {
		return fmt.Sprintf("%s://%s:%d", scheme, formatted, portNum), nil
	}
	return scheme + "://" + formatted, nil
}

func readCurationTokenEnv(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if !curationEnvNameRE.MatchString(name) {
		return "", newCurationPrepError("invalid_model_source", nil)
	}
	val := os.Getenv(name)
	if !isCleanASCIIURL(val) {
		return "", newCurationPrepError(curationResolveFailed, curationFailureDetails("token", "token_env_missing"))
	}
	return val, nil
}

func extractRawPath(rawURL string) string {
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

func isHexChar(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func decodeValidatedURLParts(parts []string, minLen int) ([]string, error) {
	if len(parts) < minLen || parts[0] != "" {
		return nil, newCurationPrepError("invalid_model_source", nil)
	}
	decoded := make([]string, 0, len(parts)-1)
	for _, rawPart := range parts[1:] {
		for i := 0; i < len(rawPart); i++ {
			if rawPart[i] == '%' && (i+2 >= len(rawPart) || !isHexChar(rawPart[i+1]) || !isHexChar(rawPart[i+2])) {
				return nil, newCurationPrepError("invalid_model_source", nil)
			}
		}
		part, err := url.PathUnescape(rawPart)
		if err != nil || part == "" || part == "." || part == ".." || part != strings.TrimSpace(part) {
			return nil, newCurationPrepError("invalid_model_source", nil)
		}
		for i := 0; i < len(part); i++ {
			c := part[i]
			if c < 32 || c >= 127 || c == '/' || c == '\\' || c == ':' {
				return nil, newCurationPrepError("invalid_model_source", nil)
			}
		}
		decoded = append(decoded, part)
	}
	return decoded, nil
}

func isDirectoryResolvable(host string, decoded []string, kind string) bool {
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

func splitDirTail(tail []string, defaultRef string, allowMSTabs bool) (string, []string, bool) {
	if len(tail) == 0 || (allowMSTabs && len(tail) == 1 && (tail[0] == "files" || tail[0] == "summary")) {
		return defaultRef, nil, true
	}
	if len(tail) >= 2 && tail[0] == "tree" {
		return tail[1], tail[2:], true
	}
	if len(tail) >= 3 && (tail[0] == "blob" || tail[0] == "resolve") {
		return tail[1], tail[2 : len(tail)-1], true
	}
	return "", nil, false
}

func parseCurationResolvableURL(rawURL, kind, hfOverride string) (parsedResolvableURL, error) {
	if kind == "" {
		kind = "auto"
	}
	bad := func() (parsedResolvableURL, error) {
		return parsedResolvableURL{}, newCurationPrepError("invalid_model_source", nil)
	}
	if (kind != "auto" && kind != "gguf" && kind != "ninfer" && kind != "directory") ||
		!isCleanASCIIURL(rawURL) || strings.Contains(rawURL, "#") {
		return bad()
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.Contains(u.Host, "@") {
		return bad()
	}
	host := strings.ToLower(u.Host)
	platform := curationPlatformForHost(host, hfOverride)
	if platform == "" || (strings.Contains(rawURL, "?") && u.RawQuery != "download=true" && u.RawQuery != "download=1") {
		return bad()
	}
	decoded, err := decodeValidatedURLParts(strings.Split(extractRawPath(rawURL), "/"), 3)
	if err != nil {
		return bad()
	}
	var owner, repo, ref, targetKind string
	var sub []string
	var ok bool
	if isDirectoryResolvable(host, decoded, kind) {
		if host == "modelscope.cn" && len(decoded) >= 3 && decoded[0] == "models" {
			ref, sub, ok = splitDirTail(decoded[3:], "master", true)
			owner, repo = decoded[1], decoded[2]
		} else if len(decoded) >= 2 {
			defRef := "main"
			if host == "modelscope.cn" {
				defRef = "master"
			}
			ref, sub, ok = splitDirTail(decoded[2:], defRef, false)
			owner, repo = decoded[0], decoded[1]
		}
		targetKind = "directory"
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
	if targetKind == "gguf" || targetKind == "ninfer" {
		ext := "." + targetKind
		if len(sub) == 0 || !strings.HasSuffix(relPath, ext) || len(sub[len(sub)-1]) <= len(ext) {
			return bad()
		}
	}
	return parsedResolvableURL{
		Platform: platform, Repository: owner + "/" + repo, Ref: ref, Path: relPath, Kind: targetKind,
	}, nil
}

func isCurationModelAssetPath(relPath string) bool {
	name := strings.ToLower(path.Base(relPath))
	ext := strings.ToLower(path.Ext(name))
	if curationAssetExts[ext] || strings.HasSuffix(name, ".index.json") || curationDirConfigFiles[name] {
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
