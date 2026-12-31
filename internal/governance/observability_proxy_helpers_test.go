package governance

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	allowedDriverRunOutcomeFields = map[string]bool{
		"ExitCode":          true,
		"TimedOut":          true,
		"Cancelled":         true,
		"SessionID":         true,
		"EventsFile":        true,
		"SessionExportFile": true,
		"LastMessageFile":   true,
		"StderrFile":        true,
		"ErrorMessage":      true,
	}
	allowedAgentRunOutcomeWireJSON = map[string]string{
		"ExitCode":          "exit_code",
		"TimedOut":          "timed_out",
		"Cancelled":         "cancelled",
		"SessionID":         "session_id",
		"EventsFile":        "events_file",
		"SessionExportFile": "session_export_file",
		"LastMessageFile":   "last_message_file",
		"StderrFile":        "stderr_file",
		"ErrorMessage":      "error_message",
	}
	forbiddenAgentDirectURLKeys = []string{
		"upstream_base_url", "upstream_url", "engine_base_url",
		"engine_url", "direct_base_url", "target_base_url",
	}
	forbiddenClientArtifactLiterals = []string{
		"agent-events.jsonl", "agent-session.json",
		"agent-last-message.txt", "agent-stderr.log",
	}
	forbiddenClientOutcomeIdents = []string{
		"EventsFile", "SessionExportFile", "LastMessageFile", "StderrFile",
	}
	forbiddenProxyImports = []string{
		"inferyard/internal/engine", "inferyard/internal/engines",
		"inferyard/internal/agentbench", "inferyard/internal/clientconnect",
		"inferyard/internal/adapters",
	}
	reProxyHardcodedEntityBranch = regexp.MustCompile(`(?:==|!=|case)\s*"(llama-cpp|mlx-lm|vllm|omlx|strata|polystrata|ninfer|splash|dima|codex|pi|dsh)"`)
	rePythonDefLine              = regexp.MustCompile(`(?m)^def\s+([A-Za-z0-9_]+)\s*\(`)
)

func parseGoSource(filename string, src []byte) (*ast.File, error) {
	fset := token.NewFileSet()
	return parser.ParseFile(fset, filename, src, 0)
}

func findStructType(file *ast.File, structName string) *ast.StructType {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if ok && ts.Name.Name == structName {
				if st, ok := ts.Type.(*ast.StructType); ok {
					return st
				}
			}
		}
	}
	return nil
}

func findFuncDecl(file *ast.File, recvType, funcName string) *ast.FuncDecl {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != funcName {
			continue
		}
		if recvType == "" {
			if fn.Recv == nil {
				return fn
			}
			continue
		}
		if fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		switch rt := fn.Recv.List[0].Type.(type) {
		case *ast.Ident:
			if rt.Name == recvType {
				return fn
			}
		case *ast.StarExpr:
			if id, ok := rt.X.(*ast.Ident); ok && id.Name == recvType {
				return fn
			}
		}
	}
	return nil
}

func collectImports(file *ast.File) []string {
	out := make([]string, 0, len(file.Imports))
	for _, imp := range file.Imports {
		if unq, err := strconv.Unquote(imp.Path.Value); err == nil {
			out = append(out, unq)
		}
	}
	return out
}

func collectStringLiterals(node ast.Node) []string {
	var out []string
	ast.Inspect(node, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if unq, err := strconv.Unquote(lit.Value); err == nil {
				out = append(out, unq)
			}
		}
		return true
	})
	return out
}

func collectSelectorNames(node ast.Node) map[string]bool {
	out := make(map[string]bool)
	ast.Inspect(node, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			out[sel.Sel.Name] = true
		}
		return true
	})
	return out
}

func validateOutcomeStructAllowlist(owner string, st *ast.StructType, allowedJSON map[string]string) []string {
	if st == nil {
		return []string{fmt.Sprintf("%s struct not found", owner)}
	}
	var errs []string
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			errs = append(errs, fmt.Sprintf("%s embeds an anonymous field; outcome structs must declare only explicit execution/evidence fields", owner))
			continue
		}
		tagVal := ""
		if field.Tag != nil {
			if unq, err := strconv.Unquote(field.Tag.Value); err == nil {
				tagVal = unq
			}
		}
		jsonKey, _, _ := strings.Cut(reflect.StructTag(tagVal).Get("json"), ",")
		for _, name := range field.Names {
			if !allowedDriverRunOutcomeFields[name.Name] {
				errs = append(errs, fmt.Sprintf("%s.%s is outside allowed execution/evidence outcome fields; record performance metrics only via internal/proxy", owner, name.Name))
				continue
			}
			if allowedJSON != nil {
				wantKey := allowedJSON[name.Name]
				if jsonKey != wantKey {
					errs = append(errs, fmt.Sprintf("%s.%s json key %q != allowed %q; outcome wire fields must not carry client metrics", owner, name.Name, jsonKey, wantKey))
				}
			}
		}
	}
	return errs
}

