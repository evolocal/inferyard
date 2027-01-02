package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/stream"
)

const (
	maxCachedUpstreams        = 128
	defaultNegativeSupportTTL = 60 * time.Second
)

type supportCacheEntry struct {
	val       int32
	expiresAt time.Time
}

type ResponsesGatewayBridge struct {
	client      *http.Client
	monoOrigin  time.Time
	nowFn       func() time.Time
	negativeTTL time.Duration

	mu                   sync.Mutex
	support              map[string]supportCacheEntry
	responseHistory      map[string][]any
	responseHistoryOrder []string
}

func NewResponsesGatewayBridge(transport http.RoundTripper) *ResponsesGatewayBridge {
	if transport == nil {
		transport = &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &ResponsesGatewayBridge{
		client:          client,
		monoOrigin:      time.Now(),
		nowFn:           time.Now,
		negativeTTL:     defaultNegativeSupportTTL,
		support:         make(map[string]supportCacheEntry),
		responseHistory: make(map[string][]any),
	}
}

func (b *ResponsesGatewayBridge) ServeHTTP(
	w http.ResponseWriter,
	r *http.Request,
	upstreamBaseURL string,
	upstreamModel string,
	rawBody []byte,
	stripHeader func(canonicalKey string) bool,
) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	origin, err := normalizeUpstreamOrigin(upstreamBaseURL)
	if err != nil {
		writeProxyError(w, http.StatusServiceUnavailable, "server_error", "invalid_upstream", "upstream service endpoint must be loopback HTTP")
		return
	}
	payload, ok := stream.DecodeJSONObject(rawBody)
	if !ok {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object")
		return
	}

	if b.getSupport(origin) == -1 {
		b.serveBridged(w, r, origin, upstreamModel, payload, stripHeader)
		return
	}

	nativePayload := cloneMapShallow(payload)
	if strings.TrimSpace(upstreamModel) != "" {
		nativePayload["model"] = upstreamModel
	}
	nativePayload = sanitizeNativeResponsesPayload(nativePayload)
	streaming, _ := nativePayload["stream"].(bool)
	fwdBody, err := canonicaljson.Marshal(nativePayload, canonicaljson.Options{})
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "failed to encode request")
		return
	}

	resp, err := b.doUpstreamPost(r.Context(), origin+"/v1/responses", fwdBody, r.Header, stripHeader)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "server_error", classifyTransportError(r.Context(), err), err.Error())
		return
	}

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		b.setSupport(origin, -1)
		b.serveBridged(w, r, origin, upstreamModel, payload, stripHeader)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_redirect", "upstream redirects are not allowed")
		return
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		b.setSupport(origin, 1)
	}
	if resp.StatusCode != http.StatusOK {
		_ = forwardBoundedResponse(w, resp)
		return
	}
	if streaming && !isJSONContentType(resp.Header.Get("Content-Type")) {
		passthroughRawSSE(r.Context(), w, resp)
		return
	}
	_ = forwardBoundedResponse(w, resp)
}

func (b *ResponsesGatewayBridge) serveBridged(
	w http.ResponseWriter,
	r *http.Request,
	origin string,
	upstreamModel string,
	payload map[string]any,
	stripHeader func(canonicalKey string) bool,
) {
	var prevMsgs []any
	if prevID, ok := payload["previous_response_id"].(string); ok && prevID != "" {
		b.mu.Lock()
		prevMsgs = b.responseHistory[prevID]
		b.mu.Unlock()
	}

	chatReq, canonicalBody, inputMsgs, err := translateResponsesToChat(payload, upstreamModel, prevMsgs)
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "bridge_error", err.Error())
		return
	}
	streaming, _ := payload["stream"].(bool)
	respModel, _ := chatReq["model"].(string)

	resp, err := b.doUpstreamPost(r.Context(), origin+"/v1/chat/completions", canonicalBody, r.Header, stripHeader)
	if err != nil {
		writeProxyError(w, http.StatusBadGateway, "server_error", classifyTransportError(r.Context(), err), err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_redirect", "upstream redirects are not allowed")
		return
	}
	if resp.StatusCode != http.StatusOK {
		_ = forwardBoundedResponse(w, resp)
		return
	}

	obs := newTurnObserver(b.nowMonoNS(), streaming)
	respID := newPrefixedID("resp_")
	createdAt := time.Now().Unix()

	var assistantContent string
	var assistantCalls []*observedToolCall

	if streaming && !isJSONContentType(resp.Header.Get("Content-Type")) {
		var bridgeErr error
		assistantContent, assistantCalls, bridgeErr = bridgeChatStreamToResponsesSSE(
			w, resp.Body, respID, respModel, createdAt, obs, b.nowMonoNS,
		)
		if bridgeErr != nil {
			return
		}
	} else {
		obs.setStreaming(false)
		rawChat, readErr := readLimitedBody(resp.Body, maxResponseBodyBytes)
		if readErr != nil {
			code := classifyUpstreamReadError(readErr)
			writeProxyError(w, http.StatusBadGateway, "server_error", code, readErr.Error())
			return
		}
		obs.observeChatResponse(rawChat, b.nowMonoNS())
		outputs, content, calls, parseErr := buildNonStreamingResponsesOutputs(rawChat)
		if parseErr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": parseErr.errObj})
			return
		}
		assistantContent, assistantCalls = content, calls
		respObj := buildResponsesObject(respID, respModel, createdAt, outputs, obs)
		writeJSON(w, http.StatusOK, respObj)
	}

	b.saveResponseHistory(respID, inputMsgs, assistantContent, assistantCalls)
}

