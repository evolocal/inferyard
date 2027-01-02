package community

import (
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
	Source               string   `json:"source"`
	AnswerClass          string   `json:"answer_class,omitempty"`
	Mode                 string   `json:"mode,omitempty"`
	GainPct              *float64 `json:"gain_pct,omitempty"`
	BaseTPS              *float64 `json:"base_tps,omitempty"`
	TunedTPS             *float64 `json:"tuned_tps,omitempty"`
	ChangedArgs          []string `json:"changed_args,omitempty"`
	ChangedEnv           []string `json:"changed_env,omitempty"`
	ChangedRequestParams []string `json:"changed_request_params,omitempty"`
}

type LaunchConfig struct {
	Command       []string          `json:"command,omitempty"`
	StartupArgs   []string          `json:"startup_args,omitempty"`
	ContextSize   *int64            `json:"context_size,omitempty"`
	GPULayers     *int              `json:"gpu_layers,omitempty"`
	Threads       *int              `json:"threads,omitempty"`
	Formal         bool              `json:"formal,omitempty"`
	MemoryOverride bool              `json:"memory_override,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	RequestParams  map[string]any    `json:"request_params,omitempty"`
	Tuning         *LaunchTuning     `json:"tuning,omitempty"`
}

func (cfg *LaunchConfig) IsZero() bool {
	if cfg == nil {
		return true
	}
	return len(cfg.Command) == 0 && len(cfg.StartupArgs) == 0 && cfg.ContextSize == nil &&
		cfg.GPULayers == nil && cfg.Threads == nil && !cfg.Formal && !cfg.MemoryOverride &&
		len(cfg.Env) == 0 && len(cfg.RequestParams) == 0 && cfg.Tuning == nil
}

type DeepLinkLaunchTarget struct {
	ArtifactID     string
	Title          string
	Engine         string
	ContextSize    int64
	GPULayers      *int
	Threads        *int
	ExtraArgs      []string
	Formal         bool
	MemoryOverride bool
	Env            map[string]string
	RequestParams  map[string]any
	Tuning         *LaunchTuning
}

func (t DeepLinkLaunchTarget) LaunchConfig() *LaunchConfig {
	cfg := &LaunchConfig{
		StartupArgs:    slices.Clone(t.ExtraArgs),
		GPULayers:      t.GPULayers,
		Threads:        t.Threads,
		Formal:         t.Formal,
		MemoryOverride: t.MemoryOverride,
		Env:            t.Env,
		RequestParams:  t.RequestParams,
		Tuning:         t.Tuning,
	}
	if t.ContextSize > 0 {
		v := t.ContextSize
		cfg.ContextSize = &v
	}
	return SanitizeLaunchConfig(cfg)
}

var (
	modelPathFlags = map[string]bool{
		"-m": true, "--model": true, "--model-path": true, "--model-dir": true, "--weights": true,
	}
	configPathFlags = map[string]bool{
		"--config": true,
	}
	mmprojPathFlags = map[string]bool{
		"--mmproj": true,
	}
	dropLocalPathFlags = map[string]bool{
		"--paged-ssd-cache-dir": true, "--base-path": true, "--log-file": true, "--lora": true,
		"--cache-dir": true, "--chat-template": true, "--chat-template-file": true,
		"--serve-record": true, "-md": true, "--model-draft": true, "--draft-model": true, "--ple": true, "--ple-gguf": true,
	}
	portOrHostFlags = map[string]bool{
		"--port": true, "-p": true, "--host": true, "-h": true,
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
	if trimmed == "" || trimmed == "<model>" || trimmed == "<config>" || trimmed == "<mmproj>" {
		return false
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, "./") || strings.HasPrefix(trimmed, "../") || strings.HasPrefix(trimmed, `\\`) {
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
	normalized := strings.ReplaceAll(trimmed, `\`, "/")
	base := path.Base(normalized)
	if base == "." || base == "/" || base == "" {
		return filepath.Base(trimmed)
	}
	return base
}

func SanitizeLaunchCommand(argv []string) []string {
	safe := preparation.DisplayCommand(argv)
	if len(safe) == 0 {
		return nil
	}
	for _, a := range safe {
		if isLaunchCredentialToken(a) {
			return nil
		}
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
		if configPathFlags[lowKey] || modelPathFlags[lowKey] || mmprojPathFlags[lowKey] {
			placeholder := "<model>"
			if configPathFlags[lowKey] {
				placeholder = "<config>"
			} else if mmprojPathFlags[lowKey] {
				placeholder = "<mmproj>"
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
		if hasEq && looksLikeLocalPath(val) {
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
	out := &LaunchConfig{Formal: cfg.Formal, MemoryOverride: cfg.MemoryOverride}
	if len(cfg.Command) > 0 {
		out.Command = SanitizeLaunchCommand(cfg.Command)
	}
	if len(cfg.StartupArgs) > 0 {
		filtered := sanitizeLaunchStartupArgs(cfg.StartupArgs)
		if len(filtered) > 0 {
			out.StartupArgs = filtered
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
	if out.IsZero() {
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

func BuildLaunchConfigFromStartupArgs(engineName string, command, startupArgs []string, ctxSize *int64) *LaunchConfig {
	return BuildLaunchConfigFromRunEngine(engineName, command, startupArgs, "", ctxSize)
}

func BuildLaunchConfigFromRunEngine(engineName string, command, startupArgs []string, runtimeConfigPath string, ctxSize *int64) *LaunchConfig {
	return BuildLaunchConfigFromRunEngineWithTuning(engineName, command, startupArgs, runtimeConfigPath, ctxSize, nil)
}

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
		case mmprojPathFlags[lowKey]:
			if hasEq {
				if looksLikeLocalPath(val) {
					extra = append(extra, key+"=<mmproj>")
				} else if val != "" && !isLaunchCredentialToken(val) {
					extra = append(extra, tok)
				}
			} else if i+1 < len(source) {
				next := strings.TrimSpace(source[i+1])
				i++
				if looksLikeLocalPath(next) {
					extra = append(extra, tok, "<mmproj>")
				} else if next != "" && !isLaunchCredentialToken(next) {
					extra = append(extra, tok, next)
				}
			}
		case modelPathFlags[lowKey], configPathFlags[lowKey], portOrHostFlags[lowKey], dropLocalPathFlags[lowKey]:
			if !hasEq && i+1 < len(source) {
				i++
			}
		case isLaunchCredentialFlag(lowKey):
			if !hasEq && i+1 < len(source) {
				i++
			}
		default:
			if !isLaunchCredentialToken(tok) && !isServerPyScriptToken(tok) && !looksLikeLocalPath(tok) && !(hasEq && looksLikeLocalPath(val)) {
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
