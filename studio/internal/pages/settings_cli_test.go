package pages

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func writeExecFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func makePagesStudioBundle(t *testing.T, root string) (studioExe, bundledCLI string) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		dir := filepath.Join(root, "InferYard Studio.app", "Contents", "MacOS")
		studioExe = filepath.Join(dir, "inferyard-studio")
		bundledCLI = filepath.Join(dir, "inferyard")
	} else {
		dir := filepath.Join(root, "studio")
		studioExe = filepath.Join(dir, "inferyard-studio")
		bundledCLI = filepath.Join(dir, "inferyard")
	}
	writeExecFixture(t, studioExe, "#!/bin/sh\nexit 0\n")
	writeExecFixture(t, bundledCLI, "#!/bin/sh\necho 'inferyard v0.30.0'\n")
	return studioExe, bundledCLI
}

func TestSettingsCLINilServiceDoesNotPanic(t *testing.T) {
	s := readyState("settings")
	s.ctx = t.Context()
	s.service = nil

	tt := renderThemed(s.generalSettingsView, 980, 1400)
	settleFrames(tt)

	if !hasTextContaining(tt, l10n.TR("settings.cli.title")) {
		t.Fatalf("expected CLI setting title, texts=%v", tt.Texts())
	}
	if !hasTextContaining(tt, l10n.TR("settings.cli.status.not_bundled")) {
		t.Fatalf("expected not-bundled status when service is nil, texts=%v", tt.Texts())
	}
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.install"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.takeover"))
}

func TestSettingsCLINotInstalledClickInstallsToPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink UI test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	studioExe, _ := makePagesStudioBundle(t, tmp)

	restore := core.SetTestCLILinkEnv(&core.CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return localBin + ":/usr/bin" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	})
	defer restore()

	_, s, drain := newSettingsTestState(t, core.UserSettings{})
	tt := renderThemed(s.generalSettingsView, 980, 1400)
	settleFrames(tt)

	if !hasTextContaining(tt, l10n.TR("settings.cli.badge.not_linked")) {
		t.Fatalf("expected not-linked badge, texts=%v", tt.Texts())
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.install"))

	click(t, tt, l10n.TR("settings.cli.action.install"))
	drain(t, 1)
	settleFrames(tt)

	if s.cliLink.status.State != core.CLILinkLinked {
		t.Fatalf("expected CLILinkLinked after install click, got %+v", s.cliLink.status)
	}
	if !hasTextContaining(tt, l10n.TR("settings.cli.badge.linked")) {
		t.Fatalf("expected linked badge after install click, texts=%v", tt.Texts())
	}
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.install"))
	if _, err := os.Readlink(filepath.Join(localBin, "inferyard")); err != nil {
		t.Fatalf("expected symlink created at ~/.local/bin/inferyard: %v", err)
	}
}

func TestSettingsCLILinkedState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink UI test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	studioExe, bundledCLI := makePagesStudioBundle(t, tmp)
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(localBin, "inferyard")
	if err := os.Symlink(bundledCLI, linkPath); err != nil {
		t.Fatal(err)
	}

	restore := core.SetTestCLILinkEnv(&core.CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return localBin + ":/usr/bin" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	})
	defer restore()

	_, s, _ := newSettingsTestState(t, core.UserSettings{})
	tt := renderThemed(s.generalSettingsView, 980, 1400)
	settleFrames(tt)

	if !hasTextContaining(tt, l10n.TR("settings.cli.badge.linked")) {
		t.Fatalf("expected linked badge, texts=%v", tt.Texts())
	}
	if !hasTextContaining(tt, linkPath) {
		t.Fatalf("expected linked path %q in texts=%v", linkPath, tt.Texts())
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.refresh"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.install"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.takeover"))
}

func TestSettingsCLIConflictTakeoverAndNonTakeover(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink UI test")
	}

	t.Run("standalone_takeover", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		localBin := filepath.Join(home, ".local", "bin")
		standalonePath := filepath.Join(localBin, "inferyard")
		writeExecFixture(t, standalonePath, "#!/bin/sh\necho 'inferyard v0.21.0'\n")
		studioExe, _ := makePagesStudioBundle(t, tmp)

		restore := core.SetTestCLILinkEnv(&core.CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return localBin + ":/usr/bin" },
			ProbeVersion:   func(context.Context, string) string { return "0.21.0" },
		})
		defer restore()

		_, s, drain := newSettingsTestState(t, core.UserSettings{})
		tt := renderThemed(s.generalSettingsView, 980, 1400)
		settleFrames(tt)

		if !hasTextContaining(tt, l10n.TR("settings.cli.badge.conflict")) {
			t.Fatalf("expected conflict badge, texts=%v", tt.Texts())
		}
		if !hasTextContaining(tt, standalonePath) || !hasTextContaining(tt, "0.21.0") {
			t.Fatalf("expected conflict path & version, texts=%v", tt.Texts())
		}
		requireRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.takeover"))

		click(t, tt, l10n.TR("settings.cli.action.takeover"))
		drain(t, 1)
		settleFrames(tt)

		if s.cliLink.status.State != core.CLILinkLinked {
			t.Fatalf("expected CLILinkLinked after takeover click, got %+v", s.cliLink.status)
		}
		if !hasTextContaining(tt, l10n.TR("settings.cli.badge.linked")) {
			t.Fatalf("expected linked badge after takeover, texts=%v", tt.Texts())
		}
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.takeover"))
	})

	t.Run("custom_shadow_no_takeover", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		localBin := filepath.Join(home, ".local", "bin")
		customBin := filepath.Join(tmp, "usr-local-bin")
		customCLI := filepath.Join(customBin, "inferyard")
		writeExecFixture(t, customCLI, "#!/bin/sh\necho 'inferyard v0.19.0'\n")
		studioExe, _ := makePagesStudioBundle(t, tmp)

		restore := core.SetTestCLILinkEnv(&core.CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return customBin + ":" + localBin },
			ProbeVersion:   func(context.Context, string) string { return "0.19.0" },
		})
		defer restore()

		_, s, _ := newSettingsTestState(t, core.UserSettings{})
		tt := renderThemed(s.generalSettingsView, 980, 1400)
		settleFrames(tt)

		if !hasTextContaining(tt, l10n.TR("settings.cli.badge.conflict")) {
			t.Fatalf("expected conflict badge, texts=%v", tt.Texts())
		}
		if !hasTextContaining(tt, customCLI) {
			t.Fatalf("expected custom conflict path %q, texts=%v", customCLI, tt.Texts())
		}
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.takeover"))
		requireRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.refresh"))
	})
}

func TestSettingsCLILinkedNotInPATHShowsCopyButton(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink UI test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	studioExe, bundledCLI := makePagesStudioBundle(t, tmp)
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bundledCLI, filepath.Join(localBin, "inferyard")); err != nil {
		t.Fatal(err)
	}

	restore := core.SetTestCLILinkEnv(&core.CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return "/usr/bin:/bin" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	})
	defer restore()

	_, s, _ := newSettingsTestState(t, core.UserSettings{})
	tt := renderThemed(s.generalSettingsView, 980, 1400)
	settleFrames(tt)

	if !hasTextContaining(tt, l10n.TR("settings.cli.badge.path_needed")) {
		t.Fatalf("expected PATH Needed badge, texts=%v", tt.Texts())
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.copy_path"))
	requireRole(t, tt, ui.RoleButton, l10n.TR("settings.cli.action.refresh"))
}
