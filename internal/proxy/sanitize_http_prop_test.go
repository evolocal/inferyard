package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type sanPropRT func(*http.Request) (*http.Response, error)

func (f sanPropRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type sanPropOriginInvalidator interface {
	InvalidateOrigin(upstreamBaseURL string)
}

func sanPropResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func sanPropServer(rt http.RoundTripper, support int32) *Server {
	s := &Server{
		cfg:              Config{UpstreamBaseURL: "http://127.0.0.1:18081", ServedModel: "local-model"},
		upstreamOrigin:   "http://127.0.0.1:18081",
		client:           &http.Client{Transport: rt},
		monoOrigin:       time.Now(),
		protocolModeSeen: make(map[ProtocolMode]struct{}),
		responseHistory:  make(map[string][]any),
	}
	s.responsesSupport.Store(support)
	return s
}

var sanPropHostedBases = []string{
	"web_search", "web_search_preview", "file_search", "code_interpreter",
	"image_generation", "mcp", "tool_search", "computer_use_preview", "computer",
}

func sanPropDrawHostedType(rt *rapid.T, label string) string {
	base := rapid.SampledFrom(sanPropHostedBases).Draw(rt, label+"_b")
	if rapid.Bool().Draw(rt, label+"_v") {
		sep := rapid.SampledFrom([]string{"_", "-"}).Draw(rt, label+"_s")
		ver := rapid.SampledFrom([]string{"2025_03_11", "2025-08-26", "0", "2026_01_01"}).Draw(rt, label+"_d")
		base = base + sep + ver
	}
	switch rapid.IntRange(0, 2).Draw(rt, label+"_c") {
	case 1:
		base = strings.ToUpper(base)
	case 2:
		base = strings.ToUpper(base[:1]) + base[1:]
	}
	if rapid.Bool().Draw(rt, label+"_p") {
		base = "  " + base + " "
	}
	return base
}

func sanPropDrawStrippedTool(rt *rapid.T, label string) map[string]any {
	if rapid.Bool().Draw(rt, label+"_app") {
		nsType := rapid.SampledFrom([]string{"namespace", "Namespace", " NAMESPACE "}).Draw(rt, label+"_nt")
		prefix := rapid.SampledFrom([]string{"mcp__codex_apps__", "MCP__Codex_Apps__", "  mcp__codex_apps__"}).Draw(rt, label+"_np")
		slug := rapid.StringMatching(`[a-z0-9_]{2,10}`).Draw(rt, label+"_sl")
		return map[string]any{"type": nsType, "name": prefix + slug, "tools": []any{map[string]any{"type": "function", "name": "nested_" + slug}}}
	}
	return map[string]any{"type": sanPropDrawHostedType(rt, label)}
}

func sanPropDrawSafeTool(rt *rapid.T, label string, functionsOnly bool) map[string]any {
	kind := "function"
	if !functionsOnly {
		kind = rapid.SampledFrom([]string{"function", "function_hosted_name", "custom", "local_namespace", "alpha_suffix_type"}).Draw(rt, label+"_k")
	}
	switch kind {
	case "function_hosted_name":
		return map[string]any{"type": "function", "name": rapid.SampledFrom([]string{"web_search", "computer", "mcp__codex_apps__userfn"}).Draw(rt, label+"_hn"), "parameters": map[string]any{"type": "object"}}
	case "custom":
		return map[string]any{"type": "custom", "name": "custom_" + rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, label+"_cn")}
	case "local_namespace":
		return map[string]any{"type": "namespace", "name": rapid.SampledFrom([]string{"local_tools", "mcp__other__svc", "workspace_ns"}).Draw(rt, label+"_nn"), "tools": []any{}}
	case "alpha_suffix_type":
		typ := rapid.SampledFrom([]string{"computer_science", "web_search_custom", "mcp_local"}).Draw(rt, label+"_at")
		return map[string]any{"type": typ, "name": "safe_" + typ}
	default:
		return map[string]any{"type": "function", "name": "fn_" + rapid.StringMatching(`[a-z0-9_]{2,10}`).Draw(rt, label+"_fn"), "parameters": map[string]any{"type": "object"}}
	}
}

func sanPropInterleave(rt *rapid.T, label string, a, b []any) []any {
	out := make([]any, 0, len(a)+len(b))
	ai, bi := 0, 0
	for ai < len(a) || bi < len(b) {
		if ai < len(a) && (bi >= len(b) || rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d_%d", label, ai, bi))) {
			out = append(out, a[ai])
			ai++
		} else {
			out = append(out, b[bi])
			bi++
		}
	}
	return out
}

