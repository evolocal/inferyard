package matrix

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
)

const (
	mcpLogTailLines    = 20
	mcpStartTimeout    = 20 * time.Second
	mcpPollInterval    = 200 * time.Millisecond
	mcpLogTailBytes    = 256 * 1024
	mcpLogScanMaxBytes = 4 * 1024 * 1024
)

var (
	mcpTrialStates      = []string{"done", "failed", "smoke_blocked", "running", "pending"}
	mcpStartedMarkerRaw = []byte(StartedMarker)
)

// ToolError is a stable, credential-free error returned as an MCP tool error result.
type ToolError struct {
	Message string
}

func (e *ToolError) Error() string { return e.Message }

// SpawnedProcess represents a detached matrix child process tracked for reaping and start confirmation.
type SpawnedProcess interface {
	PID() int
	Poll() (exited bool, exitCode int)
}

// MCPTools implements the exact 4 CLI MCP tools: schema, matrix_validate, matrix_start, matrix_status.
type MCPTools struct {
	Version      string
	StartTimeout time.Duration
	PollInterval time.Duration
	Executable   func() (string, error)
	Spawn        func(argv []string, logFile *os.File, token string) (SpawnedProcess, error)

	mu       sync.Mutex
	children []SpawnedProcess
}

type mcpToolDef struct {
	Name        string
	Description string
	InputSchema map[string]any
	Handler     func(map[string]any) (any, error)
}

// NewMCPTools creates an MCPTools instance with default OS process spawning and timeouts.
func NewMCPTools(version string) *MCPTools {
	if version == "" {
		version = DefaultVersion
	}
	return &MCPTools{
		Version:      version,
		StartTimeout: mcpStartTimeout,
		PollInterval: mcpPollInterval,
		Executable:   os.Executable,
		Spawn:        spawnDetachedMatrix,
	}
}

func (t *MCPTools) defs() []mcpToolDef {
	planInput := map[string]any{
		"plan":      map[string]any{"type": "object", "description": "matrix_plan document (or pass plan_path)"},
		"plan_path": map[string]any{"type": "string", "description": "path to a matrix_plan JSON file"},
	}
	outProp := map[string]any{"type": "string", "description": "matrix output directory"}
	return []mcpToolDef{
		{
			Name:        "schema",
			Description: "Return the JSON Schema of matrix_plan or matrix_summary.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string", "enum": []string{"matrix_plan", "matrix_summary"}},
				},
				"required": []string{"name"},
			},
			Handler: t.handleSchema,
		},
		{
			Name:        "matrix_validate",
			Description: "Validate a matrix plan and list its trial ids without touching any service.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": planInput,
			},
			Handler: t.handleValidate,
		},
		{
			Name:        "matrix_start",
			Description: "Start `inferyard matrix run` in the background and return immediately. Reuse the same plan_path and out to resume. Poll with matrix_status.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"plan_path": planInput["plan_path"],
					"out":       outProp,
					"prune_raw": map[string]any{
						"type":        "boolean",
						"description": "prune raw smoke/, trials/, and .node-state/ after a complete matrix run",
					},
				},
				"required": []string{"plan_path", "out"},
			},
			Handler: t.handleStart,
		},
		{
			Name:        "matrix_status",
			Description: "Report whether a matrix run is active in out (outcome: running, complete, partial, blocked, or stopped_without_result), trial progress, and the latest attempt's result and matrix-summary.json.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"out": outProp},
				"required":   []string{"out"},
			},
			Handler: t.handleStatus,
		},
	}
}

// ToolList returns the MCP tools/list metadata array in canonical order.
func (t *MCPTools) ToolList() []map[string]any {
	defs := t.defs()
	out := make([]map[string]any, 0, len(defs))
	for _, d := range defs {
		out = append(out, map[string]any{
			"name":        d.Name,
			"description": d.Description,
			"inputSchema": d.InputSchema,
		})
	}
	return out
}

func (t *MCPTools) lookup(name string) (func(map[string]any) (any, error), bool) {
	for _, d := range t.defs() {
		if d.Name == name {
			return d.Handler, true
		}
	}
	return nil, false
}

func (t *MCPTools) reapChildren() {
	t.mu.Lock()
	defer t.mu.Unlock()
	kept := t.children[:0]
	for _, ch := range t.children {
		if exited, _ := ch.Poll(); !exited {
			kept = append(kept, ch)
		}
	}
	t.children = kept
}

func resolveMCPPath(arguments map[string]any, key string) (string, error) {
	raw, ok := arguments[key].(string)
	if !ok || raw == "" {
		return "", &ToolError{Message: key + " is required"}
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if raw == "~" {
				raw = home
			} else {
				raw = filepath.Join(home, raw[2:])
			}
		}
	}
	return evidence.ResolvePath(raw)
}

