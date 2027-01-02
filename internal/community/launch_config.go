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
	return scanLaunchTokens(safe, launchTokenScanOptions{
		commandTemplate:    true,
		maxTokens:          MaxLaunchCommandTokens,
		enforceTokenBounds: true,
	}).tokens
}

func SanitizeLaunchConfig(cfg *LaunchConfig) *LaunchConfig {
	if cfg == nil {
		return nil
	}
	out := &LaunchConfig{Formal: cfg.Formal, MemoryOverride: cfg.MemoryOverride}
	if len(cfg.Command) > 0 {
		out.Command = SanitizeLaunchCommand(cfg.Command)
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
	if len(cfg.StartupArgs) > 0 {
		filtered := sanitizeLaunchStartupArgs(cfg.StartupArgs, out.GPULayers != nil, out.Threads != nil)
		if len(filtered) > 0 {
			out.StartupArgs = filtered
		}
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
	return BuildLaunchConfigFromRunEngineWithTuning(engineName, command, startupArgs, "", ctxSize, nil)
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
	scanned := scanLaunchTokens(source, launchTokenScanOptions{
		keepNonPathWeights: true,
		extractContext:     true,
		extractGPULayers:   true,
		extractThreads:     true,
	})
	if cfg.ContextSize == nil {
		cfg.ContextSize = scanned.contextSize
	}
	cfg.GPULayers = scanned.gpuLayers
	cfg.Threads = scanned.threads
	if len(scanned.tokens) > 0 {
		cfg.StartupArgs = scanned.tokens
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
