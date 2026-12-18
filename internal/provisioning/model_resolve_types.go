package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// ModelResolve is the strongly typed representation of `model resolve` (`model-resolve.v1`).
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

var (
	errInvalidModelResolve = errors.New("invalid model resolve result")
	resolveHex40Re         = regexp.MustCompile(`^[0-9a-f]{40}$`)
	resolveRepoPartRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func validResolveRepo(repo string) bool {
	parts := strings.Split(repo, "/")
	return len(parts) == 2 && resolveRepoPartRe.MatchString(parts[0]) && resolveRepoPartRe.MatchString(parts[1])
}

func validResolveSubpath(filePath string) bool {
	if filePath == "" {
		return true
	}
	if strings.HasPrefix(filePath, "/") || strings.HasSuffix(filePath, "/") || strings.Contains(filePath, "\\") {
		return false
	}
	for part := range strings.SplitSeq(filePath, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func validResolvePath(filePath string) bool {
	if filePath == "" || !validResolveSubpath(filePath) || (!strings.HasSuffix(filePath, ".gguf") && !strings.HasSuffix(filePath, ".ninfer")) {
		return false
	}
	base := path.Base(filePath)
	if strings.HasSuffix(base, ".ninfer") {
		return len(base) > len(".ninfer")
	}
	return len(base) > len(".gguf")
}

func parseResolveHTTPSHost(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return "", false
	}
	return strings.ToLower(u.Host), true
}

func configuredHFEndpointHost() string {
	raw := strings.TrimRight(strings.TrimSpace(os.Getenv("HF_ENDPOINT")), "/")
	if raw == "" {
		return ""
	}
	host, ok := parseResolveHTTPSHost(raw)
	if !ok {
		return ""
	}
	return host
}

func validResolveHost(platform, rawURL string) bool {
	host, ok := parseResolveHTTPSHost(rawURL)
	if !ok {
		return false
	}
	return (platform == "huggingface" && host == "huggingface.co") ||
		(platform == "modelscope" && host == "modelscope.cn")
}

func validResolveDownloadHost(platform, rawURL string) bool {
	host, ok := parseResolveHTTPSHost(rawURL)
	if !ok {
		return false
	}
	if platform == "modelscope" {
		return host == "modelscope.cn"
	}
	if platform != "huggingface" {
		return false
	}
	if host == "huggingface.co" || host == "hf-mirror.com" {
		return true
	}
	envHost := configuredHFEndpointHost()
	return envHost != "" && host == envHost
}

// Validate checks ModelResolve identity, host, path, and URL invariants.
func (r ModelResolve) Validate() error {
	if r.Definition != ModelResolveDefinition || r.ModelRequestsSent != 0 {
		return errInvalidModelResolve
	}
	if r.Bytes != nil && *r.Bytes < 1 {
		return errInvalidModelResolve
	}
	if r.Kind != "" && r.Kind != "gguf" && r.Kind != "ninfer" && r.Kind != "directory" {
		return errInvalidModelResolve
	}
	if !validResolveRepo(r.Repository) || !resolveHex40Re.MatchString(r.Revision) || strings.Contains(r.PinnedURL, "?") {
		return errInvalidModelResolve
	}
	if !validResolveHost(r.Platform, r.PinnedURL) || !validResolveDownloadHost(r.Platform, r.DownloadURL) {
		return errInvalidModelResolve
	}
	if r.Kind == "directory" {
		if !validResolveSubpath(r.Path) || strings.TrimSpace(r.Filename) == "" ||
			!strings.Contains(r.PinnedURL, "/"+r.Repository+"/tree/"+r.Revision) {
			return errInvalidModelResolve
		}
		return nil
	}
	if !validResolvePath(r.Path) || r.Filename != path.Base(r.Path) ||
		!strings.Contains(r.PinnedURL, "/"+r.Repository+"/blob/"+r.Revision+"/") {
		return errInvalidModelResolve
	}
	return nil
}

// ModelResolveFromMap converts a ResolveModelURL details map directly into a validated ModelResolve struct.
func ModelResolveFromMap(details map[string]any) (ModelResolve, error) {
	if details == nil {
		return ModelResolve{}, errInvalidModelResolve
	}
	def, _ := details["definition"].(string)
	kind, _ := details["kind"].(string)
	plat, _ := details["platform"].(string)
	repo, _ := details["repository"].(string)
	rev, _ := details["revision"].(string)
	filePath, _ := details["path"].(string)
	pinnedURL, _ := details["pinned_url"].(string)
	downloadURL, _ := details["download_url"].(string)
	filename, _ := details["filename"].(string)
	alreadyPinned, okPinned := details["already_pinned"].(bool)
	if !okPinned {
		return ModelResolve{}, errInvalidModelResolve
	}
	var bytesPtr *int64
	if rawBytes, exists := details["bytes"]; exists && rawBytes != nil {
		switch b := rawBytes.(type) {
		case int64:
			v := b
			bytesPtr = &v
		case int:
			v := int64(b)
			bytesPtr = &v
		case *int64:
			if b != nil {
				v := *b
				bytesPtr = &v
			}
		case json.Number:
			if strings.ContainsAny(string(b), ".eE") {
				return ModelResolve{}, errInvalidModelResolve
			}
			n, err := strconv.ParseInt(string(b), 10, 64)
			if err != nil {
				return ModelResolve{}, errInvalidModelResolve
			}
			bytesPtr = &n
		default:
			return ModelResolve{}, errInvalidModelResolve
		}
	}
	reqSent := 0
	if rawReq, exists := details["model_requests_sent"]; exists {
		switch n := rawReq.(type) {
		case int:
			reqSent = n
		case int64:
			reqSent = int(n)
		case json.Number:
			v, err := strconv.ParseInt(string(n), 10, 64)
			if err != nil {
				return ModelResolve{}, errInvalidModelResolve
			}
			reqSent = int(v)
		default:
			return ModelResolve{}, errInvalidModelResolve
		}
	}
	out := ModelResolve{
		Definition:        def,
		Kind:              kind,
		Platform:          plat,
		Repository:        repo,
		Revision:          rev,
		Path:              filePath,
		PinnedURL:         pinnedURL,
		DownloadURL:       downloadURL,
		Filename:          filename,
		Bytes:             bytesPtr,
		AlreadyPinned:     alreadyPinned,
		ModelRequestsSent: reqSent,
	}
	if err := out.Validate(); err != nil {
		return ModelResolve{}, err
	}
	return out, nil
}

// ResolveModelURLTyped resolves a HuggingFace or ModelScope URL directly into a validated ModelResolve struct.
func ResolveModelURLTyped(ctx context.Context, opts ModelResolveOptions) (ModelResolve, error) {
	details, err := ResolveModelURL(ctx, opts)
	if err != nil {
		return ModelResolve{}, err
	}
	return ModelResolveFromMap(details)
}
