package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	localGatewayMaxBodyBytes      = 32 << 20 // 32 MiB
	localGatewayReadHeaderTimeout = 10 * time.Second
	localGatewayIdleTimeout       = 60 * time.Second
	localGatewayDialTimeout       = 2 * time.Second
)

// LocalGatewayOptions configures StartLocalGateway.
type LocalGatewayOptions struct {
	ListenAddr string // defaults to "127.0.0.1:11435" with fallback scan 11436..11445 when empty
}

// LocalGateway serves a loopback-only unified OpenAI-compatible HTTP proxy backed by Service.
type LocalGateway struct {
	service        *Service
	httpServer     *http.Server
	upstreamClient *http.Client
	listener       net.Listener
	port           int
	baseURL        string
	running        atomic.Bool
	closeOnce      sync.Once
}

func isAddrInUseError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "address already in use") || strings.Contains(msg, "only one usage of each socket address")
}

func listenLocalGateway(listenAddr string) (net.Listener, error) {
	trimmed := strings.TrimSpace(listenAddr)
	if trimmed != "" {
		host, _, err := net.SplitHostPort(trimmed)
		if err != nil || !isStrictLoopbackHost(host) {
			return nil, fmt.Errorf("local gateway listen address must be loopback: %q", listenAddr)
		}
		ln, err := net.Listen("tcp", trimmed)
		if err != nil {
			return nil, fmt.Errorf("listen local gateway %s: %w", trimmed, err)
		}
		return ln, nil
	}
	var lastErr error
	for port := LocalGatewayDefaultPort; port <= localGatewayMaxPort; port++ {
		addr := fmt.Sprintf("127.0.0.1:%d", port)
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			return ln, nil
		}
		lastErr = err
		if !isAddrInUseError(err) {
			return nil, fmt.Errorf("listen local gateway %s: %w", addr, err)
		}
	}
	return nil, fmt.Errorf("listen local gateway: ports %d-%d unavailable: %w", LocalGatewayDefaultPort, localGatewayMaxPort, lastErr)
}

