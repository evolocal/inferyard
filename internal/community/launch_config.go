package community

import (
	"errors"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/preparation"
)

const (
	MaxLaunchCommandTokens = 48
	MaxLaunchStartupArgs   = 32
	MaxLaunchTokenLen      = 256
)

type LaunchTuning struct {
	Source      string   `json:"source"`                 // "strata_auto" | "splash_auto" | "llama_cpp_auto" | "mlx_lm_auto" | "vllm_auto" | "inferyard_sweep" | "manual"
	AnswerClass string   `json:"answer_class,omitempty"` // "exact" | "placement" | "nonrepeatable" | "quality"
	Mode        string   `json:"mode,omitempty"`         // "quick" | "thorough"
	GainPct     *float64 `json:"gain_pct,omitempty"`     // finite in [-100, 10000]
}

type LaunchConfig struct {
	Command       []string          `json:"command,omitempty"`
	StartupArgs   []string          `json:"startup_args,omitempty"`
	ContextSize   *int64            `json:"context_size,omitempty"`
	GPULayers     *int              `json:"gpu_layers,omitempty"`
	Threads       *int              `json:"threads,omitempty"`
	Formal        bool              `json:"formal,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	RequestParams map[string]any    `json:"request_params,omitempty"`
	Tuning        *LaunchTuning     `json:"tuning,omitempty"`
}

type DeepLinkLaunchTarget struct {
	ArtifactID    string
	Title         string
	Engine        string
	ContextSize   int64
	GPULayers     *int
	Threads       *int
	ExtraArgs     []string
	Formal        bool
	Env           map[string]string
	RequestParams map[string]any
	Tuning        *LaunchTuning
}

var (
	modelPathFlags = map[string]bool{
		"-m": true, "--model": true, "--model-path": true, "--model-dir": true, "--weights": true,
	}
	configPathFlags = map[string]bool{
		"--config": true,
	}
	dropLocalPathFlags = map[string]bool{
		"--paged-ssd-cache-dir": true, "--base-path": true, "--log-file": true, "--mmproj": true, "--lora": true,
		"--cache-dir": true, "--chat-template-file": true,
	}
	portOrHostFlags = map[string]bool{
		"--port": true, "-p": true, "--host": true, "-H": true,
	}
	ctxFlags = map[string]bool{
		"-c": true, "--ctx-size": true, "--context-length": true, "--max-model-len": true,
		"--max-context": true, "--max-ctx": true,
	}
	gpuLayerFlags = map[string]bool{
		"--n-gpu-layers": true, "-ngl": true, "--gpu-layers": true,
	}
	threadFlags = map[string]bool{
		"--threads": true, "-t": true,
	}
)

func hasControlRunes(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func looksLikeLocalPath(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || trimmed == "<model>" || trimmed == "<config>" {
		return false
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `\\`) {
		return true
	}
	if len(trimmed) >= 3 && trimmed[1] == ':' && (trimmed[2] == '\\' || trimmed[2] == '/') {
		return true
	}
	lower := strings.ToLower(trimmed)
	for _, ext := range modelFileExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return strings.Contains(trimmed, `\`) || strings.Count(trimmed, "/") >= 2
}

func sanitizeBinaryToken(tok string) string {
	trimmed := strings.TrimSpace(tok)
	if trimmed == "" {
		return ""
	}
	// Handle both POSIX and Windows paths regardless of host OS.
	normalized := strings.ReplaceAll(trimmed, `\`, "/")
	base := path.Base(normalized)
	if base == "." || base == "/" || base == "" {
		return filepath.Base(trimmed)
	}
	return base
}

// SanitizeLaunchCommand produces a shareable, credential-free and path-redacted command template.
func SanitizeLaunchCommand(argv []string) []string {
	safe := preparation.DisplayCommand(argv)
	if len(safe) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(safe), MaxLaunchCommandTokens))
	for i := 0; i < len(safe) && len(out) < MaxLaunchCommandTokens; i++ {
		tok := strings.TrimSpace(safe[i])
		if tok == "" || len(tok) > MaxLaunchTokenLen || hasControlRunes(tok) {
			continue
		}
		if i == 0 {
			if bin := sanitizeBinaryToken(tok); bin != "" {
				out = append(out, bin)
			}
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		if dropLocalPathFlags[lowKey] {
			if !hasEq && i+1 < len(safe) {
				i++
			}
			continue
		}
		if portOrHostFlags[lowKey] {
			if !hasEq && i+1 < len(safe) {
				i++
			}
			continue
		}
		if configPathFlags[lowKey] || modelPathFlags[lowKey] {
			placeholder := "<model>"
			if configPathFlags[lowKey] {
				placeholder = "<config>"
			}
			if hasEq {
				if looksLikeLocalPath(val) {
					out = append(out, key+"="+placeholder)
				} else {
					out = append(out, tok)
				}
			} else {
				out = append(out, tok)
				if i+1 < len(safe) && len(out) < MaxLaunchCommandTokens {
					next := strings.TrimSpace(safe[i+1])
					if looksLikeLocalPath(next) {
						out = append(out, placeholder)
					} else if next != "" && len(next) <= MaxLaunchTokenLen && !hasControlRunes(next) {
						out = append(out, next)
					}
					i++
				}
			}
			continue
		}
		if isServerPyScriptToken(tok) {
			out = append(out, "serve/server.py")
			continue
		}
		if looksLikeLocalPath(tok) {
			out = append(out, "<model>")
			continue
		}
		out = append(out, tok)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func SanitizeLaunchConfig(cfg *LaunchConfig) *LaunchConfig {
	if cfg == nil {
		return nil
	}
	out := &LaunchConfig{Formal: cfg.Formal}
	if len(cfg.Command) > 0 {
		out.Command = SanitizeLaunchCommand(cfg.Command)
	}
	if len(cfg.StartupArgs) > 0 {
		if cleaned, err := preparation.SanitizeExtraArgs(cfg.StartupArgs); err == nil && len(cleaned) > 0 {
			filtered := make([]string, 0, min(len(cleaned), MaxLaunchStartupArgs))
			for i := 0; i < len(cleaned) && len(filtered) < MaxLaunchStartupArgs; i++ {
				tok := cleaned[i]
				if len(tok) > MaxLaunchTokenLen || hasControlRunes(tok) {
					continue
				}
				key, val, hasEq := strings.Cut(tok, "=")
				lowKey := strings.ToLower(key)
				if lowKey == "--weights" {
					if hasEq {
						if !looksLikeLocalPath(val) {
							filtered = append(filtered, tok)
						}
						continue
					}
					if i+1 < len(cleaned) {
						next := cleaned[i+1]
						i++
						if !looksLikeLocalPath(next) && len(next) <= MaxLaunchTokenLen && !hasControlRunes(next) && len(filtered)+2 <= MaxLaunchStartupArgs {
							filtered = append(filtered, tok, next)
						}
					}
					continue
				}
				if dropLocalPathFlags[lowKey] || portOrHostFlags[lowKey] || modelPathFlags[lowKey] || configPathFlags[lowKey] {
					if !hasEq && i+1 < len(cleaned) {
						i++
					}
					continue
				}
				if isServerPyScriptToken(tok) || looksLikeLocalPath(tok) {
					continue
				}
				filtered = append(filtered, tok)
			}
			if len(filtered) > 0 {
				out.StartupArgs = filtered
			}
		}
	}
	if cfg.ContextSize != nil && *cfg.ContextSize >= 1 && *cfg.ContextSize <= 10_000_000 {
		v := *cfg.ContextSize
		out.ContextSize = &v
	}
	if cfg.GPULayers != nil && *cfg.GPULayers >= -1 && *cfg.GPULayers <= 9999 {
		v := *cfg.GPULayers
		out.GPULayers = &v
	}
	if cfg.Threads != nil && *cfg.Threads >= 1 && *cfg.Threads <= 4096 {
		v := *cfg.Threads
		out.Threads = &v
	}
	out.Env = sanitizeLaunchEnv(cfg.Env)
	out.RequestParams = sanitizeLaunchRequestParams(cfg.RequestParams)
	out.Tuning = sanitizeLaunchTuning(cfg.Tuning)
	if len(out.Command) == 0 && len(out.StartupArgs) == 0 && out.ContextSize == nil &&
		out.GPULayers == nil && out.Threads == nil && !out.Formal &&
		len(out.Env) == 0 && len(out.RequestParams) == 0 && out.Tuning == nil {
		return nil
	}
	return out
}

func isDriverPythonEntrypointModule(mod string) bool {
	if mod == "" {
		return false
	}
	for _, drv := range engine.All() {
		if det, ok := engine.As[engine.DetectionSpecProvider](drv); ok {
			for _, em := range det.DetectionSpec().PythonEntrypointModules {
				if strings.EqualFold(em, mod) {
					return true
				}
			}
			if len(det.DetectionSpec().PythonEntrypointModules) > 0 && strings.HasPrefix(mod, drv.ID()+".") {
				return true
			}
		}
	}
	return false
}

func stripDriverSubcommandPrefix(family string, args []string) []string {
	if len(args) == 0 {
		return args
	}
	out := args
	// Strip Python module launch prefixes declared by driver DetectionSpec.
	if len(out) >= 2 && out[0] == "-m" {
		if isDriverPythonEntrypointModule(strings.ToLower(strings.TrimSpace(out[1]))) {
			out = out[2:]
		}
	}
	if len(out) > 0 && strings.EqualFold(strings.TrimSpace(out[0]), "serve") {
		if det, ok := engine.DetectionOf(family); ok && len(det.CommandPreviewPrefix) >= 2 && strings.EqualFold(det.CommandPreviewPrefix[1], "serve") {
			out = out[1:]
		}
	}
	return out
}

// BuildLaunchConfigFromStartupArgs extracts structured launch parameters from frozen startup_args / command.
func BuildLaunchConfigFromStartupArgs(engineName string, command, startupArgs []string, ctxSize *int64) *LaunchConfig {
	return BuildLaunchConfigFromRunEngine(engineName, command, startupArgs, "", ctxSize)
}

// BuildLaunchConfigFromRunEngine extracts structured launch parameters including runtime-config artifacts.
func BuildLaunchConfigFromRunEngine(engineName string, command, startupArgs []string, runtimeConfigPath string, ctxSize *int64) *LaunchConfig {
	return BuildLaunchConfigFromRunEngineWithTuning(engineName, command, startupArgs, runtimeConfigPath, ctxSize, nil)
}

// BuildLaunchConfigFromRunEngineWithTuning extracts structured launch parameters including
// runtime-config artifacts or CLI-flag engine.tuning provenance metadata.
func BuildLaunchConfigFromRunEngineWithTuning(engineName string, command, startupArgs []string, runtimeConfigPath string, ctxSize *int64, engineTuning map[string]any) *LaunchConfig {
	if caps, ok := engine.CapabilitiesOf(engineName); ok && caps.RequiresRuntimeConfig {
		return buildRuntimeConfigLaunchConfig(engineName, command, startupArgs, runtimeConfigPath, ctxSize)
	}
	cfg := &LaunchConfig{Command: command, ContextSize: ctxSize}
	source := startupArgs
	if len(source) == 0 && len(command) > 1 {
		source = command[1:]
	}
	source = stripDriverSubcommandPrefix(engineName, source)
	var extra []string
	for i := 0; i < len(source); i++ {
		tok := strings.TrimSpace(source[i])
		if tok == "" {
			continue
		}
		key, val, hasEq := strings.Cut(tok, "=")
		lowKey := strings.ToLower(key)
		nextVal := func() (string, bool) {
			if hasEq {
				return val, true
			}
			if i+1 < len(source) {
				i++
				return strings.TrimSpace(source[i]), true
			}
			return "", false
		}
		switch {
		case ctxFlags[lowKey]:
			if vStr, ok := nextVal(); ok {
				if n, err := strconv.ParseInt(vStr, 10, 64); err == nil && n > 0 && cfg.ContextSize == nil {
					cfg.ContextSize = &n
				}
			}
		case gpuLayerFlags[lowKey]:
			if vStr, ok := nextVal(); ok {
				if n, err := strconv.Atoi(vStr); err == nil {
					cfg.GPULayers = &n
				}
			}
		case threadFlags[lowKey]:
			if vStr, ok := nextVal(); ok {
				if n, err := strconv.Atoi(vStr); err == nil {
					cfg.Threads = &n
				}
			}
		case lowKey == "--weights":
			if hasEq {
				if !looksLikeLocalPath(val) {
					extra = append(extra, tok)
				}
			} else if i+1 < len(source) {
				next := strings.TrimSpace(source[i+1])
				i++
				if next != "" && !looksLikeLocalPath(next) {
					extra = append(extra, tok, next)
				}
			}
		case modelPathFlags[lowKey], configPathFlags[lowKey], portOrHostFlags[lowKey], dropLocalPathFlags[lowKey]:
			if !hasEq && i+1 < len(source) {
				i++
			}
		default:
			if !isServerPyScriptToken(tok) && !looksLikeLocalPath(tok) {
				extra = append(extra, tok)
			}
		}
	}
	if len(extra) > 0 {
		cfg.StartupArgs = extra
	}
	if tune := extractLaunchTuningFromMap(engineTuning); tune != nil {
		cfg.Tuning = tune
	}
	if len(cfg.Command) == 0 {
		cfg.Command = synthesizeLaunchCommand(engineName, cfg)
	}
	return SanitizeLaunchConfig(cfg)
}

func preferredContextFlag(drv engine.Driver) string {
	b, ok := engine.As[engine.LaunchArgBuilder](drv)
	if !ok {
		return ""
	}
	flags := b.ContextFlags()
	for _, f := range flags {
		if strings.HasPrefix(f, "--") {
			return f
		}
	}
	if len(flags) > 0 {
		return flags[0]
	}
	return ""
}

func synthesizeLaunchCommand(family string, cfg *LaunchConfig) []string {
	drv, ok := engine.Lookup(family)
	if !ok {
		return nil
	}
	det, ok := engine.DetectionOf(drv.ID())
	if !ok || len(det.CommandPreviewPrefix) == 0 {
		return nil
	}
	cmd := slices.Clone(det.CommandPreviewPrefix)
	if cfg.ContextSize != nil && *cfg.ContextSize > 0 && drv.Capabilities().SupportsContextTuning {
		if flag := preferredContextFlag(drv); flag != "" {
			cmd = append(cmd, flag, strconv.FormatInt(*cfg.ContextSize, 10))
		}
	}
	if cfg.GPULayers != nil && det.PreviewGPULayersFlag != "" {
		cmd = append(cmd, det.PreviewGPULayersFlag, strconv.Itoa(*cfg.GPULayers))
	}
	if cfg.Threads != nil && det.PreviewThreadsFlag != "" {
		cmd = append(cmd, det.PreviewThreadsFlag, strconv.Itoa(*cfg.Threads))
	}
	cmd = append(cmd, cfg.StartupArgs...)
	return cmd
}

// ParseLaunchDeepLink validates and parses an `inferyard://launch?...` URL safely.
func ParseLaunchDeepLink(rawURL string) (DeepLinkLaunchTarget, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_url")
	}
	if !strings.EqualFold(u.Scheme, "inferyard") {
		return DeepLinkLaunchTarget{}, errors.New("unsupported_deeplink_scheme")
	}
	action := strings.ToLower(strings.Trim(strings.TrimSpace(u.Host)+strings.TrimSpace(u.Path), "/"))
	if action != "launch" {
		return DeepLinkLaunchTarget{}, errors.New("unsupported_deeplink_action")
	}
	q := u.Query()
	artifactID := strings.TrimSpace(q.Get("artifact_id"))
	title := strings.TrimSpace(q.Get("title"))
	if artifactID == "" && title == "" {
		return DeepLinkLaunchTarget{}, errors.New("missing_deeplink_model")
	}
	target := DeepLinkLaunchTarget{
		ArtifactID: truncateRunes(artifactID, 160),
		Title:      truncateRunes(title, 160),
		Engine:     truncateRunes(strings.ToLower(strings.TrimSpace(q.Get("engine"))), 64),
		Formal:     q.Get("formal") == "1" || strings.EqualFold(q.Get("formal"), "true"),
	}
	if rawCtx := strings.TrimSpace(q.Get("context_size")); rawCtx != "" {
		n, err := strconv.ParseInt(rawCtx, 10, 64)
		if err != nil || n < 1 || n > 10_000_000 {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_context_size")
		}
		target.ContextSize = n
	}
	if rawGPU := strings.TrimSpace(q.Get("gpu_layers")); rawGPU != "" {
		n, err := strconv.Atoi(rawGPU)
		if err != nil || n < -1 || n > 9999 {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_gpu_layers")
		}
		target.GPULayers = &n
	}
	if rawThreads := strings.TrimSpace(q.Get("threads")); rawThreads != "" {
		n, err := strconv.Atoi(rawThreads)
		if err != nil || n < 1 || n > 4096 {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_threads")
		}
		target.Threads = &n
	}
	if rawArgs := q["arg"]; len(rawArgs) > 0 {
		cleaned, err := preparation.SanitizeExtraArgs(rawArgs)
		if err != nil {
			return DeepLinkLaunchTarget{}, errors.New("invalid_deeplink_args")
		}
		target.ExtraArgs = cleaned
	}
	if err := parseDeepLinkTuningFields(q, &target); err != nil {
		return DeepLinkLaunchTarget{}, err
	}
	return target, nil
}

func BuildLaunchDeepLink(target DeepLinkLaunchTarget) string {
	q := url.Values{}
	if id := strings.TrimSpace(target.ArtifactID); id != "" {
		q.Set("artifact_id", id)
	}
	if title := strings.TrimSpace(target.Title); title != "" {
		q.Set("title", title)
	}
	if eng := strings.ToLower(strings.TrimSpace(target.Engine)); eng != "" {
		q.Set("engine", eng)
	}
	if target.ContextSize > 0 {
		q.Set("context_size", strconv.FormatInt(target.ContextSize, 10))
	}
	if target.GPULayers != nil {
		q.Set("gpu_layers", strconv.Itoa(*target.GPULayers))
	}
	if target.Threads != nil {
		q.Set("threads", strconv.Itoa(*target.Threads))
	}
	if target.Formal {
		q.Set("formal", "1")
	}
	for _, arg := range target.ExtraArgs {
		if trimmed := strings.TrimSpace(arg); trimmed != "" {
			q.Add("arg", trimmed)
		}
	}
	appendDeepLinkTuningFields(q, target)
	return "inferyard://launch?" + q.Encode()
}
