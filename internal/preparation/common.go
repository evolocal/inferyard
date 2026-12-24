package preparation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/internal/tuning"
)

const (
	SchemaVersion           = evidence.SchemaVersion
	DefaultServePort        = 48857
	DefaultContextSize      = 8192
	MaxGenerationTokens     = 32768
	UpstreamDefaultContext  = config.UpstreamDefaultContext
	LocalAdapter            = config.LocalAdapter
	PrismLlamaServerAdapter = "prism_llama_server_v1"

	stateDirEnvVar    = "INFERYARD_NODE_STATE_DIR"
	maxConfigJSONSize = 16 * 1024 * 1024
)

type ServePrepareOptions struct {
	ModelPath, OutDir, InstallationPath, EnginePath, RuntimeReceiptPath, System, StateDir string
	ContextSize                                                                           int
	Port                                                                                  *int
	Formal, SkipWritePlan                                                                 bool
	ExtraArgs                                                                             []string
	PreflightExtraArgs                                                                    []string
	StrataTune                                                                            *tuning.StrataTuneOverlay
	DarwinNoMetal                                                                         *bool
	GPUProbe                                                                              func(ctx context.Context, system string) map[string]any
	NVIDIAProbe                                                                           func(ctx context.Context) map[string]any
	AMDProbe                                                                              func(ctx context.Context, system string) map[string]any
}

type LocalLaunchOptions struct {
	Installation                                                                      map[string]any
	ModelPath, ServedModel, PolystrataConfig, OMLXBasePath, Backend, System, StateDir string
	PLEPaths                                                                          []string
	ContextSize, Port                                                                 int
	Standalone                                                                        bool
	DarwinNoMetal                                                                     *bool
}

type LocalLaunchSpec struct {
	Executable, WorkingDirectory string
	StartupArgs, Argv            []string
}

type PolystrataResolveOptions struct {
	Ctx                                                     context.Context
	Installation                                            map[string]any
	ModelInput, OutDir, System, ServedModel, ManagedLogPath string
	ContextSize, MinContext                                 *int
	Port                                                    int
	IncludeVision                                           *bool
	StrataTune                                              *tuning.StrataTuneOverlay
	GPUProbe                                                func(ctx context.Context, system string) map[string]any
}

type PolystrataResolvedModel struct {
	ModelAsset, ConfigPath, FallbackTokenizer, ServedModel, Backend string
	DerivedConfig                                                   map[string]any
	ContextSize                                                     int
}

type ServiceApplyParams struct {
	Family             string
	Formal, LANAccess  bool
	GPULayers, Threads *int
	ExtraArgs          []string
	Port               int
}

type CreateCandidateOptions struct {
	Workspace, Preflight, Model, Engine, RuntimeReceipt, Installation, Profile string
	Bundle, Out, Results, ServedModel, ReasoningMode, ReasoningEffort          string
	PromptCache, Endpoint, ModelRepo, ModelRevision, ModelSourceRecord         string
	MLXStateDir, System, Arch                                                  string
	Bundles, Outs, ExtraArgs                                                   []string
	Port, ContextSize, MaxTokens, ServicePID                                   *int
	TimeoutSeconds, Temperature                                                *float64
	DarwinNoMetal                                                              *bool
	AutoTune                                                                   *tuning.AutoTuneOverlay
	EnvSnapshot                                                                func(ctx context.Context) (map[string]any, error)
	HardwareProbe                                                              func(ctx context.Context, diskPath string) (map[string]any, error)
	GPUProbe                                                                   func(ctx context.Context, system string) map[string]any
	NVIDIAProbe                                                                func(ctx context.Context) map[string]any
	AMDProbe                                                                   func(ctx context.Context, system string) map[string]any
	ProcessProbe                                                               func(pid int) (platforms.LiveProcessSnapshot, error)
	VersionProbe                                                               func(ctx context.Context, exe string, timeout time.Duration) (string, string, error)
}

