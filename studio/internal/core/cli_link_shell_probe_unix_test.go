//go:build !windows

package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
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

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlinkTestBundledCLI(t *testing.T, home, target string) string {
	t.Helper()
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(localBin, "inferyard")); err != nil {
		t.Fatal(err)
	}
	return localBin
}

func isolateRealShellHome(t *testing.T, home, shellPath string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Reset PATH after macOS /etc/zprofile path_helper so host /opt/homebrew/bin
	// or /usr/local/bin never interferes with temp-home tests.
	if classifyUnixShell(shellPath) == unixShellZsh {
		writeTestFile(t, filepath.Join(home, ".zprofile"), "export PATH=\"/usr/bin:/bin\"\n")
	}
}

func TestCLILinkRealShellProbeAndAutoConfigurePATH(t *testing.T) {
	shellPath, profileRel := pickRealProbeShell(t)
	isZsh := classifyUnixShell(shellPath) == unixShellZsh

	t.Run("preconfigured_shell_fixes_gui_false_negative", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		isolateRealShellHome(t, home, shellPath)
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		symlinkTestBundledCLI(t, home, bundledCLI)
		// Include noisy stdout output and verify INFERYARD_PATH_PROBE=1 is visible.
		rc := "echo 'welcome banner'\nif [ \"$INFERYARD_PATH_PROBE\" = \"1\" ]; then export PATH=\"$HOME/.local/bin:$PATH\"; fi\n"
		writeTestFile(t, filepath.Join(home, profileRel), rc)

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
		writeTestFile(t, profilePath, "# existing user config")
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
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		symlinkTestBundledCLI(t, home, bundledCLI)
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
			writeTestFile(t, filepath.Join(home, ".zshrc"), "sleep 30\n")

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

func runRealShellCommandV(t *testing.T, shellPath, flag, home string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shellPath, flag, "command -v inferyard")
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=/usr/bin:/bin",
		"SHELL=" + shellPath,
		"TERM=dumb",
	}
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s 'command -v inferyard' failed: %v (out=%q)", shellPath, flag, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestCLILinkBashPrimaryModeProbe(t *testing.T) {
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found on host")
	}

	t.Run("darwin_login_primary_ignores_bashrc_only_entries", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		shadowBin := filepath.Join(home, "shadow-bin")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		symlinkTestBundledCLI(t, home, bundledCLI)
		makeExecFile(t, filepath.Join(shadowBin, "inferyard"), "#!/bin/sh\necho 'inferyard v0.18.0'\n")
		bashProfile := filepath.Join(home, ".bash_profile")
		writeTestFile(t, bashProfile, "export PATH=\"/usr/bin:/bin\"\n")
		writeTestFile(t, filepath.Join(home, ".bashrc"), "export PATH=\"$HOME/shadow-bin:$HOME/.local/bin:/usr/bin:/bin\"\n")

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			GOOS:           "darwin",
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ShellEnv:       func() string { return bashPath },
			ProbeVersion:   func(context.Context, string) string { return "0.18.0" },
			ProbeShellPath: func(ctx context.Context) string { return probeUnixShellPath(ctx, currentCLILinkEnv()) },
		}))

		var svc *Service
		before := svc.CLILinkStatus()
		if before.State != CLILinkLinkedNotInPATH || before.InPATH || len(before.Conflicts) != 0 {
			t.Fatalf("darwin bash must ignore ~/.bashrc-only entries, got %+v", before)
		}
		after, apiErr := svc.InstallCLILink()
		if apiErr != nil || after.State != CLILinkLinked || !after.InPATH || after.PathConfigFile != bashProfile {
			t.Fatalf("InstallCLILink() = (%+v, %+v), want CLILinkLinked with %q", after, apiErr, bashProfile)
		}
		if got := runRealShellCommandV(t, bashPath, "-lic", home); !sameLinkLocation(got, after.LinkPath, runtime.GOOS) {
			t.Fatalf("bash -lic 'command -v inferyard' = %q, want %q", got, after.LinkPath)
		}
	})

	t.Run("linux_interactive_primary_ignores_profile_only_entries", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		symlinkTestBundledCLI(t, home, bundledCLI)
		writeTestFile(t, filepath.Join(home, ".profile"), "export PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n")
		bashrc := filepath.Join(home, ".bashrc")

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			GOOS:           "linux",
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ShellEnv:       func() string { return bashPath },
			ProbeVersion:   func(context.Context, string) string { return "" },
			ProbeShellPath: func(ctx context.Context) string { return probeUnixShellPath(ctx, currentCLILinkEnv()) },
		}))

		var svc *Service
		before := svc.CLILinkStatus()
		if before.State != CLILinkLinkedNotInPATH || before.InPATH {
			t.Fatalf("linux bash must ignore ~/.profile-only ~/.local/bin, got %+v", before)
		}
		after, apiErr := svc.InstallCLILink()
		if apiErr != nil || after.State != CLILinkLinked || !after.InPATH || after.PathConfigFile != bashrc {
			t.Fatalf("InstallCLILink() = (%+v, %+v), want CLILinkLinked with %q", after, apiErr, bashrc)
		}
		if got := runRealShellCommandV(t, bashPath, "-ic", home); !sameLinkLocation(got, after.LinkPath, runtime.GOOS) {
			t.Fatalf("bash -ic 'command -v inferyard' = %q, want %q", got, after.LinkPath)
		}
	})

	t.Run("falls_back_to_secondary_mode_when_primary_times_out", func(t *testing.T) {
		prevTimeout := unixShellProbeTimeout
		unixShellProbeTimeout = 150 * time.Millisecond
		t.Cleanup(func() { unixShellProbeTimeout = prevTimeout })

		home := t.TempDir()
		fallbackBin := filepath.Join(home, "from-interactive")
		writeTestFile(t, filepath.Join(home, ".bash_profile"), "sleep 30\n")
		writeTestFile(t, filepath.Join(home, ".bashrc"), "export PATH=\"$HOME/from-interactive:/usr/bin:/bin\"\n")
		env := resolvedCLILinkEnv{
			goos:            "darwin",
			homeDir:         func() (string, error) { return home, nil },
			pathEnv:         func() string { return "/usr/bin:/bin" },
			shellEnv:        func() string { return bashPath },
			shellOverridden: true,
		}
		if got := probeUnixShellPath(context.Background(), env); !strings.Contains(got, fallbackBin) {
			t.Fatalf("expected -ic fallback PATH after -lic timeout, got %q", got)
		}
	})
}

