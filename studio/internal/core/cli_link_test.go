package core

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func makeExecFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func makeStudioBundleFixture(t *testing.T, root, bundleName string) (studioExe, bundledCLI string) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		macosDir := filepath.Join(root, bundleName+".app", "Contents", "MacOS")
		studioExe = filepath.Join(macosDir, "inferyard-studio")
		bundledCLI = filepath.Join(macosDir, "inferyard")
	} else {
		dir := filepath.Join(root, bundleName)
		studioExe = filepath.Join(dir, "inferyard-studio")
		bundledCLI = filepath.Join(dir, "inferyard")
	}
	makeExecFile(t, studioExe, "#!/bin/sh\nexit 0\n")
	makeExecFile(t, bundledCLI, "#!/bin/sh\necho 'inferyard v0.30.0'\n")
	return studioExe, bundledCLI
}

func TestCLILinkNotBundled(t *testing.T) {
	tmp := t.TempDir()
	studioExe := filepath.Join(tmp, "inferyard-studio")
	makeExecFile(t, studioExe, "#!/bin/sh\nexit 0\n")

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return filepath.Join(tmp, "home"), nil },
		PathEnv:        func() string { return "" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	})
	defer restore()

	var svc *Service
	st := svc.CLILinkStatus()
	if st.State != CLILinkNotBundled {
		t.Fatalf("State = %q, want %q (status=%+v)", st.State, CLILinkNotBundled, st)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() = true, want false for unbundled build")
	}
	if _, apiErr := svc.InstallCLILink(); apiErr == nil || apiErr.Code != "cli_unavailable" {
		t.Fatalf("InstallCLILink() error = %+v, want cli_unavailable", apiErr)
	}
}

func TestCLILinkNotInstalledAndInstallToPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return localBin + ":/usr/bin:/bin" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	})
	defer restore()

	svc := &Service{Bus: NewEventBus()}
	st := svc.CLILinkStatus()
	if st.State != CLILinkNotInstalled {
		t.Fatalf("initial State = %q, want %q (status=%+v)", st.State, CLILinkNotInstalled, st)
	}
	if !st.InPATH {
		t.Fatalf("expected InPATH=true when ~/.local/bin is in PATH: %+v", st)
	}
	if !sameCanonicalPath(st.BundledPath, bundledCLI, runtime.GOOS) {
		t.Fatalf("BundledPath = %q, want %q", st.BundledPath, bundledCLI)
	}

	wake, off, cursor := svc.Bus.Subscribe()
	defer off()

	after, apiErr := svc.InstallCLILink()
	if apiErr != nil {
		t.Fatalf("InstallCLILink() failed: %+v", apiErr)
	}
	if after.State != CLILinkLinked {
		t.Fatalf("post-install State = %q, want %q (status=%+v)", after.State, CLILinkLinked, after)
	}
	if !sameCanonicalPath(after.ActivePath, after.LinkPath, runtime.GOOS) {
		t.Fatalf("ActivePath = %q, want %q", after.ActivePath, after.LinkPath)
	}
	target, err := os.Readlink(after.LinkPath)
	if err != nil {
		t.Fatalf("readlink %s: %v", after.LinkPath, err)
	}
	if !sameCanonicalPath(target, bundledCLI, runtime.GOOS) {
		t.Fatalf("symlink target = %q, want %q", target, bundledCLI)
	}

	select {
	case <-wake:
		events, _, _ := svc.Bus.After(cursor)
		if len(events) == 0 || events[len(events)-1].Type != "cli_link.updated" {
			t.Fatalf("expected cli_link.updated event, got %+v", events)
		}
	default:
		t.Fatal("expected cli_link.updated event on bus")
	}
}

func TestCLILinkLinkedNotInPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	studioExe, _ := makeStudioBundleFixture(t, tmp, "InferYard Studio")

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return "/usr/bin:/bin" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	})
	defer restore()

	var svc *Service
	after, apiErr := svc.InstallCLILink()
	if apiErr != nil {
		t.Fatalf("InstallCLILink() failed: %+v", apiErr)
	}
	if after.State != CLILinkLinkedNotInPATH {
		t.Fatalf("State = %q, want %q (status=%+v)", after.State, CLILinkLinkedNotInPATH, after)
	}
	if after.InPATH {
		t.Fatal("expected InPATH=false")
	}
	if !strings.Contains(after.PathExportHint, `$HOME/.local/bin`) {
		t.Fatalf("PathExportHint = %q, want export hint for $HOME/.local/bin", after.PathExportHint)
	}
}

