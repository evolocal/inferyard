package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
)

const (
	ServerName             = "inferyard-studio"
	DefaultProtocolVersion = "2025-06-18"
	maxRPCBatchSize        = 64
)

var (
	supportedProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}
	rawMessageType            = reflect.TypeOf(json.RawMessage(nil))
	jsonKindType              = map[reflect.Kind]string{
		reflect.String: "string", reflect.Bool: "boolean", reflect.Int: "integer", reflect.Int64: "integer", reflect.Float64: "number",
	}
)

type M = map[string]any

type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

type ToolMeta struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema M               `json:"inputSchema"`
	Annotations ToolAnnotations `json:"annotations,omitempty"`
}
type Tool struct {
	Meta    ToolMeta
	Handler func(ctx context.Context, svc *core.Service, args json.RawMessage) (any, error)
}
type ToolError struct {
	Code        string   `json:"code"`
	Message     string   `json:"message"`
	Limitations []string `json:"limitations,omitempty"`
	Details     M        `json:"details,omitempty"`
}

func (e *ToolError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

func ann(t string, ro, d, idem, ow bool) ToolAnnotations {
	return ToolAnnotations{t, &ro, &d, &idem, &ow}
}
func annRO(t string, ow bool) ToolAnnotations      { return ann(t, true, false, true, ow) }
func annW(t string, idem, ow bool) ToolAnnotations { return ann(t, false, false, idem, ow) }
func annD(t string, ow bool) ToolAnnotations       { return ann(t, false, true, false, ow) }
func newToolError(code, msg string) error          { return &ToolError{Code: code, Message: msg} }
func invalidReq(msg string) error                  { return &ToolError{Code: "invalid_request", Message: msg} }
func isSupportedProtocolVersion(v string) bool     { return slices.Contains(supportedProtocolVersions, v) }
func hasRPCID(id json.RawMessage) bool {
	return len(bytes.TrimSpace(id)) > 0 && string(bytes.TrimSpace(id)) != "null"
}
func marshalRPC(v any) []byte                             { raw, _ := json.Marshal(v); return raw }
func isLocalNode(id string) bool                          { return normalizeNodeID(id) == core.LocalNodeID }
func apiResult[T any](v T, e *core.ApiError) (any, error) { return v, apiErr(e) }
func apiOk(e *core.ApiError, res M) (any, error)          { return res, apiErr(e) }
func goOk(e error, res M) (any, error)                    { return res, goErr("internal_error", e) }
func apiNodeEnv[T any](id, k string, v T, e *core.ApiError) (any, error) {
	return apiOk(e, M{"node_id": normalizeNodeID(id), k: v})
}
func fetchRemoteNode(svc *core.Service, id string) (core.NodeSnapshot, error) {
	s, e := svc.Node(id)
	return s, apiErr(e)
}
func normalizeNodeID(id string) string {
	if t := strings.TrimSpace(id); t != "" {
		return t
	}
	return core.LocalNodeID
}
func clampInt(v, def, hi int) int {
	if v <= 0 {
		return def
	}
	return min(v, hi)
}
func need(pairs ...string) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		if strings.TrimSpace(pairs[i+1]) == "" {
			return invalidReq(pairs[i] + " is required")
		}
	}
	return nil
}
func callPtr[P, R any](name string, p *P, fn func(P) (R, *core.ApiError)) (any, error) {
	if p == nil {
		return nil, invalidReq(name + " payload is required")
	}
	return apiResult(fn(*p))
}
func apiErr(err *core.ApiError) error {
	if err == nil {
		return nil
	}
	msg := err.Message
	if msg == "" {
		msg = err.Code
	}
	return &ToolError{err.Code, msg, err.Limitations, err.Details}
}
func goErr(code string, err error) error {
	if err == nil {
		return nil
	}
	var te *ToolError
	if errors.As(err, &te) {
		return te
	}
	var ae *core.ApiError
	if errors.As(err, &ae) {
		return apiErr(ae)
	}
	return &ToolError{Code: code, Message: err.Error()}
}

func schemaFromType(t reflect.Type) M {
	props := M{}
	var req []string
	for i := 0; t.Kind() == reflect.Struct && i < t.NumField(); i++ {
		f := t.Field(i)
		jname := strings.Split(f.Tag.Get("json"), ",")[0]
		if jname == "" || jname == "-" {
			continue
		}
		ft, prop := f.Type, M{"type": "object"}
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Type == rawMessageType {
			prop["type"] = "string"
		} else if jt := jsonKindType[ft.Kind()]; jt != "" {
			prop["type"] = jt
		} else if ft.Kind() == reflect.Slice {
			elem := "object"
			if ft.Elem().Kind() == reflect.String {
				elem = "string"
			}
			prop = M{"type": "array", "items": M{"type": elem}}
		}
		if e := f.Tag.Get("enum"); e != "" {
			prop["enum"] = strings.Split(e, ",")
		}
		if d := f.Tag.Get("desc"); d != "" {
			prop["description"] = d
		} else if jname == "node_id" {
			prop["description"] = "Target node ID; omit or 'local' for this machine."
		}
		props[jname] = prop
		if f.Tag.Get("req") != "" || f.Tag.Get("confirm") == "1" {
			req = append(req, jname)
		}
	}
	s := M{"type": "object", "properties": props}
	if len(req) > 0 {
		s["required"] = req
	}
	return s
}

