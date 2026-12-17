package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultCurationResolveTimeout = 30 * time.Second
	maxCurationJSONBodyBytes      = 16 << 20
	maxCurationRedirects          = 20
)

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
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	if port == "" {
		if scheme == "http" {
			port = "80"
		} else if scheme == "https" {
			port = "443"
		}
	}
	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

func cloneResolveBaseTransport(base http.RoundTripper) *http.Transport {
	if tr, ok := base.(*http.Transport); ok && tr != nil {
		return tr.Clone()
	}
	if def, ok := http.DefaultTransport.(*http.Transport); ok && def != nil {
		return def.Clone()
	}
	return &http.Transport{}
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
		validated, err := validateCurationProxyOrigin(req.ProxyOrigin)
		if err != nil {
			return nil, err
		}
		proxyURL, err = url.Parse(validated)
		if err != nil {
			return nil, newCurationPrepError("invalid_proxy_origin", curationFailureDetails("proxy", "invalid_proxy_origin"))
		}
	}
	allowedOrigin := ""
	if u, err := url.Parse(authBase); err == nil {
		allowedOrigin = urlOriginTuple(u)
	}
	checkRedirect := func(nextReq *http.Request, via []*http.Request) error {
		if len(via) >= maxCurationRedirects {
			return errors.New("stopped after 20 redirects")
		}
		if allowedOrigin == "" || urlOriginTuple(nextReq.URL) != allowedOrigin {
			nextReq.Header.Del("Authorization")
		}
		return nil
	}
	var transport http.RoundTripper
	if req.HTTPClient != nil {
		transport = req.HTTPClient.Transport
	}
	bypassProxy := platform == "huggingface" && isCurationHFMirrorEndpoint(authBase)
	if bypassProxy {
		if req.HTTPClient == nil {
			tr := cloneResolveBaseTransport(nil)
			tr.Proxy = nil
			transport = tr
		}
	} else if proxyURL != nil {
		tr := cloneResolveBaseTransport(transport)
		tr.Proxy = http.ProxyURL(proxyURL)
		transport = tr
	}
	return &http.Client{
		Transport:     transport,
		Timeout:       timeout,
		CheckRedirect: checkRedirect,
	}, nil
}

func doCurationRequest(
	ctx context.Context,
	client *http.Client,
	method, rawURL string,
	hdrs http.Header,
	stage string,
) (*http.Response, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.Canceled) {
				return nil, context.Canceled
			}
			return nil, curationResolveErr(stage, classifyCurationNetErr(err))
		}
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
			return nil, context.Canceled
		}
		return nil, curationResolveErr(stage, "transfer_error")
	}
	for k, vals := range hdrs {
		httpReq.Header[k] = append([]string(nil), vals...)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
			return nil, context.Canceled
		}
		return nil, curationResolveErr(stage, classifyCurationNetErr(err))
	}
	return resp, nil
}

func readBodyJSONValue(ctx context.Context, r io.Reader) (any, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxCurationJSONBodyBytes+1))
	if err != nil {
		if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
			return nil, context.Canceled
		}
		return nil, err
	}
	if len(raw) > maxCurationJSONBodyBytes {
		return nil, errors.New("response too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, errors.New("extra data after JSON value")
		}
		return nil, err
	}
	return val, nil
}

func resolveUnpinnedRevision(
	ctx context.Context,
	client *http.Client,
	parsed parsedResolvableURL,
	apiHdrs http.Header,
	hfBase, msBase string,
) (string, error) {
	if parsed.Platform == "huggingface" {
		revURL := fmt.Sprintf("%s/api/models/%s/revision/%s", hfBase, parsed.Repository, quoteCurationURLSegment(parsed.Ref))
		resp, err := doCurationRequest(ctx, client, http.MethodGet, revURL, apiHdrs, "resolve")
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", curationResolveErr("resolve", classifyCurationHTTPStatus(resp.StatusCode))
		}
		val, jErr := readBodyJSONValue(ctx, resp.Body)
		if jErr != nil {
			if errors.Is(jErr, context.Canceled) {
				return "", context.Canceled
			}
			return "", curationResolveErr("resolve", "upstream_http_error")
		}
		obj, _ := val.(map[string]any)
		sha, sOK := obj["sha"].(string)
		if !sOK || !curationRevRE.MatchString(sha) {
			return "", curationResolveErr("resolve", "upstream_http_error")
		}
		return strings.ToLower(sha), nil
	}
	treeURL := curationTreeAPIURL("modelscope", parsed.Repository, parsed.Ref, "", hfBase, msBase)
	resp, err := doCurationRequest(ctx, client, http.MethodGet, treeURL, apiHdrs, "resolve")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", curationResolveErr("resolve", classifyCurationHTTPStatus(resp.StatusCode))
	}
	val, jErr := readBodyJSONValue(ctx, resp.Body)
	if jErr != nil {
		if errors.Is(jErr, context.Canceled) {
			return "", context.Canceled
		}
		return "", curationResolveErr("resolve", "upstream_http_error")
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return "", curationResolveErr("resolve", "upstream_http_error")
	}
	return extractMSRevision(obj, parsed.Path, parsed.Kind == "directory")
}