func TestCLILinkStaleDanglingSymlinkAutoRepairs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
	linkPath := filepath.Join(localBin, "inferyard")
	danglingTarget := filepath.Join(tmp, "Moved", "InferYard Studio.app", "Contents", "MacOS", "inferyard")
	if err := os.Symlink(danglingTarget, linkPath); err != nil {
		t.Fatal(err)
	}

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return localBin + ":/usr/bin" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	})
	defer restore()

	svc := &Service{Bus: NewEventBus()}
	st := svc.CLILinkStatus()
	if st.State != CLILinkStaleLink {
		t.Fatalf("State = %q, want %q (status=%+v)", st.State, CLILinkStaleLink, st)
	}
	if !svc.RepairCLILinkIfNeeded() {
		t.Fatal("expected RepairCLILinkIfNeeded() to repair dangling symlink")
	}
	repaired := svc.CLILinkStatus()
	if repaired.State != CLILinkLinked {
		t.Fatalf("post-repair State = %q, want %q (status=%+v)", repaired.State, CLILinkLinked, repaired)
	}
	gotTarget, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if !sameCanonicalPath(gotTarget, bundledCLI, runtime.GOOS) {
		t.Fatalf("repaired target = %q, want %q", gotTarget, bundledCLI)
	}
}

func TestCLILinkStaleOldStudioSymlinkAutoRepairs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	_, oldBundledCLI := makeStudioBundleFixture(t, filepath.Join(tmp, "old"), "InferYard Studio")
	newStudioExe, newBundledCLI := makeStudioBundleFixture(t, filepath.Join(tmp, "new"), "InferYard Studio")

	linkPath := filepath.Join(localBin, "inferyard")
	if err := os.Symlink(oldBundledCLI, linkPath); err != nil {
		t.Fatal(err)
	}

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return newStudioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return localBin + ":/usr/bin" },
		ProbeVersion:   func(context.Context, string) string { return "0.29.0" },
	})
	defer restore()

	var svc *Service
	st := svc.CLILinkStatus()
	if st.State != CLILinkStaleLink {
		t.Fatalf("State = %q, want %q (status=%+v)", st.State, CLILinkStaleLink, st)
	}
	if !svc.RepairCLILinkIfNeeded() {
		t.Fatal("expected RepairCLILinkIfNeeded() to update symlink from old Studio bundle to new bundle")
	}
	gotTarget, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if !sameCanonicalPath(gotTarget, newBundledCLI, runtime.GOOS) {
		t.Fatalf("repaired target = %q, want %q", gotTarget, newBundledCLI)
	}
}

func TestCLILinkStandaloneBinaryNeverAutoOverwrittenButTakeoverWorks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	standalonePath := filepath.Join(localBin, "inferyard")
	makeExecFile(t, standalonePath, "#!/bin/sh\necho 'inferyard v0.20.0'\n")
	studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return localBin + ":/usr/bin" },
		ProbeVersion:   func(context.Context, string) string { return "0.20.0" },
	})
	defer restore()

	var svc *Service
	st := svc.CLILinkStatus()
	if st.State != CLILinkConflict {
		t.Fatalf("State = %q, want %q (status=%+v)", st.State, CLILinkConflict, st)
	}
	if st.ActiveVersion != "0.20.0" {
		t.Fatalf("ActiveVersion = %q, want 0.20.0", st.ActiveVersion)
	}
	if len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "standalone" || !st.Conflicts[0].CanTakeover {
		t.Fatalf("Conflicts = %+v, want 1 standalone conflict with CanTakeover=true", st.Conflicts)
	}

	// Startup repair MUST NOT overwrite an independent standalone binary.
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() must not overwrite standalone binary")
	}
	linfo, err := os.Lstat(standalonePath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("standalone binary should remain a regular file after RepairCLILinkIfNeeded, lstat err=%v mode=%v", err, linfo.Mode())
	}

	// Explicit user takeover replaces standalone binary atomically with symlink to bundled CLI.
	after, apiErr := svc.InstallCLILink()
	if apiErr != nil {
		t.Fatalf("InstallCLILink() takeover failed: %+v", apiErr)
	}
	if after.State != CLILinkLinked {
		t.Fatalf("post-takeover State = %q, want %q (status=%+v)", after.State, CLILinkLinked, after)
	}
	gotTarget, err := os.Readlink(standalonePath)
	if err != nil {
		t.Fatalf("expected symlink after takeover: %v", err)
	}
	if !sameCanonicalPath(gotTarget, bundledCLI, runtime.GOOS) {
		t.Fatalf("takeover target = %q, want %q", gotTarget, bundledCLI)
	}
}