func toolDef[In any](name, desc string, ann ToolAnnotations, fn func(context.Context, *core.Service, In) (any, error)) Tool {
	var zero In
	rt := reflect.TypeOf(zero)
	return Tool{
		Meta: ToolMeta{name, desc, schemaFromType(rt), ann},
		Handler: func(ctx context.Context, svc *core.Service, raw json.RawMessage) (any, error) {
			var in In
			if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
				if trimmed[0] != '{' {
					return nil, invalidReq("arguments must be a JSON object")
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, invalidReq(fmt.Sprintf("invalid arguments: %v", err))
				}
			}
			if rv := reflect.ValueOf(in); rv.Kind() == reflect.Struct {
				vals := make(map[string]string, rt.NumField())
				for i := 0; i < rt.NumField(); i++ {
					if rv.Field(i).Kind() == reflect.String {
						vals[strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]] = strings.TrimSpace(rv.Field(i).String())
					}
				}
				var firstErr error
				for i := 0; i < rt.NumField(); i++ {
					f, fv := rt.Field(i), rv.Field(i)
					if f.Tag.Get("confirm") == "1" && !fv.Bool() {
						return nil, newToolError("confirmation_required", fmt.Sprintf("%s is destructive; pass confirm=true to proceed", name))
					}
					if firstErr != nil {
						continue
					}
					jname, req := strings.Split(f.Tag.Get("json"), ",")[0], f.Tag.Get("req") == "1"
					if k, allowed, ok := strings.Cut(f.Tag.Get("when"), "="); !req && ok && slices.Contains(strings.Split(allowed, ","), vals[k]) {
						req = true
					}
					if req && ((fv.Kind() == reflect.String && vals[jname] == "") || (fv.Kind() == reflect.Pointer && fv.IsNil()) || (fv.Kind() == reflect.Slice && fv.Len() == 0)) {
						firstErr = invalidReq(jname + " is required")
					} else if e := f.Tag.Get("enum"); e != "" && fv.Kind() == reflect.String && vals[jname] != "" && !slices.Contains(strings.Split(e, ","), vals[jname]) {
						firstErr = invalidReq(fmt.Sprintf("%s must be one of %s", jname, e))
					}
				}
				if firstErr != nil {
					return nil, firstErr
				}
			}
			return fn(ctx, svc, in)
		},
	}
}

func noArgTool(name, desc string, ann ToolAnnotations, fn func(context.Context, *core.Service) (any, error)) Tool {
	return Tool{ToolMeta{name, desc, M{"type": "object", "properties": M{}}, ann}, func(ctx context.Context, svc *core.Service, _ json.RawMessage) (any, error) { return fn(ctx, svc) }}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type Handler struct {
	service       *core.Service
	offlineReason string
	tools         []Tool
	index         map[string]Tool
}

func NewHandler(svc *core.Service) *Handler {
	tools := append(append(studioTools(), serviceAndNodeTools()...), benchmarkAndReportTools()...)
	idx := make(map[string]Tool, len(tools))
	for _, t := range tools {
		idx[t.Meta.Name] = t
	}
	return &Handler{service: svc, tools: tools, index: idx}
}
func NewOfflineHandler(reason string) *Handler {
	h := NewHandler(nil)
	h.offlineReason = strings.TrimSpace(reason)
	return h
}
func (h *Handler) Tools() []ToolMeta {
	out := make([]ToolMeta, len(h.tools))
	for i, t := range h.tools {
		out[i] = t.Meta
	}
	return out
}

func (h *Handler) HandlePayload(ctx context.Context, payload []byte) ([]byte, bool, string) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil, false, DefaultProtocolVersion
	}
	isBatch, items := trimmed[0] == '[', []json.RawMessage{trimmed}
	if isBatch {
		if json.Unmarshal(trimmed, &items) != nil {
			return marshalRPC(rpcErrorResponse(nil, -32700, "parse error")), false, DefaultProtocolVersion
		}
		if len(items) == 0 {
			return marshalRPC(rpcErrorResponse(nil, -32600, "invalid request")), false, DefaultProtocolVersion
		}
		if len(items) > maxRPCBatchSize {
			return marshalRPC(rpcErrorResponse(nil, -32600, fmt.Sprintf("batch size exceeds maximum (%d)", maxRPCBatchSize))), false, DefaultProtocolVersion
		}
	}
	replies, isInit, ver := make([]rpcResponse, 0, len(items)), false, DefaultProtocolVersion
	for _, item := range items {
		if ctx != nil && ctx.Err() != nil {
			if resp := cancelledRPCResponse(item, ctx.Err()); resp != nil {
				replies = append(replies, *resp)
			}
			continue
		}
		resp, initVer := h.handleOneRaw(ctx, item)
		if initVer != "" {
			isInit, ver = true, initVer
		}
		if resp != nil {
			replies = append(replies, *resp)
		}
	}
	if len(replies) == 0 {
		return nil, isInit, ver
	}
	if !isBatch {
		return marshalRPC(replies[0]), isInit, ver
	}
	return marshalRPC(replies), isInit, ver
}

