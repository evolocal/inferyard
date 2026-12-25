package preparation

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/engine"
)

type extGGUFServeDriver struct{}

func (*extGGUFServeDriver) ID() string                 { return "ext-gguf-rt" }
func (*extGGUFServeDriver) Aliases() []string          { return nil }
func (*extGGUFServeDriver) ContextFlags() []string     { return []string{"-c"} }
func (*extGGUFServeDriver) ModelOptionFlags() []string { return []string{"-m"} }
func (*extGGUFServeDriver) Meta() engine.Metadata {
	return engine.Metadata{
		ID:            "ext-gguf-rt",
		DisplayName:   "External GGUF Runtime",
		ModelFormats:  []engine.ModelFormat{engine.ModelFormatGGUF},
		PrimaryFormat: engine.ModelFormatGGUF,
		Platforms: map[string][]string{
			runtime.GOOS: {"cpu", "metal"},
		},
	}
}
func (*extGGUFServeDriver) Capabilities() engine.Capabilities {
	return engine.Capabilities{SupportsLiveQueue: true, SupportsFormalBenchmark: true}
}
func (*extGGUFServeDriver) Protocol() engine.ProtocolSpec {
	return engine.ProtocolSpec{
		DefaultAdapterID: "local_openai_v1",
		FormalAdapterID:  "local_openai_v1",
		VersionPath:      "/props",
		Health:           engine.HealthProbeSpec{Path: "/health"},
		Queue:            engine.QueueMetricsSpec{PrometheusPath: "/metrics", MetricPrefixes: []string{"llamacpp:"}},
	}
}
func (*extGGUFServeDriver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	args := []string{"-m", req.ModelPath, "-c", "2048", "--metrics", "--alias", req.ServedModel}
	return append(args, req.NetworkArgs...), nil
}

func TestExternalGGUFEnginePrepareServePlanAndInstallation(t *testing.T) {
	t.Cleanup(func() { _ = engine.SetExternalDrivers(nil) })
	if err := engine.SetExternalDrivers([]engine.Driver{&extGGUFServeDriver{}}); err != nil {
		t.Fatalf("SetExternalDrivers: %v", err)
	}

	tmp := t.TempDir()
	exePath := filepath.Join(tmp, "ext-gguf-server")
	if runtime.GOOS == "windows" {
		exePath += ".exe"
	}
	writeBytes(t, exePath, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	modelPath := candTestGGUFWithTemplate(t, filepath.Join(tmp, "tiny.gguf"), "Inferyard Tiny Qwen3", 4096)

	instDoc := map[string]any{
		"schema_version":    int64(config.SchemaVersion),
		"definition":        config.LocalInstallationDefinition,
		"family":            "ext-gguf-rt",
		"executable":        exePath,
		"working_directory": tmp,
		"runtime_roots":     []any{tmp},
		"environment":       map[string]any{},
	}
	instPath := writeJSONFixture(t, filepath.Join(tmp, "installation.json"), instDoc)
	if _, err := os.Stat(instPath); err != nil {
		t.Fatal(err)
	}

	port := 49123
	plan := verifyServePlanSchema(t, "ext-gguf-rt", ServePrepareOptions{
		InstallationPath: instPath,
		ModelPath:        modelPath,
		ContextSize:      2048,
		Port:             &port,
		OutDir:           filepath.Join(tmp, "plan"),
	}, "ext-gguf-rt", false)
	if plan.ModelKind != "gguf" {
		t.Fatalf("ModelKind = %q, want gguf", plan.ModelKind)
	}
}
