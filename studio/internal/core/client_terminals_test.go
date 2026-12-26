package core

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/clientconnect"
)

func TestServiceClientTerminalPreferenceAndLaunchFallback(t *testing.T) {
	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "dima")
	if runtime.GOOS == "windows" {
		fakeBin += ".exe"
	}
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	origDetect := detectClientTerminalsFn
	origLaunch := launchClientPlan
	t.Cleanup(func() {
		detectClientTerminalsFn = origDetect
		launchClientPlan = origLaunch
	})

	installed := []clientconnect.TerminalApp{
		{ID: "terminal", DisplayName: "Terminal", Path: "/System/Applications/Utilities/Terminal.app", IsDefault: true},
		{ID: "iterm2", DisplayName: "iTerm2", Path: "/Applications/iTerm.app"},
		{ID: "ghostty", DisplayName: "Ghostty", Path: "/Applications/Ghostty.app"},
	}
	detectClientTerminalsFn = func() []clientconnect.TerminalApp { return installed }

	var launchedPlans []clientconnect.LaunchPlan
	launchClientPlan = func(plan clientconnect.LaunchPlan) error {
		launchedPlans = append(launchedPlans, plan)
		return nil
	}

	svc := newTestService(t, initTestWorkspace(t))

	if got := svc.DetectClientTerminals(); len(got) != 3 || got[1].ID != "iterm2" {
		t.Fatalf("DetectClientTerminals() = %+v", got)
	}
	if got := svc.PreferredClientTerminal(); got != "" {
		t.Fatalf("initial PreferredClientTerminal() = %q, want empty", got)
	}

	svc.SavePreferredClientTerminal("iTerm")
	if got := svc.PreferredClientTerminal(); got != "iterm2" {
		t.Fatalf("PreferredClientTerminal() = %q, want iterm2", got)
	}

	plan, apiErr := svc.LaunchClient(t.Context(), "dima", clientconnect.LaunchOptions{})
	if apiErr != nil {
		t.Fatalf("LaunchClient with saved terminal failed: %+v", apiErr)
	}
	if plan.Terminal != "iterm2" || len(launchedPlans) != 1 || launchedPlans[0].Terminal != "iterm2" {
		t.Fatalf("expected fallback terminal iterm2, plan=%+v launched=%+v", plan, launchedPlans)
	}

	plan, apiErr = svc.LaunchClient(t.Context(), "dima", clientconnect.LaunchOptions{Terminal: "ghostty"})
	if apiErr != nil {
		t.Fatalf("LaunchClient with explicit terminal failed: %+v", apiErr)
	}
	if plan.Terminal != "ghostty" {
		t.Fatalf("expected explicit terminal ghostty, plan=%+v", plan)
	}

	plan, apiErr = svc.LaunchClient(t.Context(), "dima", clientconnect.LaunchOptions{Terminal: clientconnect.TerminalAuto})
	if apiErr != nil {
		t.Fatalf("LaunchClient with auto terminal failed: %+v", apiErr)
	}
	if plan.Terminal != "" {
		t.Fatalf("expected auto terminal to clear saved override, got %q", plan.Terminal)
	}

	installed = []clientconnect.TerminalApp{
		{ID: "terminal", DisplayName: "Terminal", Path: "/System/Applications/Utilities/Terminal.app", IsDefault: true},
	}
	plan, apiErr = svc.LaunchClient(t.Context(), "dima", clientconnect.LaunchOptions{})
	if apiErr != nil {
		t.Fatalf("LaunchClient when saved terminal uninstalled failed: %+v", apiErr)
	}
	if plan.Terminal != "" {
		t.Fatalf("expected uninstalled saved terminal to fall back to default, got %q", plan.Terminal)
	}

	svc.SavePreferredClientTerminal("auto")
	if got := svc.PreferredClientTerminal(); got != "" {
		t.Fatalf("PreferredClientTerminal() after auto = %q, want empty", got)
	}
}
