package matrix

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/provisioning"
)

const evalLogFile = "eval.log"

type ModelInspectFunc func(context.Context, provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error)

var (
	evalTokenEnvRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	evalKindValues = []string{"auto", "gguf", "ninfer", "directory"}
)

func (t *MCPTools) inspectModel(ctx context.Context, opts provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error) {
	if t.InspectModel != nil {
		return t.InspectModel(ctx, opts)
	}
	return provisioning.InspectModelSource(ctx, opts)
}

func (t *MCPTools) evalToolDefs() []mcpToolDef {
	suitesProp := map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": `benchmark suites to run (default ["zh-core"])`}
	tokenEnvProp := map[string]any{"type": "string", "description": "name of an environment variable holding the provider token (never the token value)"}
	return []mcpToolDef{
		{
			Name:        "model_inspect",
			Description: "Inspect a Hugging Face or ModelScope model source without downloading weights: returns ranked variants, hardware fit, engine plan, security audit, suites, human_summary, and next_command.",
			InputSchema: map[string]any{
				"type": "object", "required": []string{"url"},
				"properties": map[string]any{
					"url": map[string]any{"type": "string", "description": "Hugging Face or ModelScope model or directory URL"}, "kind": map[string]any{"type": "string", "enum": evalKindValues, "description": "source kind (default auto)"},
					"token_env": tokenEnvProp, "suites": suitesProp, "proxy_origin": map[string]any{"type": "string", "description": "optional HTTP proxy origin for inspection requests"},
				},
			},
			Handler: t.handleModelInspect,
		},
		{
			Name:        "eval_start",
			Description: "Start `inferyard eval` in the background for a Hugging Face or ModelScope model URL and return immediately. Poll the matrix run with matrix_status using matrix_out.",
			InputSchema: map[string]any{
				"type": "object", "required": []string{"url", "out"},
				"properties": map[string]any{
					"url": map[string]any{"type": "string", "description": "Hugging Face or ModelScope model URL"}, "out": map[string]any{"type": "string", "description": "evaluation output directory"},
					"suites": suitesProp, "variant": map[string]any{"type": "string", "description": "variant selector or quant label (default auto)"}, "context_size": map[string]any{"type": "integer", "description": "context size for the run"},
					"engine": map[string]any{"type": "string", "description": "engine family or path override"}, "token_env": tokenEnvProp, "skip_bench": map[string]any{"type": "boolean", "description": "skip benchmark suites"},
					"allow_unsafe_model": map[string]any{"type": "boolean", "description": "override a block security verdict when allowed"}, "prune_raw": map[string]any{"type": "boolean", "description": "prune raw smoke/, trials/, and .node-state/ after a complete run"},
				},
			},
			Handler: t.handleEvalStart,
		},
	}
}

func (t *MCPTools) handleModelInspect(arguments map[string]any) (any, error) {
	url, err := requiredStringArg(arguments, "url")
	if err != nil {
		return nil, err
	}
	kind := "auto"
	if raw := arguments["kind"]; raw != nil {
		s, ok := raw.(string)
		trimmed := strings.TrimSpace(s)
		if !ok || (trimmed != "" && !slices.Contains(evalKindValues, trimmed)) {
			return nil, &ToolError{Message: "kind must be one of " + strings.Join(evalKindValues, ", ")}
		}
		if trimmed != "" {
			kind = trimmed
		}
	}
	tokenEnv, err := optionalTokenEnvArg(arguments)
	if err != nil {
		return nil, err
	}
	suites, err := evalSuitesArg(arguments)
	if err != nil {
		return nil, err
	}
	proxyOrigin, err := optionalStringArg(arguments, "proxy_origin")
	if err != nil {
		return nil, err
	}
	return t.inspectModel(context.Background(), provisioning.ModelInspectOptions{URL: url, Kind: kind, TokenEnv: tokenEnv, Suites: suites, ProxyOrigin: proxyOrigin})
}

