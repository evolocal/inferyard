//go:build !windows

package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func pickRealProbeShell(t *testing.T) (shellPath, profileRel string) {
	t.Helper()
	if p, err := exec.LookPath("zsh"); err == nil {
		return p, ".zshrc"
	}
	if p, err := exec.LookPath("sh"); err == nil {
		return p, ".profile"
	}
	t.Skip("neither zsh nor sh found on host")
	return "", ""
}

func isolateRealShellHome(t *testing.T, home, shellPath string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Reset PATH after macOS /etc/zprofile path_helper so host /opt/homebrew/bin
	// or /usr/local/bin never interferes with temp-home tests.
	if classifyUnixShell(shellPath) == unixShellZsh {
		if err := os.WriteFile(filepath.Join(home, ".zprofile"), []byte("export PATH=\"/usr/bin:/bin\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCLILinkRealShellProbeAndAutoConfigurePATH(t *testing.T) {
	shellPath, profileRel := pickRealProbeShell(t)
	isZsh := classifyUnixShell(shellPath) == unixShellZsh

	t.Run("preconfigured_shell_fixes_gui_false_negative", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		isolateRealShellHome(t, home, shellPath)
		localBin := filepath.Join(home, ".local", "bin")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		if err := os.MkdirAll(localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(bundledCLI, filepath.Join(localBin, "inferyard")); err != nil {
			t.Fatal(err)
		}
		// Include noisy stdout output and verify INFERYARD_PATH_PROBE=1 is visible.
		rc := "echo 'welcome banner'\nif [ \"$INFERYARD_PATH_PROBE\" = \"1\" ]; then export PATH=\"$HOME/.local/bin:$PATH\"; fi\n"
		if err := os.WriteFile(filepath.Join(home, profileRel), []byte(rc), 0o644); err != nil {
			t.Fatal(err)
		}

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ShellEnv:       func() string { return shellPath },
			ProbeVersion:   func(context.Context, string) string { return "" },
			ProbeShellPath: func(ctx context.Context) string { return probeUnixShellPath(ctx, currentCLILinkEnv()) },
		}))

		var svc *Service
		st := svc.CLILinkStatus()
		if st.State != CLILinkLinked || !st.InPATH {
			t.Fatalf("expected CLILinkLinked from real shell probe despite minimal GUI PATH, got %+v", st)
		}
	})

	t.Run("install_auto_configures_profile_and_is_idempotent", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		isolateRealShellHome(t, home, shellPath)
		profilePath := filepath.Join(home, profileRel)
		// Existing content without trailing newline tests newline insertion too.
		if err := os.WriteFile(profilePath, []byte("# existing user config"), 0o644); err != nil {
			t.Fatal(err)
		}
		studioExe, _ := makeStudioBundleFixture(t, tmp, "InferYard Studio")

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ShellEnv:       func() string { return shellPath },
			ProbeVersion:   func(context.Context, string) string { return "" },
			ProbeShellPath: func(ctx context.Context) string { return probeUnixShellPath(ctx, currentCLILinkEnv()) },
		}))

		var svc *Service
		before := svc.CLILinkStatus()
		if before.State != CLILinkNotInstalled || before.InPATH || !before.CanAutoConfigurePATH {
			t.Fatalf("unexpected initial status: %+v", before)
		}

		after, apiErr := svc.InstallCLILink()
		if apiErr != nil || after.State != CLILinkLinked || !after.InPATH || after.PathConfigFile != profilePath {
			t.Fatalf("InstallCLILink() = (%+v, %+v), want CLILinkLinked with PathConfigFile=%q", after, apiErr, profilePath)
		}
		raw1, err := os.ReadFile(profilePath)
		if err != nil {
			t.Fatal(err)
		}
		want := "# existing user config\n" + unixShellProfileMarker + "\n" + unixDefaultPathExportHint + "\n"
		if string(raw1) != want {
			t.Fatalf("profile content = %q, want %q", string(raw1), want)
		}

		// Second call must be a no-op and never duplicate lines.
		again, apiErr := svc.InstallCLILink()
		if apiErr != nil || again.State != CLILinkLinked || again.PathConfigFile != "" {
			t.Fatalf("second InstallCLILink() = (%+v, %+v), want linked no-op", again, apiErr)
		}
		raw2, err := os.ReadFile(profilePath)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw2) != string(raw1) {
			t.Fatalf("second InstallCLILink() mutated profile: %q != %q", string(raw2), string(raw1))
		}
	})

	t.Run("linked_not_in_path_install_upgrades_to_linked", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		isolateRealShellHome(t, home, shellPath)
		localBin := filepath.Join(home, ".local", "bin")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		if err := os.MkdirAll(localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(bundledCLI, filepath.Join(localBin, "inferyard")); err != nil {
			t.Fatal(err)
		}
		profilePath := filepath.Join(home, profileRel)

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ShellEnv:       func() string { return shellPath },
			ProbeVersion:   func(context.Context, string) string { return "" },
			ProbeShellPath: func(ctx context.Context) string { return probeUnixShellPath(ctx, currentCLILinkEnv()) },
		}))

		var svc *Service
		before := svc.CLILinkStatus()
		if before.State != CLILinkLinkedNotInPATH || !before.CanAutoConfigurePATH {
			t.Fatalf("expected CLILinkLinkedNotInPATH with CanAutoConfigurePATH, got %+v", before)
		}
		after, apiErr := svc.InstallCLILink()
		if apiErr != nil || after.State != CLILinkLinked || after.PathConfigFile != profilePath {
			t.Fatalf("InstallCLILink() from linked_not_in_path = (%+v, %+v), want linked with %q", after, apiErr, profilePath)
		}
	})

	t.Run("takeover_standalone_also_configures_shell_profile", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		isolateRealShellHome(t, home, shellPath)
		localBin := filepath.Join(home, ".local", "bin")
		makeExecFile(t, filepath.Join(localBin, "inferyard"), "#!/bin/sh\necho 'inferyard v0.20.0'\n")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		profilePath := filepath.Join(home, profileRel)

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ShellEnv:       func() string { return shellPath },
			ProbeVersion:   func(context.Context, string) string { return "0.20.0" },
			ProbeShellPath: func(ctx context.Context) string { return probeUnixShellPath(ctx, currentCLILinkEnv()) },
		}))

		var svc *Service
		after, apiErr := svc.TakeoverStandaloneCLI()
		if apiErr != nil || after.State != CLILinkLinked || after.PathConfigFile != profilePath {
			t.Fatalf("TakeoverStandaloneCLI() = (%+v, %+v), want CLILinkLinked with %q", after, apiErr, profilePath)
		}
		got, err := os.Readlink(filepath.Join(localBin, "inferyard"))
		if err != nil || !sameCanonicalPath(got, bundledCLI, runtime.GOOS) {
			t.Fatalf("takeover target = %q (err=%v), want %q", got, err, bundledCLI)
		}
	})

	if isZsh {
		t.Run("probe_timeout_kills_hanging_shell_promptly", func(t *testing.T) {
			prevTimeout := unixShellProbeTimeout
			unixShellProbeTimeout = 150 * time.Millisecond
			t.Cleanup(func() { unixShellProbeTimeout = prevTimeout })

			tmp := t.TempDir()
			home := filepath.Join(tmp, "home")
			isolateRealShellHome(t, home, shellPath)
			// Hang in .zshrc; fallback -lc skips .zshrc and still succeeds via .zprofile.
			if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("sleep 30\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			env := resolvedCLILinkEnv{
				goos:            runtime.GOOS,
				homeDir:         func() (string, error) { return home, nil },
				pathEnv:         func() string { return "/usr/bin:/bin" },
				shellEnv:        func() string { return shellPath },
				shellOverridden: true,
			}
			start := time.Now()
			got := probeUnixShellPath(context.Background(), env)
			elapsed := time.Since(start)
			if elapsed > 2*time.Second {
				t.Fatalf("probeUnixShellPath hung too long (%v)", elapsed)
			}
			if !strings.Contains(got, "/usr/bin") {
				t.Fatalf("expected -lc fallback PATH after -lic timeout, got %q", got)
			}
		})
	}
}

