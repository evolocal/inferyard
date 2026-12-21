package matrix

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"inferyard/internal/redaction"
)

// SupportedMCPVersions lists MCP protocol versions supported by `inferyard mcp`.
var SupportedMCPVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// MCPServer implements InferYard's newline-delimited JSON-RPC 2.0 stdio MCP server.
type MCPServer struct {
	Version string
	Tools   *MCPTools
}

// NewMCPServer creates an MCPServer advertising version and exposing the 4 matrix tools.
func NewMCPServer(version string) *MCPServer {
	if version == "" {
		version = DefaultVersion
	}
	return &MCPServer{Version: version, Tools: NewMCPTools(version)}
}

// Serve runs the newline-delimited JSON-RPC 2.0 loop over stdin/stdout until EOF.
func (s *MCPServer) Serve(stdin io.Reader, stdout io.Writer) error {
	if s.Version == "" {
		s.Version = DefaultVersion
	}
	if s.Tools == nil {
		s.Tools = NewMCPTools(s.Version)
	}
	reader := bufio.NewReader(stdin)
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 {
			if wErr := s.serveLine(raw, stdout); wErr != nil {
				return wErr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *MCPServer) serveLine(raw []byte, stdout io.Writer) error {
	line := strings.TrimSpace(string(raw))
	if line == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var msg, extra, response any
	if err := dec.Decode(&msg); err != nil || !errors.Is(dec.Decode(&extra), io.EOF) {
		response = rpcError(nil, -32700, "parse error")
	} else if batch, isArr := msg.([]any); isArr && len(batch) > 0 {
		var replies []any
		for _, item := range batch {
			if reply := s.dispatch(item); reply != nil {
				replies = append(replies, reply)
			}
		}
		if len(replies) > 0 {
			response = replies
		}
	} else if reply := s.dispatch(msg); reply != nil {
		response = reply
	}
	if response == nil {
		return nil
	}
	encoded, err := marshalJSONNoEscape(response)
	if err != nil {
		return err
	}
	_, err = stdout.Write(append(encoded, '\n'))
	return err
}

func (s *MCPServer) dispatch(msg any) map[string]any {
	obj, ok := msg.(map[string]any)
	if !ok || obj == nil {
		return rpcError(nil, -32600, "invalid request")
	}
	return s.Handle(obj)
}

// Handle processes a single JSON-RPC 2.0 request object, returning nil for notifications.
func (s *MCPServer) Handle(message map[string]any) map[string]any {
	reqID, hasID := message["id"]
	if !hasID || reqID == nil {
		return nil
	}
	params := asMap(message["params"])
	if params == nil {
		params = map[string]any{}
	}
	var result map[string]any
	switch asString(message["method"]) {
	case "initialize":
		protoVer := SupportedMCPVersions[0]
		if requested := asString(params["protocolVersion"]); slices.Contains(SupportedMCPVersions, requested) {
			protoVer = requested
		}
		result = map[string]any{
			"protocolVersion": protoVer,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "inferyard", "version": s.Version},
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{"tools": s.Tools.ToolList()}
	case "tools/call":
		res, lookupErr := s.callTool(params)
		if lookupErr != nil {
			return rpcError(reqID, -32602, lookupErr.Error())
		}
		result = res
	default:
		return rpcError(reqID, -32601, "method not found")
	}
	return map[string]any{"jsonrpc": "2.0", "id": reqID, "result": result}
}

func (s *MCPServer) callTool(params map[string]any) (map[string]any, error) {
	handler, exists := s.Tools.lookup(asString(params["name"]))
	if !exists {
		return nil, errors.New("unknown tool")
	}
	args := map[string]any{}
	if rawArgs, has := params["arguments"]; has && rawArgs != nil {
		m, ok := rawArgs.(map[string]any)
		if !ok {
			return toolErrorResult("arguments must be an object"), nil
		}
		args = m
	}
	val, err := handler(args)
	if err != nil {
		var te *ToolError
		if !errors.As(err, &te) && isIOError(err) {
			return toolErrorResult("io_error"), nil
		}
		return toolErrorResult(err.Error()), nil
	}
	rawText, err := marshalJSONNoEscape(val)
	if err != nil {
		return toolErrorResult("internal_error"), nil
	}
	return map[string]any{
		"content":           []any{map[string]any{"type": "text", "text": string(rawText)}},
		"structuredContent": val,
	}, nil
}

func toolErrorResult(msg string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": redaction.RedactSensitiveText(msg)}}, "isError": true}
}

func rpcError(reqID any, code int, msg string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": reqID, "error": map[string]any{"code": code, "message": msg}}
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func isIOError(err error) bool {
	var pathErr *os.PathError
	var linkErr *os.LinkError
	var sysErr *os.SyscallError
	return errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &sysErr) ||
		errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist)
}