func sanPropIsForbiddenTool(raw any) bool {
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	typ, _ := m["type"].(string)
	tl := strings.ToLower(strings.TrimSpace(typ))
	for _, base := range sanPropHostedBases {
		if tl == base || (len(tl) >= len(base)+2 && strings.HasPrefix(tl, base) && (tl[len(base)] == '_' || tl[len(base)] == '-') && tl[len(base)+1] >= '0' && tl[len(base)+1] <= '9') {
			return true
		}
	}
	if tl == "namespace" {
		name, _ := m["name"].(string)
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "mcp__codex_apps__")
	}
	return false
}

func TestPropNativeResponsesSanitizationViaServerAndGateway(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nSafe := rapid.IntRange(0, 4).Draw(rt, "nSafe")
		nStripped := rapid.IntRange(1, 5).Draw(rt, "nStripped")
		safeTools := make([]any, nSafe)
		for i := 0; i < nSafe; i++ {
			safeTools[i] = sanPropDrawSafeTool(rt, fmt.Sprintf("safe_%d", i), false)
		}
		strippedTools := make([]any, nStripped)
		for i := 0; i < nStripped; i++ {
			strippedTools[i] = sanPropDrawStrippedTool(rt, fmt.Sprintf("strip_%d", i))
		}
		allTools := sanPropInterleave(rt, "tool", safeTools, strippedTools)

		nValidIn := rapid.IntRange(1, 3).Draw(rt, "nValidIn")
		nExtraIn := rapid.IntRange(0, 3).Draw(rt, "nExtraIn")
		validInputs := make([]any, nValidIn)
		for i := 0; i < nValidIn; i++ {
			validInputs[i] = map[string]any{
				"type":    "message",
				"role":    rapid.SampledFrom([]string{"developer", "user"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				"content": rapid.StringMatching(`[a-zA-Z0-9 _-]{2,15}`).Draw(rt, fmt.Sprintf("txt_%d", i)),
			}
		}
		extraInputs := make([]any, nExtraIn)
		for i := 0; i < nExtraIn; i++ {
			extraInputs[i] = map[string]any{
				"type":  rapid.SampledFrom([]string{"additional_tools", "Additional_Tools", " additional_tools "}).Draw(rt, fmt.Sprintf("add_%d", i)),
				"role":  "developer",
				"tools": []any{map[string]any{"type": "function", "name": "extra_fn"}},
			}
		}
		allInputs := sanPropInterleave(rt, "in", validInputs, extraInputs)

		tcKind := rapid.SampledFrom([]string{
			"none_key", "str_required", "fn_choice", "local_ns_choice",
			"hosted_choice", "codex_ns_choice", "allowed_all_stripped", "allowed_mixed",
		}).Draw(rt, "tcKind")
		payload := map[string]any{"model": "client-alias", "tools": allTools, "input": allInputs, "stream": false}
		var (
			wantTC    any
			wantHasTC bool
		)
		switch tcKind {
		case "str_required":
			payload["tool_choice"] = "required"
			wantTC, wantHasTC = "required", nSafe > 0
		case "fn_choice":
			fc := map[string]any{"type": "function", "name": "exec_command"}
			payload["tool_choice"], wantTC, wantHasTC = fc, fc, nSafe > 0
		case "local_ns_choice":
			nc := map[string]any{"type": "namespace", "name": "local_tools"}
			payload["tool_choice"], wantTC, wantHasTC = nc, nc, nSafe > 0
		case "hosted_choice":
			payload["tool_choice"] = map[string]any{"type": sanPropDrawHostedType(rt, "tcHosted")}
		case "codex_ns_choice":
			payload["tool_choice"] = map[string]any{"type": "namespace", "name": "mcp__codex_apps__slack"}
		case "allowed_all_stripped":
			payload["tool_choice"] = map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{sanPropDrawStrippedTool(rt, "tcs1"), sanPropDrawStrippedTool(rt, "tcs2")}}
		case "allowed_mixed":
			keepTool := sanPropDrawSafeTool(rt, "tcKeep", true)
			payload["tool_choice"] = map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{sanPropDrawStrippedTool(rt, "tcm"), keepTool}}
			wantTC, wantHasTC = map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{keepTool}}, nSafe > 0
		}

		reqBytes, err := json.Marshal(payload)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		var (
			mu         sync.Mutex
			seenBodies [][]byte
		)
		captureRT := sanPropRT(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			seenBodies = append(seenBodies, raw)
			mu.Unlock()
			return sanPropResp(200, `{"id":"resp_ok","object":"response","status":"completed","output":[]}`), nil
		})

		srv := sanPropServer(captureRT, 1)
		srvRec := httptest.NewRecorder()
		srv.handleResponses(srvRec, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBytes)))
		gw := NewResponsesGatewayBridge(captureRT)
		gw.setSupport("http://127.0.0.1:18081", 1)
		gwRec := httptest.NewRecorder()
		gw.ServeHTTP(gwRec, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBytes)), "http://127.0.0.1:18081", "local-model", reqBytes, nil)

		if srvRec.Code != 200 || gwRec.Code != 200 || len(seenBodies) != 2 || !bytes.Equal(seenBodies[0], seenBodies[1]) {
			rt.Fatalf("capture mismatch srv=%d gw=%d n=%d", srvRec.Code, gwRec.Code, len(seenBodies))
		}
		var got map[string]any
		if err := json.Unmarshal(seenBodies[0], &got); err != nil {
			rt.Fatalf("unmarshal upstream: %v", err)
		}
		if nSafe == 0 {
			if _, ok := got["tools"]; ok {
				rt.Fatalf("tools not deleted when all stripped: %#v", got["tools"])
			}
			if _, ok := got["tool_choice"]; ok {
				rt.Fatalf("dangling tool_choice kept when all tools stripped: %#v", got["tool_choice"])
			}
		} else {
			gotTools, ok := got["tools"].([]any)
			if !ok || !reflect.DeepEqual(gotTools, safeTools) {
				rt.Fatalf("tools=%#v, want %#v", got["tools"], safeTools)
			}
			for _, item := range gotTools {
				if sanPropIsForbiddenTool(item) {
					rt.Fatalf("forbidden tool survived: %#v", item)
				}
			}
			gotTC, hasTC := got["tool_choice"]
			if hasTC != wantHasTC || (wantHasTC && !reflect.DeepEqual(gotTC, wantTC)) {
				rt.Fatalf("tcKind=%s got=(%v,%#v), want=(%v,%#v)", tcKind, hasTC, gotTC, wantHasTC, wantTC)
			}
		}
		if gotIn, ok := got["input"].([]any); !ok || !reflect.DeepEqual(gotIn, validInputs) {
			rt.Fatalf("input=%#v, want %#v", got["input"], validInputs)
		}
		if turns := srv.Turns(); len(turns) != 1 || turns[0].RequestToolsCount != nSafe {
			rt.Fatalf("RequestToolsCount=%+v, want %d", turns, nSafe)
		}
		gw.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(seenBodies[0])), "http://127.0.0.1:18081", "local-model", seenBodies[0], nil)
		if len(seenBodies) != 3 || !bytes.Equal(seenBodies[0], seenBodies[2]) {
			rt.Fatalf("sanitization not idempotent")
		}
	})
}