func (b *ResponsesGatewayBridge) doUpstreamPost(
	ctx context.Context,
	targetURL string,
	body []byte,
	incoming http.Header,
	stripHeader func(canonicalKey string) bool,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	copyGatewaySafeHeaders(req.Header, incoming, stripHeader)
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = int64(len(body))
	return b.client.Do(req)
}

func copyGatewaySafeHeaders(dst, src http.Header, stripHeader func(canonicalKey string) bool) {
	for k, vals := range src {
		c := http.CanonicalHeaderKey(k)
		switch c {
		case "Authorization", "X-Api-Key", "Origin", "Cookie", "Host",
			"Content-Length", "Accept-Encoding",
			"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
			"Te", "Trailers", "Transfer-Encoding", "Upgrade":
			continue
		}
		if stripHeader != nil && stripHeader(c) {
			continue
		}
		for _, v := range vals {
			dst.Add(c, v)
		}
	}
}

func passthroughRawSSE(ctx context.Context, w http.ResponseWriter, resp *http.Response) {
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "text/event-stream; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := w.Write(buf[:n]); wErr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr == io.EOF {
			return
		}
		if readErr != nil {
			if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			panic(http.ErrAbortHandler)
		}
	}
}

func (b *ResponsesGatewayBridge) nowMonoNS() int64 {
	return time.Since(b.monoOrigin).Nanoseconds()
}

func (b *ResponsesGatewayBridge) now() time.Time {
	if b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

func (b *ResponsesGatewayBridge) getSupport(origin string) int32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.support[origin]
	if !ok {
		return 0
	}
	if entry.val == -1 && !entry.expiresAt.IsZero() && !b.now().Before(entry.expiresAt) {
		delete(b.support, origin)
		return 0
	}
	return entry.val
}

func (b *ResponsesGatewayBridge) InvalidateOrigin(upstreamBaseURL string) {
	if b == nil {
		return
	}
	origin, err := normalizeUpstreamOrigin(upstreamBaseURL)
	if err != nil {
		return
	}
	b.mu.Lock()
	delete(b.support, origin)
	b.mu.Unlock()
}

func (b *ResponsesGatewayBridge) setSupport(origin string, val int32) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.support) >= maxCachedUpstreams {
		clear(b.support)
	}
	entry := supportCacheEntry{val: val}
	if val == -1 {
		ttl := b.negativeTTL
		if ttl <= 0 {
			ttl = defaultNegativeSupportTTL
		}
		entry.expiresAt = b.now().Add(ttl)
	}
	b.support[origin] = entry
}

func (b *ResponsesGatewayBridge) saveResponseHistory(respID string, inputMsgs []any, content string, calls []*observedToolCall) {
	hist := cloneMessages(inputMsgs)
	if assistantMsg := buildAssistantHistoryMessage(content, calls); assistantMsg != nil {
		hist = append(hist, assistantMsg)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.responseHistoryOrder) >= maxHistoryEntries {
		oldest := b.responseHistoryOrder[0]
		b.responseHistoryOrder = b.responseHistoryOrder[1:]
		delete(b.responseHistory, oldest)
	}
	b.responseHistory[respID] = hist
	b.responseHistoryOrder = append(b.responseHistoryOrder, respID)
}
