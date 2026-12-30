package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"inferyard/studio/internal/core"
)

type batchExpectation struct {
	idJSON     string
	expectsErr bool
	errCode    int
}

func TestPropB84549cHandlePayloadMidBatchCancel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		h := NewHandler(&core.Service{})
		h.index["prop_cancel_trigger"] = Tool{
			Meta: ToolMeta{Name: "prop_cancel_trigger", Description: "cancels", InputSchema: M{"type": "object", "properties": M{}}},
			Handler: func(_ context.Context, _ *core.Service, _ json.RawMessage) (any, error) {
				cancel()
				return M{"triggered": true}, nil
			},
		}

		preCount := rapid.IntRange(0, 4).Draw(t, "pre_count")
		postCount := rapid.IntRange(1, 6).Draw(t, "post_count")
		preCancel := rapid.Bool().Draw(t, "pre_cancel")
		if preCancel {
			cancel()
		}

		var items []json.RawMessage
		var want []batchExpectation
		nextID := 1
		addItem := func(afterCancel bool, label string) {
			kind := rapid.IntRange(0, 3).Draw(t, label+"_kind")
			switch kind {
			case 0:
				idVal := nextID
				nextID++
				idJSON := fmt.Sprintf("%d", idVal)
				if rapid.Bool().Draw(t, label+"_str_id") {
					idJSON = fmt.Sprintf(`"s-%d"`, idVal)
				}
				items = append(items, json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"ping"}`, idJSON)))
				if afterCancel {
					want = append(want, batchExpectation{idJSON: idJSON, expectsErr: true, errCode: -32000})
				} else {
					want = append(want, batchExpectation{idJSON: idJSON})
				}
			case 1:
				items = append(items, json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
			case 2:
				items = append(items, json.RawMessage(`{"jsonrpc":"2.0","id":null,"method":"ping"}`))
			default:
				prim := rapid.SampledFrom([]string{"42", `"str"`, "true"}).Draw(t, label+"_prim")
				items = append(items, json.RawMessage(prim))
				want = append(want, batchExpectation{idJSON: "null", expectsErr: true, errCode: -32600})
			}
		}

		for i := range preCount {
			addItem(preCancel, fmt.Sprintf("pre_%d", i))
		}
		if !preCancel {
			trigID := fmt.Sprintf("%d", nextID)
			nextID++
			items = append(items, json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"tools/call","params":{"name":"prop_cancel_trigger","arguments":{}}}`, trigID)))
			want = append(want, batchExpectation{idJSON: trigID})
		}
		for i := range postCount {
			addItem(true, fmt.Sprintf("post_%d", i))
		}
		if !slices.ContainsFunc(want, func(e batchExpectation) bool { return e.expectsErr && e.errCode == -32000 }) {
			idJSON := fmt.Sprintf("%d", nextID)
			items = append(items, json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"ping"}`, idJSON)))
			want = append(want, batchExpectation{idJSON: idJSON, expectsErr: true, errCode: -32000})
		}

		payload, err := json.Marshal(items)
		if err != nil {
			t.Fatalf("marshal batch: %v", err)
		}
		reply, _, _ := h.HandlePayload(ctx, payload)
		if len(want) == 0 {
			if len(reply) != 0 {
				t.Fatalf("expected nil reply, got %s", string(reply))
			}
			return
		}
		var got []rpcResponse
		if err := json.Unmarshal(reply, &got); err != nil {
			t.Fatalf("unmarshal batch reply %q: %v", string(reply), err)
		}
		if len(got) != len(want) {
			t.Fatalf("batch reply count = %d, want %d (reply=%s)", len(got), len(want), string(reply))
		}
		for i, w := range want {
			gotID := string(bytes.TrimSpace(got[i].ID))
			if gotID != w.idJSON {
				t.Fatalf("reply[%d] id = %s, want %s", i, gotID, w.idJSON)
			}
			if w.expectsErr {
				if got[i].Error == nil || got[i].Error.Code != w.errCode {
					t.Fatalf("reply[%d] error = %+v, want code %d", i, got[i].Error, w.errCode)
				}
				if w.errCode == -32000 && !strings.Contains(got[i].Error.Message, "cancelled") {
					t.Fatalf("reply[%d] expected cancelled message, got %q", i, got[i].Error.Message)
				}
			} else if got[i].Error != nil {
				t.Fatalf("reply[%d] unexpected error: %+v", i, got[i].Error)
			}
		}
	})
}

func TestPropB84549cStdioBridgeResponseValidationAndTimeouts(t *testing.T) {
	var mu sync.Mutex
	respStatus := http.StatusOK
	respBody := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		st, body := respStatus, respBody
		mu.Unlock()
		w.WriteHeader(st)
		if body != "" {
			_, _ = w.Write([]byte(body))
		}
	}))
	defer srv.Close()

	epPath := filepath.Join(t.TempDir(), EndpointFileName)
	if err := WriteEndpointRecord(epPath, EndpointRecord{
		Version:   "0.0.1",
		PID:       1,
		URL:       srv.URL + MCPHTTPPath,
		Token:     "prop-secret-token",
		ConfigDir: filepath.Dir(epPath),
		StartedAt: "2026-12-26T00:00:00Z",
	}); err != nil {
		t.Fatalf("WriteEndpointRecord: %v", err)
	}
	sb, err := NewStdioBridge(BridgeOptions{EndpointPath: epPath})
	if err != nil {
		t.Fatalf("NewStdioBridge: %v", err)
	}
	if sb.client == nil || sb.client.Timeout <= 0 {
		t.Fatalf("StdioBridge client timeout must be positive, got %+v", sb.client)
	}
	tr, ok := sb.client.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout <= 0 {
		t.Fatalf("StdioBridge ResponseHeaderTimeout must be positive, got %+v", sb.client.Transport)
	}

	rapid.Check(t, func(t *rapid.T) {
		isBatch := rapid.Bool().Draw(t, "is_batch")
		expectReply := rapid.Bool().Draw(t, "expect_reply")
		var payload []byte
		var expectedIDs []string
		if !isBatch {
			if expectReply {
				id := rapid.IntRange(1, 999).Draw(t, "single_id")
				idStr := fmt.Sprintf("%d", id)
				expectedIDs = []string{idStr}
				payload = []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"ping"}`, idStr))
			} else if rapid.Bool().Draw(t, "null_id") {
				payload = []byte(`{"jsonrpc":"2.0","id":null,"method":"ping"}`)
			} else {
				payload = []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			}
		} else {
			count := rapid.IntRange(1, 4).Draw(t, "batch_len")
			var items []json.RawMessage
			for i := range count {
				hasID := expectReply && (i == 0 || rapid.Bool().Draw(t, fmt.Sprintf("b_id_%d", i)))
				if hasID {
					idStr := fmt.Sprintf("%d", 100+i)
					expectedIDs = append(expectedIDs, idStr)
					items = append(items, json.RawMessage(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"method":"ping"}`, idStr)))
				} else {
					items = append(items, json.RawMessage(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
				}
			}
			payload, _ = json.Marshal(items)
		}

		mode := rapid.IntRange(0, 6).Draw(t, "resp_mode")
		mu.Lock()
		switch mode {
		case 0:
			respStatus, respBody = http.StatusAccepted, ""
		case 1:
			respStatus, respBody = http.StatusNoContent, ""
		case 2:
			respStatus, respBody = http.StatusOK, "   \n\t  "
		case 3:
			respStatus, respBody = http.StatusOK, `{"jsonrpc":"2.0","id":1`
		case 4:
			respStatus = http.StatusOK
			respBody = rapid.SampledFrom([]string{`"ok"`, "123", "true", "null"}).Draw(t, "scalar_body")
		case 5:
			respStatus = http.StatusOK
			respBody = "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"result\": {}\n}\n"
		default:
			respStatus = http.StatusOK
			respBody = "[\n  {\"jsonrpc\":\"2.0\",\"id\":100,\"result\":{}}\n]\n"
		}
		mu.Unlock()

		reply := sb.Dispatch(context.Background(), payload)
		switch mode {
		case 0, 1, 2:
			if !expectReply {
				if len(reply) != 0 {
					t.Fatalf("mode=%d notification expected nil reply, got %q", mode, string(reply))
				}
				return
			}
			assertBridgeErrorIDs(t, reply, isBatch, expectedIDs)
		case 3, 4:
			if !expectReply {
				if len(reply) != 0 {
					t.Fatalf("mode=%d notification expected nil reply, got %q", mode, string(reply))
				}
				return
			}
			assertBridgeErrorIDs(t, reply, isBatch, expectedIDs)
		default:
			if len(reply) == 0 || !json.Valid(reply) || bytes.ContainsRune(reply, '\n') {
				t.Fatalf("mode=%d expected compact valid JSON reply without newlines, got %q", mode, string(reply))
			}
		}
	})
}

func assertBridgeErrorIDs(t *rapid.T, reply []byte, isBatch bool, wantIDs []string) {
	if len(reply) == 0 || !json.Valid(reply) {
		t.Fatalf("expected valid JSON-RPC error payload, got %q", string(reply))
	}
	var resps []rpcResponse
	if isBatch {
		if err := json.Unmarshal(reply, &resps); err != nil {
			t.Fatalf("expected batch error array, got %q: %v", string(reply), err)
		}
	} else {
		var single rpcResponse
		if err := json.Unmarshal(reply, &single); err != nil {
			t.Fatalf("expected single error object, got %q: %v", string(reply), err)
		}
		resps = []rpcResponse{single}
	}
	if len(resps) != len(wantIDs) {
		t.Fatalf("bridge error count = %d, want %d (reply=%s)", len(resps), len(wantIDs), string(reply))
	}
	for i, id := range wantIDs {
		if string(bytes.TrimSpace(resps[i].ID)) != id {
			t.Fatalf("bridge error[%d] id = %s, want %s", i, string(resps[i].ID), id)
		}
		if resps[i].Error == nil || resps[i].Error.Code != -32000 {
			t.Fatalf("bridge error[%d] = %+v, want code -32000", i, resps[i].Error)
		}
	}
}
