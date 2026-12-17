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

type unixCLIFixture struct {
	tmp, home, localBin, linkPath, studioExe, bundledCLI string
}

func setupUnixCLIFixture(t *testing.T, pathFor func(localBin string) string, probeVer string) unixCLIFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")
	pathVal := localBin + ":/usr/bin:/bin"
	if pathFor != nil {
		pathVal = pathFor(localBin)
	}
	restore := SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return pathVal },
		ProbeVersion:   func(context.Context, string) string { return probeVer },
	})
	t.Cleanup(restore)
	return unixCLIFixture{tmp, home, localBin, filepath.Join(localBin, "inferyard"), studioExe, bundledCLI}
}

func TestCLILinkNotBundled(t *testing.T) {
	tmp := t.TempDir()
	studioExe := filepath.Join(tmp, "inferyard-studio")
	makeExecFile(t, studioExe, "#!/bin/sh\nexit 0\n")
	t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return filepath.Join(tmp, "home"), nil },
		PathEnv:        func() string { return "" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	}))

	var svc *Service
	if st := svc.CLILinkStatus(); st.State != CLILinkNotBundled {
		t.Fatalf("State = %q, want %q (status=%+v)", st.State, CLILinkNotBundled, st)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() = true, want false for unbundled build")
	}
	if _, apiErr := svc.InstallCLILink(); apiErr == nil || apiErr.Code != "cli_unavailable" {
		t.Fatalf("InstallCLILink() error = %+v, want cli_unavailable", apiErr)
	}
	if _, apiErr := svc.TakeoverStandaloneCLI(); apiErr == nil || apiErr.Code != "cli_unavailable" {
		t.Fatalf("TakeoverStandaloneCLI() error = %+v, want cli_unavailable", apiErr)
	}
}

func TestCLILinkNotInstalledAndInstallToPATH(t *testing.T) {
	fx := setupUnixCLIFixture(t, nil, "")
	svc := &Service{Bus: NewEventBus()}
	st := svc.CLILinkStatus()
	if st.State != CLILinkNotInstalled || !st.InPATH || !sameCanonicalPath(st.BundledPath, fx.bundledCLI, runtime.GOOS) {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	wake, off, cursor := svc.Bus.Subscribe()
	defer off()

	after, apiErr := svc.InstallCLILink()
	if apiErr != nil || after.State != CLILinkLinked || !sameCanonicalPath(after.ActivePath, after.LinkPath, runtime.GOOS) {
		t.Fatalf("InstallCLILink() = (%+v, %+v), want CLILinkLinked", after, apiErr)
	}
	target, err := os.Readlink(after.LinkPath)
	if err != nil || !sameCanonicalPath(target, fx.bundledCLI, runtime.GOOS) {
		t.Fatalf("symlink target = %q (err=%v), want %q", target, err, fx.bundledCLI)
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
	t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return "/usr/bin:/bin" },
		ShellEnv:       func() string { return "/opt/bin/nu" },
		ProbeVersion:   func(context.Context, string) string { return "" },
	}))
	var svc *Service
	after, apiErr := svc.InstallCLILink()
	if apiErr != nil || after.State != CLILinkLinkedNotInPATH || after.InPATH || after.CanAutoConfigurePATH || !strings.Contains(after.PathExportHint, `$HOME/.local/bin`) {
		t.Fatalf("unexpected status=(%+v, %+v)", after, apiErr)
	}
}

