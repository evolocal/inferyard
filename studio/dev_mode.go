//go:build !release

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"inferyard/internal/logging"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const devHostStateEnv = "INFERYARD_DEV_HOST_STATE_PATH"

func init() {
	applyDevelopmentOptions = func(o *core.Options) {
		if o == nil || o.HostStatePath != "" {
			return
		}
		if raw := strings.TrimSpace(os.Getenv(devHostStateEnv)); raw != "" {
			o.HostStatePath = filepath.Clean(raw)
		}
	}
}

type devStatusReporter struct {
	path string
}

func (r devStatusReporter) report(state, errMsg string) {
	if r.path == "" {
		return
	}
	payload := map[string]any{"state": state, "pid": os.Getpid()}
	if errMsg != "" {
		payload["error"] = errMsg
	}
	if err := atomicWriteJSONNoSymlink(r.path, payload); err != nil {
		logging.Component("studio.dev").Warn("dev_status_write_failed", "path", r.path, "error", err)
	}
}

type multiStringFlag struct {
	target *[]string
}

func (f multiStringFlag) String() string {
	if f.target == nil {
		return ""
	}
	return strings.Join(*f.target, string(os.PathListSeparator))
}

func (f multiStringFlag) Set(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("path must not be empty")
	}
	*f.target = append(*f.target, trimmed)
	return nil
}

func registerDevelopment(flags *flag.FlagSet, o *startupOptions) {
	flags.StringVar(&o.devProfile, "dev-profile", "", "Isolated development profile directory")
	flags.StringVar(&o.devAssets, "dev-assets", "", "Shared development assets directory for models and engines")
	flags.Var(multiStringFlag{target: &o.devROModels}, "dev-ro-models", "Read-only model root directory shared into development mode (repeatable)")
	flags.Var(multiStringFlag{target: &o.devROEngines}, "dev-ro-engines", "Read-only engine root directory shared into development mode (repeatable)")
	flags.StringVar(&o.devLabel, "dev-label", "", "Development label shown in window title and sidebar")
	flags.StringVar(&o.devStatus, "dev-status", "", "Status JSON path for launcher readiness and shutdown handoff")
}

func resolveDevReadOnlyDirs(raw []string, exclude string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		resolved, err := resolveDevPath(item, false)
		if err != nil {
			return nil, err
		}
		st, err := os.Stat(resolved)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("not a directory: %s", resolved)
		}
		if resolved == exclude || slices.Contains(out, resolved) {
			continue
		}
		out = append(out, resolved)
	}
	return out, nil
}

func resolveDevStatusPath(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	parent, err := resolveDevPath(filepath.Dir(raw), true)
	if err != nil {
		return "", fmt.Errorf("invalid --dev-status: %w", err)
	}
	return filepath.Join(parent, filepath.Base(raw)), nil
}

func resolveDevReadOnlyAssets(o startupOptions, models, engines string) ([]string, []string, error) {
	roModels, err := resolveDevReadOnlyDirs(o.devROModels, models)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid --dev-ro-models: %w", err)
	}
	roEngines, err := resolveDevReadOnlyDirs(o.devROEngines, engines)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid --dev-ro-engines: %w", err)
	}
	return roModels, roEngines, nil
}

func developmentBindings(o startupOptions) (*core.BoundPaths, mygo.WindowStateStore, devStatusReporter, error) {
	if o.devProfile == "" {
		return nil, nil, devStatusReporter{}, nil
	}
	profile, err := resolveDevPath(o.devProfile, true)
	if err != nil {
		return nil, nil, devStatusReporter{}, fmt.Errorf("invalid --dev-profile: %w", err)
	}
	assetsInput := o.devAssets
	if assetsInput == "" {
		assetsInput = filepath.Join(profile, "assets")
	}
	assets, err := resolveDevPath(assetsInput, true)
	if err != nil {
		return nil, nil, devStatusReporter{}, fmt.Errorf("invalid --dev-assets: %w", err)
	}
	statusPath, err := resolveDevStatusPath(o.devStatus)
	if err != nil {
		return nil, nil, devStatusReporter{}, err
	}
	models, engines, workspace := filepath.Join(assets, "models"), filepath.Join(assets, "engines"), filepath.Join(profile, "workspace")
	for _, dir := range []string{models, engines} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, devStatusReporter{}, err
		}
	}
	roModels, roEngines, err := resolveDevReadOnlyAssets(o, models, engines)
	if err != nil {
		return nil, nil, devStatusReporter{}, err
	}
	label := o.devLabel
	if label == "" {
		label = "dev"
	}
	paths := &core.BoundPaths{
		Workspace: workspace, Results: filepath.Join(workspace, "results"),
		Models: models, Engines: engines, ReadOnlyModels: roModels, ReadOnlyEngines: roEngines,
		Settings: filepath.Join(profile, "settings.json"), Source: l10n.TRf("dev.source", "label", label),
		WindowTitle: l10n.TRf("app.title.dev", "label", label), SourceLabel: label,
	}
	return paths, devWindowStates{filepath.Join(profile, "window-state.json")}, devStatusReporter{path: statusPath}, nil
}

func resolveDevPath(raw string, mkdir bool) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if mkdir {
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return "", err
		}
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func atomicWriteJSONNoSymlink(path string, value any) error {
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through symlink: %s", path)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type devWindowStates struct{ path string }

func (s devWindowStates) LoadWindowStates() (map[string]mygo.WindowState, error) {
	if st, err := os.Lstat(s.path); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("refusing to read symlink window state: %s", s.path)
	}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var states map[string]mygo.WindowState
	return states, json.Unmarshal(raw, &states)
}

func (s devWindowStates) SaveWindowStates(states map[string]mygo.WindowState) error {
	return atomicWriteJSONNoSymlink(s.path, states)
}