func validateAgentDriverBoundary(typesSrc, extSrc []byte) []string {
	var errs []string
	typesFile, err := parseGoSource("internal/agentbench/types.go", typesSrc)
	if err != nil {
		return []string{fmt.Sprintf("parse types.go: %v", err)}
	}

	reqStruct := findStructType(typesFile, "DriverRunRequest")
	if reqStruct == nil {
		errs = append(errs, "DriverRunRequest struct not found in internal/agentbench/types.go")
	} else {
		var hasProxyURL, hasProxyToken bool
		for _, field := range reqStruct.Fields.List {
			for _, name := range field.Names {
				if name.Name == "ProxyBaseURL" {
					hasProxyURL = true
				}
				if name.Name == "ProxyAuthToken" {
					hasProxyToken = true
				}
				lower := strings.ToLower(name.Name)
				if strings.Contains(lower, "upstream") || lower == "enginebaseurl" || lower == "engineurl" || lower == "directbaseurl" || lower == "targetbaseurl" {
					errs = append(errs, fmt.Sprintf("DriverRunRequest.%s leaks raw engine endpoint; coding agents must route exclusively via ProxyBaseURL", name.Name))
				}
			}
		}
		if !hasProxyURL || !hasProxyToken {
			errs = append(errs, "DriverRunRequest must define both ProxyBaseURL and ProxyAuthToken")
		}
	}
	errs = append(errs, validateOutcomeStructAllowlist("agentbench.DriverRunOutcome", findStructType(typesFile, "DriverRunOutcome"), nil)...)

	extFile, err := parseGoSource("internal/extensions/agent_ext.go", extSrc)
	if err != nil {
		return append(errs, fmt.Sprintf("parse agent_ext.go: %v", err))
	}
	errs = append(errs, validateOutcomeStructAllowlist("extensions.agentRunOutcomeWire", findStructType(extFile, "agentRunOutcomeWire"), allowedAgentRunOutcomeWireJSON)...)

	runFn := findFuncDecl(extFile, "AgentExtension", "Run")
	if runFn == nil || runFn.Body == nil {
		errs = append(errs, "(*AgentExtension).Run not found in internal/extensions/agent_ext.go")
	} else {
		lits := collectStringLiterals(runFn.Body)
		if !slices.Contains(lits, "proxy_base_url") || !slices.Contains(lits, "proxy_auth_token") {
			errs = append(errs, "(*AgentExtension).Run must pass both proxy_base_url and proxy_auth_token to external agent drivers")
		}
		for _, badKey := range forbiddenAgentDirectURLKeys {
			if slices.Contains(lits, badKey) {
				errs = append(errs, fmt.Sprintf("(*AgentExtension).Run passes forbidden direct endpoint key %q; route external agents through L7 proxy", badKey))
			}
		}
	}
	return errs
}

func validateBuiltinAgentDriver(rel string, src []byte) []string {
	var errs []string
	file, err := parseGoSource(rel, src)
	if err != nil {
		return []string{fmt.Sprintf("parse %s: %v", rel, err)}
	}
	imports := collectImports(file)
	if slices.Contains(imports, "net/http") {
		errs = append(errs, fmt.Sprintf("%s imports net/http; built-in coding agent drivers must configure the agent CLI against req.ProxyBaseURL rather than talking directly to engines", rel))
	}
	sels := collectSelectorNames(file)
	if !sels["ProxyBaseURL"] || !sels["ProxyAuthToken"] {
		errs = append(errs, fmt.Sprintf("%s must consume both req.ProxyBaseURL and req.ProxyAuthToken", rel))
	}
	if sels["UpstreamBaseURL"] {
		errs = append(errs, fmt.Sprintf("%s references UpstreamBaseURL directly; route traffic via req.ProxyBaseURL", rel))
	}
	return errs
}

