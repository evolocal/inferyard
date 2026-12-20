//go:build !windows

package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLILinkUnsupportedShellAndReadOnlyProfile(t *testing.T) {
	t.Run("unsupported_shell_touches_no_files", func(t *testing.T) {
		for _, shell := range []string{"/opt/bin/nu", "/bin/tcsh"} {
			tmp := t.TempDir()
			home := filepath.Join(tmp, "home")
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			studioExe, _ := makeStudioBundleFixture(t, tmp, "InferYard Studio")
			t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
				ExecutablePath: func() (string, error) { return studioExe, nil },
				HomeDir:        func() (string, error) { return home, nil },
				PathEnv:        func() string { return "/usr/bin:/bin" },
				ShellEnv:       func() string { return shell },
				ProbeVersion:   func(context.Context, string) string { return "" },
			}))

			var svc *Service
			st, apiErr := svc.InstallCLILink()
			if apiErr != nil || st.State != CLILinkLinkedNotInPATH || st.CanAutoConfigurePATH || st.PathExportHint == "" {
				t.Fatalf("shell %s: got (%+v, %+v)", shell, st, apiErr)
			}
			entries, err := os.ReadDir(home)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Name() != ".local" {
					t.Fatalf("unsupported shell %s unexpectedly created %q", shell, e.Name())
				}
			}
		}
	})

	t.Run("readonly_profile_soft_on_install_hard_on_configure", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses chmod 0444")
		}
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		zshrc := filepath.Join(home, ".zshrc")
		if err := os.WriteFile(zshrc, []byte("# locked\n"), 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(zshrc, 0o644) })
		studioExe, _ := makeStudioBundleFixture(t, tmp, "InferYard Studio")

		t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
			ExecutablePath: func() (string, error) { return studioExe, nil },
			HomeDir:        func() (string, error) { return home, nil },
			PathEnv:        func() string { return "/usr/bin:/bin" },
			ShellEnv:       func() string { return "/bin/zsh" },
			ProbeVersion:   func(context.Context, string) string { return "" },
		}))

		var svc *Service
		// Fresh install creates symlink and gracefully falls back to CLILinkLinkedNotInPATH.
		st, apiErr := svc.InstallCLILink()
		if apiErr != nil || st.State != CLILinkLinkedNotInPATH || st.PathExportHint == "" {
			t.Fatalf("fresh install with read-only profile = (%+v, %+v), want linked_not_in_path with nil err", st, apiErr)
		}
		if _, err := os.Readlink(filepath.Join(home, ".local", "bin", "inferyard")); err != nil {
			t.Fatalf("expected symlink created despite read-only profile: %v", err)
		}
		// Explicit retry on already-linked CLI surfaces the exact write error.
		st2, apiErr2 := svc.InstallCLILink()
		if apiErr2 == nil || st2.State != CLILinkLinkedNotInPATH {
			t.Fatalf("configure PATH on read-only profile = (%+v, %+v), want ApiError", st2, apiErr2)
		}
		raw, _ := os.ReadFile(zshrc)
		if string(raw) != "# locked\n" {
			t.Fatalf("read-only profile was modified: %q", string(raw))
		}
	})
}

