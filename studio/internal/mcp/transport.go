package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/logging"
	"inferyard/studio/internal/core"
)

const (
	EndpointEnvVar              = "INFERYARD_STUDIO_MCP_ENDPOINT"
	EndpointFileName            = "mcp-endpoint.json"
	MCPHTTPPath                 = "/mcp"
	DeepLinkHTTPPath            = "/deeplink"
	maxRPCBodyBytes             = 4 << 20
	maxDeepLinkBodyBytes        = 8 << 10
	maxBridgeResponseBytes      = 32 << 20
	maxConcurrentRequests       = 32
	defaultEOFDrainTimeout      = 2 * time.Second
	cancelWaitTimeout           = 2 * time.Second
	bridgeResponseHeaderTimeout = 30 * time.Second
	bridgeClientTimeout         = 2 * time.Minute
)

var errStdinLineTooLarge = errors.New("stdin JSON-RPC message exceeds maximum size")

type EndpointRecord struct {
	Version   string `json:"version"`
	PID       int    `json:"pid"`
	URL       string `json:"url"`
	Token     string `json:"token"`
	ConfigDir string `json:"config_dir"`
	StartedAt string `json:"started_at"`
}

func resolveEndpointPath(explicit, configDir string) (string, error) {
	for _, p := range []string{explicit, os.Getenv(EndpointEnvVar)} {
		if t := strings.TrimSpace(p); t != "" {
			return filepath.Clean(t), nil
		}
	}
	if configDir != "" {
		return filepath.Join(configDir, EndpointFileName), nil
	}
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "InferYard Studio", EndpointFileName), err
}
func isLoopbackHost(h string) bool {
	return slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, strings.ToLower(h))
}

func WriteEndpointRecord(path string, rec EndpointRecord) error {
	if st, err := os.Lstat(path); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to write MCP endpoint through symlink: %s", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err = os.Chmod(tmpName, 0o600); err == nil {
		if _, err = tmp.Write(append(raw, '\n')); err == nil {
			err = tmp.Sync()
		}
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
	}
	return err
}

func ReadEndpointRecord(path string) (EndpointRecord, error) {
	var rec EndpointRecord
	st, err := os.Lstat(path)
	if err != nil {
		return rec, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return rec, fmt.Errorf("refusing to read MCP endpoint symlink: %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return rec, fmt.Errorf("invalid MCP endpoint file: %w", err)
	}
	if strings.TrimSpace(rec.URL) == "" || strings.TrimSpace(rec.Token) == "" {
		return rec, errors.New("incomplete MCP endpoint record")
	}
	u, err := url.Parse(strings.TrimSpace(rec.URL))
	if err != nil || u.Scheme != "http" || u.User != nil || u.Host == "" {
		return rec, errors.New("MCP endpoint URL must use http on loopback")
	}
	if !isLoopbackHost(u.Hostname()) {
		return rec, fmt.Errorf("refusing non-loopback MCP endpoint host: %s", u.Hostname())
	}
	return rec, nil
}

type ServerOptions struct{ EndpointPath, ListenAddr string }
type LocalServer struct {
	handler      *Handler
	httpServer   *http.Server
	port         int
	token        string
	endpointPath string
	record       EndpointRecord
	closeOnce    sync.Once
	deepLinkMu   sync.RWMutex
	onDeepLink   func(string)
}

func (s *LocalServer) SetDeepLinkHandler(fn func(string)) {
	if s == nil {
		return
	}
	s.deepLinkMu.Lock()
	s.onDeepLink = fn
	s.deepLinkMu.Unlock()
}

func StartLocalServer(svc *core.Service, opts ServerOptions) (*LocalServer, error) {
	if svc == nil {
		return nil, errors.New("core service is required")
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("generate MCP token: %w", err)
	}
	listenAddr := strings.TrimSpace(opts.ListenAddr)
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen local MCP server: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ep, _ := resolveEndpointPath(opts.EndpointPath, svc.ConfigDir())
	rec := EndpointRecord{
		Version: core.Version, PID: os.Getpid(), URL: fmt.Sprintf("http://127.0.0.1:%d%s", port, MCPHTTPPath),
		Token: hex.EncodeToString(buf), ConfigDir: svc.ConfigDir(), StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	srv := &LocalServer{handler: NewHandler(svc), port: port, token: rec.Token, endpointPath: ep, record: rec}
	mux := http.NewServeMux()
	mux.HandleFunc(MCPHTTPPath, srv.handleMCP)
	mux.HandleFunc(DeepLinkHTTPPath, srv.handleDeepLink)
	srv.httpServer = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	if err := WriteEndpointRecord(ep, rec); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("write MCP endpoint record: %w", err)
	}
	boundAddr := ln.Addr().String()
	go func() {
		if err := srv.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logging.Component("mcp").Error("http_server_failed", "addr", boundAddr, "error", err)
		}
	}()
	return srv, nil
}