func cancelledRPCResponse(raw []byte, cause error) *rpcResponse {
	trimmed := bytes.TrimSpace(raw)
	var req rpcRequest
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &req) != nil {
		if len(trimmed) > 0 && trimmed[0] != '{' && json.Valid(trimmed) {
			return rpcErrorResponse(nil, -32600, "invalid request")
		}
		return rpcErrorResponse(nil, -32700, "parse error")
	}
	if !hasRPCID(req.ID) {
		return nil
	}
	return rpcErrorResponse(req.ID, -32000, fmt.Sprintf("request cancelled: %v", cause))
}

func (h *Handler) handleOneRaw(ctx context.Context, raw []byte) (*rpcResponse, string) {
	trimmed := bytes.TrimSpace(raw)
	var req rpcRequest
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &req) != nil {
		if len(trimmed) > 0 && trimmed[0] != '{' && json.Valid(trimmed) {
			return rpcErrorResponse(nil, -32600, "invalid request"), ""
		}
		return rpcErrorResponse(nil, -32700, "parse error"), ""
	}
	if !hasRPCID(req.ID) {
		return nil, ""
	}
	switch req.Method {
	case "":
		return rpcErrorResponse(req.ID, -32600, "invalid request"), ""
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		ver, sv := DefaultProtocolVersion, strings.TrimSpace(core.Version)
		if isSupportedProtocolVersion(p.ProtocolVersion) {
			ver = p.ProtocolVersion
		}
		if sv == "" {
			sv = "dev"
		}
		return &rpcResponse{"2.0", req.ID, M{"protocolVersion": ver, "capabilities": M{"tools": M{}}, "serverInfo": M{"name": ServerName, "version": sv}}, nil}, ver
	case "ping":
		return &rpcResponse{"2.0", req.ID, M{}, nil}, ""
	case "tools/list":
		return &rpcResponse{"2.0", req.ID, M{"tools": h.Tools()}, nil}, ""
	case "tools/call":
		res, rpcErr := h.handleToolCall(ctx, req.Params)
		return &rpcResponse{"2.0", req.ID, res, rpcErr}, ""
	default:
		return rpcErrorResponse(req.ID, -32601, "method not found"), ""
	}
}

func (h *Handler) handleToolCall(ctx context.Context, rawParams json.RawMessage) (M, *rpcError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if len(bytes.TrimSpace(rawParams)) > 0 && json.Unmarshal(rawParams, &params) != nil {
		return nil, &rpcError{-32602, "invalid params"}
	}
	tool, ok := h.index[params.Name]
	if !ok {
		return nil, &rpcError{-32602, "unknown tool: " + params.Name}
	}
	if h.service == nil {
		msg := "InferYard Studio is not running. Launch InferYard Studio and retry."
		if h.offlineReason != "" {
			msg += " (" + h.offlineReason + ")"
		}
		return toolErrorResult(&ToolError{Code: "studio_not_running", Message: msg}), nil
	}
	value, err := tool.Handler(ctx, h.service, params.Arguments)
	if err != nil {
		return toolErrorResult(goErr("internal_error", err).(*ToolError)), nil
	}
	if value == nil {
		value = M{"ok": true}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return toolErrorResult(&ToolError{Code: "internal_error", Message: "failed to encode tool result"}), nil
	}
	trimmed := bytes.TrimSpace(encoded)
	out := M{"content": []M{{"type": "text", "text": string(trimmed)}}}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		out["structuredContent"] = json.RawMessage(trimmed)
	}
	return out, nil
}

func toolErrorResult(err *ToolError) M {
	if encoded, mErr := json.Marshal(err); mErr == nil {
		return M{"content": []M{{"type": "text", "text": string(encoded)}}, "isError": true}
	}
	return M{"content": []M{{"type": "text", "text": err.Error()}}, "isError": true}
}

func rpcErrorResponse(id json.RawMessage, code int, msg string) *rpcResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{code, msg}}
}
