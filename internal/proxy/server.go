package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/logging"
)

const (
	maxRequestBodyBytes  = 64 << 20 // 64 MiB for 256K-token prompts.
	maxResponseBodyBytes = 64 << 20
	maxHistoryEntries    = 64
	readHeaderTimeout    = 15 * time.Second
	idleTimeout          = 2 * time.Minute
	dialTimeout          = 15 * time.Second
)

// Server is a loopback observing HTTP proxy for OpenAI-compatible Chat and Responses APIs.
type Server struct {
	cfg            Config
	upstreamOrigin string
	authToken      string
	listener       net.Listener
	httpServer     *http.Server
	client         *http.Client
	ownedTransport *http.Transport
	port           int
	baseURL        string
	monoOrigin     time.Time

	// 0 = auto-detect, 1 = supported, -1 = unsupported (bridge to chat).
	responsesSupport atomic.Int32
	closeOnce        sync.Once

	mu                      sync.Mutex
	turns                   []TurnRecord
	protocolModes           []ProtocolMode
	protocolModeSeen        map[ProtocolMode]struct{}
	primaryCount            int
	hasPrevPrimary          bool
	prevPrimaryPromptTokens int64
	prevPrimaryReqBytes     int64
	prevPrimaryCanonical    []byte
	responseHistory         map[string][]any
	responseHistoryOrder    []string
	turnsLogErrCount        int
	lastTurnsLogErr         error
}

// Start binds an ephemeral loopback port on 127.0.0.1:0 and serves the observing proxy.
func Start(ctx context.Context, cfg Config) (*Server, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	upstreamOrigin, err := normalizeUpstreamOrigin(cfg.UpstreamBaseURL)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(cfg.AuthToken)
	if token == "" {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("generate proxy auth token: %w", err)
		}
		token = hex.EncodeToString(buf)
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen proxy on 127.0.0.1:0: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
		_ = ln.Close()
		return nil, errors.New("proxy listener did not bind a loopback TCP address")
	}

	client := cfg.HTTPClient
	var ownedTransport *http.Transport
	if client == nil {
		ownedTransport = &http.Transport{
			Proxy:                 nil, // Never inherit proxy env vars for loopback upstream.
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		client = &http.Client{
			Transport: ownedTransport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	s := &Server{
		cfg:              cfg,
		upstreamOrigin:   upstreamOrigin,
		authToken:        token,
		listener:         ln,
		client:           client,
		ownedTransport:   ownedTransport,
		port:             tcpAddr.Port,
		baseURL:          fmt.Sprintf("http://127.0.0.1:%d/v1", tcpAddr.Port),
		monoOrigin:       time.Now(),
		protocolModeSeen: make(map[ProtocolMode]struct{}),
		responseHistory:  make(map[string][]any),
	}
	if cfg.UpstreamSupportsResponses != nil {
		if *cfg.UpstreamSupportsResponses {
			s.responsesSupport.Store(1)
		} else {
			s.responsesSupport.Store(-1)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/v1/models", s.handleModels)
	mux.HandleFunc("/v1/tokenize", s.handleTokenize)
	mux.HandleFunc("/v1/chat/completions", s.handleChatCompletions)
	mux.HandleFunc("/v1/responses", s.handleResponses)

	s.httpServer = &http.Server{
		Handler:           s.guardSecurity(mux),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
	listenAddr := ln.Addr().String()
	go func() {
		if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Component("proxy").Error("http_server_failed", "addr", listenAddr, "error", err)
		}
	}()
	return s, nil
}

// BaseURL returns the proxy OpenAI-compatible base URL (http://127.0.0.1:<port>/v1).
func (s *Server) BaseURL() string {
	if s == nil {
		return ""
	}
	return s.baseURL
}

// AuthToken returns the bearer/API-key token required for /v1/* endpoints.
func (s *Server) AuthToken() string {
	if s == nil {
		return ""
	}
	return s.authToken
}

// Port returns the bound loopback TCP port.
func (s *Server) Port() int {
	if s == nil {
		return 0
	}
	return s.port
}

// Turns returns a deep-copied snapshot of all finalized turns in completion order.
func (s *Server) Turns() []TurnRecord {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TurnRecord, len(s.turns))
	for i, rec := range s.turns {
		out[i] = cloneTurnRecord(rec)
	}
	return out
}

// ProtocolModes returns the deduplicated protocol modes observed so far in order of first use.
func (s *Server) ProtocolModes() []ProtocolMode {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ProtocolMode(nil), s.protocolModes...)
}

// TurnsLogErrorCount returns the number of turns whose TurnsLogPath append failed.
func (s *Server) TurnsLogErrorCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnsLogErrCount
}

// LastTurnsLogError returns the most recent TurnsLogPath append error, if any.
func (s *Server) LastTurnsLogError() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastTurnsLogErr
}