func (s *LocalServer) Endpoint() EndpointRecord { return s.record }

func (s *LocalServer) Close(ctx context.Context) error {
	var closeErr error
	s.closeOnce.Do(func() {
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
		}
		err1 := s.httpServer.Shutdown(ctx)
		var err2 error
		if rec, err := ReadEndpointRecord(s.endpointPath); err == nil && rec.PID == s.record.PID && rec.Token == s.record.Token {
			if rErr := os.Remove(s.endpointPath); rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
				err2 = rErr
			}
		}
		if closeErr = err2; err1 != nil && !errors.Is(err1, http.ErrServerClosed) {
			closeErr = err1
		}
	})
	return closeErr
}

func (s *LocalServer) checkLocalAuth(w http.ResponseWriter, r *http.Request) bool {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(r.Host))
	if port, pErr := strconv.Atoi(portStr); err != nil || pErr != nil || port != s.port || !isLoopbackHost(host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return false
	}
	if strings.TrimSpace(r.Header.Get("Origin")) != "" {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return false
	}
	if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "Bearer ") || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(auth[7:])), []byte(s.token)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="inferyard-studio-mcp"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func (s *LocalServer) handleDeepLink(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDeepLinkBodyBytes))
	if err != nil {
		http.Error(w, "invalid deeplink body", http.StatusBadRequest)
		return
	}
	var payload struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(payload.URL)), "inferyard://") {
		http.Error(w, "invalid deeplink url", http.StatusBadRequest)
		return
	}
	s.deepLinkMu.RLock()
	fn := s.onDeepLink
	s.deepLinkMu.RUnlock()
	if fn == nil {
		http.Error(w, "deeplink handler unavailable", http.StatusServiceUnavailable)
		return
	}
	fn(strings.TrimSpace(payload.URL))
	w.WriteHeader(http.StatusNoContent)
}

