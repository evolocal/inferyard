package proxy

import (
	"io"
	"net/http"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/stream"
	"inferyard/internal/logging"
)

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	rawBody, ok := readRequestBody(w, r)
	if !ok {
		return
	}
	payload, ok := stream.DecodeJSONObject(rawBody)
	if !ok {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object")
		return
	}

	reqBytes := int64(len(rawBody))
	toolsCount := sliceLen(payload["tools"])
	if s.cfg.ServedModel != "" {
		payload["model"] = s.cfg.ServedModel
	}
	streaming, _ := payload["stream"].(bool)
	if streaming {
		injectStreamIncludeUsage(payload)
	}
	prefixBytes, prefixSHA := canonicalPromptPrefix(false, payload)
	fwdBody, err := canonicaljson.Marshal(payload, canonicaljson.Options{})
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "failed to encode request")
		return
	}

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	tSendNS := s.nowMonoNS()
	obs := newTurnObserver(tSendNS, streaming)
	base := TurnRecord{
		APIEndpoint:       "/v1/chat/completions",
		ProtocolMode:      ProtocolModeNativeChat,
		StartedAt:         startedAt,
		RequestBytes:      reqBytes,
		PrefixSHA256:      prefixSHA,
		RequestToolsCount: toolsCount,
	}

	resp, err := s.doUpstreamPost(r.Context(), "/v1/chat/completions", fwdBody, r.Header)
	if err != nil {
		cat := classifyTransportError(r.Context(), err)
		base.ErrorCategory = stringPtr(cat)
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		writeProxyError(w, http.StatusBadGateway, "server_error", cat, err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		base.HTTPStatus = http.StatusBadGateway
		base.ErrorCategory = stringPtr("upstream_redirect")
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_redirect", "upstream redirects are not allowed")
		return
	}

	base.HTTPStatus = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		if fwdErr := forwardBoundedResponse(w, resp); fwdErr != nil {
			base.HTTPStatus = http.StatusBadGateway
			base.ErrorCategory = stringPtr(classifyUpstreamReadError(fwdErr))
		} else {
			base.ErrorCategory = stringPtr(classifyHTTPStatusError(resp.StatusCode))
		}
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		return
	}

	abortStream := false
	if streaming && !isJSONContentType(resp.Header.Get("Content-Type")) {
		var streamErr error
		abortStream, streamErr = s.passthroughSSE(r.Context(), w, resp, func(ev stream.SSEEvent, now int64) {
			obs.observeChatEvent(ev.Data, now)
		})
		if streamErr != nil {
			base.ErrorCategory = stringPtr("stream_error")
		}
	} else {
		obs.setStreaming(false)
		body, readErr := readLimitedBody(resp.Body, maxResponseBodyBytes)
		endNS := s.nowMonoNS()
		if readErr != nil {
			code := classifyUpstreamReadError(readErr)
			base.HTTPStatus = http.StatusBadGateway
			base.ErrorCategory = stringPtr(code)
			s.recordTurn(obs.finalize(base, endNS), prefixBytes)
			writeProxyError(w, http.StatusBadGateway, "server_error", code, readErr.Error())
			return
		}
		writeUpstreamBytes(w, resp, body)
		obs.observeChatResponse(body, endNS)
	}
	s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
	if abortStream {
		panic(http.ErrAbortHandler)
	}
}

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	rawBody, ok := readRequestBody(w, r)
	if !ok {
		return
	}
	payload, ok := stream.DecodeJSONObject(rawBody)
	if !ok {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "request body must be a JSON object")
		return
	}

	mode := s.responsesSupport.Load()
	if mode == -1 {
		s.handleResponsesBridge(w, r, payload, int64(len(rawBody)))
		return
	}

	nativePayload := cloneMapShallow(payload)
	if s.cfg.ServedModel != "" {
		nativePayload["model"] = s.cfg.ServedModel
	}
	nativePayload = sanitizeNativeResponsesPayload(nativePayload)
	streaming, _ := nativePayload["stream"].(bool)
	prefixBytes, prefixSHA := canonicalPromptPrefix(true, nativePayload)
	fwdBody, err := canonicaljson.Marshal(nativePayload, canonicaljson.Options{})
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "failed to encode request")
		return
	}

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	tSendNS := s.nowMonoNS()
	resp, err := s.doUpstreamPost(r.Context(), "/v1/responses", fwdBody, r.Header)
	if err != nil {
		obs := newTurnObserver(tSendNS, streaming)
		cat := classifyTransportError(r.Context(), err)
		base := TurnRecord{
			APIEndpoint:       "/v1/responses",
			ProtocolMode:      ProtocolModeNativeResponses,
			StartedAt:         startedAt,
			ErrorCategory:     stringPtr(cat),
			RequestBytes:      int64(len(rawBody)),
			PrefixSHA256:      prefixSHA,
			RequestToolsCount: sliceLen(nativePayload["tools"]),
		}
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		writeProxyError(w, http.StatusBadGateway, "server_error", cat, err.Error())
		return
	}

	if mode == 0 && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		s.responsesSupport.Store(-1)
		s.handleResponsesBridge(w, r, payload, int64(len(rawBody)))
		return
	}
	defer resp.Body.Close()
	if mode == 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		s.responsesSupport.Store(1)
	}

	obs := newTurnObserver(tSendNS, streaming)
	base := TurnRecord{
		APIEndpoint:       "/v1/responses",
		ProtocolMode:      ProtocolModeNativeResponses,
		StartedAt:         startedAt,
		HTTPStatus:        resp.StatusCode,
		RequestBytes:      int64(len(rawBody)),
		PrefixSHA256:      prefixSHA,
		RequestToolsCount: sliceLen(nativePayload["tools"]),
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		base.HTTPStatus = http.StatusBadGateway
		base.ErrorCategory = stringPtr("upstream_redirect")
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_redirect", "upstream redirects are not allowed")
		return
	}
	if resp.StatusCode != http.StatusOK {
		if fwdErr := forwardBoundedResponse(w, resp); fwdErr != nil {
			base.HTTPStatus = http.StatusBadGateway
			base.ErrorCategory = stringPtr(classifyUpstreamReadError(fwdErr))
		} else {
			base.ErrorCategory = stringPtr(classifyHTTPStatusError(resp.StatusCode))
		}
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		return
	}

	abortStream := false
	if streaming && !isJSONContentType(resp.Header.Get("Content-Type")) {
		var streamErr error
		abortStream, streamErr = s.passthroughSSE(r.Context(), w, resp, func(ev stream.SSEEvent, now int64) {
			obs.observeResponsesSSE(ev, now)
		})
		if streamErr != nil {
			base.ErrorCategory = stringPtr("stream_error")
		}
	} else {
		obs.setStreaming(false)
		body, readErr := readLimitedBody(resp.Body, maxResponseBodyBytes)
		endNS := s.nowMonoNS()
		if readErr != nil {
			code := classifyUpstreamReadError(readErr)
			base.HTTPStatus = http.StatusBadGateway
			base.ErrorCategory = stringPtr(code)
			s.recordTurn(obs.finalize(base, endNS), prefixBytes)
			writeProxyError(w, http.StatusBadGateway, "server_error", code, readErr.Error())
			return
		}
		writeUpstreamBytes(w, resp, body)
		obs.observeResponsesBody(body, endNS)
	}
	s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
	if abortStream {
		panic(http.ErrAbortHandler)
	}
}

