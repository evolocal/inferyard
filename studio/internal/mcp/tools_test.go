package mcp

import (
	"context"
	"encoding/json"
	"testing"
)

func callTool(t *testing.T, h *Handler, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	reqObj := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	}
	rawReq, err := json.Marshal(reqObj)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rawResp, _, _ := h.HandlePayload(context.Background(), rawReq)
	var envelope struct {
		Result map[string]any `json:"result"`
		Error  *rpcError      `json:"error"`
	}
	if err := json.Unmarshal(rawResp, &envelope); err != nil {
		t.Fatalf("unmarshal response for %s: %v (%s)", name, err, string(rawResp))
	}
	if envelope.Error != nil {
		t.Fatalf("unexpected JSON-RPC error for %s: %+v", name, envelope.Error)
	}
	isErr, _ := envelope.Result["isError"].(bool)
	if isErr {
		content := envelope.Result["content"].([]any)[0].(map[string]any)["text"].(string)
		var errPayload map[string]any
		_ = json.Unmarshal([]byte(content), &errPayload)
		return errPayload, true
	}
	if structured, ok := envelope.Result["structuredContent"].(map[string]any); ok {
		return structured, false
	}
	return envelope.Result, false
}

func TestServicePresetsAndDestructiveConfirmationGuards(t *testing.T) {
	svc := newTestCoreService(t)
	h := NewHandler(svc)

	// Save preset -> conflict without overwrite -> overwrite -> list -> delete.
	preset := map[string]any{
		"preset_name":  "Fast",
		"model":        "demo-model",
		"engine":       "llama-cpp",
		"context_size": 8192,
	}
	if res, isErr := callTool(t, h, "service_preset_manage", map[string]any{
		"action": "save",
		"preset": preset,
	}); isErr {
		t.Fatalf("save preset failed: %v", res)
	}
	if res, isErr := callTool(t, h, "service_preset_manage", map[string]any{
		"action":          "save",
		"preset":          preset,
		"allow_overwrite": false,
	}); !isErr {
		t.Fatalf("expected conflict on duplicate preset without allow_overwrite, got %v", res)
	}
	if res, isErr := callTool(t, h, "service_preset_manage", map[string]any{
		"action":          "save",
		"preset":          preset,
		"allow_overwrite": true,
	}); isErr {
		t.Fatalf("overwrite preset failed: %v", res)
	}
	listed, isErr := callTool(t, h, "service_presets_list", map[string]any{
		"model":  "demo-model",
		"engine": "llama-cpp",
	})
	if isErr {
		t.Fatalf("service_presets_list failed: %v", listed)
	}
	if len(listed["presets"].([]any)) != 1 {
		t.Fatalf("expected 1 preset, got %v", listed["presets"])
	}
	if res, isErr := callTool(t, h, "service_preset_manage", map[string]any{
		"action":      "delete",
		"model":       "demo-model",
		"engine":      "llama-cpp",
		"preset_name": "Fast",
	}); isErr {
		t.Fatalf("delete preset failed: %v", res)
	}

	// Destructive confirmation guards across all 4 destructive tools.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"asset_delete", map[string]any{"kind": "model", "name": "foo"}},
		{"workspace_cleanup", map[string]any{"scope": "local_workspace"}},
		{"node_remove", map[string]any{"node_id": "node-1"}},
		{"services_stop_all", map[string]any{}},
	} {
		res, isErr := callTool(t, h, tc.name, tc.args)
		if !isErr || res["code"] != "confirmation_required" {
			t.Fatalf("%s without confirm=true must fail with confirmation_required, got isErr=%v res=%v", tc.name, isErr, res)
		}
	}
}