// ForwardDeepLink delivers a deep link to an already-running Studio instance for the same config dir.
func ForwardDeepLink(ctx context.Context, configDir, rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(strings.ToLower(trimmed), "inferyard://") {
		return false
	}
	ep, err := resolveEndpointPath("", configDir)
	if err != nil {
		return false
	}
	rec, err := ReadEndpointRecord(ep)
	if err != nil {
		return false
	}
	u, err := url.Parse(rec.URL)
	if err != nil {
		return false
	}
	u.Path = DeepLinkHTTPPath
	body, err := json.Marshal(map[string]string{"url": trimmed})
	if err != nil {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+rec.Token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}

func (s *LocalServer) handleMCP(w http.ResponseWriter, r *http.Request) {
	if !s.checkLocalAuth(w, r) {
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	reqProto := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	if reqProto != "" && !isSupportedProtocolVersion(reqProto) {
		http.Error(w, "unsupported MCP-Protocol-Version", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRPCBodyBytes))
	if err != nil {
		code, msg := http.StatusBadRequest, "failed to read request body"
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			code, msg = http.StatusRequestEntityTooLarge, "request body too large"
		}
		http.Error(w, msg, code)
		return
	}
	reply, isInit, negotiated := s.handler.HandlePayload(r.Context(), body)
	if !isInit && reqProto != "" {
		negotiated = reqProto
	}
	w.Header().Set("MCP-Protocol-Version", negotiated)
	if len(reply) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(reply)
}

type BridgeOptions struct{ EndpointPath string }
type StdioBridge struct {
	endpointPath    string
	client          *http.Client
	maxRespBytes    int64
	eofDrainTimeout time.Duration
	mu              sync.Mutex
	cached          *EndpointRecord
	protocolVer     string
}
type onlineHTTPError string

func (e onlineHTTPError) Error() string { return string(e) }

func NewStdioBridge(opts BridgeOptions) (*StdioBridge, error) {
	path, err := resolveEndpointPath(opts.EndpointPath, "")
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          maxConcurrentRequests,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: bridgeResponseHeaderTimeout,
	}
	return &StdioBridge{
		endpointPath: path, maxRespBytes: maxBridgeResponseBytes, eofDrainTimeout: defaultEOFDrainTimeout,
		client: &http.Client{
			Transport:     tr,
			Timeout:       bridgeClientTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func RunStdioBridge(ctx context.Context, opts BridgeOptions, stdin io.Reader, stdout, stderr io.Writer) error {
	b, err := NewStdioBridge(opts)
	if err != nil {
		return err
	}
	return b.Serve(ctx, stdin, stdout, stderr)
}
func RunStdioDirect(ctx context.Context, handler *Handler, in io.Reader, out io.Writer) error {
	return runStdioDirectWithTimeout(ctx, handler, in, out, defaultEOFDrainTimeout)
}
func runStdioDirectWithTimeout(ctx context.Context, handler *Handler, in io.Reader, out io.Writer, eofDrain time.Duration) error {
	if handler == nil {
		return errors.New("mcp handler is required")
	}
	return serveStdio(ctx, func(reqCtx context.Context, p []byte) []byte { r, _, _ := handler.HandlePayload(reqCtx, p); return r }, eofDrain, in, out, nil, "")
}
func (b *StdioBridge) Serve(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) error {
	return serveStdio(ctx, b.Dispatch, b.eofDrainTimeout, stdin, stdout, stderr, "inferyard-studio mcp")
}

func (b *StdioBridge) Dispatch(ctx context.Context, payload []byte) []byte {
	reply, err := b.forwardWithReconnect(ctx, payload)
	if err == nil {
		return reply
	}
	var onlineErr onlineHTTPError
	if errors.As(err, &onlineErr) {
		return bridgeErrorPayload(payload, -32000, string(onlineErr))
	}
	fallback, isInit, negotiated := NewOfflineHandler(fmt.Sprintf("endpoint %s: %v", b.endpointPath, err)).HandlePayload(ctx, payload)
	if isInit {
		b.setProtocolVersion(negotiated)
	}
	return fallback
}

func (b *StdioBridge) forwardWithReconnect(ctx context.Context, payload []byte) ([]byte, error) {
	isInit := payloadHasInitialize(payload)
	rec, fromCache, err := b.loadEndpoint(false)
	if err != nil {
		return nil, err
	}
	var oe onlineHTTPError
	reply, err := b.post(ctx, rec, payload, isInit)
	if err == nil || errors.As(err, &oe) {
		return reply, err
	}
	if fromCache {
		if rec2, _, rErr := b.loadEndpoint(true); rErr != nil {
			err = rErr
		} else if rec2.URL != rec.URL || rec2.Token != rec.Token {
			if reply, err = b.post(ctx, rec2, payload, isInit); err == nil || errors.As(err, &oe) {
				return reply, err
			}
		}
	}
	b.mu.Lock()
	b.cached = nil
	b.mu.Unlock()
	return nil, err
}

func (b *StdioBridge) loadEndpoint(force bool) (EndpointRecord, bool, error) {
	b.mu.Lock()
	if !force && b.cached != nil {
		rec := *b.cached
		b.mu.Unlock()
		return rec, true, nil
	}
	b.mu.Unlock()
	rec, err := ReadEndpointRecord(b.endpointPath)
	if err == nil {
		b.mu.Lock()
		b.cached = &rec
		b.mu.Unlock()
	}
	return rec, false, err
}

func (b *StdioBridge) setProtocolVersion(ver string) {
	if isSupportedProtocolVersion(ver) {
		b.mu.Lock()
		b.protocolVer = ver
		b.mu.Unlock()
	}
}

func (b *StdioBridge) post(ctx context.Context, rec EndpointRecord, payload []byte, isInit bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rec.URL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+rec.Token)
	if !isInit {
		b.mu.Lock()
		if b.protocolVer != "" {
			req.Header.Set("MCP-Protocol-Version", b.protocolVer)
		}
		b.mu.Unlock()
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	expectsReply := payloadExpectsReply(payload)
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("studio MCP rejected authentication (HTTP %d)", resp.StatusCode)
		}
		if !expectsReply {
			return nil, nil
		}
		return nil, onlineHTTPError(fmt.Sprintf("studio MCP returned empty HTTP %d response", resp.StatusCode))
	}
	limit := int64(maxBridgeResponseBytes)
	if b.maxRespBytes > 0 {
		limit = b.maxRespBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, onlineHTTPError(fmt.Sprintf("studio MCP response exceeded bridge limit (%d bytes)", limit))
	}
	if resp.StatusCode != http.StatusOK {
		detail := strings.TrimSpace(string(body))
		if detail == "" {
			detail = http.StatusText(resp.StatusCode)
		}
		return nil, onlineHTTPError(fmt.Sprintf("studio MCP HTTP %d: %s", resp.StatusCode, detail))
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		if !expectsReply {
			return nil, nil
		}
		return nil, onlineHTTPError("studio MCP returned empty HTTP 200 response")
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, trimmed); err != nil {
		return nil, onlineHTTPError("studio MCP returned invalid JSON response")
	}
	out := compacted.Bytes()
	if len(out) == 0 || (out[0] != '{' && out[0] != '[') {
		return nil, onlineHTTPError("studio MCP returned non-JSON-RPC response")
	}
	if isInit {
		b.setProtocolVersion(strings.TrimSpace(resp.Header.Get("MCP-Protocol-Version")))
	}
	return out, nil
}

func decodeRequests(payload []byte) ([]rpcRequest, bool, bool) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil, false, false
	}
	if trimmed[0] == '[' {
		var batch []rpcRequest
		return batch, true, json.Unmarshal(trimmed, &batch) == nil
	}
	var req rpcRequest
	err := json.Unmarshal(trimmed, &req)
	return []rpcRequest{req}, false, err == nil
}