func (s *Server) handleResponsesBridge(w http.ResponseWriter, r *http.Request, payload map[string]any, reqBytes int64) {
	var prevMsgs []any
	if prevID, ok := payload["previous_response_id"].(string); ok && prevID != "" {
		s.mu.Lock()
		prevMsgs = s.responseHistory[prevID]
		s.mu.Unlock()
	}

	chatReq, canonicalBody, inputMsgs, err := translateResponsesToChat(payload, s.cfg.ServedModel, prevMsgs)
	if err != nil {
		writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "bridge_error", err.Error())
		return
	}
	streaming, _ := payload["stream"].(bool)
	prefixBytes, prefixSHA := canonicalPromptPrefix(false, chatReq)
	respModel, _ := chatReq["model"].(string)

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	tSendNS := s.nowMonoNS()
	obs := newTurnObserver(tSendNS, streaming)
	base := TurnRecord{
		APIEndpoint:       "/v1/responses",
		ProtocolMode:      ProtocolModeResponsesToChatBridge,
		StartedAt:         startedAt,
		RequestBytes:      reqBytes,
		PrefixSHA256:      prefixSHA,
		RequestToolsCount: sliceLen(chatReq["tools"]),
	}

	resp, err := s.doUpstreamPost(r.Context(), "/v1/chat/completions", canonicalBody, r.Header)
	if err != nil {
		cat := classifyTransportError(r.Context(), err)
		base.ErrorCategory = stringPtr(cat)
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		writeProxyError(w, http.StatusBadGateway, "server_error", cat, err.Error())
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		base.HTTPStatus = http.StatusBadGateway
		base.ErrorCategory = stringPtr("upstream_redirect")
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		writeProxyError(w, http.StatusBadGateway, "server_error", "upstream_redirect", "upstream redirects are not allowed")
		return
	}
	base.HTTPStatus = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		if fwdErr := forwardBoundedResponse(w, resp); fwdErr != nil {
			base.HTTPStatus = http.StatusBadGateway
			base.ErrorCategory = stringPtr(classifyUpstreamReadError(fwdErr))
		} else {
			base.ErrorCategory = stringPtr(classifyHTTPStatusError(resp.StatusCode))
		}
		s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
		return
	}

	respID := newPrefixedID("resp_")
	createdAt := time.Now().Unix()

	var assistantContent string
	var assistantCalls []*observedToolCall
	var bridgeFailed bool

	if streaming && !isJSONContentType(resp.Header.Get("Content-Type")) {
		var bridgeErr error
		assistantContent, assistantCalls, bridgeErr = bridgeChatStreamToResponsesSSE(
			w, resp.Body, respID, respModel, createdAt, obs, s.nowMonoNS,
		)
		if bridgeErr != nil {
			base.ErrorCategory = stringPtr("stream_error")
			bridgeFailed = true
		}
	} else {
		obs.setStreaming(false)
		rawChat, readErr := readLimitedBody(resp.Body, maxResponseBodyBytes)
		endNS := s.nowMonoNS()
		if readErr != nil {
			code := classifyUpstreamReadError(readErr)
			base.HTTPStatus = http.StatusBadGateway
			base.ErrorCategory = stringPtr(code)
			s.recordTurn(obs.finalize(base, endNS), prefixBytes)
			writeProxyError(w, http.StatusBadGateway, "server_error", code, readErr.Error())
			return
		}
		obs.observeChatResponse(rawChat, endNS)
		outputs, content, calls, parseErr := buildNonStreamingResponsesOutputs(rawChat)
		if parseErr != nil {
			base.HTTPStatus = http.StatusBadGateway
			base.ErrorCategory = stringPtr(parseErr.category)
			if obs.finishReason == nil {
				obs.finishReason = stringPtr("failed")
			}
			s.recordTurn(obs.finalize(base, endNS), prefixBytes)
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": parseErr.errObj})
			return
		}
		assistantContent, assistantCalls = content, calls
		respObj := buildResponsesObject(respID, respModel, createdAt, outputs, obs)
		writeJSON(w, http.StatusOK, respObj)
	}

	if !bridgeFailed {
		s.saveResponseHistory(respID, inputMsgs, assistantContent, assistantCalls)
	}
	s.recordTurn(obs.finalize(base, s.nowMonoNS()), prefixBytes)
}

