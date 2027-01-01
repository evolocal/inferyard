package agentbench

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
)

type ProtocolMode = proxy.ProtocolMode

const (
	ProtocolModeNativeChat      = proxy.ProtocolModeNativeChat
	ProtocolModeNativeResponses = proxy.ProtocolModeNativeResponses
)

type Driver interface {
	ID() string
	DisplayName() string
	BaseOverheadBytes() int
	DefaultProtocolMode(opts map[string]string) proxy.ProtocolMode
	Detect(ctx context.Context, binaryOverride string) DriverInfo
	Run(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error)
}

var driverIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

type driverRegistry struct {
	byID map[string]Driver
	all  []Driver
}

var (
	builtinDrivers = []Driver{
		dimaDriver{},
		codexDriver{},
	}
	builtinDriverByID map[string]Driver
	builtinRegistry   *driverRegistry
	activeDrivers     atomic.Pointer[driverRegistry]
)

func init() {
	builtinDriverByID = make(map[string]Driver, len(builtinDrivers))
	for _, d := range builtinDrivers {
		builtinDriverByID[d.ID()] = d
	}
	builtinRegistry = &driverRegistry{
		byID: builtinDriverByID,
		all:  slices.Clone(builtinDrivers),
	}
	activeDrivers.Store(builtinRegistry)
}

func ValidDriverID(id string) bool {
	return driverIDPattern.MatchString(id)
}

func IsBuiltin(id string) bool {
	_, ok := builtinDriverByID[strings.ToLower(strings.TrimSpace(id))]
	return ok
}

func SetExternalDrivers(drivers []Driver) []error {
	if len(drivers) == 0 {
		activeDrivers.Store(builtinRegistry)
		return nil
	}
	byID := make(map[string]Driver, len(builtinDriverByID)+len(drivers))
	for id, d := range builtinDriverByID {
		byID[id] = d
	}
	var accepted []Driver
	var errs []error
	for _, d := range drivers {
		if d == nil {
			errs = append(errs, errors.New("agentbench: nil external driver"))
			continue
		}
		id := d.ID()
		if !ValidDriverID(id) {
			errs = append(errs, fmt.Errorf("agentbench: invalid external driver id %q (must match %s)", id, driverIDPattern.String()))
			continue
		}
		if _, isBuiltin := builtinDriverByID[id]; isBuiltin {
			errs = append(errs, fmt.Errorf("agentbench: external driver id %q conflicts with built-in driver", id))
			continue
		}
		if _, dup := byID[id]; dup {
			errs = append(errs, fmt.Errorf("agentbench: duplicate external driver id %q", id))
			continue
		}
		byID[id] = d
		accepted = append(accepted, d)
	}
	if len(accepted) == 0 {
		activeDrivers.Store(builtinRegistry)
		return errs
	}
	slices.SortFunc(accepted, func(a, b Driver) int { return strings.Compare(a.ID(), b.ID()) })
	all := make([]Driver, 0, len(builtinDrivers)+len(accepted))
	all = append(all, builtinDrivers...)
	all = append(all, accepted...)
	activeDrivers.Store(&driverRegistry{byID: byID, all: all})
	return errs
}

func ListDrivers() []Driver {
	return slices.Clone(activeDrivers.Load().all)
}

func DetectDrivers(ctx context.Context) []DriverInfo {
	if ctx == nil {
		ctx = context.Background()
	}
	drivers := ListDrivers()
	out := make([]DriverInfo, 0, len(drivers))
	for _, d := range drivers {
		out = append(out, d.Detect(ctx, ""))
	}
	return out
}

func LookupDriver(id string) (Driver, error) {
	norm := strings.ToLower(strings.TrimSpace(id))
	if d, ok := activeDrivers.Load().byID[norm]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("unsupported agent driver %q", id)
}

func resolveBinary(defaultName, override string) (string, error) {
	target := strings.TrimSpace(override)
	if target == "" {
		target = defaultName
	}
	if strings.ContainsRune(target, os.PathSeparator) || (runtime.GOOS == "windows" && strings.ContainsRune(target, '/')) {
		abs, err := filepath.Abs(target)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return "", fmt.Errorf("agent binary path is a directory: %s", abs)
		}
		return abs, nil
	}
	resolved, err := exec.LookPath(target)
	if err == nil {
		abs, absErr := filepath.Abs(resolved)
		if absErr != nil {
			return resolved, nil
		}
		return abs, nil
	}
	if fallback := resolveFromCommonDirs(target); fallback != "" {
		return fallback, nil
	}
	return "", err
}