func TestCLILinkLinuxColocatedBundledCLILinkedNeverSelfSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	studioExe := filepath.Join(localBin, "inferyard-studio")
	bundledCLI := filepath.Join(localBin, "inferyard")
	cliContent := "#!/bin/sh\necho 'inferyard v0.0.61'\n"
	makeExecFile(t, studioExe, "#!/bin/sh\nexit 0\n")
	makeExecFile(t, bundledCLI, cliContent)

	pathEnv := localBin + ":/usr/bin:/bin"
	t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
		GOOS:           "linux",
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return pathEnv },
		ProbeVersion:   func(context.Context, string) string { return "" },
	}))

	var svc *Service
	if st := svc.CLILinkStatus(); st.State != CLILinkLinked || !st.InPATH || len(st.Conflicts) != 0 {
		t.Fatalf("co-located in PATH: got %+v, want CLILinkLinked with no conflicts", st)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() must not touch co-located bundled CLI")
	}
	for _, call := range []func() (CLILinkStatus, *ApiError){svc.InstallCLILink, svc.TakeoverStandaloneCLI} {
		after, apiErr := call()
		if apiErr != nil || after.State != CLILinkLinked {
			t.Fatalf("unexpected result on co-located CLI: (%+v, %+v)", after, apiErr)
		}
		linfo, err := os.Lstat(bundledCLI)
		if err != nil || linfo.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("co-located bundled CLI must stay a regular file (never self-symlink): err=%v mode=%v", err, linfo.Mode())
		}
		raw, err := os.ReadFile(bundledCLI)
		if err != nil || string(raw) != cliContent {
			t.Fatalf("co-located bundled CLI content altered: %q (err=%v)", string(raw), err)
		}
	}

	pathEnv = "/usr/bin:/bin"
	if st := svc.CLILinkStatus(); st.State != CLILinkLinkedNotInPATH || st.InPATH || len(st.Conflicts) != 0 {
		t.Fatalf("co-located outside PATH: got %+v, want CLILinkLinkedNotInPATH", st)
	}
}