func validateExampleAgentScript(rel string, src []byte) []string {
	text := string(src)
	var errs []string
	if !strings.Contains(text, `"proxy_base_url"`) || !strings.Contains(text, `"proxy_auth_token"`) {
		errs = append(errs, fmt.Sprintf("%s must consume proxy_base_url and proxy_auth_token", rel))
	}
	for _, badKey := range forbiddenAgentDirectURLKeys {
		if strings.Contains(text, `"`+badKey+`"`) {
			errs = append(errs, fmt.Sprintf("%s references forbidden direct endpoint key %q", rel, badKey))
		}
	}
	runBody := extractPythonFuncBody(text, "handle_run")
	if runBody == "" {
		return append(errs, fmt.Sprintf("%s missing handle_run function", rel))
	}
	for _, badMetricKey := range []string{
		`"prompt_tokens":`, `"completion_tokens":`, `"cached_tokens":`,
		`"reasoning_tokens":`, `"ttft_ms":`, `"decode_tps":`,
		`"prefill_tps":`, `"wall_time_s":`, `"model_time_s":`,
		`"metrics":`, `"timings":`, `"usage":`,
	} {
		if strings.Contains(runBody, badMetricKey) {
			errs = append(errs, fmt.Sprintf("%s handle_run emits client self-reported metric key %s; rely on L7 proxy capture instead", rel, badMetricKey))
		}
	}
	return errs
}

func extractPythonFuncBody(src, funcName string) string {
	matches := rePythonDefLine.FindAllStringSubmatchIndex(src, -1)
	for idx, m := range matches {
		if len(m) >= 4 && src[m[2]:m[3]] == funcName {
			end := len(src)
			if idx+1 < len(matches) {
				end = matches[idx+1][0]
			}
			return src[m[0]:end]
		}
	}
	return ""
}

func validateMetricsSingleSource(orchSrc, analyzeSrc, metricsSrc []byte) []string {
	var errs []string
	orchFile, err := parseGoSource("internal/agentbench/orchestrator.go", orchSrc)
	if err != nil {
		return []string{fmt.Sprintf("parse orchestrator.go: %v", err)}
	}
	runFn := findFuncDecl(orchFile, "", "Run")
	if runFn == nil || runFn.Body == nil {
		errs = append(errs, "agentbench.Run not found in orchestrator.go")
	} else {
		proxyVars := make(map[string]bool)
		var passesProxyURL, passesProxyToken bool
		ast.Inspect(runFn.Body, func(n ast.Node) bool {
			if assign, ok := n.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 && len(assign.Lhs) >= 1 {
				if isPkgCall(assign.Rhs[0], "proxy", "Start") {
					if id, ok := assign.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
						proxyVars[id.Name] = true
					}
				}
			}
			return true
		})
		ast.Inspect(runFn.Body, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			id, ok := lit.Type.(*ast.Ident)
			if !ok || id.Name != "DriverRunRequest" {
				return true
			}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				if key.Name == "ProxyBaseURL" && isMethodCallOnAnyIdent(kv.Value, proxyVars, "BaseURL") {
					passesProxyURL = true
				}
				if key.Name == "ProxyAuthToken" && isMethodCallOnAnyIdent(kv.Value, proxyVars, "AuthToken") {
					passesProxyToken = true
				}
			}
			return true
		})
		if len(proxyVars) == 0 || !passesProxyURL || !passesProxyToken {
			errs = append(errs, "agentbench.Run must start internal/proxy and bind DriverRunRequest.ProxyBaseURL/ProxyAuthToken directly to the proxy server BaseURL()/AuthToken()")
		}
	}

	analyzeFile, err := parseGoSource("internal/agentbench/analyze.go", analyzeSrc)
	if err != nil {
		return append(errs, fmt.Sprintf("parse analyze.go: %v", err))
	}
	sealFn := findFuncDecl(analyzeFile, "", "verifySealedManifest")
	if sealFn == nil || !slices.Contains(collectStringLiterals(sealFn), "turns.jsonl") {
		errs = append(errs, "verifySealedManifest must require proxy-captured turns.jsonl")
	}
	errs = append(errs, checkNoClientLogConsumption("internal/agentbench/analyze.go", analyzeFile, false)...)

	metricsFile, err := parseGoSource("internal/agentbench/metrics.go", metricsSrc)
	if err != nil {
		return append(errs, fmt.Sprintf("parse metrics.go: %v", err))
	}
	compFn := findFuncDecl(metricsFile, "", "computeMetricsAndSummary")
	if compFn == nil || !funcAcceptsProxyTurnsSlice(compFn) {
		errs = append(errs, "computeMetricsAndSummary must accept []proxy.TurnRecord as its turn telemetry input")
	}
	errs = append(errs, checkNoClientLogConsumption("internal/agentbench/metrics.go", metricsFile, true)...)
	return errs
}

