package osenv

import (
	"fmt"
	"strings"
)

// ExecuteTool runs one of the four Plan B virtual OS tools and records the transcript/audit trail.
func ExecuteTool(sess *SessionFile, tool string, args map[string]any) ToolResult {
	if sess == nil || sess.State == nil {
		return ToolResult{OK: false, ExitCode: 1, Error: "invalid session state"}
	}
	var res ToolResult
	var summary string
	switch tool {
	case "read_file":
		p := strArg(args, "path")
		summary = "read_file " + p
		if p == "" {
			res = ToolResult{OK: false, ExitCode: 1, Error: "read_file requires path"}
		} else if txt, err := sess.State.ReadFile(p); err != nil {
			res = ToolResult{OK: false, ExitCode: 1, Error: err.Error(), Stderr: err.Error()}
		} else {
			res = ToolResult{OK: true, ExitCode: 0, Stdout: txt}
		}
	case "write_file":
		p := strArg(args, "path")
		content := strArg(args, "content")
		summary = "write_file " + p
		if p == "" {
			res = ToolResult{OK: false, ExitCode: 1, Error: "write_file requires path"}
		} else if norm, err := sess.State.WriteFile(p, content, false); err != nil {
			res = ToolResult{OK: false, ExitCode: 1, Error: err.Error(), Stderr: err.Error()}
		} else {
			res = ToolResult{OK: true, ExitCode: 0, Stdout: fmt.Sprintf("wrote %d bytes to %s", len(content), norm)}
		}
	case "list_dir":
		p := strArg(args, "path")
		if p == "" {
			p = sess.State.Cwd
		}
		summary = "list_dir " + p
		children, err := sess.State.ListDir(p)
		if err != nil {
			res = ToolResult{OK: false, ExitCode: 1, Error: err.Error(), Stderr: err.Error()}
		} else {
			var lines []string
			for _, c := range children {
				lines = append(lines, formatLongEntry(c.Name, c.Entry))
			}
			res = ToolResult{OK: true, ExitCode: 0, Stdout: strings.Join(lines, "\n")}
		}
	case "run_command":
		cmd := strArg(args, "command")
		summary = "run_command " + cmd
		if strings.TrimSpace(cmd) == "" {
			res = ToolResult{OK: false, ExitCode: 1, Error: "run_command requires command"}
		} else {
			res = sess.State.RunCommand(cmd)
		}
	default:
		summary = "unknown_tool " + tool
		res = ToolResult{OK: false, ExitCode: 1, Error: fmt.Sprintf("unknown tool %q (supported: read_file, write_file, list_dir, run_command)", tool)}
	}
	step := len(sess.Transcript) + 1
	sess.State.Audit = append(sess.State.Audit, AuditEntry{
		Step:     step,
		Tool:     tool,
		Args:     args,
		ExitCode: res.ExitCode,
		Summary:  summary,
	})
	sess.Transcript = append(sess.Transcript, TranscriptEntry{
		Step:   step,
		Tool:   tool,
		Args:   args,
		Result: res,
	})
	return res
}

func strArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// ToolDefinitions returns OpenAI-compatible function calling tool definitions for Plan B.
func ToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": "Read the full text content of a file in the virtual OS.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "File path"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "write_file",
				"description": "Create or overwrite a file in the virtual OS with the given text content.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "File path"},
						"content": map[string]any{"type": "string", "description": "Full file content"},
					},
					"required": []string{"path", "content"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "list_dir",
				"description": "List direct entries inside a directory in the virtual OS.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "Directory path"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "run_command",
				"description": "Execute a shell command inside the simulated target OS (PowerShell/CMD on Windows, bash on Linux, zsh on macOS).",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{"type": "string", "description": "Command line to execute"},
					},
					"required": []string{"command"},
				},
			},
		},
	}
}