func (t *MCPTools) handleEvalStart(arguments map[string]any) (any, error) {
	t.reapChildren()
	url, err := requiredStringArg(arguments, "url")
	if err != nil {
		return nil, err
	}
	if !provisioning.IsSupportedModelURL(url) {
		return nil, &ToolError{Message: "url must be a supported Hugging Face or ModelScope model URL"}
	}
	outDir, err := resolveMCPPath(arguments, "out")
	if err != nil {
		return nil, err
	}
	suites, err := evalSuitesArg(arguments)
	if err != nil {
		return nil, err
	}
	variant, err := optionalStringArg(arguments, "variant")
	if err != nil {
		return nil, err
	}
	engine, err := optionalStringArg(arguments, "engine")
	if err != nil {
		return nil, err
	}
	tokenEnv, err := optionalTokenEnvArg(arguments)
	if err != nil {
		return nil, err
	}
	contextSize, hasContext, err := optionalContextSizeArg(arguments)
	if err != nil {
		return nil, err
	}
	skipBench, err := optionalBoolArg(arguments, "skip_bench")
	if err != nil {
		return nil, err
	}
	allowUnsafe, err := optionalBoolArg(arguments, "allow_unsafe_model")
	if err != nil {
		return nil, err
	}
	pruneRaw, err := optionalBoolArg(arguments, "prune_raw")
	if err != nil {
		return nil, err
	}
	matrixOuts := EvalMatrixDirs(outDir, suites)
	for _, m := range matrixOuts {
		if OutputRunning(m) {
			return nil, &ToolError{Message: "eval_already_running"}
		}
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
	argv := []string{exePath, "eval", url, "--out", outDir, "--yes"}
	for _, s := range suites {
		argv = append(argv, "--suite", s)
	}
	addFlag := func(name, value string) {
		if value != "" {
			argv = append(argv, name, value)
		}
	}
	boolFlag := func(name string, on bool) {
		if on {
			argv = append(argv, name)
		}
	}
	ctxValue := ""
	if hasContext {
		ctxValue = strconv.FormatInt(contextSize, 10)
	}
	addFlag("--variant", variant)
	addFlag("--context", ctxValue)
	addFlag("--engine", engine)
	addFlag("--token-env", tokenEnv)
	boolFlag("--skip-bench", skipBench)
	boolFlag("--allow-unsafe-model", allowUnsafe)
	boolFlag("--prune-raw", pruneRaw)
	logPath := filepath.Join(outDir, evalLogFile)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	spawnFn := t.Spawn
	if spawnFn == nil {
		spawnFn = spawnDetachedMatrix
	}
	proc, err := spawnFn(argv, logFile, randomHex16())
	_ = logFile.Close()
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.children = append(t.children, proc)
	t.mu.Unlock()
	return map[string]any{
		"started": true, "pid": proc.PID(), "out": outDir, "matrix_out": matrixOuts[0], "matrix_outs": matrixOuts,
		"log": logPath, "suites": suites, "url": url,
	}, nil
}

func EvalSuiteMatrixDir(outDir, suiteDirKey string, multi bool) string {
	if !multi {
		return filepath.Join(outDir, "matrix")
	}
	return filepath.Join(outDir, "matrix-"+suiteDirKey)
}

func EvalMatrixDirs(outDir string, suites []string) []string {
	if len(suites) <= 1 {
		return []string{filepath.Join(outDir, "matrix")}
	}
	dirs := make([]string, 0, len(suites))
	for _, raw := range suites {
		s := strings.TrimSpace(raw)
		key := s
		if strings.ContainsAny(s, `/\`) || strings.HasSuffix(strings.ToLower(s), ".json") {
			key = strings.TrimSuffix(filepath.Base(s), ".json")
		}
		dirs = append(dirs, EvalSuiteMatrixDir(outDir, key, true))
	}
	return dirs
}

func requiredStringArg(arguments map[string]any, key string) (string, error) {
	s, ok := arguments[key].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", &ToolError{Message: key + " is required"}
	}
	return strings.TrimSpace(s), nil
}

func optionalStringArg(arguments map[string]any, key string) (string, error) {
	raw := arguments[key]
	if raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", &ToolError{Message: key + " must be a string"}
	}
	return strings.TrimSpace(s), nil
}

func optionalBoolArg(arguments map[string]any, key string) (bool, error) {
	raw := arguments[key]
	if raw == nil {
		return false, nil
	}
	if b, ok := raw.(bool); ok {
		return b, nil
	}
	return false, &ToolError{Message: key + " must be a boolean"}
}

func optionalTokenEnvArg(arguments map[string]any) (string, error) {
	name, err := optionalStringArg(arguments, "token_env")
	if err != nil || name == "" || evalTokenEnvRE.MatchString(name) {
		return name, err
	}
	return "", &ToolError{Message: "token_env must be an environment variable name matching ^[A-Za-z_][A-Za-z0-9_]*$, never a token value"}
}

func optionalContextSizeArg(arguments map[string]any) (int64, bool, error) {
	raw := arguments["context_size"]
	if raw == nil {
		return 0, false, nil
	}
	if n, ok := strictInt64(raw); ok && n > 0 {
		return n, true, nil
	}
	return 0, false, &ToolError{Message: "context_size must be a positive integer"}
}

func evalSuitesArg(arguments map[string]any) ([]string, error) {
	raw := arguments["suites"]
	if raw == nil {
		return []string{provisioning.DefaultEvalSuite}, nil
	}
	list, ok := asStringSlice(raw)
	if !ok {
		return nil, &ToolError{Message: "suites must be an array of strings"}
	}
	suites := make([]string, 0, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "-") {
			return nil, &ToolError{Message: "suites contains an invalid suite name"}
		}
		if s != "" && !slices.Contains(suites, s) {
			suites = append(suites, s)
		}
	}
	if len(suites) == 0 {
		suites = []string{provisioning.DefaultEvalSuite}
	}
	return suites, nil
}