func TestCLILinkProfileSymlinkAndShellTargets(t *testing.T) {
	t.Run("dotfiles_symlink_and_mode_preserved", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		dotfiles := filepath.Join(tmp, "dotfiles")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dotfiles, 0o755); err != nil {
			t.Fatal(err)
		}
		realTarget := filepath.Join(dotfiles, "zshrc")
		if err := os.WriteFile(realTarget, []byte("export FOO=bar"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(home, ".zshrc")
		if err := os.Symlink(realTarget, link); err != nil {
			t.Fatal(err)
		}

		env := resolvedCLILinkEnv{goos: "darwin", shellEnv: func() string { return "/bin/zsh" }, shellOverridden: true}
		profilePath, updated, err := ensureUnixShellProfilePath(env, home, filepath.Join(home, ".local", "bin"))
		if err != nil || !updated || profilePath != link {
			t.Fatalf("ensureUnixShellProfilePath = (%q, %v, %v)", profilePath, updated, err)
		}
		linfo, err := os.Lstat(link)
		if err != nil || linfo.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("dotfiles symlink was overwritten! err=%v mode=%v", err, linfo.Mode())
		}
		st, err := os.Stat(realTarget)
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("target mode = %o (err=%v), want 0600", st.Mode().Perm(), err)
		}
		raw, _ := os.ReadFile(realTarget)
		if !strings.Contains(string(raw), "export FOO=bar\n"+unixShellProfileMarker+"\n"+unixDefaultPathExportHint+"\n") {
			t.Fatalf("unexpected target content: %q", string(raw))
		}
	})

	t.Run("dangling_symlink_and_directory_rejected", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		dangling := filepath.Join(home, ".zshrc")
		if err := os.Symlink(filepath.Join(tmp, "missing-target"), dangling); err != nil {
			t.Fatal(err)
		}
		env := resolvedCLILinkEnv{goos: "darwin", shellEnv: func() string { return "/bin/zsh" }, shellOverridden: true}
		if _, updated, err := ensureUnixShellProfilePath(env, home, filepath.Join(home, ".local", "bin")); err == nil || updated {
			t.Fatalf("expected error for dangling symlink, got updated=%v err=%v", updated, err)
		}
		if got, err := os.Readlink(dangling); err != nil || got != filepath.Join(tmp, "missing-target") {
			t.Fatalf("dangling symlink altered: %q (err=%v)", got, err)
		}

		dirHome := filepath.Join(tmp, "dirhome")
		if err := os.MkdirAll(filepath.Join(dirHome, ".zshrc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, updated, err := ensureUnixShellProfilePath(env, dirHome, filepath.Join(dirHome, ".local", "bin")); err == nil || updated {
			t.Fatalf("expected error when profile path is a directory, got updated=%v err=%v", updated, err)
		}
	})

	t.Run("macos_bash_respects_existing_profile_and_bash_login", func(t *testing.T) {
		for _, existing := range []string{".profile", ".bash_login"} {
			home := t.TempDir()
			existingPath := filepath.Join(home, existing)
			if err := os.WriteFile(existingPath, []byte("# existing\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			env := resolvedCLILinkEnv{goos: "darwin", shellEnv: func() string { return "/bin/bash" }, shellOverridden: true}
			gotPath, updated, err := ensureUnixShellProfilePath(env, home, filepath.Join(home, ".local", "bin"))
			if err != nil || !updated || gotPath != existingPath {
				t.Fatalf("existing %s: got (%q, %v, %v)", existing, gotPath, updated, err)
			}
			if _, statErr := os.Lstat(filepath.Join(home, ".bash_profile")); !os.IsNotExist(statErr) {
				t.Fatalf("must NEVER create .bash_profile when %s exists", existing)
			}
		}

		emptyHome := t.TempDir()
		env := resolvedCLILinkEnv{goos: "darwin", shellEnv: func() string { return "/bin/bash" }, shellOverridden: true}
		gotPath, _, err := ensureUnixShellProfilePath(env, emptyHome, filepath.Join(emptyHome, ".local", "bin"))
		if err != nil || gotPath != filepath.Join(emptyHome, ".bash_profile") {
			t.Fatalf("empty macOS bash home: got (%q, %v), want .bash_profile", gotPath, err)
		}

		linuxHome := t.TempDir()
		linuxEnv := resolvedCLILinkEnv{goos: "linux", shellEnv: func() string { return "/bin/bash" }, shellOverridden: true}
		gotLinux, _, err := ensureUnixShellProfilePath(linuxEnv, linuxHome, filepath.Join(linuxHome, ".local", "bin"))
		if err != nil || gotLinux != filepath.Join(linuxHome, ".bashrc") {
			t.Fatalf("linux bash home: got (%q, %v), want .bashrc", gotLinux, err)
		}
	})

	t.Run("fish_and_zdotdir_and_passwd_lookup", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		xdg := filepath.Join(tmp, "xdg")
		studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
		localBin := filepath.Join(home, ".local", "bin")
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
			ShellEnv:       func() string { return "/opt/homebrew/bin/fish" },
			EnvLookup: func(key string) (string, bool) {
				if key == "XDG_CONFIG_HOME" {
					return xdg, true
				}
				return "", false
			},
			ProbeVersion: func(context.Context, string) string { return "" },
		}))
		var svc *Service
		st := svc.CLILinkStatus()
		if st.PathExportHint != unixFishPathExportHint || !st.CanAutoConfigurePATH {
			t.Fatalf("fish status = %+v, want fish hint & CanAutoConfigurePATH", st)
		}
		fishEnv := currentCLILinkEnv()
		fishFile, updated, err := ensureUnixShellProfilePath(fishEnv, home, localBin)
		wantFish := filepath.Join(xdg, "fish", "conf.d", "inferyard.fish")
		if err != nil || !updated || fishFile != wantFish {
			t.Fatalf("fish profile = (%q, %v, %v), want %q", fishFile, updated, err, wantFish)
		}
		raw, _ := os.ReadFile(wantFish)
		if !strings.Contains(string(raw), unixFishPathExportHint) {
			t.Fatalf("fish profile content = %q, want %q", string(raw), unixFishPathExportHint)
		}

		zdot := filepath.Join(tmp, "zdot")
		zshEnv := resolvedCLILinkEnv{
			goos:            "darwin",
			shellEnv:        func() string { return "/bin/zsh" },
			shellOverridden: true,
			envLookup: func(key string) (string, bool) {
				if key == "ZDOTDIR" {
					return zdot, true
				}
				return "", false
			},
		}
		_, zshTarget, ok := unixShellProfileTarget(zshEnv, home)
		if !ok || zshTarget != filepath.Join(zdot, ".zshrc") {
			t.Fatalf("ZDOTDIR target = (%q, %v), want %q", zshTarget, ok, filepath.Join(zdot, ".zshrc"))
		}

		passwdFile := filepath.Join(tmp, "passwd")
		if err := os.WriteFile(passwdFile, []byte("# comment\nroot:x:0:0:root:/root:/bin/sh\nalice:x:501:20:Alice:/home/alice:/bin/zsh\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := lookupPasswdShell(passwdFile, 501); got != "/bin/zsh" {
			t.Fatalf("lookupPasswdShell(501) = %q, want /bin/zsh", got)
		}
	})
}