func TestPropTranslateResponsesToChatSanitizationParity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nFn := rapid.IntRange(0, 3).Draw(rt, "nFn")
		nStripped := rapid.IntRange(1, 4).Draw(rt, "nStripped")
		rawTools := make([]any, 0, nFn+nStripped)
		wantNames := make([]string, 0, nFn)
		for i := 0; i < nFn; i++ {
			tool := sanPropDrawSafeTool(rt, fmt.Sprintf("fn_%d", i), true)
			rawTools = append(rawTools, tool)
			wantNames = append(wantNames, tool["name"].(string))
		}
		for i := 0; i < nStripped; i++ {
			rawTools = append(rawTools, sanPropDrawStrippedTool(rt, fmt.Sprintf("bad_%d", i)))
		}

		nAdd := rapid.IntRange(1, 3).Draw(rt, "nAdd")
		inputItems := make([]any, 0, nAdd+2)
		for i := 0; i < nAdd; i++ {
			inputItems = append(inputItems, map[string]any{"type": "additional_tools", "role": "developer", "tools": []any{map[string]any{"type": "function", "name": "ignored"}}})
		}
		sysTxt := rapid.StringMatching(`[a-zA-Z0-9 _-]{3,16}`).Draw(rt, "sysTxt")
		usrTxt := rapid.StringMatching(`[a-zA-Z0-9 _-]{3,16}`).Draw(rt, "usrTxt")
		inputItems = append(inputItems, map[string]any{"type": "message", "role": "developer", "content": sysTxt}, map[string]any{"type": "message", "role": "user", "content": usrTxt})

		tcKind := rapid.SampledFrom([]string{"required", "hosted", "codex_ns", "allowed_all_stripped", "allowed_mixed", "fn"}).Draw(rt, "tcKind")
		var rawTC any
		switch tcKind {
		case "required":
			rawTC = "required"
		case "hosted":
			rawTC = map[string]any{"type": sanPropDrawHostedType(rt, "chatTC")}
		case "codex_ns":
			rawTC = map[string]any{"type": "namespace", "name": "mcp__codex_apps__linear"}
		case "allowed_all_stripped":
			rawTC = map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{sanPropDrawStrippedTool(rt, "chatStrip")}}
		case "allowed_mixed":
			rawTC = map[string]any{"type": "allowed_tools", "mode": "auto", "tools": []any{sanPropDrawStrippedTool(rt, "chatMixBad"), sanPropDrawSafeTool(rt, "chatMixGood", true)}}
		case "fn":
			rawTC = map[string]any{"type": "function", "name": "exec_command"}
		}

		reqMap := map[string]any{"model": "m", "input": inputItems, "tools": rawTools, "tool_choice": rawTC, "stream": false}
		chatReq, _, msgs, err := translateResponsesToChat(reqMap, "served-m", nil)
		if err != nil {
			rt.Fatalf("translateResponsesToChat: %v", err)
		}
		if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[0].(map[string]any)["content"] != sysTxt || msgs[1].(map[string]any)["content"] != usrTxt {
			rt.Fatalf("unexpected translated messages: %#v", msgs)
		}
		if nFn == 0 {
			if _, ok := chatReq["tools"]; ok {
				rt.Fatalf("expected chat tools omitted, got %#v", chatReq["tools"])
			}
			if _, ok := chatReq["tool_choice"]; ok {
				rt.Fatalf("expected dangling chat tool_choice omitted, got %#v", chatReq["tool_choice"])
			}
		} else {
			gotTools, _ := chatReq["tools"].([]any)
			if len(gotTools) != nFn {
				rt.Fatalf("chat tools len=%d, want %d", len(gotTools), nFn)
			}
			for i, item := range gotTools {
				if item.(map[string]any)["function"].(map[string]any)["name"] != wantNames[i] {
					rt.Fatalf("chat tool %d mismatch: %#v", i, item)
				}
			}
			gotTC, hasTC := chatReq["tool_choice"]
			switch tcKind {
			case "hosted", "codex_ns", "allowed_all_stripped":
				if hasTC {
					rt.Fatalf("tcKind=%s leaked into chat tool_choice: %#v", tcKind, gotTC)
				}
			case "allowed_mixed":
				m, ok := gotTC.(map[string]any)
				nested, _ := m["tools"].([]any)
				if !hasTC || !ok || len(nested) != 1 || sanPropIsForbiddenTool(nested[0]) {
					rt.Fatalf("allowed_mixed invalid: %#v", gotTC)
				}
			case "required":
				if !hasTC || gotTC != "required" {
					rt.Fatalf("required tool_choice=%#v", gotTC)
				}
			case "fn":
				if !hasTC {
					rt.Fatalf("fn tool_choice missing")
				}
			}
		}

		reqBytes, _ := json.Marshal(reqMap)
		srv := sanPropServer(sanPropRT(func(*http.Request) (*http.Response, error) {
			return sanPropResp(200, `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`), nil
		}), -1)
		srv.handleResponses(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBytes)))
		if turns := srv.Turns(); len(turns) != 1 || turns[0].RequestToolsCount != nFn {
			rt.Fatalf("bridged RequestToolsCount=%+v, want %d", turns, nFn)
		}
	})
}