func TestCLILinkStaleStudioSymlinksAutoRepair(t *testing.T) {
	t.Run("dangling_macos_bundle", func(t *testing.T) {
		fx := setupUnixCLIFixture(t, nil, "")
		if err := os.MkdirAll(fx.localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		dangling := filepath.Join(fx.tmp, "Moved", "InferYard Studio.app", "Contents", "MacOS", "inferyard")
		if err := os.Symlink(dangling, fx.linkPath); err != nil {
			t.Fatal(err)
		}
		svc := &Service{Bus: NewEventBus()}
		if st := svc.CLILinkStatus(); st.State != CLILinkStaleLink {
			t.Fatalf("State = %q, want %q (%+v)", st.State, CLILinkStaleLink, st)
		}
		if !svc.RepairCLILinkIfNeeded() {
			t.Fatal("expected RepairCLILinkIfNeeded() to repair dangling Studio bundle symlink")
		}
		got, err := os.Readlink(fx.linkPath)
		if err != nil || !sameCanonicalPath(got, fx.bundledCLI, runtime.GOOS) {
			t.Fatalf("repaired target = %q (err=%v), want %q", got, err, fx.bundledCLI)
		}
	})

	t.Run("dangling_linux_release_archive", func(t *testing.T) {
		fx := setupUnixCLIFixture(t, nil, "")
		if err := os.MkdirAll(fx.localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		dangling := filepath.Join(fx.tmp, "inferyard-studio-v0.0.60-linux-amd64", "inferyard")
		if err := os.Symlink(dangling, fx.linkPath); err != nil {
			t.Fatal(err)
		}
		var svc *Service
		if st := svc.CLILinkStatus(); st.State != CLILinkStaleLink {
			t.Fatalf("State = %q, want %q (%+v)", st.State, CLILinkStaleLink, st)
		}
		if !svc.RepairCLILinkIfNeeded() {
			t.Fatal("expected RepairCLILinkIfNeeded() to repair dangling release-archive symlink")
		}
	})

	t.Run("live_old_studio_bundle", func(t *testing.T) {
		fx := setupUnixCLIFixture(t, nil, "0.29.0")
		if err := os.MkdirAll(fx.localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		_, oldCLI := makeStudioBundleFixture(t, filepath.Join(fx.tmp, "old"), "InferYard Studio")
		if err := os.Symlink(oldCLI, fx.linkPath); err != nil {
			t.Fatal(err)
		}
		var svc *Service
		if st := svc.CLILinkStatus(); st.State != CLILinkStaleLink {
			t.Fatalf("State = %q, want %q (%+v)", st.State, CLILinkStaleLink, st)
		}
		if !svc.RepairCLILinkIfNeeded() {
			t.Fatal("expected RepairCLILinkIfNeeded() to update old Studio symlink")
		}
		got, err := os.Readlink(fx.linkPath)
		if err != nil || !sameCanonicalPath(got, fx.bundledCLI, runtime.GOOS) {
			t.Fatalf("repaired target = %q (err=%v), want %q", got, err, fx.bundledCLI)
		}
	})
}

func TestCLILinkUnknownAndUnreadableBrokenSymlinkNeverAutoRepaired(t *testing.T) {
	t.Run("unknown_external_volume_target", func(t *testing.T) {
		fx := setupUnixCLIFixture(t, nil, "")
		if err := os.MkdirAll(fx.localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		extTarget := "/Volumes/External/tools/my-inferyard"
		if err := os.Symlink(extTarget, fx.linkPath); err != nil {
			t.Fatal(err)
		}
		var svc *Service
		st := svc.CLILinkStatus()
		if st.State != CLILinkConflict || len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "custom" || st.Conflicts[0].CanTakeover {
			t.Fatalf("unexpected status for unknown broken symlink: %+v", st)
		}
		if svc.RepairCLILinkIfNeeded() {
			t.Fatal("RepairCLILinkIfNeeded() must NOT overwrite unknown broken symlink")
		}
		if _, apiErr := svc.InstallCLILink(); apiErr == nil || apiErr.Code != "conflict" {
			t.Fatalf("InstallCLILink() err = %+v, want conflict", apiErr)
		}
		if _, apiErr := svc.TakeoverStandaloneCLI(); apiErr == nil || apiErr.Code != "conflict" {
			t.Fatalf("TakeoverStandaloneCLI() err = %+v, want conflict", apiErr)
		}
		if got, err := os.Readlink(fx.linkPath); err != nil || got != extTarget {
			t.Fatalf("symlink modified: got %q (err=%v), want %q", got, err, extTarget)
		}
	})

	t.Run("permission_denied_target_not_stale", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses chmod 0000")
		}
		fx := setupUnixCLIFixture(t, nil, "")
		if err := os.MkdirAll(fx.localBin, 0o755); err != nil {
			t.Fatal(err)
		}
		locked := filepath.Join(fx.tmp, "locked")
		target := filepath.Join(locked, "InferYard Studio.app", "Contents", "MacOS", "inferyard")
		makeExecFile(t, target, "#!/bin/sh\necho 'inferyard v0.28.0'\n")
		if err := os.Symlink(target, fx.linkPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

		var svc *Service
		st := svc.CLILinkStatus()
		if st.State != CLILinkConflict || len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "custom" || st.Conflicts[0].CanTakeover {
			t.Fatalf("permission-denied symlink should be non-takeoverable custom conflict: %+v", st)
		}
		if svc.RepairCLILinkIfNeeded() {
			t.Fatal("RepairCLILinkIfNeeded() must NOT overwrite symlink on permission error")
		}
	})
}

func TestCLILinkRepairExecutesZeroExternalBinaries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell script probe test")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	localBin := filepath.Join(home, ".local", "bin")
	customBin := filepath.Join(tmp, "custom-bin")
	marker := filepath.Join(tmp, "probe-ran.marker")
	probeCLI := filepath.Join(customBin, "inferyard")
	makeExecFile(t, probeCLI, "#!/bin/sh\necho ran > "+marker+"\necho 'inferyard v0.18.0'\n")
	studioExe, bundledCLI := makeStudioBundleFixture(t, tmp, "InferYard Studio")

	// Intentionally leave ProbeVersion nil so default subprocess probe would run if called.
	t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return home, nil },
		PathEnv:        func() string { return customBin + ":" + localBin },
	}))

	var svc *Service
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("expected RepairCLILinkIfNeeded() = false when canonical link is absent")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("RepairCLILinkIfNeeded() executed external PATH binary! marker stat err=%v", err)
	}

	// Even when repairing a real stale Studio symlink, RepairCLILinkIfNeeded must never execute PATH binaries.
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(localBin, "inferyard")
	dangling := filepath.Join(tmp, "Moved", "InferYard Studio.app", "Contents", "MacOS", "inferyard")
	if err := os.Symlink(dangling, linkPath); err != nil {
		t.Fatal(err)
	}
	if !svc.RepairCLILinkIfNeeded() {
		t.Fatal("expected RepairCLILinkIfNeeded() = true for stale Studio symlink")
	}
	if got, err := os.Readlink(linkPath); err != nil || !sameCanonicalPath(got, bundledCLI, runtime.GOOS) {
		t.Fatalf("repaired target = %q (err=%v), want %q", got, err, bundledCLI)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("RepairCLILinkIfNeeded() executed external PATH binary after repair! marker stat err=%v", err)
	}
}

