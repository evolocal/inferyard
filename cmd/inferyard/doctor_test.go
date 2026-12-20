package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func writeFakeCLI(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(resolved)
}

func hasIssueCode(issues []doctorIssue, code string) bool {
	for _, it := range issues {
		if it.Code == code {
			return true
		}
	}
	return false
}

func TestDoctorHealthyStandaloneSkipsSelfProbe(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	binPath := filepath.Join(binDir, cliBinaryNameForOS(runtime.GOOS))
	resolved := writeFakeCLI(t, binPath)

	var probeCalls atomic.Int32
	report := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS:               runtime.GOOS,
		PathEnv:            binDir + string(os.PathListSeparator) + binDir,
		ActiveInfo:         installInfo{ExecutablePath: binPath, ResolvedPath: resolved, ManagedBy: installOwnershipStandalone},
		ActiveVersion:      "0.0.60",
		IgnoreSystemStudio: true,
		Probe: func(_ context.Context, _ string) (doctorProbeResult, error) {
			probeCalls.Add(1)
			return doctorProbeResult{Version: "9.9.9", ManagedBy: installOwnershipStandalone}, nil
		},
	})

	if report.Status != doctorStatusOK {
		t.Fatalf("expected ok status, got %+v", report)
	}
	if probeCalls.Load() != 0 {
		t.Fatalf("expected self probe to be skipped, got %d calls", probeCalls.Load())
	}
	if len(report.PathEntries) != 1 || !report.PathEntries[0].ActiveOnPath {
		t.Fatalf("expected deduplicated single active PATH entry, got %+v", report.PathEntries)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("expected zero issues, got %+v", report.Issues)
	}
}

func TestDoctorHealthyStudioSymlinkNoConflict(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test runs on Unix")
	}
	tmp := t.TempDir()
	studioDir := filepath.Join(tmp, "InferYard Studio.app", "Contents", "MacOS")
	studioCLI := filepath.Join(studioDir, "inferyard")
	resolvedStudio := writeFakeCLI(t, studioCLI)
	writeFakeCLI(t, filepath.Join(studioDir, "inferyard-studio"))

	localBin := filepath.Join(tmp, "local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(localBin, "inferyard")
	if err := os.Symlink(studioCLI, linkPath); err != nil {
		t.Fatal(err)
	}

	var probeCalls atomic.Int32
	report := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS:               runtime.GOOS,
		PathEnv:            localBin,
		ActiveInfo:         installInfo{ExecutablePath: linkPath, ResolvedPath: resolvedStudio, ManagedBy: installOwnershipStudio},
		ActiveVersion:      "0.0.60",
		ExtraStudioPaths:   []string{studioCLI},
		IgnoreSystemStudio: true,
		Probe: func(_ context.Context, _ string) (doctorProbeResult, error) {
			probeCalls.Add(1)
			return doctorProbeResult{}, nil
		},
	})

	if report.Status != doctorStatusOK {
		t.Fatalf("expected ok status for Studio symlink, got %+v", report)
	}
	if probeCalls.Load() != 0 {
		t.Fatalf("expected zero re-exec probes for self Studio symlink, got %d", probeCalls.Load())
	}
	if len(report.PathEntries) != 1 || report.PathEntries[0].SymlinkTarget != studioCLI {
		t.Fatalf("expected symlink target %q, got %+v", studioCLI, report.PathEntries)
	}
	if len(report.StudioInstallations) != 1 {
		t.Fatalf("expected 1 studio installation, got %+v", report.StudioInstallations)
	}
}

func TestDoctorDetectsStandaloneShadowingStudioAndPathDuplicates(t *testing.T) {
	tmp := t.TempDir()
	bin1 := filepath.Join(tmp, "bin1")
	bin2 := filepath.Join(tmp, "bin2")
	studioDir := filepath.Join(tmp, "studio")

	exeName := cliBinaryNameForOS(runtime.GOOS)
	cli1 := filepath.Join(bin1, exeName)
	cli2 := filepath.Join(bin2, exeName)
	studioCLI := filepath.Join(studioDir, exeName)
	res1 := writeFakeCLI(t, cli1)
	res2 := writeFakeCLI(t, cli2)
	resStudio := writeFakeCLI(t, studioCLI)
	sibling := "inferyard-studio"
	if runtime.GOOS == "windows" {
		sibling = "inferyard-studio.exe"
	}
	writeFakeCLI(t, filepath.Join(studioDir, sibling))

	report := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS:               runtime.GOOS,
		PathEnv:            bin1 + string(os.PathListSeparator) + bin2,
		ActiveInfo:         installInfo{ExecutablePath: cli1, ResolvedPath: res1, ManagedBy: installOwnershipStandalone},
		ActiveVersion:      "0.0.55",
		ExtraStudioPaths:   []string{studioCLI},
		IgnoreSystemStudio: true,
		Probe: func(_ context.Context, target string) (doctorProbeResult, error) {
			switch canonicalCompareKey(target, runtime.GOOS) {
			case canonicalCompareKey(res2, runtime.GOOS):
				return doctorProbeResult{Version: "0.0.58", ManagedBy: installOwnershipStandalone}, nil
			case canonicalCompareKey(resStudio, runtime.GOOS):
				return doctorProbeResult{Version: "0.0.60", ManagedBy: installOwnershipStudio}, nil
			default:
				return doctorProbeResult{Version: "0.0.55", ManagedBy: installOwnershipStandalone}, nil
			}
		},
	})

	if report.Status != doctorStatusConflict {
		t.Fatalf("expected conflict status, got %+v", report)
	}
	for _, code := range []string{"standalone_shadows_studio", "path_shadowing", "version_mismatch"} {
		if !hasIssueCode(report.Issues, code) {
			t.Fatalf("missing expected issue %q in %+v", code, report.Issues)
		}
	}
	if len(report.PathEntries) != 2 || !report.PathEntries[0].ActiveOnPath || !report.PathEntries[1].Shadowed {
		t.Fatalf("unexpected PATH ordering/shadowing: %+v", report.PathEntries)
	}
	if len(report.Remediations) == 0 {
		t.Fatalf("expected actionable remediations, got none")
	}
	var textOut bytes.Buffer
	writeDoctorTextReport(&textOut, report)
	if !strings.Contains(textOut.String(), "CONFLICT") || !strings.Contains(textOut.String(), "Recommended actions:") {
		t.Fatalf("unexpected text output:\n%s", textOut.String())
	}
}

func TestDoctorDetectsDanglingSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("dangling symlink test runs on Unix")
	}
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(binDir, "inferyard")
	missingTarget := filepath.Join(tmp, "Removed.app", "Contents", "MacOS", "inferyard")
	if err := os.Symlink(missingTarget, dangling); err != nil {
		t.Fatal(err)
	}

	activeBin := filepath.Join(tmp, "other", "inferyard")
	resolvedActive := writeFakeCLI(t, activeBin)

	report := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS:               runtime.GOOS,
		PathEnv:            binDir,
		ActiveInfo:         installInfo{ExecutablePath: activeBin, ResolvedPath: resolvedActive, ManagedBy: installOwnershipStandalone},
		ActiveVersion:      "0.0.60",
		IgnoreSystemStudio: true,
	})

	if report.Status != doctorStatusConflict {
		t.Fatalf("expected conflict for dangling symlink, got %+v", report)
	}
	if !hasIssueCode(report.Issues, "dangling_symlink") {
		t.Fatalf("expected dangling_symlink issue, got %+v", report.Issues)
	}
}

func TestDoctorCLISubprocessJSONAndExitCodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := buildW4cCLI(t)
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin1")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rawBin, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	cli1 := filepath.Join(binDir, cliBinaryNameForOS(runtime.GOOS))
	if err := os.WriteFile(cli1, rawBin, 0o755); err != nil {
		t.Fatal(err)
	}

	// Healthy single-binary run returns exit 0.
	envHealthy := []string{
		"PATH=" + binDir,
		"INFERYARD_IGNORE_SYSTEM_STUDIO=1",
		"INFERYARD_STUDIO_CLI=",
	}
	code, stdout, stderr := runCLICmd(t, cli1, envHealthy, "doctor", "--json")
	if code != exitOK {
		t.Fatalf("healthy doctor expected exit %d, got %d (stderr=%s stdout=%s)", exitOK, code, stderr, stdout)
	}
	var healthyReport doctorReport
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &healthyReport); err != nil {
		t.Fatalf("decode doctor JSON: %v\nstdout=%s", err, stdout)
	}
	if healthyReport.Status != doctorStatusOK {
		t.Fatalf("expected ok status, got %+v", healthyReport)
	}

	// Add second copy on PATH -> conflict returns exit 3.
	binDir2 := filepath.Join(tmp, "bin2")
	if err := os.MkdirAll(binDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	cli2 := filepath.Join(binDir2, cliBinaryNameForOS(runtime.GOOS))
	if err := os.WriteFile(cli2, rawBin, 0o755); err != nil {
		t.Fatal(err)
	}
	envConflict := []string{
		"PATH=" + binDir + string(os.PathListSeparator) + binDir2,
		"INFERYARD_IGNORE_SYSTEM_STUDIO=1",
		"INFERYARD_STUDIO_CLI=",
	}
	code, stdout, stderr = runCLICmd(t, cli1, envConflict, "doctor", "--json")
	if code != exitIncomplete {
		t.Fatalf("conflict doctor expected exit %d, got %d (stderr=%s stdout=%s)", exitIncomplete, code, stderr, stdout)
	}
	var conflictReport doctorReport
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &conflictReport); err != nil {
		t.Fatalf("decode conflict doctor JSON: %v\nstdout=%s", err, stdout)
	}
	if conflictReport.Status != doctorStatusConflict || !hasIssueCode(conflictReport.Issues, "path_shadowing") {
		t.Fatalf("expected path_shadowing conflict, got %+v", conflictReport)
	}
}