func (s *Server) saveResponseHistory(respID string, inputMsgs []any, content string, calls []*observedToolCall) {
	hist := cloneMessages(inputMsgs)
	if assistantMsg := buildAssistantHistoryMessage(content, calls); assistantMsg != nil {
		hist = append(hist, assistantMsg)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.responseHistoryOrder) >= maxHistoryEntries {
		oldest := s.responseHistoryOrder[0]
		s.responseHistoryOrder = s.responseHistoryOrder[1:]
		delete(s.responseHistory, oldest)
	}
	s.responseHistory[respID] = hist
	s.responseHistoryOrder = append(s.responseHistoryOrder, respID)
}

func (s *Server) recordTurn(rec TurnRecord, canonicalPrefix []byte) {
	s.mu.Lock()
	rec.TurnIndex = len(s.turns) + 1
	rec.Role = classifyTurnRole(
		s.cfg.ExpectTools,
		s.cfg.TargetFloorTokens,
		rec.RequestToolsCount,
		rec.PromptTokens,
		rec.RequestBytes,
		s.hasPrevPrimary,
		s.prevPrimaryPromptTokens,
		s.prevPrimaryReqBytes,
		s.awaitingPostCompactionPrimary,
	)
	if s.hasPrevPrimary {
		rec.CommonPrefixRatio = commonPrefixRatio(s.prevPrimaryCanonical, canonicalPrefix)
	}
	switch rec.Role {
	case TurnRolePrimary:
		s.primaryCount++
		rec.PrimaryIndex = s.primaryCount
		s.hasPrevPrimary = true
		s.awaitingPostCompactionPrimary = false
		if rec.PromptTokens != nil {
			s.prevPrimaryPromptTokens = *rec.PromptTokens
		}
		s.prevPrimaryReqBytes = rec.RequestBytes
		s.prevPrimaryCanonical = canonicalPrefix
	case TurnRoleCompaction:
		rec.PrimaryIndex = 0
		if s.cfg.ExpectTools && rec.RequestToolsCount == 0 {
			s.awaitingPostCompactionPrimary = true
		} else {
			s.awaitingPostCompactionPrimary = false
			if rec.PromptTokens != nil && *rec.PromptTokens > 0 {
				s.prevPrimaryPromptTokens = *rec.PromptTokens
			} else if rec.PromptTokens == nil {
				s.prevPrimaryPromptTokens = 0
			}
			s.prevPrimaryReqBytes = rec.RequestBytes
			s.prevPrimaryCanonical = canonicalPrefix
		}
	default:
		rec.PrimaryIndex = 0
	}
	if _, seen := s.protocolModeSeen[rec.ProtocolMode]; !seen {
		s.protocolModeSeen[rec.ProtocolMode] = struct{}{}
		s.protocolModes = append(s.protocolModes, rec.ProtocolMode)
	}
	stored := cloneTurnRecord(rec)
	s.turns = append(s.turns, stored)
	logErr := appendTurnJSONL(s.cfg.TurnsLogPath, stored)
	if logErr != nil {
		s.turnsLogErrCount++
		s.lastTurnsLogErr = logErr
	}
	cb := s.cfg.OnTurn
	s.mu.Unlock()

	if logErr != nil {
		logging.Component("proxy").Error("turns_log_append_failed",
			"path", s.cfg.TurnsLogPath,
			"turn_index", stored.TurnIndex,
			"error", logErr,
		)
	}
	if cb != nil {
		cb(cloneTurnRecord(stored))
	}
}
