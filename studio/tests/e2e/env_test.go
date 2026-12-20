package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

type Env struct {
	Workspace   string
	Results     string
	Models      string
	Settings    string
	CLIPath     string
	HostLockDir string
	Options     core.Options
}

var (
	sharedCLIOnce sync.Once
	sharedCLIDir  string
	sharedCLIPath string
	sharedCLIErr  error
)

func cliBinName() string {
	if runtime.GOOS == "windows" {
		return "inferyard.exe"
	}
	return "inferyard"
}

func sharedCLIBinary(t *testing.T) string {
	t.Helper()
	sharedCLIOnce.Do(func() {
		dir, err := os.MkdirTemp("", "inferyard-e2e-cli-*")
		if err != nil {
			sharedCLIErr = fmt.Errorf("mkdir temp cli dir: %w", err)
			return
		}
		sharedCLIDir = dir
		binPath := filepath.Join(dir, cliBinName())
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/inferyard")
		cmd.Dir = repoRoot(t)
		cmd.Env = withEnvOverride(os.Environ(), "CGO_ENABLED", "0")
		if out, err := cmd.CombinedOutput(); err != nil {
			sharedCLIErr = fmt.Errorf("go build ./cmd/inferyard: %v\n%s", err, string(out))
			return
		}
		sharedCLIPath = binPath
	})
	if sharedCLIErr != nil {
		t.Fatal(sharedCLIErr)
	}
	return sharedCLIPath
}

func cleanupSharedCLIBinary() {
	if sharedCLIDir != "" {
		_ = os.RemoveAll(sharedCLIDir)
	}
}

func allowParallel(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv("INFERYARD_E2E_ROOT")) == "" {
		t.Parallel()
	}
}

func withEnvOverride(environ []string, key, value string) []string {
	out := make([]string, 0, len(environ)+1)
	replaced := false
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if ok && (k == key || (runtime.GOOS == "windows" && strings.EqualFold(k, key))) {
			if !replaced {
				out = append(out, key+"="+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, key+"="+value)
	}
	return out
}

func (e *Env) Command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = withEnvOverride(os.Environ(), "INFERYARD_HOST_LOCK_DIR", e.HostLockDir)
	return cmd
}

func (e *Env) CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = withEnvOverride(os.Environ(), "INFERYARD_HOST_LOCK_DIR", e.HostLockDir)
	return cmd
}

func NewEnv(t *testing.T, cliPath string) *Env {
	t.Helper()
	root := t.TempDir()
	if keep := os.Getenv("INFERYARD_E2E_ROOT"); keep != "" {
		root = keep
		if _, sub, isSubtest := strings.Cut(t.Name(), "/"); isSubtest && sub != "" {
			root = filepath.Join(keep, strings.ReplaceAll(sub, "/", "_"))
		}
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	hostRoot, err := os.MkdirTemp(root, "host-")
	if err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "workspace")
	env := &Env{
		Workspace:   workspace,
		Results:     filepath.Join(workspace, "results"),
		Models:      filepath.Join(workspace, "models"),
		Settings:    filepath.Join(root, "settings.json"),
		CLIPath:     cliPath,
		HostLockDir: hostRoot,
	}
	env.Options = core.Options{
		SettingsPath:       env.Settings,
		HostStatePath:      filepath.Join(hostRoot, "host-state.json"),
		EngineStartTimeout: 30 * time.Second,
	}
	return env
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve source path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

func ResolveCLI(t *testing.T) string {
	t.Helper()
	if override := os.Getenv("INFERYARD_E2E_CLI"); override != "" {
		abs, err := filepath.Abs(override)
		if err != nil {
			t.Fatal(err)
		}
		return abs
	}
	return sharedCLIBinary(t)
}