// ResolveModelURL resolves a HuggingFace or ModelScope GGUF, NInfer, or directory URL to a pinned commit revision,
// matching provisioning/model_resolve.py:resolve_model_url without importing internal/provisioning.
func ResolveModelURL(ctx context.Context, req ModelResolveRequest) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := parseCurationResolvableURL(req.URL, req.Kind, req.HFEndpoint)
	if err != nil {
		return nil, err
	}
	token, err := readCurationTokenEnv(req.TokenEnv)
	if err != nil {
		return nil, err
	}
	hfBase := effectiveCurationHFEndpoint(req.HFEndpoint)
	msBase := effectiveCurationMSEndpoint(req.ModelScopeEndpoint)
	authBase := hfBase
	if parsed.Platform != "huggingface" {
		authBase = msBase
	}
	client, err := buildResolveHTTPClient(req, parsed.Platform, authBase)
	if err != nil {
		return nil, err
	}
	if req.HTTPClient == nil && client.Transport != nil {
		defer client.CloseIdleConnections()
	}
	apiHdrs := http.Header{"Accept": []string{"application/json"}}
	headHdrs := http.Header{"Accept-Encoding": []string{"identity"}}
	if token != "" {
		apiHdrs.Set("Authorization", "Bearer "+token)
		headHdrs.Set("Authorization", "Bearer "+token)
	}
	alreadyPinned := curationRevRE.MatchString(parsed.Ref)
	revision := strings.ToLower(parsed.Ref)
	if !alreadyPinned {
		revision, err = resolveUnpinnedRevision(ctx, client, parsed, apiHdrs, hfBase, msBase)
		if err != nil {
			return nil, err
		}
	}

	if parsed.Kind == "directory" {
		suffix := ""
		if parsed.Path != "" {
			suffix = "/" + quoteCurationURLPath(parsed.Path)
		}
		pinnedURL := fmt.Sprintf("https://%s/%s/tree/%s%s", parsed.host(), parsed.Repository, revision, suffix)
		totalBytes, dirAssets, pErr := probeCurationDirectorySummary(ctx, client, parsed, revision, apiHdrs, hfBase, msBase)
		if pErr != nil {
			return nil, pErr
		}
		nameBase := parsed.Path
		if nameBase == "" {
			nameBase = parsed.Repository
		}
		if idx := strings.LastIndexByte(nameBase, '/'); idx >= 0 {
			nameBase = nameBase[idx+1:]
		}
		return map[string]any{
			"definition": curationResolveDef, "kind": "directory", "platform": parsed.Platform,
			"repository": parsed.Repository, "revision": revision, "path": parsed.Path,
			"pinned_url": pinnedURL, "download_url": pinnedURL, "filename": nameBase,
			"bytes": totalBytes, "directory_assets": dirAssets,
			"already_pinned": alreadyPinned, "model_requests_sent": 0,
		}, nil
	}

	pinnedURL := fmt.Sprintf("https://%s/%s/blob/%s/%s", parsed.host(), parsed.Repository, revision, quoteCurationURLPath(parsed.Path))
	var downloadURL, probeURL string
	if parsed.Platform == "huggingface" {
		downloadURL = fmt.Sprintf("%s/%s/resolve/%s/%s", hfBase, parsed.Repository, revision, quoteCurationURLPath(parsed.Path))
		probeURL = downloadURL
	} else {
		downloadURL = fmt.Sprintf(
			"https://modelscope.cn/api/v1/models/%s/repo?Revision=%s&FilePath=%s",
			parsed.Repository, url.QueryEscape(revision), url.QueryEscape(parsed.Path),
		)
		probeURL = fmt.Sprintf(
			"%s/api/v1/models/%s/repo?Revision=%s&FilePath=%s",
			msBase, parsed.Repository, url.QueryEscape(revision), url.QueryEscape(parsed.Path),
		)
	}
	sizeBytes, pErr := probeCurationContentLength(ctx, client, probeURL, headHdrs)
	if pErr != nil {
		return nil, pErr
	}
	filename := parsed.Path
	if idx := strings.LastIndexByte(filename, '/'); idx >= 0 {
		filename = filename[idx+1:]
	}
	return map[string]any{
		"definition": curationResolveDef, "platform": parsed.Platform, "repository": parsed.Repository,
		"revision": revision, "path": parsed.Path, "pinned_url": pinnedURL,
		"download_url": downloadURL, "filename": filename, "bytes": sizeBytes,
		"already_pinned": alreadyPinned, "model_requests_sent": 0,
	}, nil
}