func resolveFromCommonDirs(target string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	var dirs []string
	switch runtime.GOOS {
	case "darwin":
		dirs = []string{"/opt/homebrew/bin", "/usr/local/bin", "/opt/local/bin"}
		if home != "" {
			dirs = append(dirs,
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, ".local", "share", "mise", "shims"),
				filepath.Join(home, ".asdf", "shims"),
				filepath.Join(home, ".volta", "bin"),
				filepath.Join(home, ".bun", "bin"),
				filepath.Join(home, ".npm-global", "bin"),
				filepath.Join(home, "Library", "pnpm"),
				filepath.Join(home, ".pnpm"),
				filepath.Join(home, ".cargo", "bin"),
				filepath.Join(home, "go", "bin"),
			)
			dirs = append(dirs, versionedNodeBins(
				filepath.Join(home, ".local", "share", "mise", "installs", "node"), "bin",
				filepath.Join(home, ".nvm", "versions", "node"), "bin",
				filepath.Join(home, ".fnm", "node-versions"), filepath.Join("installation", "bin"),
			)...)
		}
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			dirs = append(dirs, filepath.Join(appData, "npm"))
		}
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			dirs = append(dirs,
				filepath.Join(localAppData, "pnpm"),
				filepath.Join(localAppData, "Volta", "bin"),
			)
		}
		if home != "" {
			dirs = append(dirs,
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, ".volta", "bin"),
				filepath.Join(home, ".bun", "bin"),
				filepath.Join(home, ".cargo", "bin"),
				filepath.Join(home, "go", "bin"),
			)
		}
	default:
		dirs = []string{"/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"}
		if home != "" {
			dirs = append(dirs,
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, ".local", "share", "mise", "shims"),
				filepath.Join(home, ".asdf", "shims"),
				filepath.Join(home, ".volta", "bin"),
				filepath.Join(home, ".bun", "bin"),
				filepath.Join(home, ".npm-global", "bin"),
				filepath.Join(home, ".local", "share", "pnpm"),
				filepath.Join(home, ".cargo", "bin"),
				filepath.Join(home, "go", "bin"),
			)
			dirs = append(dirs, versionedNodeBins(
				filepath.Join(home, ".local", "share", "mise", "installs", "node"), "bin",
				filepath.Join(home, ".nvm", "versions", "node"), "bin",
			)...)
		}
	}
	for _, dir := range dirs {
		for _, cand := range candidateAgentNames(target) {
			full := filepath.Join(dir, cand)
			if info, err := os.Stat(full); err == nil && !info.IsDir() {
				if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
					continue
				}
				return full
			}
		}
	}
	return ""
}

func candidateAgentNames(target string) []string {
	if runtime.GOOS != "windows" || filepath.Ext(target) != "" {
		return []string{target}
	}
	exts := []string{".exe", ".cmd", ".bat", ".com"}
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		out = append(out, target+e)
	}
	return out
}

func versionedNodeBins(pairs ...string) []string {
	var dirs []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parent, suffix := pairs[i], pairs[i+1]
		entries, err := os.ReadDir(parent)
		if err != nil || len(entries) == 0 {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
		slices.Sort(names)
		for i := len(names) - 1; i >= 0; i-- {
			dirs = append(dirs, filepath.Join(parent, names[i], suffix))
		}
	}
	return dirs
}

func hashBinaryResolved(binPath string) *string {
	resolved, err := filepath.EvalSymlinks(binPath)
	if err != nil {
		resolved = binPath
	}
	sha, _, err := evidence.SHA256File(resolved)
	if err != nil || sha == "" {
		return nil
	}
	return &sha
}

func probeBinaryVersion(ctx context.Context, binPath string, args ...string) string {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binPath, args...)
	cmd.Env = sanitizedEnv([]string{"OPENAI_", "ANTHROPIC_", "GEMINI_", "DIM_", "CODEX_"}, map[string]string{
		"DIMCODE_UPDATE_CHECK": "0",
		"NO_COLOR":             "1",
	})
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	_ = cmd.Run()
	raw := strings.TrimSpace(stdout.String())
	if raw == "" {
		raw = strings.TrimSpace(stderr.String())
	}
	return normalizeVersion(raw)
}

func normalizeVersion(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			if len(trimmed) > 64 {
				if runes := []rune(trimmed); len(runes) > 64 {
					return string(runes[:64])
				}
			}
			return trimmed
		}
	}
	return "unknown"
}

func sanitizedEnv(stripPrefixes []string, extra map[string]string) []string {
	allStrip := make([]string, 0, len(stripPrefixes)+4)
	for _, p := range stripPrefixes {
		allStrip = append(allStrip, strings.ToUpper(p))
	}
	allStrip = append(allStrip, "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY")

	overrideKeys := make(map[string]struct{}, len(extra)+1)
	for k := range extra {
		overrideKeys[strings.ToUpper(k)] = struct{}{}
	}
	overrideKeys["NO_PROXY"] = struct{}{}

	base := os.Environ()
	out := make([]string, 0, len(base)+len(extra)+1)
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upperK := strings.ToUpper(k)
		if _, overridden := overrideKeys[upperK]; overridden {
			continue
		}
		drop := false
		for _, prefix := range allStrip {
			if strings.HasPrefix(upperK, prefix) {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, entry)
		}
	}
	out = append(out, "NO_PROXY=127.0.0.1,localhost,::1")
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

func exitCodeFromErr(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func runWithContextTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}