func TestCLILinkStandaloneRefusesInstallAllowsExplicitTakeover(t *testing.T) {
	fx := setupUnixCLIFixture(t, nil, "0.20.0")
	makeExecFile(t, fx.linkPath, "#!/bin/sh\necho 'inferyard v0.20.0'\n")

	var svc *Service
	st := svc.CLILinkStatus()
	if st.State != CLILinkConflict || st.ActiveVersion != "0.20.0" ||
		len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "standalone" || !st.Conflicts[0].CanTakeover {
		t.Fatalf("unexpected standalone conflict status: %+v", st)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() must not overwrite standalone binary")
	}
	// Normal InstallCLILink must REFUSE to overwrite standalone binary (prevents TOCTOU overwrite).
	refused, apiErr := svc.InstallCLILink()
	if apiErr == nil || apiErr.Code != "conflict" || refused.State != CLILinkConflict {
		t.Fatalf("InstallCLILink() on standalone = (%+v, %+v), want conflict error", refused, apiErr)
	}
	if linfo, err := os.Lstat(fx.linkPath); err != nil || linfo.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("standalone binary must stay intact after refused InstallCLILink: err=%v mode=%v", err, linfo.Mode())
	}
	// Explicit TakeoverStandaloneCLI atomically replaces standalone binary with symlink to bundled CLI.
	after, apiErr := svc.TakeoverStandaloneCLI()
	if apiErr != nil || after.State != CLILinkLinked {
		t.Fatalf("TakeoverStandaloneCLI() = (%+v, %+v), want CLILinkLinked", after, apiErr)
	}
	if got, err := os.Readlink(fx.linkPath); err != nil || !sameCanonicalPath(got, fx.bundledCLI, runtime.GOOS) {
		t.Fatalf("takeover target = %q (err=%v), want %q", got, err, fx.bundledCLI)
	}
}

func TestCLILinkCustomShadowAndMultiConflictOrdering(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	customBin := filepath.Join(tmp, "usr-local-bin")
	customCLI := filepath.Join(customBin, "inferyard")
	makeExecFile(t, customCLI, "#!/bin/sh\necho 'inferyard v0.18.0'\n")

	fx := setupUnixCLIFixture(t, func(localBin string) string { return customBin + ":" + localBin }, "0.18.0")
	var svc *Service

	// Without canonical standalone: custom conflict blocks takeover; Install links canonical without deleting custom.
	st := svc.CLILinkStatus()
	if st.State != CLILinkConflict || len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "custom" || st.Conflicts[0].CanTakeover {
		t.Fatalf("unexpected custom shadow status: %+v", st)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() must not repair when canonical link absent")
	}
	after, apiErr := svc.InstallCLILink()
	if apiErr != nil || after.State != CLILinkConflict {
		t.Fatalf("InstallCLILink() under shadow = (%+v, %+v), want CLILinkConflict", after, apiErr)
	}
	if _, err := os.Stat(customCLI); err != nil {
		t.Fatalf("custom binary outside canonical path must NEVER be deleted: %v", err)
	}

	// Replace canonical link with standalone binary: Conflicts[0] must stay the higher-precedence custom binary.
	if err := os.Remove(fx.linkPath); err != nil {
		t.Fatal(err)
	}
	makeExecFile(t, fx.linkPath, "#!/bin/sh\necho 'inferyard v0.20.0'\n")
	multi := svc.CLILinkStatus()
	if multi.State != CLILinkConflict || len(multi.Conflicts) != 2 {
		t.Fatalf("expected 2 conflicts, got %+v", multi)
	}
	if multi.Conflicts[0].Path != customCLI || multi.Conflicts[0].CanTakeover {
		t.Fatalf("Conflicts[0] = %+v, want non-takeoverable customCLI %q", multi.Conflicts[0], customCLI)
	}
	if multi.Conflicts[1].Kind != "standalone" || !multi.Conflicts[1].CanTakeover {
		t.Fatalf("Conflicts[1] = %+v, want takeoverable standalone", multi.Conflicts[1])
	}
}

