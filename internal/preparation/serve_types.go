package preparation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

const (
	// SchemaVersion is the active v3 wire schema version for serve_plan documents.
	SchemaVersion = evidence.SchemaVersion
	// DefaultServePort is the default loopback port for standalone serve plans.
	DefaultServePort = 48857
	// DefaultContextSize is the default context size when unspecified by callers.
	DefaultContextSize = 8192
	// MaxGenerationTokens caps automatic context raising for generation budgets.
	MaxGenerationTokens = 32768
	// UpstreamDefaultContext is the PolyStrata/Strata upstream default context size.
	UpstreamDefaultContext = config.UpstreamDefaultContext
	// LocalAdapter is the OpenAI-compatible adapter identifier for local engines.
	LocalAdapter = config.LocalAdapter
	// PrismLlamaServerAdapter is the community llama-server adapter identifier.
	PrismLlamaServerAdapter = "prism_llama_server_v1"

	stateDirEnvVar    = "INFERYARD_NODE_STATE_DIR"
	maxConfigJSONSize = 16 * 1024 * 1024
)

// ServePrepareOptions configures PrepareServePlan (matching `inferyard serve prepare`).
type ServePrepareOptions struct {
	ModelPath          string
	ContextSize        int
	Port               *int
	OutDir             string
	InstallationPath   string
	EnginePath         string
	RuntimeReceiptPath string
	Formal             bool
	ExtraArgs          []string
	// SkipWritePlan suppresses writing serve-plan.json / serve-plan-formal.json to disk
	// for in-process callers that only consume the returned plan document.
	// When OutDir is empty, disk plan writing is also skipped automatically.
	SkipWritePlan bool

	// Optional environment/test overrides (zero values use live host probes).
	System        string
	StateDir      string
	DarwinNoMetal *bool
	GPUProbe      func(ctx context.Context, system string) map[string]any
	NVIDIAProbe   func(ctx context.Context) map[string]any
	AMDProbe      func(ctx context.Context, system string) map[string]any
}

// LocalLaunchOptions configures BuildLocalLaunchSpec (matching launch.py:startup).
type LocalLaunchOptions struct {
	Installation     map[string]any
	ModelPath        string
	PLEPaths         []string
	ServedModel      string
	ContextSize      int
	Port             int
	PolystrataConfig string
	OMLXBasePath     string
	Standalone       bool
	Backend          string
	System           string
	StateDir         string
	DarwinNoMetal    *bool
}

// LocalLaunchSpec describes a concrete local-engine process launch.
type LocalLaunchSpec struct {
	Executable       string
	StartupArgs      []string
	Argv             []string
	WorkingDirectory string
}

// PolystrataResolveOptions configures ResolvePolystrataModel.
type PolystrataResolveOptions struct {
	Ctx            context.Context
	Installation   map[string]any
	ModelInput     string
	OutDir         string
	ContextSize    *int
	System         string
	ServedModel    string
	Port           int
	IncludeVision  *bool
	ManagedLogPath string
	MinContext     *int
	GPUProbe       func(ctx context.Context, system string) map[string]any
}

// PolystrataResolvedModel holds the resolved PolyStrata/Strata model asset, config, and backend.
type PolystrataResolvedModel struct {
	ModelAsset        string
	ConfigPath        string
	DerivedConfig     map[string]any
	ContextSize       int
	FallbackTokenizer string
	ServedModel       string
	Backend           string
}

// ServiceApplyParams configures runtime parameter overrides for ApplyServiceParams.
type ServiceApplyParams struct {
	Family    string
	Formal    bool
	LANAccess bool
	GPULayers *int
	Threads   *int
	ExtraArgs []string
	Port      int
}

// BoolPtr returns a pointer to v.
func BoolPtr(v bool) *bool { return &v }

// IntPtr returns a pointer to v.
func IntPtr(v int) *int { return &v }

func normalizeHostOS(system string) string {
	switch strings.ToLower(strings.TrimSpace(system)) {
	case "":
		return platforms.PlatformName()
	case "darwin":
		return "Darwin"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	default:
		return strings.TrimSpace(system)
	}
}

func isStrataFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.RequiresRuntimeConfig
	}
	return family == "polystrata" || family == "strata"
}

func isDirectoryFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.DirectoryModel
	}
	return family == "mlx-lm" || family == "vllm" || family == "omlx"
}

func isPythonBinaryName(name string) bool {
	low := strings.ToLower(name)
	return strings.HasPrefix(low, "python") && !strings.Contains(low, "config")
}

func wrapPrepError(err error) error {
	if err == nil {
		return nil
	}
	var pErr *provisioning.PreparationError
	if errors.As(err, &pErr) {
		return pErr
	}
	var cPrep *config.PreparationError
	if errors.As(err, &cPrep) {
		return provisioning.NewPrepError(cPrep.Reason, cPrep.Code, nil)
	}
	var pf *evidence.PreflightError
	if errors.As(err, &pf) {
		return provisioning.NewPrepError(pf.Error(), 2, nil)
	}
	return err
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func anyToString(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func strictInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), true
		}
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func stringSliceFromAny(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		out := make([]string, len(x))
		copy(out, x)
		return out, true
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func deepCopyAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return deepCopyMap(x)
	case map[string]string:
		out := make(map[string]string, len(x))
		for k, val := range x {
			out[k] = val
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCopyAny(item)
		}
		return out
	case []string:
		out := make([]string, len(x))
		copy(out, x)
		return out
	default:
		return v
	}
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyAny(v)
	}
	return out
}

// splitRawParentBase splits a path into (parent, base) without lexical cleaning,
// using os.IsPathSeparator so symlink/.. segments in parent are preserved.
func splitRawParentBase(p string) (string, string) {
	vol := filepath.VolumeName(p)
	trimmed := p
	for len(trimmed) > len(vol)+1 && os.IsPathSeparator(trimmed[len(trimmed)-1]) {
		trimmed = trimmed[:len(trimmed)-1]
	}
	lastSep := -1
	for i := len(trimmed) - 1; i >= len(vol); i-- {
		if os.IsPathSeparator(trimmed[i]) {
			lastSep = i
			break
		}
	}
	if lastSep < len(vol) {
		if vol != "" {
			return vol, trimmed[len(vol):]
		}
		return ".", trimmed
	}
	base := trimmed[lastSep+1:]
	parent := trimmed[:lastSep]
	if parent == "" || parent == vol {
		parent = trimmed[:lastSep+1]
	}
	return parent, base
}

func pathBaseRaw(p string) string {
	_, base := splitRawParentBase(p)
	return base
}

func lowerSuffix(p string) string {
	base := pathBaseRaw(p)
	if base == "" || base == "." || base == ".." {
		return ""
	}
	idx := strings.LastIndexByte(base, '.')
	if idx <= 0 {
		return ""
	}
	if strings.Trim(base[:idx], ".") == "" {
		return ""
	}
	return strings.ToLower(base[idx:])
}

func pathStem(p string) string {
	base := pathBaseRaw(p)
	suf := lowerSuffix(base)
	if suf == "" {
		return base
	}
	return base[:len(base)-len(suf)]
}

func isSymlinkPath(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isRealDir(p string) bool {
	return isDir(p) && !isSymlinkPath(p)
}

func isUsableBinary(p, system string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if system == "Windows" || runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

func isRelativeTo(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func readStrictJSON(path, errReason string) (any, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigJSONSize {
		return nil, provisioning.NewPrepError(errReason, 2, nil)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return nil, provisioning.NewPrepError(errReason, 2, nil)
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, provisioning.NewPrepError(errReason, 2, nil)
	}
	return val, nil
}
