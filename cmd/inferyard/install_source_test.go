package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDetectInstallOwnershipMatrix(t *testing.T) {
	makeExists := func(paths ...string) func(string) bool {
		set := make(map[string]bool, len(paths))
		for _, p := range paths {
			set[p] = true
		}
		return func(p string) bool { return set[p] }
	}

	cases := []struct {
		name        string
		resolved    string
		goos        string
		ver         string
		buildSource string
		existing    []string
		want        string
	}{
		{
			name:     "macos app contents macos",
			resolved: "/Applications/InferYard Studio.app/Contents/MacOS/inferyard",
			goos:     "darwin",
			ver:      "0.0.60",
			want:     installOwnershipStudio,
		},
		{
			name:     "macos app contents resources bin",
			resolved: "/Users/alice/Applications/InferYard Studio.app/Contents/Resources/bin/inferyard",
			goos:     "darwin",
			ver:      "0.0.60",
			want:     installOwnershipStudio,
		},
		{
			name:     "macos sibling inferyard-studio",
			resolved: "/opt/studio/inferyard",
			goos:     "darwin",
			ver:      "0.0.60",
			existing: []string{"/opt/studio/inferyard-studio"},
			want:     installOwnershipStudio,
		},
		{
			name:     "linux sibling inferyard-studio",
			resolved: "/opt/inferyard-studio/inferyard",
			goos:     "linux",
			ver:      "0.0.60",
			existing: []string{"/opt/inferyard-studio/inferyard-studio"},
			want:     installOwnershipStudio,
		},
		{
			name:     "linux standalone without sibling",
			resolved: "/home/alice/.local/bin/inferyard",
			goos:     "linux",
			ver:      "0.0.60",
			want:     installOwnershipStandalone,
		},
		{
			name:     "windows bin parent with studio exe",
			resolved: `C:\Users\alice\AppData\Local\Programs\InferYard Studio\bin\inferyard.exe`,
			goos:     "windows",
			ver:      "0.0.60",
			existing: []string{`C:\Users\alice\AppData\Local\Programs\InferYard Studio\inferyard-studio.exe`},
			want:     installOwnershipStudio,
		},
		{
			name:     "windows same dir studio exe",
			resolved: `C:\Program Files\InferYard Studio\inferyard.exe`,
			goos:     "windows",
			ver:      "0.0.60",
			existing: []string{`C:\Program Files\InferYard Studio\inferyard-studio.exe`},
			want:     installOwnershipStudio,
		},
		{
			name:     "windows standalone without studio exe",
			resolved: `C:\Users\alice\AppData\Local\inferyard\bin\inferyard.exe`,
			goos:     "windows",
			ver:      "0.0.60",
			want:     installOwnershipStandalone,
		},
		{
			name:     "dev version string",
			resolved: "/usr/local/bin/inferyard",
			goos:     "darwin",
			ver:      "dev",
			want:     installOwnershipDev,
		},
		{
			name:        "dev build source override",
			resolved:    "/usr/local/bin/inferyard",
			goos:        "linux",
			ver:         "0.0.60",
			buildSource: "dev",
			want:        installOwnershipDev,
		},
		{
			name:     "go build cache path",
			resolved: "/var/folders/xx/T/go-build123456789/b001/exe/inferyard",
			goos:     "darwin",
			ver:      "0.0.60",
			want:     installOwnershipDev,
		},
		{
			name:     "studio dev app bundle",
			resolved: "/tmp/dev/bin/InferYard Studio Dev.app/Contents/MacOS/inferyard",
			goos:     "darwin",
			ver:      "0.0.60",
			existing: []string{"/tmp/dev/bin/InferYard Studio Dev.app/Contents/MacOS/inferyard-studio"},
			want:     installOwnershipDev,
		},
		{
			name:     "repo build directory",
			resolved: "/src/inferyard/build/inferyard",
			goos:     "linux",
			ver:      "0.0.60",
			existing: []string{"/src/inferyard/go.mod"},
			want:     installOwnershipDev,
		},
		{
			name:     "studio build directory inside repo",
			resolved: "/src/inferyard/studio/build/inferyard",
			goos:     "darwin",
			ver:      "0.0.60",
			existing: []string{"/src/inferyard/go.mod"},
			want:     installOwnershipDev,
		},
		{
			name:     "standalone in home local bin",
			resolved: "/Users/alice/.local/bin/inferyard",
			goos:     "darwin",
			ver:      "0.0.60",
			want:     installOwnershipStandalone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := detectInstallOwnership(tc.resolved, tc.goos, tc.ver, tc.buildSource, makeExists(tc.existing...))
			if got != tc.want {
				t.Fatalf("detectInstallOwnership(%q, %q) = %q, want %q", tc.resolved, tc.goos, got, tc.want)
			}
		})
	}
}