func isPkgCall(expr ast.Expr, pkgName, funcName string) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == pkgName && sel.Sel.Name == funcName
}

func isMethodCallOnAnyIdent(expr ast.Expr, allowedIdents map[string]bool, methodName string) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != methodName {
		return false
	}
	recv, ok := sel.X.(*ast.Ident)
	return ok && allowedIdents[recv.Name]
}

func funcAcceptsProxyTurnsSlice(fn *ast.FuncDecl) bool {
	if fn == nil || fn.Type == nil || fn.Type.Params == nil {
		return false
	}
	for _, field := range fn.Type.Params.List {
		arr, ok := field.Type.(*ast.ArrayType)
		if !ok || arr.Len != nil {
			continue
		}
		if sel, ok := arr.Elt.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "proxy" && sel.Sel.Name == "TurnRecord" {
				return true
			}
		}
	}
	return false
}

func checkNoClientLogConsumption(owner string, file *ast.File, forbidOutcomeType bool) []string {
	var errs []string
	for _, lit := range collectStringLiterals(file) {
		if slices.Contains(forbiddenClientArtifactLiterals, lit) {
			errs = append(errs, fmt.Sprintf("%s references client log artifact %q; metrics must derive solely from proxy turns.jsonl", owner, lit))
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if slices.Contains(forbiddenClientOutcomeIdents, id.Name) {
				errs = append(errs, fmt.Sprintf("%s references client artifact field %s; metrics must derive solely from proxy turns.jsonl", owner, id.Name))
			}
			if forbidOutcomeType && id.Name == "DriverRunOutcome" {
				errs = append(errs, fmt.Sprintf("%s references DriverRunOutcome; computeMetricsAndSummary must consume proxy turns only", owner))
			}
		}
		return true
	})
	return errs
}

func validateProxyIsolation(rel string, src []byte) []string {
	var errs []string
	file, err := parseGoSource(rel, src)
	if err != nil {
		return []string{fmt.Sprintf("parse %s: %v", rel, err)}
	}
	for _, imp := range collectImports(file) {
		for _, forbidden := range forbiddenProxyImports {
			if imp == forbidden || strings.HasPrefix(imp, forbidden+"/") {
				errs = append(errs, fmt.Sprintf("%s imports %q; L7 Observability Proxy must remain engine- and agent-agnostic", rel, imp))
			}
		}
	}
	if matches := reProxyHardcodedEntityBranch.FindAllString(string(src), -1); len(matches) > 0 {
		errs = append(errs, fmt.Sprintf("%s contains hardcoded engine/agent branch(es) %v; keep internal/proxy protocol-level only", rel, matches))
	}
	return errs
}

func validateProtocolBridgeWiring(servicesSrc, launchGatewaySrc []byte) []string {
	var errs []string
	svcFile, err := parseGoSource("studio/internal/core/services.go", servicesSrc)
	if err != nil {
		return []string{fmt.Sprintf("parse services.go: %v", err)}
	}
	if !collectSelectorNames(svcFile)["NewResponsesGatewayBridge"] {
		errs = append(errs, "studio/internal/core/services.go must wire proxy.NewResponsesGatewayBridge for non-intrusive Responses API bridging")
	}
	lgFile, err := parseGoSource("cmd/inferyard/launch_gateway.go", launchGatewaySrc)
	if err != nil {
		return append(errs, fmt.Sprintf("parse launch_gateway.go: %v", err))
	}
	attachFn := findFuncDecl(lgFile, "", "attachResponsesBridgeProxy")
	if attachFn == nil || attachFn.Body == nil {
		errs = append(errs, "cmd/inferyard/launch_gateway.go missing attachResponsesBridgeProxy")
	} else {
		sels := collectSelectorNames(attachFn.Body)
		if !sels["startProxy"] || !sels["BaseURL"] || !sels["AuthToken"] {
			errs = append(errs, "attachResponsesBridgeProxy must start L7 proxy and bind BaseURL + AuthToken")
		}
	}
	return errs
}
