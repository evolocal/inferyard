package extensions

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

const judgeMaxBodyBytes = 4 << 20

// JudgeProxyConfig configures a temporary loopback chat-completions proxy for judge calls.
type JudgeProxyConfig struct {
	UpstreamURL string            // e.g. http://127.0.0.1:8080/v1 or http://127.0.0.1:8080
	APIKey      string            // optional upstream bearer key, never returned to caller
	Model       string            // optional forced model field override in JSON body
	Transport   http.RoundTripper // optional for tests
}

// JudgeProxy is a loopback-only HTTP proxy restricted to POST /v1/chat/completions.
type JudgeProxy struct {
	baseURL, token, model string
	proxy                 *httputil.ReverseProxy
	server                *http.Server
	cancel                context.CancelFunc
	serveDone             chan struct{}
	closeOnce             sync.Once
}

// StartJudgeProxy starts a loopback-only proxy bound to runCtx with a random bearer token.
func StartJudgeProxy(runCtx context.Context, cfg JudgeProxyConfig) (*JudgeProxy, error) {
	if runCtx == nil {
		runCtx = context.Background()
	}
	if err := runCtx.Err(); err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(cfg.UpstreamURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("invalid judge proxy upstream url")
	}
	u.Path = strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1/chat/completions"), "/v1") + "/v1/chat/completions"
	u.RawPath, u.User = "", nil
	var rawToken [32]byte
	_, _ = rand.Read(rawToken[:])
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(runCtx)
	p := &JudgeProxy{
		baseURL: "http://" + ln.Addr().String() + "/v1", token: hex.EncodeToString(rawToken[:]),
		model: strings.TrimSpace(cfg.Model), cancel: cancel, serveDone: make(chan struct{}),
		proxy: &httputil.ReverseProxy{
			Transport: cfg.Transport, FlushInterval: -1,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = u.Scheme, u.Host, u.Host
				pr.Out.URL.Path, pr.Out.URL.RawPath, pr.Out.URL.RawQuery = u.Path, "", u.RawQuery
				pr.Out.Header.Del("Authorization")
				if key := strings.TrimSpace(cfg.APIKey); key != "" {
					pr.Out.Header.Set("Authorization", "Bearer "+key)
				}
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
				http.Error(w, "upstream error", http.StatusBadGateway)
			},
		},
	}
	p.server = &http.Server{Handler: http.HandlerFunc(p.judgeServeHTTP), ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { defer close(p.serveDone); _ = p.server.Serve(ln) }()
	go func() { <-ctx.Done(); _ = p.Close() }()
	if err := runCtx.Err(); err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

// BaseURL returns the loopback OpenAI-compatible base URL ("http://127.0.0.1:<port>/v1").
func (p *JudgeProxy) BaseURL() string { return p.baseURL }

// Token returns the 64-character hex bearer token required by the proxy.
func (p *JudgeProxy) Token() string { return p.token }

// Close cancels in-flight upstream requests and gracefully shuts down the loopback server.
func (p *JudgeProxy) Close() error {
	if p == nil {
		return nil
	}
	p.closeOnce.Do(func() {
		p.cancel()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if err := p.server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = p.server.Close()
		}
		<-p.serveDone
	})
	return nil
}

func (p *JudgeProxy) judgeServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(got), []byte(p.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, judgeMaxBodyBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	} else if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if p.model != "" {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
			http.Error(w, "invalid json request body", http.StatusBadRequest)
			return
		}
		payload["model"], _ = json.Marshal(p.model)
		body, _ = json.Marshal(payload)
	}
	r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(strings.NewReader(string(body))), int64(len(body)), nil
	r.Header.Del("Content-Length")
	p.proxy.ServeHTTP(w, r)
}