// StartLocalGateway binds a loopback-only unified OpenAI HTTP gateway and attaches it to svc.
func StartLocalGateway(svc *Service, opts LocalGatewayOptions) (*LocalGateway, error) {
	if svc == nil {
		return nil, errors.New("core service is required")
	}
	ln, err := listenLocalGateway(opts.ListenAddr)
	if err != nil {
		return nil, err
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
		_ = ln.Close()
		return nil, errors.New("local gateway listener did not bind a loopback TCP address")
	}
	host := "127.0.0.1"
	if tcpAddr.IP.To4() == nil {
		host = "::1"
	}
	gw := &LocalGateway{
		service:  svc,
		listener: ln,
		port:     tcpAddr.Port,
		baseURL:  fmt.Sprintf("http://%s/v1", net.JoinHostPort(host, strconv.Itoa(tcpAddr.Port))),
		upstreamClient: &http.Client{
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: (&net.Dialer{
					Timeout:   localGatewayDialTimeout,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				MaxIdleConns:    16,
				IdleConnTimeout: localGatewayIdleTimeout,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("upstream redirects are not allowed")
			},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", gw.handleHealth)
	mux.HandleFunc("/v1/models", gw.handleModels)
	mux.HandleFunc("/models", gw.handleModels)
	mux.HandleFunc("/v1/chat/completions", gw.handleProxy("/chat/completions"))
	mux.HandleFunc("/v1/completions", gw.handleProxy("/completions"))
	mux.HandleFunc("/v1/embeddings", gw.handleProxy("/embeddings"))

	gw.httpServer = &http.Server{
		Handler:           gw.guardLoopback(mux),
		ReadHeaderTimeout: localGatewayReadHeaderTimeout,
		IdleTimeout:       localGatewayIdleTimeout,
	}
	gw.running.Store(true)
	svc.attachLocalGateway(gw)
	go func() {
		_ = gw.httpServer.Serve(ln)
	}()
	return gw, nil
}

// Port returns the bound loopback TCP port.
func (g *LocalGateway) Port() int {
	if g == nil {
		return 0
	}
	return g.port
}

// BaseURL returns the normalized loopback OpenAI base URL (e.g. http://127.0.0.1:11435/v1).
func (g *LocalGateway) BaseURL() string {
	if g == nil {
		return ""
	}
	return g.baseURL
}

// Running reports whether this gateway instance is actively accepting requests.
func (g *LocalGateway) Running() bool {
	return g != nil && g.running.Load()
}

// Close detaches the gateway from Service and shuts down its HTTP listener.
func (g *LocalGateway) Close(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var closeErr error
	g.closeOnce.Do(func() {
		g.running.Store(false)
		g.service.detachLocalGateway(g)
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
		}
		err := g.httpServer.Shutdown(ctx)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = g.httpServer.Close()
			closeErr = err
		}
		if g.upstreamClient != nil {
			g.upstreamClient.CloseIdleConnections()
		}
	})
	return closeErr
}

func (g *LocalGateway) guardLoopback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.validHost(r.Host) {
			writeGatewayError(w, http.StatusForbidden, "invalid_request_error", "forbidden_host", "forbidden host")
			return
		}
		if !validLoopbackOrigin(r.Header.Get("Origin")) {
			writeGatewayError(w, http.StatusForbidden, "invalid_request_error", "origin_not_allowed", "origin not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *LocalGateway) validHost(hostHeader string) bool {
	if strings.TrimSpace(hostHeader) == "" {
		return false
	}
	host, portStr, err := net.SplitHostPort(hostHeader)
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port != g.port {
		return false
	}
	return isStrictLoopbackHost(host)
}

func validLoopbackOrigin(origin string) bool {
	trimmed := strings.TrimSpace(origin)
	if trimmed == "" {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false
	}
	if !isStrictLoopbackHost(u.Hostname()) {
		return false
	}
	if portStr := u.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return false
		}
	}
	return true
}

func writeGatewayJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeGatewayError(w http.ResponseWriter, status int, errType, code, message string) {
	writeGatewayJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    code,
		},
	})
}

func (g *LocalGateway) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeGatewayError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed")
		return
	}
	st := g.service.GatewayStatus()
	writeGatewayJSON(w, http.StatusOK, struct {
		Status        string        `json:"status"`
		Running       bool          `json:"running"`
		Port          int           `json:"port"`
		BaseURL       string        `json:"base_url"`
		CurrentModel  string        `json:"current_model"`
		CurrentReady  bool          `json:"current_ready"`
		CurrentTarget *GatewayRoute `json:"current_target,omitempty"`
		RouteCount    int           `json:"route_count"`
	}{
		Status:        "ok",
		Running:       true,
		Port:          g.port,
		BaseURL:       g.baseURL,
		CurrentModel:  LocalGatewayCurrentModel,
		CurrentReady:  st.CurrentTarget != nil,
		CurrentTarget: st.CurrentTarget,
		RouteCount:    len(st.Routes),
	})
}

type gatewayModelObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	OwnedBy string `json:"owned_by"`
}

func (g *LocalGateway) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeGatewayError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed")
		return
	}
	routes := g.service.GatewayRoutes()
	data := make([]gatewayModelObject, 0, len(routes)+1)
	data = append(data, gatewayModelObject{
		ID:      LocalGatewayCurrentModel,
		Object:  "model",
		OwnedBy: "inferyard",
	})
	for _, route := range routes {
		data = append(data, gatewayModelObject{
			ID:      route.ModelID,
			Object:  "model",
			OwnedBy: "inferyard",
		})
	}
	writeGatewayJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

