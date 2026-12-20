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
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func hasIssueCode(issues []doctorIssue, code string) bool {
	for _, it := range issues {
		if it.Code == code {
			return true
		}
	}
	return false
}

func TestDetectInstallOwnershipMatrix(t *testing.T) {
	cases := []struct {
		name, resolved, goos, ver, src, want string
		existing                             []string
	}{
		{"macos app macos", "/Applications/InferYard Studio.app/Contents/MacOS/inferyard", "darwin", "0.0.60", "", installOwnershipStudio, nil},
		{"macos app resources", "/Users/a/Applications/InferYard Studio.app/Contents/Resources/bin/inferyard", "darwin", "0.0.60", "", installOwnershipStudio, nil},
		{"linux studio sibling", "/opt/studio/inferyard", "linux", "0.0.60", "", installOwnershipStudio, []string{"/opt/studio/inferyard-studio"}},
		{"windows studio bin parent", `C:\Users\a\AppData\Local\Programs\InferYard Studio\bin\inferyard.exe`, "windows", "0.0.60", "", installOwnershipStudio, []string{`C:\Users\a\AppData\Local\Programs\InferYard Studio\inferyard-studio.exe`}},
		{"windows standalone", `C:\Users\a\AppData\Local\inferyard\bin\inferyard.exe`, "windows", "0.0.60", "", installOwnershipStandalone, nil},
		{"dev version", "/usr/local/bin/inferyard", "darwin", "dev", "", installOwnershipDev, nil},
		{"go build cache", "/var/folders/xx/T/go-build123/b001/exe/inferyard", "darwin", "0.0.60", "", installOwnershipDev, nil},
		{"repo build dir", "/src/inferyard/studio/build/inferyard", "darwin", "0.0.60", "", installOwnershipDev, []string{"/src/inferyard/go.mod"}},
		{"standalone local bin", "/Users/a/.local/bin/inferyard", "darwin", "0.0.60", "", installOwnershipStandalone, nil},
	}
	for _, tc := range cases {
		set := map[string]bool{}
		for _, p := range tc.existing {
			set[p] = true
		}
		if got := detectInstallOwnership(tc.resolved, tc.goos, tc.ver, tc.src, func(p string) bool { return set[p] }); got != tc.want {
			t.Errorf("%s: detectInstallOwnership = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDoctorHealthyStudioConflictAndDanglingSymlink(t *testing.T) {
	tmp := t.TempDir()
	exeName := cliBinaryNameForOS(runtime.GOOS)

	// 1. Healthy standalone deduplicates PATH and skips self probe.
	bin1 := filepath.Join(tmp, "bin1")
	cli1 := filepath.Join(bin1, exeName)
	res1 := writeFakeCLI(t, cli1)
	var probeCalls atomic.Int32
	rep := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS: runtime.GOOS, PathEnv: bin1 + string(os.PathListSeparator) + bin1,
		ActiveInfo: installInfo{ExecutablePath: cli1, ResolvedPath: res1, ManagedBy: installOwnershipStandalone},
		ActiveVersion: "0.0.60", IgnoreSystemStudio: true,
		Probe: func(context.Context, string) (doctorProbeResult, error) { probeCalls.Add(1); return doctorProbeResult{}, nil },
	})
	if rep.Status != doctorStatusOK || probeCalls.Load() != 0 || len(rep.PathEntries) != 1 {
		t.Fatalf("healthy scan unexpected: status=%s probes=%d entries=%+v", rep.Status, probeCalls.Load(), rep.PathEntries)
	}

	// 2. Standalone shadowing Studio + PATH duplicate + version mismatch.
	bin2, studioDir := filepath.Join(tmp, "bin2"), filepath.Join(tmp, "studio")
	cli2, studioCLI := filepath.Join(bin2, exeName), filepath.Join(studioDir, exeName)
	res2, resStudio := writeFakeCLI(t, cli2), writeFakeCLI(t, studioCLI)
	sibling := "inferyard-studio"
	if runtime.GOOS == "windows" {
		sibling = "inferyard-studio.exe"
	}
	writeFakeCLI(t, filepath.Join(studioDir, sibling))
	conflict := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS: runtime.GOOS, PathEnv: bin1 + string(os.PathListSeparator) + bin2,
		ActiveInfo: installInfo{ExecutablePath: cli1, ResolvedPath: res1, ManagedBy: installOwnershipStandalone},
		ActiveVersion: "0.0.55", ExtraStudioPaths: []string{studioCLI}, IgnoreSystemStudio: true,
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
	if conflict.Status != doctorStatusConflict || len(conflict.Remediations) == 0 {
		t.Fatalf("expected conflict with remediations: %+v", conflict)
	}
	for _, code := range []string{"standalone_shadows_studio", "path_shadowing", "version_mismatch"} {
		if !hasIssueCode(conflict.Issues, code) {
			t.Fatalf("missing issue %q in %+v", code, conflict.Issues)
		}
	}
	var textOut bytes.Buffer
	writeDoctorTextReport(&textOut, conflict)
	if !strings.Contains(textOut.String(), "CONFLICT") || !strings.Contains(textOut.String(), "Recommended actions:") {
		t.Fatalf("unexpected text output:\n%s", textOut.String())
	}

	// 3. Unix symlink checks: healthy Studio symlink + dangling symlink conflict.
	if runtime.GOOS != "windows" {
		linkDir := filepath.Join(tmp, "links")
		_ = os.MkdirAll(linkDir, 0o755)
		studioLink := filepath.Join(linkDir, "inferyard")
		_ = os.Symlink(studioCLI, studioLink)
		sRep := runDoctorScan(context.Background(), doctorScanConfig{
			GOOS: runtime.GOOS, PathEnv: linkDir,
			ActiveInfo: installInfo{ExecutablePath: studioLink, ResolvedPath: resStudio, ManagedBy: installOwnershipStudio},
			ActiveVersion: "0.0.60", ExtraStudioPaths: []string{studioCLI}, IgnoreSystemStudio: true,
		})
		if sRep.Status != doctorStatusOK || len(sRep.StudioInstallations) != 1 {
			t.Fatalf("healthy studio symlink unexpected: %+v", sRep)
		}
		danglingDir := filepath.Join(tmp, "dangling")
		_ = os.MkdirAll(danglingDir, 0o755)
		_ = os.Symlink(filepath.Join(tmp, "missing", "inferyard"), filepath.Join(danglingDir, "inferyard"))
		dRep := runDoctorScan(context.Background(), doctorScanConfig{
			GOOS: runtime.GOOS, PathEnv: danglingDir,
			ActiveInfo: installInfo{ExecutablePath: cli1, ResolvedPath: res1, ManagedBy: installOwnershipStandalone},
			ActiveVersion: "0.0.60", IgnoreSystemStudio: true,
		})
		if dRep.Status != doctorStatusConflict || !hasIssueCode(dRep.Issues, "dangling_symlink") {
			t.Fatalf("expected dangling_symlink conflict: %+v", dRep)
		}
	}
}

func TestDoctorAndVersionCLISubprocess(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := buildW4cCLI(t)
	tmp := t.TempDir()
	rawBin, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	bin1, bin2 := filepath.Join(tmp, "b1"), filepath.Join(tmp, "b2")
	_ = os.MkdirAll(bin1, 0o755)
	_ = os.MkdirAll(bin2, 0o755)
	cli1 := filepath.Join(bin1, cliBinaryNameForOS(runtime.GOOS))
	_ = os.WriteFile(cli1, rawBin, 0o755)

	if code, out, _ := runCLICmd(t, cli1, nil, "--version"); code != 0 || !strings.Contains(out, "source=standalone") {
		t.Fatalf("--version unexpected: code=%d out=%q", code, out)
	}
	baseEnv := []string{"INFERYARD_IGNORE_SYSTEM_STUDIO=1", "INFERYARD_STUDIO_CLI="}
	if code, out, _ := runCLICmd(t, cli1, append(baseEnv, "PATH="+bin1), "doctor", "--json"); code != exitOK || !strings.Contains(out, `"status":"ok"`) {
		t.Fatalf("healthy doctor failed: code=%d out=%s", code, out)
	}
	_ = os.WriteFile(filepath.Join(bin2, cliBinaryNameForOS(runtime.GOOS)), rawBin, 0o755)
	code, out, _ := runCLICmd(t, cli1, append(baseEnv, "PATH="+bin1+string(os.PathListSeparator)+bin2), "doctor", "--json")
	var rep doctorReport
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &rep); err != nil || code != exitIncomplete || !hasIssueCode(rep.Issues, "path_shadowing") {
		t.Fatalf("conflict doctor failed: code=%d err=%v rep=%+v", code, err, rep)
	}
}