type ContextSpeedCandidateOptions struct {
	EnginePath, RuntimeReceipt, ModelPath, OutDir, ResultsDir, System, Arch string
	ContextSize, Port                                                       int
	GPULayers                                                               *int
	ExtraArgs                                                               []string
	DarwinNoMetal                                                           *bool
	EnvSnapshot                                                             func(ctx context.Context) (map[string]any, error)
	HardwareProbe                                                           func(ctx context.Context, diskPath string) (map[string]any, error)
	NVIDIAProbe                                                             func(ctx context.Context) map[string]any
	VersionProbe                                                            func(ctx context.Context, exe string, timeout time.Duration) (string, string, error)
}

type ContextSpeedCandidateResult struct {
	CandidatePath, OutDir, EnginePath, Backend string
	StartupArgs                                []string
	Details                                    map[string]any
}

type BindServiceOptions struct {
	CandidatePath, Endpoint, OutDir, MLXStateDir string
	PID                                          int
}

func BoolPtr(v bool) *bool { return &v }
func IntPtr(v int) *int    { return &v }

func checkCtx(ctx context.Context) error {
	if ctx != nil {
		return ctx.Err()
	}
	return nil
}

func unwrapContextErr(ctx context.Context, err error) (error, bool) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err, true
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err(), true
	}
	return err, false
}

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
	}
	return strings.TrimSpace(system)
}

func normalizeStrataBackend(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "rocm", "hip":
		return "hip"
	case "metal", "cuda", "cpu":
		return s
	}
	return ""
}

func envMapFromInstallation(inst map[string]any) map[string]string {
	out := map[string]string{}
	if rawEnv, ok := asMap(inst["environment"]); ok {
		for k, v := range rawEnv {
			out[k] = anyToString(v)
		}
	} else if rawEnvStr, ok := inst["environment"].(map[string]string); ok {
		maps.Copy(out, rawEnvStr)
	}
	return out
}

func ggufMaxContext(md map[string]any) int64 {
	if arch := strVal(md["general.architecture"]); arch != "" {
		if v, ok := strictInt(md[arch+".context_length"]); ok && v > 0 {
			return v
		}
	}
	return 0
}

func resolveStrictOrEmpty(p string) string { res, _ := evidence.ResolvePathStrict(p); return res }

func isStrataFamily(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.RequiresRuntimeConfig
}

func isDirectoryFamily(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.DirectoryModel
}

func allowedCandidatePlatforms(family string) []provisioning.PlatformPair {
	drv, ok := engine.Lookup(family)
	if !ok {
		return []provisioning.PlatformPair{{System: "Darwin", Arch: "arm64"}}
	}
	var out []provisioning.PlatformPair
	for _, entry := range []struct {
		goos string
		pair provisioning.PlatformPair
	}{
		{"darwin", provisioning.PlatformPair{System: "Darwin", Arch: "arm64"}},
		{"linux", provisioning.PlatformPair{System: "Linux", Arch: "x64"}},
		{"windows", provisioning.PlatformPair{System: "Windows", Arch: "x64"}},
	} {
		if len(drv.Meta().Platforms[entry.goos]) > 0 {
			out = append(out, entry.pair)
		}
	}
	return out
}

func wrapPrepError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*provisioning.PreparationError](err); ok {
		return err
	}
	if cPrep, ok := errors.AsType[*config.PreparationError](err); ok {
		return provisioning.NewPrepError(cPrep.Reason, cPrep.Code, nil)
	}
	if pf, ok := errors.AsType[*evidence.PreflightError](err); ok {
		return provisioning.NewPrepError(pf.Error(), 2, nil)
	}
	return err
}

func strVal(v any) string                { s, _ := v.(string); return s }
func asMap(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok && m != nil }

