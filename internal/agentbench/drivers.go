package agentbench

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"inferyard/internal/evidence"
)

// Driver abstracts a real external coding-agent CLI driven against the observing proxy.
type Driver interface {
	ID() string
	DisplayName() string
	BaseOverheadBytes() int
	Detect(ctx context.Context, binaryOverride string) DriverInfo
	Run(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error)
}

var registeredDrivers = []Driver{
	dimaDriver{},
	codexDriver{},
}

// DetectDrivers probes all registered coding-agent CLIs on the local machine.
func DetectDrivers(ctx context.Context) []DriverInfo {
	if ctx == nil {
		ctx = context.Background()
	}
	out := make([]DriverInfo, 0, len(registeredDrivers))
	for _, d := range registeredDrivers {
		out = append(out, d.Detect(ctx, ""))
	}
	return out
}

// LookupDriver returns the driver matching id (case-insensitive).
func LookupDriver(id string) (Driver, error) {
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, d := range registeredDrivers {
		if d.ID() == norm {
			return d, nil
		}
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
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return resolved, nil
	}
	return abs, nil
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
				return trimmed[:64]
			}
			return trimmed
		}
	}
	return "unknown"
}

func sanitizedEnv(stripPrefixes []string, extra map[string]string) []string {
	// Always strip proxy env vars so loopback traffic to 127.0.0.1 is never hijacked.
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

// shortTempDir returns a short temporary directory path safe for macOS's 104-byte Unix socket limit.
func shortTempDir(prefix string) (string, error) {
	if runtime.GOOS != "windows" {
		if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
			return os.MkdirTemp("/tmp", prefix)
		}
	}
	return os.MkdirTemp("", prefix)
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
