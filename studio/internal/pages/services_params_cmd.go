package pages

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func formatModelCompactMeta(m core.ModelAsset) string {
	var parts []string
	if memBytes := m.EffectiveMemoryBytes(); memBytes != nil && *memBytes > 0 {
		parts = append(parts, fmt.Sprintf("%.1f GiB", float64(*memBytes)/uiBytesPerGiB))
	}
	if m.ContextLength != nil && *m.ContextLength > 0 {
		parts = append(parts, l10n.TRf("models.serve.drawer.context_limit", "limit", formatContextTokens(*m.ContextLength)))
	}
	return strings.Join(parts, " · ")
}

func intPtrEqualUI(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func presetMatchesServiceState(p core.ServicePreset, st core.EngineState, requestedPort int) bool {
	if strings.TrimSpace(st.Family) == "mlx-lm" && len(st.Command) > 1 && p.Formal != preparation.IsFormalMLXArgv(st.Command) {
		return false
	}
	return defaultServiceContextSize(p.ContextSize) == defaultServiceContextSize(st.ContextSize) &&
		p.Port == requestedPort && p.LANAccess == st.LANAccess &&
		intPtrEqualUI(p.GPULayers, st.GPULayers) && intPtrEqualUI(p.Threads, st.Threads) &&
		slices.Equal(p.ExtraArgs, st.ExtraArgs)
}

func hasForbiddenExtraPrimaryFlagsForTarget(rawExtra string, remote bool) bool {
	tokens, ok := splitExtraArgs(rawExtra)
	if !ok || len(tokens) == 0 {
		return false
	}
	cleaned, ok := core.SanitizeExtraArgs(tokens)
	if !ok {
		return true
	}
	if remote {
		return core.HasForbiddenRemoteExtraArgs(cleaned)
	}
	return core.HasForbiddenStandaloneExtraArgs(cleaned)
}

func stripTierManagedExtraArgs(family, tier, rawExtra string) string {
	tokens, ok := splitExtraArgs(rawExtra)
	if !ok || len(tokens) == 0 {
		return rawExtra
	}
	cleaned, cleanOK := core.SanitizeExtraArgs(tokens)
	if !cleanOK {
		return rawExtra
	}
	kept := core.StripTierManagedArgs(family, tier, cleaned)
	return pick(slices.Equal(kept, cleaned), rawExtra, joinExtraArgs(kept))
}

const (
	previewAutoPortSentinel     = "\x00placeholder:auto-port\x00"
	previewModelSentinel        = "\x00placeholder:model\x00"
	previewStrataConfigSentinel = "\x00placeholder:strata-serve-config.json\x00"
)

func (s *viewState) resolvePreviewPortToken(req core.StandaloneStartRequest) string {
	if req.Port > 0 {
		return strconv.Itoa(req.Port)
	}
	if rawP := strings.TrimSpace(s.serviceParams.portText); rawP != "" && rawP != "0" {
		return rawP
	}
	if s.serviceParams.mode == serviceParamsModeRunning {
		if svc, ok := s.findManagedServiceByID(s.serviceParams.serviceID); ok && svc.Port > 0 {
			return strconv.Itoa(svc.Port)
		}
	}
	return previewAutoPortSentinel
}

func (s *viewState) resolvePreviewServedModelName(modelArg, family string) string {
	st := &s.serviceParams
	if st.mode == serviceParamsModeRunning {
		if svc, ok := s.findManagedServiceByID(st.serviceID); ok && svc.ModelName == st.model && strings.TrimSpace(svc.ServedModel) != "" {
			return strings.TrimSpace(svc.ServedModel)
		}
	}
	if modelArg == previewModelSentinel {
		return "model"
	}
	base := remotePathBase(modelArg)
	if ext := filepath.Ext(base); strings.EqualFold(ext, ".gguf") || strings.EqualFold(ext, ".ninfer") {
		base = base[:len(base)-len(ext)]
	}
	if base == "" || base == "." || base == "/" || base == string(filepath.Separator) {
		return "model"
	}
	return base
}

type previewTokenArgs struct {
	modelArg, servedName, ctxVal, host, portStr string
	modelAsset                                  core.ModelAsset
	hasModel                                    bool
	engAsset                                    core.EngineAsset
	hasEng                                      bool
	req                                         core.StandaloneStartRequest
}

func previewMLXServerModule(p previewTokenArgs) string {
	modelPath := ""
	if p.modelArg != "" && p.modelArg != previewModelSentinel {
		modelPath = p.modelArg
	}
	execPath := ""
	if p.hasEng {
		execPath = strings.TrimSpace(p.engAsset.Path)
	}
	if modelPath != "" {
		if _, _, ok := engines.ReadDirectoryModelType(modelPath); ok {
			plan := engines.ResolveMLXStandaloneServer(modelPath, execPath)
			if plan.Module == "mlx_vlm.server" || plan.NeedsVLM {
				return "mlx_vlm.server"
			}
			return "mlx_lm.server"
		}
	}
	modelName := p.req.Model
	modelArch := ""
	if p.hasModel {
		modelName = cmp.Or(strings.TrimSpace(p.modelAsset.Name), modelName)
		modelArch = strings.TrimSpace(p.modelAsset.Architecture)
	}
	if engines.ModelNeedsMLXVLMByMeta("", modelName, modelArch) {
		return "mlx_vlm.server"
	}
	return "mlx_lm.server"
}

func buildLlamaPreviewTokens(p previewTokenArgs) []string {
	localInst := p.hasEng && p.engAsset.Kind == "local_installation"
	exe := pick(p.hasEng && !localInst && strings.TrimSpace(p.engAsset.Path) != "", p.engAsset.Path, "llama-server")
	ngl := pick(p.req.GPULayers != nil, formatOptInt(p.req.GPULayers), "99")
	tokens := []string{exe, "-m", p.modelArg}
	if p.hasModel {
		for _, plePath := range config.ResolveModelCompanions(p.modelAsset.Path).PLEPaths {
			tokens = append(tokens, "--ple", plePath)
		}
	}
	tokens = append(tokens, "--n-gpu-layers", ngl, "-c", p.ctxVal, "--metrics")
	if !localInst {
		tokens = append(tokens, "--jinja")
	}
	tokens = append(tokens, "--alias", p.servedName)
	if p.req.Threads != nil {
		tokens = append(tokens, "--threads", strconv.Itoa(*p.req.Threads))
	}
	return append(tokens, "--host", p.host, "--port", p.portStr)
}

func previewBaseTokens(family string, p previewTokenArgs) []string {
	switch family {
	case "vllm":
		return []string{"python", "-m", "vllm.entrypoints.openai.api_server", "--model", p.modelArg, "--max-model-len", p.ctxVal, "--gpu-memory-utilization", "0.40", "--served-model-name", p.servedName, "--host", p.host, "--port", p.portStr}
	case "mlx-lm":
		if p.req.Formal {
			return []string{"python", "mlx_server.py", "--model", p.modelArg, "--max-model-len", p.ctxVal, "--served-model-name", p.servedName, "--host", p.host, "--port", p.portStr}
		}
		return []string{"python", "-m", previewMLXServerModule(p), "--model", p.modelArg, "--host", p.host, "--port", p.portStr}
	case "omlx":
		return []string{"omlx", "serve", "--model-dir", p.modelArg, "--host", p.host, "--port", p.portStr}
	case "polystrata", "strata":
		return []string{"python", "serve/server.py", "--engine", "strata", "--config", previewStrataConfigSentinel, "--host", p.host, "--port", p.portStr}
	case "ninfer":
		exe := pick(p.hasEng && p.engAsset.Kind != "local_installation" && strings.TrimSpace(p.engAsset.Path) != "", p.engAsset.Path, "ninfer-kvmem-server")
		return []string{exe, p.modelArg, "--max-context", p.ctxVal, "--model-id", p.servedName, "--kv-dtype", "int8", "--host", p.host, "--port", p.portStr}
	default:
		return buildLlamaPreviewTokens(p)
	}
}

func (s *viewState) buildServiceParamsCommandPreview(model core.ModelAsset, hasModel bool, req core.StandaloneStartRequest) string {
	st := &s.serviceParams
	family := s.serviceParamsEngineFamily(st.engine)
	engAsset, hasEng := s.findEngineAsset(st.engine)
	modelArg := cmp.Or(pick(hasModel, strings.TrimSpace(model.Path), ""), st.model, previewModelSentinel)
	tokens := previewBaseTokens(family, previewTokenArgs{
		modelArg: modelArg, servedName: s.resolvePreviewServedModelName(modelArg, family),
		ctxVal: strconv.FormatInt(defaultServiceContextSize(req.ContextSize), 10),
		host:   pick(st.lanAccess, "0.0.0.0", "127.0.0.1"), portStr: s.resolvePreviewPortToken(req),
		modelAsset: model, hasModel: hasModel, engAsset: engAsset, hasEng: hasEng, req: req,
	})
	userExtra, _ := splitExtraArgs(st.extraArgsText)
	effectiveExtra := composeStructuredExtraArgs(st, family, userExtra)
	if req.Formal && family == "mlx-lm" {
		effectiveExtra = preparation.StripFormalMLXStandaloneArgs(effectiveExtra)
	}
	if len(effectiveExtra) > 0 && len(tokens) > 0 {
		tokens = append([]string{tokens[0]}, core.MergeExtraFlags(family, tokens[1:], effectiveExtra)...)
	}
	return formatPreviewCommand(tokens, strings.HasPrefix(strings.ToLower(nodeTargetPlatform(s.activeNode())), "windows"))
}

func decodePreviewPlaceholder(arg string) (string, bool) {
	switch arg {
	case previewAutoPortSentinel:
		return "<auto-port>", true
	case previewModelSentinel:
		return "<model>", true
	case previewStrataConfigSentinel:
		return "<strata-serve-config.json>", true
	}
	return "", false
}

func isPOSIXShellSafeToken(arg string) bool {
	if arg == "" {
		return false
	}
	for i := 0; i < len(arg); i++ {
		ch := arg[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		switch ch {
		case '_', '@', '%', '+', '=', ':', ',', '.', '/', '-':
		default:
			return false
		}
	}
	return true
}

func quoteWindowsArgvToken(arg string) string {
	var b strings.Builder
	b.WriteByte('"')
	runes := []rune(arg)
	for i := 0; i < len(runes); {
		if runes[i] == '\\' {
			n := 0
			for i+n < len(runes) && runes[i+n] == '\\' {
				n++
			}
			b.WriteString(strings.Repeat(`\`, pick(i+n == len(runes) || runes[i+n] == '"', 2*n, n)))
			i += n
			continue
		}
		if runes[i] == '"' {
			b.WriteString(`\"`)
		} else {
			b.WriteRune(runes[i])
		}
		i++
	}
	b.WriteByte('"')
	return b.String()
}

func escapeCmdMeta(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`"&|<>()^%!`, r) {
			b.WriteByte('^')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func quoteWindowsShellArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\n\r\"'&|<>()^%!;,") && !strings.HasSuffix(arg, `\`) {
		return arg
	}
	argv := quoteWindowsArgvToken(arg)
	return pick(strings.ContainsAny(arg, `"%`), escapeCmdMeta(argv), argv)
}

func formatCommand(args []string, isWindows, allowPlaceholders bool) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if allowPlaceholders {
			if label, ok := decodePreviewPlaceholder(arg); ok {
				parts = append(parts, label)
				continue
			}
		}
		switch {
		case isWindows:
			parts = append(parts, quoteWindowsShellArg(arg))
		case !isPOSIXShellSafeToken(arg):
			parts = append(parts, "'"+strings.ReplaceAll(arg, "'", `'\''`)+"'")
		default:
			parts = append(parts, arg)
		}
	}
	return strings.Join(parts, " ")
}

func formatPreviewCommand(args []string, isWindows bool) string {
	return formatCommand(args, isWindows, true)
}
func formatShellCommand(args []string, isWindows bool) string {
	return formatCommand(args, isWindows, false)
}

var serviceExtraArgConflictRules = []struct {
	flags    []string
	labelKey string
}{
	{[]string{"-ngl", "--gpu-layers", "--n-gpu-layers"}, "services.params.gpu_layers_label"},
	{[]string{"-t", "--threads"}, "services.params.threads_label"},
	{[]string{"-fa", "--flash-attn"}, "common.flash_attn"},
	{[]string{"-ctk", "-ctv", "--cache-type-k", "--cache-type-v", "--kv-cache-dtype"}, "services.params.kv_cache_label"},
	{[]string{"-np", "--parallel", "--max-num-seqs", "--max-concurrent-requests"}, "common.max_concurrency"},
	{[]string{"--gpu-memory-utilization"}, "services.params.vllm_mem_label"},
	{[]string{"-tp", "--tensor-parallel-size"}, "services.params.vllm_tp_label"},
	{[]string{"--max-tokens"}, "services.params.mlx_max_tokens_label"},
	{[]string{"--memory-guard"}, "services.params.omlx_mem_guard_label"},
	{[]string{"--hot-cache-max-size"}, "services.params.omlx_hot_cache_label"},
	{[]string{"--paged-ssd-cache-max-size"}, "services.params.omlx_ssd_cache_label"},
	{[]string{"--no-cache"}, "services.params.omlx_no_cache_label"},
}

func (s *viewState) detectServiceExtraArgsConflicts(rawExtra string) []string {
	tokens, ok := splitExtraArgs(rawExtra)
	if !ok || len(tokens) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var hits []string
	for _, tok := range tokens {
		flagName, _, _ := strings.Cut(tok, "=")
		for _, r := range serviceExtraArgConflictRules {
			if !seen[r.labelKey] && slices.Contains(r.flags, flagName) {
				seen[r.labelKey] = true
				hits = append(hits, l10n.TR(r.labelKey))
			}
		}
	}
	return hits
}

func splitExtraArgs(raw string) ([]string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	runes := []rune(raw)
	var out []string
	var cur strings.Builder
	var quote rune
	inToken := false
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if quote == '\'' {
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if quote == '"' {
			if r == '\\' {
				n := 0
				for i+n < len(runes) && runes[i+n] == '\\' {
					n++
				}
				if i+n < len(runes) && runes[i+n] == '"' {
					cur.WriteString(strings.Repeat(`\`, n/2))
					if n%2 == 1 {
						cur.WriteRune('"')
					} else {
						quote = 0
					}
					i += n
				} else {
					cur.WriteString(strings.Repeat(`\`, n))
					i += n - 1
				}
				continue
			}
			if r == '"' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		switch r {
		case '\'', '"':
			quote, inToken = r, true
		case ' ', '\t', '\n', '\r':
			if inToken {
				out = append(out, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inToken {
		out = append(out, cur.String())
	}
	return out, true
}

func joinExtraArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "" || strings.ContainsAny(arg, " \t\n\r\"'") || strings.HasSuffix(arg, `\`) {
			parts = append(parts, quoteWindowsArgvToken(arg))
		} else {
			parts = append(parts, arg)
		}
	}
	return strings.Join(parts, " ")
}