func TestPropNativeSupportCachingOnly2xxAndInvalidateOrigin(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		non2xx := rapid.SampledFrom([]int{400, 401, 403, 408, 422, 429, 500, 503}).Draw(rt, "non2xx")
		fallbackStatus := rapid.SampledFrom([]int{404, 405, 501}).Draw(rt, "fallbackStatus")
		okStatus := rapid.SampledFrom([]int{200, 201}).Draw(rt, "okStatus")
		portA := rapid.IntRange(10000, 29999).Draw(rt, "portA")
		portB := rapid.IntRange(30000, 49999).Draw(rt, "portB")
		urlA, urlB := fmt.Sprintf("http://127.0.0.1:%d", portA), fmt.Sprintf("http://127.0.0.1:%d", portB)
		urlASuffix := rapid.SampledFrom([]string{"", "/", "/v1", "/v1/"}).Draw(rt, "suffix")

		var (
			mu        sync.Mutex
			statusA   = non2xx
			respHitsA int
			chatHitsA int
		)
		transport := sanPropRT(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == fmt.Sprintf("127.0.0.1:%d", portB) {
				return sanPropResp(200, `{"id":"resp_b","object":"response","status":"completed","output":[]}`), nil
			}
			mu.Lock()
			st := statusA
			if r.URL.Path == "/v1/chat/completions" {
				chatHitsA++
				mu.Unlock()
				return sanPropResp(200, `{"id":"chat_a","choices":[{"index":0,"message":{"role":"assistant","content":"bridged"},"finish_reason":"stop"}]}`), nil
			}
			respHitsA++
			mu.Unlock()
			if st >= 200 && st < 300 {
				return sanPropResp(st, `{"id":"resp_a","object":"response","status":"completed","output":[]}`), nil
			}
			return sanPropResp(st, `{"error":{"message":"err"}}`), nil
		})

		reqBody := []byte(`{"model":"m","input":"hi","stream":false}`)
		bridge := NewResponsesGatewayBridge(transport)
		bridge.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)), urlA+urlASuffix, "m", reqBody, nil)
		if got := bridge.getSupport(urlA); got != 0 {
			rt.Fatalf("gateway cached support=%d on HTTP %d, want 0", got, non2xx)
		}

		srv := sanPropServer(transport, 0)
		srv.upstreamOrigin = urlA
		srv.handleResponses(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)))
		if got := srv.responsesSupport.Load(); got != 0 {
			rt.Fatalf("Server cached responsesSupport=%d on HTTP %d, want 0", got, non2xx)
		}

		bridge.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)), urlB, "m", reqBody, nil)
		if got := bridge.getSupport(urlB); got != 1 {
			rt.Fatalf("gateway support[B]=%d after 200, want 1", got)
		}

		mu.Lock()
		statusA = fallbackStatus
		mu.Unlock()
		recFB := httptest.NewRecorder()
		bridge.ServeHTTP(recFB, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)), urlA, "m", reqBody, nil)
		if recFB.Code != 200 || bridge.getSupport(urlA) != -1 || chatHitsA != 1 {
			rt.Fatalf("fallback=%d failed: code=%d support=%d chatHits=%d", fallbackStatus, recFB.Code, bridge.getSupport(urlA), chatHitsA)
		}

		inv, ok := any(bridge).(sanPropOriginInvalidator)
		if !ok {
			rt.Fatalf("ResponsesGatewayBridge does not expose InvalidateOrigin")
		}
		var nilBridge *ResponsesGatewayBridge
		if nilInv, ok := any(nilBridge).(sanPropOriginInvalidator); ok {
			nilInv.InvalidateOrigin(urlA)
		}
		inv.InvalidateOrigin("")
		inv.InvalidateOrigin("https://example.com/v1")
		inv.InvalidateOrigin("  " + urlA + urlASuffix + " ")
		if bridge.getSupport(urlA) != 0 || bridge.getSupport(urlB) != 1 {
			rt.Fatalf("InvalidateOrigin bad state: A=%d B=%d", bridge.getSupport(urlA), bridge.getSupport(urlB))
		}

		mu.Lock()
		statusA, respHitsBefore := okStatus, respHitsA
		mu.Unlock()
		bridge.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)), urlA, "m", reqBody, nil)
		if bridge.getSupport(urlA) != 1 || respHitsA != respHitsBefore+1 || chatHitsA != 1 {
			rt.Fatalf("post-invalidation %d failed: support=%d respHits=%d chatHits=%d", okStatus, bridge.getSupport(urlA), respHitsA, chatHitsA)
		}
		srv.handleResponses(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)))
		if got := srv.responsesSupport.Load(); got != 1 {
			rt.Fatalf("Server responsesSupport=%d after %d, want 1", got, okStatus)
		}
	})
}