func (g *LocalGateway) handleProxy(upstreamSuffix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeGatewayError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, localGatewayMaxBodyBytes)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeGatewayError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "request body exceeds 32 MiB limit")
				return
			}
			writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request_body", "failed to read request body")
			return
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
			writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object")
			return
		}
		rawModel, hasModel := payload["model"]
		var requestedModel string
		if !hasModel || json.Unmarshal(rawModel, &requestedModel) != nil || strings.TrimSpace(requestedModel) == "" {
			writeGatewayError(w, http.StatusBadRequest, "invalid_request_error", "missing_model", "request must include a non-empty model string")
			return
		}
		route, ok := g.service.ResolveGatewayRoute(requestedModel)
		if !ok {
			msg := fmt.Sprintf("Model %q is not running in InferYard Studio. Start it in InferYard Studio or request %q.", strings.TrimSpace(requestedModel), LocalGatewayCurrentModel)
			if strings.TrimSpace(requestedModel) == LocalGatewayCurrentModel {
				msg = "No model service is currently running in InferYard Studio. Start a model in InferYard Studio and retry."
			}
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "model_not_running", msg)
			return
		}
		upstreamBase, ok := normalizeLoopbackHTTPBaseURL(route.BaseURL, false)
		if !ok {
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "invalid_upstream", "upstream service endpoint must be loopback HTTP")
			return
		}
		encodedModel, err := json.Marshal(route.UpstreamModel)
		if err != nil {
			writeGatewayError(w, http.StatusInternalServerError, "server_error", "internal_error", "failed to encode upstream model")
			return
		}
		payload["model"] = encodedModel
		forwardBody, err := json.Marshal(payload)
		if err != nil {
			writeGatewayError(w, http.StatusInternalServerError, "server_error", "internal_error", "failed to encode forwarded request")
			return
		}

		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstreamBase+upstreamSuffix, bytes.NewReader(forwardBody))
		if err != nil {
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "service_unreachable", "failed to construct upstream request")
			return
		}
		copySanitizedUpstreamHeaders(upReq.Header, r.Header)
		upReq.Header.Set("Content-Type", "application/json")

		resp, err := g.upstreamClient.Do(upReq)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			writeGatewayError(w, http.StatusServiceUnavailable, "server_error", "service_unreachable", "upstream model service is unreachable")
			return
		}
		defer resp.Body.Close()

		copyResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		flusher, canFlush := w.(http.Flusher)
		if canFlush {
			flusher.Flush()
		}
		buf := make([]byte, 32*1024)
		for {
			n, readErr := resp.Body.Read(buf)
			if n > 0 {
				if _, writeErr := w.Write(buf[:n]); writeErr != nil {
					return
				}
				if canFlush {
					flusher.Flush()
				}
			}
			if readErr != nil {
				if !errors.Is(readErr, io.EOF) && r.Context().Err() == nil {
					panic(http.ErrAbortHandler)
				}
				return
			}
		}
	}
}

var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func connectionHeaderTokens(h http.Header) map[string]bool {
	var extra map[string]bool
	for _, raw := range h.Values("Connection") {
		for _, tok := range strings.Split(raw, ",") {
			if canonical := http.CanonicalHeaderKey(strings.TrimSpace(tok)); canonical != "" {
				if extra == nil {
					extra = map[string]bool{}
				}
				extra[canonical] = true
			}
		}
	}
	return extra
}

func copySanitizedUpstreamHeaders(dst, src http.Header) {
	connTokens := connectionHeaderTokens(src)
	for k, vals := range src {
		canonical := http.CanonicalHeaderKey(k)
		if hopByHopHeaders[canonical] || connTokens[canonical] {
			continue
		}
		switch canonical {
		case "Authorization", "X-Api-Key", "Host", "Content-Length", "Origin":
			continue
		}
		if strings.HasPrefix(strings.ToLower(canonical), "x-magpie-") {
			continue
		}
		for _, v := range vals {
			dst.Add(canonical, v)
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	connTokens := connectionHeaderTokens(src)
	for k, vals := range src {
		canonical := http.CanonicalHeaderKey(k)
		if hopByHopHeaders[canonical] || connTokens[canonical] {
			continue
		}
		for _, v := range vals {
			dst.Add(canonical, v)
		}
	}
}