func TestCLILinkBashDualProbeOrdering(t *testing.T) {
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found on host")
	}
	home := t.TempDir()
	loginBin := filepath.Join(home, "from-login")
	interactiveBin := filepath.Join(home, "from-interactive")
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("export PATH=\"$HOME/from-login:/usr/bin:/bin\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte("export PATH=\"$HOME/from-interactive:/usr/bin:/bin\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	darwinEnv := resolvedCLILinkEnv{
		goos:            "darwin",
		homeDir:         func() (string, error) { return home, nil },
		pathEnv:         func() string { return "/usr/bin:/bin" },
		shellEnv:        func() string { return bashPath },
		shellOverridden: true,
	}
	darwinGot := probeUnixShellPath(context.Background(), darwinEnv)
	if !strings.Contains(darwinGot, loginBin) || !strings.Contains(darwinGot, interactiveBin) {
		t.Fatalf("darwin bash probe missing dirs: %q", darwinGot)
	}
	if strings.Index(darwinGot, loginBin) > strings.Index(darwinGot, interactiveBin) {
		t.Fatalf("darwin bash probe should prefer login (-lic) before interactive (-ic): %q", darwinGot)
	}

	linuxEnv := darwinEnv
	linuxEnv.goos = "linux"
	linuxGot := probeUnixShellPath(context.Background(), linuxEnv)
	if !strings.Contains(linuxGot, loginBin) || !strings.Contains(linuxGot, interactiveBin) {
		t.Fatalf("linux bash probe missing dirs: %q", linuxGot)
	}
	if strings.Index(linuxGot, interactiveBin) > strings.Index(linuxGot, loginBin) {
		t.Fatalf("linux bash probe should prefer interactive (-ic) before login (-lic): %q", linuxGot)
	}
}