func payloadHasInitialize(payload []byte) bool {
	reqs, _, ok := decodeRequests(payload)
	return ok && slices.ContainsFunc(reqs, func(r rpcRequest) bool { return r.Method == "initialize" })
}

func payloadExpectsReply(payload []byte) bool {
	reqs, _, ok := decodeRequests(payload)
	if !ok {
		return len(bytes.TrimSpace(payload)) > 0
	}
	return slices.ContainsFunc(reqs, func(r rpcRequest) bool { return hasRPCID(r.ID) })
}

func bridgeErrorPayload(payload []byte, code int, msg string) []byte {
	reqs, isBatch, ok := decodeRequests(payload)
	if !ok {
		return marshalRPC(rpcErrorResponse(nil, code, msg))
	}
	var replies []rpcResponse
	for _, item := range reqs {
		if hasRPCID(item.ID) {
			replies = append(replies, *rpcErrorResponse(item.ID, code, msg))
		}
	}
	if len(replies) == 0 {
		return nil
	}
	if !isBatch {
		return marshalRPC(replies[0])
	}
	return marshalRPC(replies)
}

func waitWG(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func serveStdio(ctx context.Context, dispatch func(context.Context, []byte) []byte, eofDrain time.Duration, in io.Reader, out, stderr io.Writer, logPrefix string) error {
	if in == nil || out == nil {
		return errors.New("stdin and stdout are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if eofDrain <= 0 {
		eofDrain = defaultEOFDrainTimeout
	}
	reqCtx, reqCancel := context.WithCancel(ctx)
	defer reqCancel()

	var writeMu sync.Mutex
	var wg sync.WaitGroup
	sem, writeErrCh := make(chan struct{}, maxConcurrentRequests), make(chan error, 1)
	writeLine := func(b []byte, force bool) {
		writeMu.Lock()
		var err error
		if force || reqCtx.Err() == nil {
			_, err = out.Write(append(bytes.Clone(b), '\n'))
		}
		writeMu.Unlock()
		if err != nil && !force {
			select {
			case writeErrCh <- err:
			default:
			}
			reqCancel()
		}
	}
	lines, scanErr := make(chan []byte, 1), make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 64*1024), maxRPCBodyBytes)
		for sc.Scan() {
			if p := bytes.Clone(bytes.TrimSpace(sc.Bytes())); len(p) > 0 {
				select {
				case lines <- p:
				case <-reqCtx.Done():
					close(lines)
					return
				}
			}
		}
		if err := sc.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				err = errStdinLineTooLarge
			}
			scanErr <- err
		}
		close(lines)
	}()

	var retErr error
	drain := false
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case retErr = <-writeErrCh:
			break loop
		case p, ok := <-lines:
			if !ok {
				select {
				case err := <-scanErr:
					if errors.Is(err, errStdinLineTooLarge) {
						writeLine(marshalRPC(rpcErrorResponse(nil, -32600, err.Error())), true)
					}
					if stderr != nil {
						_, _ = fmt.Fprintf(stderr, "%s: read stdin: %v\n", logPrefix, err)
					}
					retErr = err
				default:
					drain = true
				}
				break loop
			}
			select {
			case sem <- struct{}{}:
				wg.Add(1)
				go func(p []byte) {
					defer func() { <-sem; wg.Done() }()
					if reply := dispatch(reqCtx, p); len(reply) > 0 {
						writeLine(reply, false)
					}
				}(p)
			case <-reqCtx.Done():
			}
		}
	}
	if !drain || !waitWG(&wg, eofDrain) {
		reqCancel()
		waitWG(&wg, cancelWaitTimeout)
	}
	if retErr == nil && drain {
		select {
		case retErr = <-writeErrCh:
		default:
		}
	}
	return retErr
}