func TestCLILinkCustomSymlinkAtCanonicalNotAutoRepairedOrTakenOver(t *testing.T) {
	fx := setupUnixCLIFixture(t, func(localBin string) string { return localBin }, "0.19.0")
	customCLI := filepath.Join(fx.tmp, "custom", "my-inferyard")
	makeExecFile(t, customCLI, "#!/bin/sh\necho 'inferyard v0.19.0'\n")
	if err := os.MkdirAll(fx.localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(customCLI, fx.linkPath); err != nil {
		t.Fatal(err)
	}

	var svc *Service
	st := svc.CLILinkStatus()
	if st.State != CLILinkConflict || len(st.Conflicts) != 1 || st.Conflicts[0].Kind != "custom" || st.Conflicts[0].CanTakeover {
		t.Fatalf("Conflicts = %+v, want 1 non-takeoverable custom conflict", st.Conflicts)
	}
	if svc.RepairCLILinkIfNeeded() {
		t.Fatal("RepairCLILinkIfNeeded() must not overwrite live non-Studio symlink")
	}
	if _, apiErr := svc.InstallCLILink(); apiErr == nil || apiErr.Code != "conflict" {
		t.Fatalf("InstallCLILink() on custom symlink err = %+v, want conflict", apiErr)
	}
	if _, apiErr := svc.TakeoverStandaloneCLI(); apiErr == nil || apiErr.Code != "conflict" {
		t.Fatalf("TakeoverStandaloneCLI() on custom symlink err = %+v, want conflict", apiErr)
	}
	if got, err := os.Readlink(fx.linkPath); err != nil || got != customCLI {
		t.Fatalf("custom symlink altered: %q (err=%v), want %q", got, err, customCLI)
	}
}

func TestCLILinkWindowsPathMergeAndVersionParser(t *testing.T) {
	got, changed := mergeWindowsUserPath(`%USERPROFILE%\bin;C:\Tools\`, `C:\Users\me\AppData\Local\Programs\InferYard Studio\bin`)
	if !changed || got != `%USERPROFILE%\bin;C:\Tools\;C:\Users\me\AppData\Local\Programs\InferYard Studio\bin` {
		t.Fatalf("unexpected merged path: changed=%v got=%q", changed, got)
	}
	if got2, changed2 := mergeWindowsUserPath(got, `c:\users\me\appdata\local\programs\inferyard studio\bin\`); changed2 || got2 != got {
		t.Fatalf("expected idempotent merge, changed=%v got=%q", changed2, got2)
	}
	if got3, changed3 := mergeWindowsUserPath(`"C:\Program Files\InferYard Studio\bin\"`, `C:\Program Files\InferYard Studio\bin`); changed3 || got3 != `"C:\Program Files\InferYard Studio\bin\"` {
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
		script := filepath.Join(t.TempDir(), "inferyard")
		makeExecFile(t, script, "#!/bin/sh\necho 'inferyard v0.31.2 source=standalone'\n")
		if v := probeExternalCLIVersion(context.Background(), script); v != "0.31.2" {
			t.Fatalf("probeExternalCLIVersion = %q, want 0.31.2", v)
		}
	}
}