func TestCLILinkRepairSkipsShellProbeAndShellConflictPrecedence(t *testing.T) {
	t.Run("repair_never_invokes_shell_probe", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		localBin := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		dangling := filepath.Join(tmp, "Moved", "InferYard Studio.app", "Contents", "MacOS", "inferyard")
		if err := os.Symlink(dangling, filepath.Join(localBin, "inferyard")); err != nil {
			t.Fatal(err)
		}
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")

		probed := false
		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ProbeShellPath: func(context.Context) string {
				probed = true
				return localBin + ":/usr/bin:/bin"
			},
		}))

		var svc *Service
		if !svc.RepairCLILinkIfNeeded() {
			t.Fatal("expected RepairCLILinkIfNeeded() to repair stale symlink")
		}
		if probed {
			t.Fatal("RepairCLILinkIfNeeded() MUST NOT execute shell PATH probe")
		}
		if got, err := os.Readlink(filepath.Join(localBin, "inferyard")); err != nil || !sameCanonicalPath(got, bundledCLI, runtime.GOOS) {
			t.Fatalf("repaired target = %q (err=%v), want %q", got, err, bundledCLI)
		}
	})

	t.Run("shell_path_conflict_precedence_detected_under_gui_path", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		localBin := filepath.Join(home, ".local", "bin")
		customBin := filepath.Join(tmp, "custom-bin")
		customCLI := filepath.Join(customBin, "inferyard")
		makeExecFile(t, customCLI, "#!/bin/sh\necho 'inferyard v0.18.0'\n")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		if err := os.MkdirAll(localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(bundledCLI, filepath.Join(localBin, "inferyard")); err != nil {
			t.Fatal(err)
		}

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ProbeShellPath: func(context.Context) string { return customBin + ":" + localBin + ":/usr/bin:/bin" },
			ProbeVersion:   func(context.Context, string) string { return "0.18.0" },
		}))

		var svc *Service
		st := svc.CLILinkStatus()
		if st.State != CLILinkConflict || st.ActivePath != customCLI || len(st.Conflicts) != 1 || st.Conflicts[0].Path != customCLI {
			t.Fatalf("expected conflict from shell PATH precedence, got %+v", st)
		}
	})
}
