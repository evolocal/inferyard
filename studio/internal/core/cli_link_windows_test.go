//go:build windows

package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCLILinkWindowsTakeoverPreservesStandaloneOnPathWriteFailure(t *testing.T) {
	tmp := t.TempDir()
	studioDir := filepath.Join(tmp, "InferYard Studio")
	studioExe := filepath.Join(studioDir, "inferyard-studio.exe")
	bundledCLI := filepath.Join(studioDir, "bin", "inferyard.exe")
	localAppData := filepath.Join(tmp, "LocalAppData")
	standaloneCLI := filepath.Join(localAppData, "inferyard", "bin", "inferyard.exe")
	wantContent := []byte("standalone-cli-payload")

	for _, p := range []string{studioExe, bundledCLI} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte("studio"), 0o755); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(standaloneCLI), 0o755); err != nil {
		t.Fatalf("mkdir standalone: %v", err)
	}
	if err := os.WriteFile(standaloneCLI, wantContent, 0o755); err != nil {
		t.Fatalf("write standalone: %v", err)
	}

	t.Cleanup(SetTestCLILinkEnv(&CLILinkEnv{
		GOOS:           "windows",
		ExecutablePath: func() (string, error) { return studioExe, nil },
		HomeDir:        func() (string, error) { return tmp, nil },
		LocalAppData:   func() string { return localAppData },
		PathEnv:        func() string { return filepath.Dir(standaloneCLI) },
		ReadUserPath:   func() (string, bool, error) { return filepath.Dir(standaloneCLI), true, nil },
		WriteUserPath:  func(string) error { return os.ErrPermission },
		ProbeVersion:   func(context.Context, string) string { return "0.0.59" },
	}))

	st, apiErr := takeoverPlatformCLILink(currentCLILinkEnv())
	if apiErr == nil {
		t.Fatalf("expected error when WriteUserPath fails, got nil (state=%s)", st.State)
	}
	if st.State != CLILinkConflict {
		t.Fatalf("expected conflict state preserved after PATH write failure, got %s", st.State)
	}
	gotContent, err := os.ReadFile(standaloneCLI)
	if err != nil {
		t.Fatalf("standalone CLI was deleted on PATH write failure: %v", err)
	}
	if string(gotContent) != string(wantContent) {
		t.Fatalf("standalone CLI content altered: got %q want %q", gotContent, wantContent)
	}
}