func anyToString(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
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
		return int64(x), x <= math.MaxInt64
	case json.Number:
		if !strings.ContainsAny(string(x), ".eE") {
			n, err := strconv.ParseInt(string(x), 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

func strictPositiveFloat(v any) bool {
	if n, ok := strictInt(v); ok {
		return n > 0
	}
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case json.Number:
		var err error
		if f, err = x.Float64(); err != nil {
			return false
		}
	default:
		return false
	}
	return !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0
}

func stringSliceFromAny(v any) ([]string, bool) {
	if xs, ok := v.([]string); ok {
		return append([]string(nil), xs...), true
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(raw))
	for i, item := range raw {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func stringsToAny(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

func mapSliceFromAny(v any) []map[string]any {
	if xs, ok := v.([]map[string]any); ok {
		return xs
	}
	raw, _ := v.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func deepCopyAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return deepCopyMap(x)
	case map[string]string:
		return maps.Clone(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCopyAny(item)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	}
	return v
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

func hasExactKeys(m map[string]any, keys []string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func splitRawParentBase(p string) (string, string) {
	vol, t := filepath.VolumeName(p), p
	for len(t) > len(vol)+1 && os.IsPathSeparator(t[len(t)-1]) {
		t = t[:len(t)-1]
	}
	for i := len(t) - 1; i >= len(vol); i-- {
		if os.IsPathSeparator(t[i]) {
			if parent := t[:i]; parent != "" && parent != vol {
				return parent, t[i+1:]
			}
			return t[:i+1], t[i+1:]
		}
	}
	if vol != "" {
		return vol, t[len(vol):]
	}
	return ".", t
}

func pathBaseRaw(p string) string { _, base := splitRawParentBase(p); return base }

func lowerSuffix(p string) string {
	base := pathBaseRaw(p)
	idx := strings.LastIndexByte(base, '.')
	if base == "" || base == "." || base == ".." || idx <= 0 || strings.Trim(base[:idx], ".") == "" {
		return ""
	}
	return strings.ToLower(base[idx:])
}

func pathStem(p string) string {
	base := pathBaseRaw(p)
	return strings.TrimSuffix(base, lowerSuffix(base))
}
func isRealDir(p string) bool                 { return fileio.IsDir(p) && !fileio.IsLinkedPath(p) }
func readDirEntries(dir string) []os.DirEntry { entries, _ := os.ReadDir(dir); return entries }

func isUsableBinary(p, system string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && (system == "Windows" || runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0)
}

func canonicalizeExistingPath(p string) string {
	return firstNonEmpty(resolveStrictOrEmpty(p), map[bool]string{true: filepath.Clean(p)}[p != ""])
}

func readStrictJSON(path, errReason string) (any, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigJSONSize {
		return nil, provisioning.NewPrepError(errReason, 2, nil)
	}
	if raw, err := os.ReadFile(path); err == nil && utf8.Valid(raw) {
		if val, err := canonicaljson.ParseStrict(raw); err == nil {
			return val, nil
		}
	}
	return nil, provisioning.NewPrepError(errReason, 2, nil)
}

func decodeJSONValueFile(path string) (any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val, trailing any
	return val, dec.Decode(&val) == nil && dec.Decode(&trailing) == io.EOF
}

func marshalPrettyJSON(value any, canonical bool) ([]byte, error) {
	var buf bytes.Buffer
	if canonical {
		compact, err := canonicaljson.Marshal(value, canonicaljson.Options{})
		if err != nil || json.Indent(&buf, compact, "", "  ") != nil {
			return nil, err
		}
		buf.WriteByte('\n')
		return buf.Bytes(), nil
	}
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeSyncClose(f *os.File, data []byte, chmod bool) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err == nil && chmod && runtime.GOOS != "windows" {
		err = f.Chmod(0o600)
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		return provisioning.NewPrepError("io_error", 4, nil)
	}
	return nil
}

func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
}

func writeAtomicFile(ctx context.Context, dir, finalName string, data []byte, exclusive bool) (string, error) {
	if err := checkCtx(ctx); err != nil {
		return "", err
	}
	finalPath := filepath.Join(dir, finalName)
	if info, err := os.Lstat(finalPath); err == nil {
		if exclusive {
			return "", provisioning.NewPrepError("output_exists", 2, nil)
		}
		if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	tmp, err := os.CreateTemp(dir, "."+finalName+".*.tmp")
	if err != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	tmpPath, cleanup := tmp.Name(), true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := writeSyncClose(tmp, data, true); err != nil {
		return "", err
	}
	if err := checkCtx(ctx); err != nil {
		return "", err
	}
	if !exclusive && runtime.GOOS == "windows" {
		_ = os.Remove(finalPath)
	}
	if os.Rename(tmpPath, finalPath) != nil {
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	syncDir(dir)
	cleanup = false
	return finalPath, nil
}

func writeAtomicJSON(ctx context.Context, dir, finalName string, value any) (string, error) {
	raw, err := marshalPrettyJSON(value, false)
	if err != nil {
		return "", err
	}
	return writeAtomicFile(ctx, dir, finalName, raw, false)
}

func mapOutputPathErr(err error) error {
	if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return provisioning.NewPrepError("output_exists", 2, nil)
	}
	return err
}

func validateNewOutPath(rawOut string, inputs []string, ioErrOnParent bool) (string, error) {
	if rawOut == "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	pErr := func(err error) error {
		if ioErrOnParent {
			return provisioning.NewPrepError("io_error", 4, nil)
		}
		return mapOutputPathErr(err)
	}
	absOut, err := evidence.AbsolutePreserveLinks(rawOut)
	if err != nil {
		return "", pErr(err)
	}
	if _, lErr := os.Lstat(absOut); lErr == nil {
		return "", provisioning.NewPrepError("output_exists", 2, nil)
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", pErr(lErr)
	}
	parent, base := splitRawParentBase(absOut)
	if base == "" || base == "." || base == ".." {
		return "", provisioning.NewPrepError("output_exists", 2, nil)
	}
	resolvedParent, err := evidence.ResolvePathStrict(parent)
	if err != nil || !fileio.IsDir(resolvedParent) {
		if err == nil {
			err = os.ErrExist
		}
		return "", pErr(err)
	}
	resolved := filepath.Join(resolvedParent, base)
	for _, src := range inputs {
		if resSrc, rErr := evidence.ResolvePath(src); src != "" && rErr == nil && fileio.IsWithinRoot(resSrc, resolved) {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	return resolved, nil
}

type candOutputDir struct {
	path string
	root *os.Root
}

func createFreshOutDir(rawOut string, inputs []string, ioErrOnParent bool) (string, error) {
	finalPath, err := validateNewOutPath(rawOut, inputs, ioErrOnParent)
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(finalPath, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return "", provisioning.NewPrepError("output_exists", 2, nil)
		}
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	return finalPath, nil
}

func openNewOutputDir(rawOut string, inputs []string) (*candOutputDir, error) {
	created, err := createFreshOutDir(rawOut, inputs, true)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(created); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, provisioning.NewPrepError("output_exists", 2, nil)
	}
	root, err := os.OpenRoot(created)
	if err != nil {
		return nil, mapOutputPathErr(err)
	}
	return &candOutputDir{path: created, root: root}, nil
}

func (d *candOutputDir) close() {
	if d != nil && d.root != nil {
		_ = d.root.Close()
		d.root = nil
	}
}

func (d *candOutputDir) writeFile(name string, data []byte) error {
	f, err := d.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return mapOutputPathErr(err)
	}
	return writeSyncClose(f, data, false)
}

func (d *candOutputDir) writeJSON(name string, value any) error {
	raw, err := marshalPrettyJSON(value, true)
	if err != nil {
		return err
	}
	return d.writeFile(name, raw)
}

func (d *candOutputDir) finish(name, kind string, details map[string]any) (map[string]any, error) {
	doc := map[string]any{"kind": kind, "schema_version": int64(SchemaVersion)}
	maps.Copy(doc, details)
	return details, d.writeJSON(name, doc)
}