func TestOSPathHelpersRespectTargetGOOS(t *testing.T) {
	if got := osDirName("/opt/studio/inferyard", "darwin"); got != "/opt/studio" {
		t.Fatalf("osDirName(darwin) = %q, want /opt/studio", got)
	}
	if got := osBaseName("/opt/studio/inferyard", "linux"); got != "inferyard" {
		t.Fatalf("osBaseName(linux) = %q, want inferyard", got)
	}
	if got := joinOSPath("/opt/studio", "inferyard-studio", "darwin"); got != "/opt/studio/inferyard-studio" {
		t.Fatalf("joinOSPath(darwin) = %q, want /opt/studio/inferyard-studio", got)
	}
	if got := joinOSPath("/src/inferyard", "go.mod", "linux"); got != "/src/inferyard/go.mod" {
		t.Fatalf("joinOSPath(linux) = %q, want /src/inferyard/go.mod", got)
	}
	if got := osDirName(`C:\Program Files\InferYard Studio\bin\inferyard.exe`, "windows"); got != `C:\Program Files\InferYard Studio\bin` {
		t.Fatalf("osDirName(windows) = %q", got)
	}
	if got := osBaseName(`C:\Program Files\InferYard Studio\bin`, "windows"); got != "bin" {
		t.Fatalf("osBaseName(windows) = %q, want bin", got)
	}
	if got := joinOSPath(`C:\Program Files\InferYard Studio`, "inferyard-studio.exe", "windows"); got != `C:\Program Files\InferYard Studio\inferyard-studio.exe` {
		t.Fatalf("joinOSPath(windows) = %q", got)
	}
}

func TestVersionAndVersionsExposeInstallSourceAndPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := buildW4cCLI(t)
	tmp := t.TempDir()

	// Standalone binary directly invoked.
	code, stdout, stderr := runCLICmd(t, bin, nil, "--version")
	if code != 0 {
		t.Fatalf("--version failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stdout, "source=standalone") {
		t.Fatalf("expected source=standalone in %q", stdout)
	}

	code, stdout, stderr = runCLICmd(t, bin, nil, "--versions")
	if code != 0 {
		t.Fatalf("--versions failed: code=%d stderr=%s", code, stderr)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &payload); err != nil {
		t.Fatalf("decode --versions JSON: %v\nstdout=%s", err, stdout)
	}
	for _, key := range []string{
		"tool_version", "source", "schema_version", "supported_schema_versions",
		"runtime", "go_version", "os", "arch",
		"executable_path", "resolved_path", "managed_by",
	} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("missing key %q in --versions output: %+v", key, payload)
		}
	}
	if payload["managed_by"] != installOwnershipStandalone || payload["source"] != installOwnershipStandalone {
		t.Fatalf("expected standalone ownership, got %+v", payload)
	}

	// Place binary alongside sibling inferyard-studio (and symlink to it on Unix) to verify Studio detection.
	studioDir := filepath.Join(tmp, "studio-bundle")
	if err := os.MkdirAll(studioDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rawBin, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	studioCLI := filepath.Join(studioDir, cliBinaryNameForOS(runtime.GOOS))
	if err := os.WriteFile(studioCLI, rawBin, 0o755); err != nil {
		t.Fatal(err)
	}
	studioSibling := "inferyard-studio"
	if runtime.GOOS == "windows" {
		studioSibling = "inferyard-studio.exe"
	}
	if err := os.WriteFile(filepath.Join(studioDir, studioSibling), []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	invokePath := studioCLI
	if runtime.GOOS != "windows" {
		linkDir := filepath.Join(tmp, "bin")
		if err := os.MkdirAll(linkDir, 0o755); err != nil {
			t.Fatal(err)
		}
		invokePath = filepath.Join(linkDir, "inferyard")
		if err := os.Symlink(studioCLI, invokePath); err != nil {
			t.Fatal(err)
		}
	}

	code, stdout, stderr = runCLICmd(t, invokePath, nil, "--version")
	if code != 0 {
		t.Fatalf("studio --version failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stdout, "source=studio") {
		t.Fatalf("expected source=studio in %q", stdout)
	}

	code, stdout, stderr = runCLICmd(t, invokePath, nil, "--versions")
	if code != 0 {
		t.Fatalf("studio --versions failed: code=%d stderr=%s", code, stderr)
	}
	var studioPayload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &studioPayload); err != nil {
		t.Fatalf("decode studio --versions JSON: %v\nstdout=%s", err, stdout)
	}
	if studioPayload["managed_by"] != installOwnershipStudio || studioPayload["source"] != installOwnershipStudio {
		t.Fatalf("expected studio ownership, got %+v", studioPayload)
	}
	wantResolved, _ := filepath.EvalSymlinks(studioCLI)
	if gotResolved, _ := studioPayload["resolved_path"].(string); filepath.Clean(gotResolved) != filepath.Clean(wantResolved) {
		t.Fatalf("resolved_path = %q, want %q", gotResolved, wantResolved)
	}
}