func TestUnixPathExportLineEscapingAndControlCharRejection(t *testing.T) {
	home := "/Users/alice"
	evilDir := `/opt/$(touch /tmp/pwn)/"quoted"/` + "`id`" + `\end`

	for _, kind := range []unixShellKind{unixShellZsh, unixShellBash, unixShellSh} {
		got, err := unixPathExportLine(kind, "darwin", home, evilDir)
		if err != nil {
			t.Fatalf("unixPathExportLine(%s) unexpected error: %v", kind, err)
		}
		want := `export PATH="/opt/\$(touch /tmp/pwn)/\"quoted\"/\` + "`id\\" + "`" + `\\end:$PATH"`
		if got != want {
			t.Fatalf("unixPathExportLine(%s) =\n  %s\nwant\n  %s", kind, got, want)
		}
	}

	gotFish, err := unixPathExportLine(unixShellFish, "linux", home, evilDir)
	if err != nil {
		t.Fatalf("unixPathExportLine(fish) unexpected error: %v", err)
	}
	wantFish := `fish_add_path -p "/opt/\$(touch /tmp/pwn)/\"quoted\"/` + "`id`" + `\\end"`
	if gotFish != wantFish {
		t.Fatalf("unixPathExportLine(fish) =\n  %s\nwant\n  %s", gotFish, wantFish)
	}

	defaultLine, err := unixPathExportLine(unixShellZsh, "darwin", home, filepath.Join(home, ".local", "bin"))
	if err != nil || defaultLine != unixDefaultPathExportHint {
		t.Fatalf("default zsh line = (%q, %v), want %q", defaultLine, err, unixDefaultPathExportHint)
	}

	for _, bad := range []string{"/opt/bin\nexport EVIL=1", "/opt/bin\rbad", "/opt/bin\x00bad"} {
		if _, err := unixPathExportLine(unixShellZsh, "darwin", home, bad); err == nil {
			t.Fatalf("expected error for control char in %q", bad)
		}
		tmpHome := t.TempDir()
		env := resolvedCLILinkEnv{goos: "darwin", shellEnv: func() string { return "/bin/zsh" }, shellOverridden: true}
		if _, updated, err := ensureUnixShellProfilePath(env, tmpHome, bad); err == nil || updated {
			t.Fatalf("expected profile update rejected for %q, got updated=%v err=%v", bad, updated, err)
		}
		if _, statErr := os.Stat(filepath.Join(tmpHome, ".zshrc")); !os.IsNotExist(statErr) {
			t.Fatalf("profile must not be created for rejected linkDir %q", bad)
		}
	}
}