func TestCLILinkZshZdotdirFromZshenv(t *testing.T) {
	zshPath, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not found on host")
	}
	cases := []struct {
		name   string
		zshenv string
	}{
		{
			name:   "unconditional",
			zshenv: "export ZDOTDIR=\"$HOME/.config/zsh\"\n",
		},
		{
			name:   "interactive_only",
			zshenv: "[[ -o interactive ]] || return\nexport ZDOTDIR=\"$HOME/.config/zsh\"\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			home := filepath.Join(tmp, "home")
			zdot := filepath.Join(home, ".config", "zsh")
			writeTestFile(t, filepath.Join(home, ".zshenv"), tc.zshenv)
			// Reset PATH after macOS /etc/zprofile path_helper so host bins do not leak.
			writeTestFile(t, filepath.Join(zdot, ".zprofile"), "export PATH=\"/usr/bin:/bin\"\n")
			zdotZshrc := filepath.Join(zdot, ".zshrc")
			writeTestFile(t, zdotZshrc, "# user\n")
			studioExe, _ := makeStudioBundleFixture(t, tmp, "InferYard Studio")

			t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
				ExecutablePath: func() (string, error) { return studioExe, nil },
				HomeDir:        func() (string, error) { return home, nil },
				PathEnv:        func() string { return "/usr/bin:/bin" },
				ShellEnv:       func() string { return zshPath },
				EnvLookup:      func(string) (string, bool) { return "", false },
				ProbeVersion:   func(context.Context, string) string { return "" },
				ProbeShellPath: func(ctx context.Context) string { return probeUnixShellPath(ctx, currentCLILinkEnv()) },
			}))

			var svc *Service
			st, apiErr := svc.InstallCLILink()
			if apiErr != nil || st.State != CLILinkLinked || !st.InPATH || st.PathConfigFile != zdotZshrc {
				t.Fatalf("InstallCLILink() = (%+v, %+v), want CLILinkLinked with PathConfigFile=%q", st, apiErr, zdotZshrc)
			}
			if _, statErr := os.Lstat(filepath.Join(home, ".zshrc")); !os.IsNotExist(statErr) {
				t.Fatalf("must NOT create %s when ZDOTDIR is set in .zshenv", filepath.Join(home, ".zshrc"))
			}
			if got := runRealShellCommandV(t, zshPath, "-lic", home); !sameLinkLocation(got, st.LinkPath, runtime.GOOS) {
				t.Fatalf("zsh -lic 'command -v inferyard' = %q, want %q", got, st.LinkPath)
			}
		})
	}
}

func TestCLILinkFishProbeUsesInteractiveLoginWithFallback(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeFish := filepath.Join(tmp, "fish")
	script := "#!/bin/sh\n" +
		"flag=\"$1\"\n" +
		"cmd=\"$2\"\n" +
		"if [ \"$flag\" = \"-lic\" ] && [ -f \"$HOME/.fail-lic\" ]; then exit 1; fi\n" +
		"token=$(printf '%s' \"$cmd\" | sed -n 's/.*__INFERYARD_PROBE_BEGIN_\\([0-9a-f]*\\)__.*/\\1/p')\n" +
		"printf '\\n__INFERYARD_PROBE_BEGIN_%s__/fish/%s__INFERYARD_PROBE_END_%s__\\n' \"$token\" \"$flag\" \"$token\"\n"
	makeExecFile(t, fakeFish, script)

	env := resolvedCLILinkEnv{
		goos:            runtime.GOOS,
		homeDir:         func() (string, error) { return home, nil },
		pathEnv:         func() string { return "/usr/bin:/bin" },
		shellEnv:        func() string { return fakeFish },
		shellOverridden: true,
	}
	if got := probeUnixShellPath(context.Background(), env); got != "/fish/-lic" {
		t.Fatalf("fish primary probe = %q, want /fish/-lic", got)
	}
	writeTestFile(t, filepath.Join(home, ".fail-lic"), "1")
	if got := probeUnixShellPath(context.Background(), env); got != "/fish/-lc" {
		t.Fatalf("fish fallback probe = %q, want /fish/-lc", got)
	}
}

func TestCLILinkRepairSkipsShellProbeAndShellConflictPrecedence(t *testing.T) {
	t.Run("repair_never_invokes_shell_probe", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		dangling := filepath.Join(tmp, "Moved", "InferYard Studio.app", "Contents", "MacOS", "inferyard")
		localBin := symlinkTestBundledCLI(t, home, dangling)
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
		customBin := filepath.Join(tmp, "custom-bin")
		customCLI := filepath.Join(customBin, "inferyard")
		makeExecFile(t, customCLI, "#!/bin/sh\necho 'inferyard v0.18.0'\n")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		localBin := symlinkTestBundledCLI(t, home, bundledCLI)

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