// Close gracefully shuts down the loopback proxy server.
func (s *Server) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
		}
		if err := s.httpServer.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = s.httpServer.Close()
			closeErr = err
		}
		if s.ownedTransport != nil {
			s.ownedTransport.CloseIdleConnections()
		}
	})
	return closeErr
}

// ProbeResponsesSupport checks whether a loopback upstream exposes POST /v1/responses.
func ProbeResponsesSupport(ctx context.Context, upstreamBaseURL string, client *http.Client) bool {
	origin, err := normalizeUpstreamOrigin(upstreamBaseURL)
	if err != nil {
		return false
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	if client == nil {
		client = &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				Proxy:       nil,
				DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/v1/responses", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		return false
	}
	return resp.StatusCode >= 200 && resp.StatusCode < 500
}

func (s *Server) nowMonoNS() int64 {
	return time.Since(s.monoOrigin).Nanoseconds()
}

func (s *Server) guardSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, portStr, err := net.SplitHostPort(strings.TrimSpace(r.Host))
		port, pErr := strconv.Atoi(portStr)
		if err != nil || pErr != nil || port != s.port || !isLoopbackHost(host) {
			writeProxyError(w, http.StatusForbidden, "invalid_request_error", "forbidden_host", "forbidden host")
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
			if !isAllowedLoopbackOrigin(origin) {
				writeProxyError(w, http.StatusForbidden, "invalid_request_error", "origin_not_allowed", "origin not allowed")
				return
			}
		}
		if r.URL.Path != "/health" && !s.isAuthorized(r) {
			writeProxyError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isAuthorized(r *http.Request) bool {
	expected := []byte(s.authToken)
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if scheme, tok, ok := strings.Cut(auth, " "); ok && strings.EqualFold(scheme, "bearer") {
			tok = strings.TrimSpace(tok)
			if subtle.ConstantTimeCompare([]byte(tok), expected) == 1 {
				return true
			}
		}
	}
	if key := strings.TrimSpace(r.Header.Get("X-Api-Key")); key != "" {
		if subtle.ConstantTimeCompare([]byte(key), expected) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"port":     s.port,
		"base_url": s.baseURL,
	})
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	upReq, err := s.newUpstreamRequest(r.Context(), http.MethodGet, "/v1/models", nil, r.Header)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_error", err.Error())
		return
	}
	resp, err := s.client.Do(upReq)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_unreachable", err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_redirect", "upstream redirects are not allowed")
		return
	}
	_ = forwardBoundedResponse(w, resp)
}

func (s *Server) handleTokenize(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	body, ok := readRequestBody(w, r)
	if !ok {
		return
	}
	resp, err := s.doUpstreamPost(r.Context(), "/tokenize", body, r.Header)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_unreachable", err.Error())
		return
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		resp, err = s.doUpstreamPost(r.Context(), "/v1/tokenize", body, r.Header)
		if err != nil {
			writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_unreachable", err.Error())
			return
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_redirect", "upstream redirects are not allowed")
		return
	}
	_ = forwardBoundedResponse(w, resp)
}