func (t *MCPTools) handleSchema(arguments map[string]any) (any, error) {
	name := asString(arguments["name"])
	if name != "matrix_plan" && name != "matrix_summary" {
		return nil, &ToolError{Message: "name must be matrix_plan or matrix_summary"}
	}
	raw, err := schemas.RawBytes(name)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (t *MCPTools) handleValidate(arguments map[string]any) (any, error) {
	var (
		plan map[string]any
		err  error
	)
	if rawPlan, exists := arguments["plan"]; exists {
		plan, err = CheckPlan(rawPlan)
	} else {
		var planPath string
		planPath, err = resolveMCPPath(arguments, "plan_path")
		if err == nil {
			plan, err = LoadPlan(planPath)
		}
	}
	if err != nil {
		return nil, err
	}
	trials, err := Expand(plan)
	if err != nil {
		return nil, err
	}
	ver := t.Version
	if ver == "" {
		ver = DefaultVersion
	}
	problems := make([]string, 0)
	if exp := asString(plan["expected_version"]); exp != "" && exp != ver {
		problems = append(problems, "version_mismatch")
	}
	if len(trials) > MaxReportTrials {
		problems = append(problems, "too_many_trials")
	}
	trialIDs := make([]string, len(trials))
	for i, tr := range trials {
		trialIDs[i] = tr.TrialID
	}
	return map[string]any{
		"valid":             len(problems) == 0,
		"problems":          problems,
		"inferyard_version": ver,
		"trial_count":       len(trials),
		"trials":            trialIDs,
	}, nil
}

func (t *MCPTools) handleStart(arguments map[string]any) (any, error) {
	t.reapChildren()
	planPath, err := resolveMCPPath(arguments, "plan_path")
	if err != nil {
		return nil, err
	}
	outDir, err := resolveMCPPath(arguments, "out")
	if err != nil {
		return nil, err
	}
	pruneRaw := false
	if rawPrune, exists := arguments["prune_raw"]; exists && rawPrune != nil {
		b, ok := rawPrune.(bool)
		if !ok {
			return nil, &ToolError{Message: "prune_raw must be a boolean"}
		}
		pruneRaw = b
	}
	valRaw, err := t.handleValidate(map[string]any{"plan_path": planPath})
	if err != nil {
		return nil, err
	}
	report := asMap(valRaw)
	if valid, _ := report["valid"].(bool); !valid {
		probs, _ := asStringSlice(report["problems"])
		return nil, &ToolError{Message: strings.Join(probs, ", ")}
	}
	if OutputRunning(outDir) {
		return nil, &ToolError{Message: "matrix_already_running"}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	exeFn := t.Executable
	if exeFn == nil {
		exeFn = os.Executable
	}
	exePath, err := exeFn()
	if err != nil {
		return nil, err
	}
	argv := []string{exePath, "matrix", "run", "--plan", planPath, "--out", outDir}
	if pruneRaw {
		argv = append(argv, "--prune-raw")
	}
	logPath := filepath.Join(outDir, MatrixLogFile)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	offset, err := logFile.Seek(0, io.SeekEnd)
	if err != nil {
		_ = logFile.Close()
		return nil, err
	}
	token := randomHex16()
	spawnFn := t.Spawn
	if spawnFn == nil {
		spawnFn = spawnDetachedMatrix
	}
	proc, err := spawnFn(argv, logFile, token)
	_ = logFile.Close()
	if err != nil {
		return nil, err
	}

	t.mu.Lock()
	t.children = append(t.children, proc)
	t.mu.Unlock()
	defer t.reapChildren()

	if err := t.awaitStart(proc, logPath, offset, token); err != nil {
		return nil, err
	}
	return map[string]any{
		"started":     true,
		"pid":         proc.PID(),
		"out":         outDir,
		"log":         logPath,
		"trial_count": report["trial_count"],
	}, nil
}

func (t *MCPTools) handleStatus(arguments map[string]any) (any, error) {
	t.reapChildren()
	outDir, err := resolveMCPPath(arguments, "out")
	if err != nil {
		return nil, err
	}
	running := OutputRunning(outDir)
	progress, ok := readMatrixProgressFromDB(outDir)
	if !ok {
		progress = extractStateProgress(readOptionalJSONDict(filepath.Join(outDir, "state.json")))
	}

	lines, attempt := tailStatusLog(filepath.Join(outDir, MatrixLogFile), mcpLogTailBytes, mcpLogScanMaxBytes)
	var result map[string]any
	if !running && attempt != nil {
		result = lastMatrixResult(attempt)
	}
	var outcome any
	switch {
	case running:
		outcome = "running"
	case result != nil:
		outcome = result["status"]
	case attempt == nil:
		outcome = nil
	default:
		outcome = "stopped_without_result"
	}

	var summary any
	if result != nil {
		if details := asMap(result["details"]); details != nil && asString(details["summary"]) != "" {
			if doc := readOptionalJSONDict(filepath.Join(outDir, "matrix-summary.json")); doc != nil {
				summary = doc
			}
		}
	}
	logTail := lines
	if len(logTail) > mcpLogTailLines {
		logTail = logTail[len(logTail)-mcpLogTailLines:]
	}
	if logTail == nil {
		logTail = []string{}
	}
	var resultVal any
	if result != nil {
		resultVal = result
	}
	return map[string]any{
		"out":      outDir,
		"running":  running,
		"outcome":  outcome,
		"progress": progress,
		"result":   resultVal,
		"summary":  summary,
		"log_tail": logTail,
	}, nil
}
