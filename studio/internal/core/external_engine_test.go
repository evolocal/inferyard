package core

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"inferyard/internal/engine"
	"inferyard/internal/extensions"
)

func TestStudioInitAndRegisterExternalEngine(t *testing.T) {
	t.Cleanup(func() { extensions.ApplyToCore(nil) })

	extDir := t.TempDir()
	specJSON := `{
		"schema_version": 1,
		"id": "ext-studio-rt",
		"display_name": "External Studio RT",
		"primary_format": "gguf",
		"model_formats": ["gguf"],
		"platforms": {
			"darwin": ["metal", "cpu"],
			"linux": ["cpu", "cuda"],
			"windows": ["cpu", "cuda"]
		},
		"protocol": {
			"default_adapter_id": "local_openai_v1",
			"version_path": "/props",
			"health": {"path": "/health"},
			"queue": {"prometheus_path": "/metrics", "metric_prefixes": ["llamacpp:"]}
		},
		"launch_args": ["-m", "{model_path}", "-c", "{context_size}", "--host", "{host}", "--port", "{port}"]
	}`
	mustWriteFile(t, filepath.Join(extDir, "engines", "ext-studio-rt.json"), []byte(specJSON), 0o644)
	t.Setenv(extensions.EnvExtDir, extDir)

	ws := t.TempDir()
	svc := newTestService(t, ws)
	if !engine.Has("ext-studio-rt") {
		t.Fatal("Service.New did not load external engine ext-studio-rt")
	}

	engDir := filepath.Join(t.TempDir(), "ext-bin")
	exePath := filepath.Join(engDir, "ext-server")
	if runtime.GOOS == "windows" {
		exePath += ".exe"
	}
	mustWriteFile(t, exePath, []byte("#!/bin/sh\nexit 0\n"), 0o755)

	resp, apiErr := svc.InitAndRegisterLocalEngine(t.Context(), InitLocalEngineRequest{
		Family:           "ext-studio-rt",
		Executable:       exePath,
		WorkingDirectory: engDir,
		RuntimeRoots:     []string{engDir},
	})
	if apiErr != nil {
		t.Fatalf("InitAndRegisterLocalEngine(ext-studio-rt) failed: %+v", apiErr)
	}
	if len(resp.Settings.EngineInstallations) == 0 {
		t.Fatalf("expected registered installation in settings, got %+v", resp.Settings)
	}
	instPath := resp.Settings.EngineInstallations[0]
	if _, err := os.Stat(instPath); err != nil {
		t.Fatalf("registered installation missing on disk: %v", err)
	}

	// Verify registry listing and self-contained check recognize the external family dynamically.
	entries := installationEntries([]string{instPath})
	if len(entries) != 1 || entries[0].family != "ext-studio-rt" {
		t.Fatalf("installationEntries = %+v, want family=ext-studio-rt", entries)
	}
	selfDir := filepath.Join(ws, "self-contained")
	selfExe := filepath.Join(selfDir, "ext-server")
	if runtime.GOOS == "windows" {
		selfExe += ".exe"
	}
	mustWriteFile(t, selfExe, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	selfInst := filepath.Join(selfDir, "installation.json")
	mustWriteFile(t, selfInst, []byte(fmt.Sprintf(`{"family":"ext-studio-rt","executable":%q}`, filepath.Base(selfExe))), 0o644)
	if !isSelfContainedEngineInstallation(selfDir, selfInst) {
		t.Fatal("isSelfContainedEngineInstallation rejected dynamically registered external family")
	}
	if !slices.Contains(engine.ExternalIDs(), "ext-studio-rt") {
		t.Fatalf("expected ext-studio-rt in engine.ExternalIDs(), got %v", engine.ExternalIDs())
	}
}