func TestCLILinkCustomShadowingCopyNeverDeleted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	customBin := filepath.Join(tmp, "usr-local-bin")
	customCLI := filepath.Join(customBin, "inferyard")
	makeExecFile(t, customCLI, "#!/bin/sh\necho 'inferyard v0.18.0'\n")
	studioExe, _ := makeStudioBundleFixture(t, tmp, "InferYard Studio")

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return customBin + ":" + localBin },
		ProbeVersion:   func(context.Context, string) string { return "0.18.0" },
	})
	defer restore()

	var svc *Service
	st := svc.CLILinkStatus()
	if st.State != CLILinkConflict {
		t.Fatalf("State = %q, want %q (status=%+v)", st.State, CLILinkConflict, st)
	}
	if len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "custom" || st.Conflicts[0].CanTakeover {
		t.Fatalf("Conflicts = %+v, want 1 custom non-takeover conflict", st.Conflicts)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() must not repair while shadowed by custom binary")
	}

	after, apiErr := svc.InstallCLILink()
	if apiErr != nil {
		t.Fatalf("InstallCLILink() failed: %+v", apiErr)
	}
	if _, err := os.Stat(customCLI); err != nil {
		t.Fatalf("custom binary outside canonical path must NEVER be deleted: %v", err)
	}
	if after.State != CLILinkConflict {
		t.Fatalf("expected conflict to persist while custom binary precedes ~/.local/bin on PATH: %+v", after)
	}
}

func TestCLILinkCustomSymlinkAtCanonicalNotAutoRepaired(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	customCLI := filepath.Join(tmp, "custom", "my-inferyard")
	makeExecFile(t, customCLI, "#!/bin/sh\necho 'inferyard v0.19.0'\n")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(localBin, "inferyard")
	if err := os.Symlink(customCLI, linkPath); err != nil {
		t.Fatal(err)
	}
	studioExe, _ := makeStudioBundleFixture(t, tmp, "InferYard Studio")

	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return localBin },
		ProbeVersion:   func(context.Context, string) string { return "0.19.0" },
	})
	defer restore()

	var svc *Service
	st := svc.CLILinkStatus()
	if st.State != CLILinkConflict {
		t.Fatalf("State = %q, want %q (status=%+v)", st.State, CLILinkConflict, st)
	}
	if len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "custom" || !st.Conflicts[0].CanTakeover {
		t.Fatalf("Conflicts = %+v, want 1 custom conflict at canonical path with CanTakeover=true", st.Conflicts)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() must not overwrite live non-Studio symlink")
	}
}

func TestCLILinkWindowsPathMergeAndVersionParser(t *testing.T) {
	got, changed := mergeWindowsUserPath(`%USERPROFILE%\bin;C:\Tools\`, `C:\Users\me\AppData\Local\Programs\InferYard Studio\bin`)
	if !changed {
		t.Fatal("expected mergeWindowsUserPath to report changed=true")
	}
	if got != `%USERPROFILE%\bin;C:\Tools\;C:\Users\me\AppData\Local\Programs\InferYard Studio\bin` {
		t.Fatalf("unexpected merged path: %q", got)
	}
	// Case-insensitive + trailing backslash idempotency.
	got2, changed2 := mergeWindowsUserPath(got, `c:\users\me\appdata\local\programs\inferyard studio\bin\`)
	if changed2 || got2 != got {
		t.Fatalf("expected idempotent merge, changed=%v got=%q", changed2, got2)
	}
	// Quoted entry idempotency.
	got3, changed3 := mergeWindowsUserPath(`"C:\Program Files\InferYard Studio\bin\"`, `C:\Program Files\InferYard Studio\bin`)
	if changed3 || got3 != `"C:\Program Files\InferYard Studio\bin\"` {
		t.Fatalf("expected quoted entry dedup, changed=%v got=%q", changed3, got3)
	}

	if v := parseCLIVersionOutput("inferyard v0.27.3\n"); v != "0.27.3" {
		t.Fatalf("parseCLIVersionOutput = %q, want 0.27.3", v)
	}
	if v := parseCLIVersionOutput("inferyard.exe 0.28.0 source=standalone\r\n"); v != "0.28.0" {
		t.Fatalf("parseCLIVersionOutput = %q, want 0.28.0", v)
	}
	if v := parseCLIVersionOutput("some-other-tool 1.2.3"); v != "" {
		t.Fatalf("parseCLIVersionOutput(other) = %q, want empty", v)
	}

	if runtime.GOOS != "windows" {
		tmp := t.TempDir()
		script := filepath.Join(tmp, "inferyard")
		makeExecFile(t, script, "#!/bin/sh\necho 'inferyard v0.31.2 source=standalone'\n")
		if v := probeExternalCLIVersion(context.Background(), script); v != "0.31.2" {
			t.Fatalf("probeExternalCLIVersion = %q, want 0.31.2", v)
		}
	}
}
