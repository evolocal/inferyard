package core

import (
	"encoding/json"
	"inferyard/internal/embedded"
	"os"
	"path/filepath"
	"strings"
)

func builtinCLIProbe() InferyardProbe {
	ver := strings.TrimPrefix(strings.TrimSpace(Version), "v")
	if ver == "" || ver == "dev" {
		ver = embedded.ToolVersion()
	}
	var verPtr *string
	if ver != "" {
		verPtr = ptr(ver)
	}
	return InferyardProbe{Status: "ok", Version: verPtr, Source: "builtin"}
}

func inferyardBaseDir() (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	return filepath.Join(home, ".inferyard"), true
}

func workspaceRoot(u UserSettings) *string {
	if u.WorkspaceRoot != nil {
		return u.WorkspaceRoot
	}
	if base, ok := inferyardBaseDir(); ok {
		return ptr(filepath.Join(base, "workspace"))
	}
	return nil
}

func derivedWorkspaceSubdir(override string, u UserSettings, sub string) *string {
	if strings.TrimSpace(override) != "" {
		return ptr(filepath.Clean(override))
	}
	if u.WorkspaceRoot == nil || strings.TrimSpace(*u.WorkspaceRoot) == "" {
		return nil
	}
	return ptr(filepath.Join(filepath.Clean(*u.WorkspaceRoot), sub))
}

func derivedResultsRoot(u UserSettings, paths *BoundPaths) *string {
	override := ""
	if paths != nil {
		override = paths.Results
	}
	return derivedWorkspaceSubdir(override, u, "results")
}

func derivedModelsRoot(u UserSettings, paths *BoundPaths) *string {
	override := ""
	if paths != nil {
		override = paths.Models
	}
	return derivedWorkspaceSubdir(override, u, "models")
}

func derivedReportsRoot(u UserSettings, paths *BoundPaths) *string {
	if paths != nil && strings.TrimSpace(paths.Reports) != "" {
		return ptr(filepath.Clean(paths.Reports))
	}
	if paths != nil && strings.TrimSpace(paths.Workspace) != "" {
		return ptr(filepath.Join(filepath.Clean(paths.Workspace), "reports"))
	}
	return derivedWorkspaceSubdir("", u, "reports")
}

func (s *Service) resultsRoot(u UserSettings) *string { return derivedResultsRoot(u, s.paths) }
func (s *Service) modelsRoot(u UserSettings) *string  { return derivedModelsRoot(u, s.paths) }
func (s *Service) reportsRoot(u UserSettings) *string { return derivedReportsRoot(u, s.paths) }

func directoryReadiness(path *string, configured bool) DirectoryReadiness {
	r := DirectoryReadiness{Path: path, Configured: configured}
	if path != nil {
		st, err := os.Stat(*path)
		r.Exists = err == nil && st.IsDir()
	}
	return r
}

func isInitializedWorkspace(wsPath string) bool {
	if strings.TrimSpace(wsPath) == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(wsPath, "preparation.json"))
	if err != nil {
		return false
	}
	var prep struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(raw, &prep) == nil && prep.Kind == "community_init.v1"
}

func (s *Service) Readiness() Readiness {
	u := s.userSettings()
	w := directoryReadiness(workspaceRoot(u), u.WorkspaceRoot != nil)
	if w.Exists {
		w.Initialized = isInitializedWorkspace(*w.Path)
	}
	results, models := s.resultsRoot(u), s.modelsRoot(u)
	return Readiness{
		CLI: builtinCLIProbe(), Workspace: w,
		Results: directoryReadiness(results, results != nil),
		Models:  directoryReadiness(models, models != nil),
	}
}

func (s *Service) FirstRun() bool  { return firstRun(s.userSettings()) }
func firstRun(u UserSettings) bool { return u.WorkspaceRoot == nil }

func (s *Service) Provision() (SettingsResponse, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	if s.paths == nil {
		if u.WorkspaceRoot = workspaceRoot(u); u.WorkspaceRoot == nil {
			return SettingsResponse{}, Err("internal_error")
		}
	}
	results, models := s.resultsRoot(u), s.modelsRoot(u)
	if results == nil || models == nil {
		return SettingsResponse{}, Err("internal_error")
	}
	dirs := []string{*results, *models}
	if engines := workspaceEnginesRoot(u, s.paths); engines != "" {
		dirs = append(dirs, engines)
	}
	for _, path := range dirs {
		if os.MkdirAll(path, 0700) != nil {
			return SettingsResponse{}, Err("internal_error")
		}
	}
	result, err := s.saveSettings(u)
	if err == nil {
		s.Bus.Publish("sync.reset", map[string]string{"reason": "settings_changed"})
	}
	return result, err
}
