package engine

import (
	"slices"
	"testing"
)

func TestLlamaCppBuildLaunchArgsIncludesMMProj(t *testing.T) {
	drv, ok := Lookup("llama-cpp")
	if !ok {
		t.Fatal("llama-cpp driver not found")
	}
	builder, ok := As[LaunchArgBuilder](drv)
	if !ok {
		t.Fatal("llama-cpp driver missing LaunchArgBuilder")
	}
	args, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/vlm.gguf",
		ServedModel: "vlm",
		ContextSize: 8192,
		Backend:     "metal",
		System:      "Darwin",
		PLEPaths:    []string{"/models/ple.gguf"},
		MMProjPaths: []string{"/models/mmproj.gguf"},
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8080"},
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs: %v", err)
	}
	pleIdx := slices.Index(args, "--ple")
	mmIdx := slices.Index(args, "--mmproj")
	if pleIdx < 0 || pleIdx+1 >= len(args) || args[pleIdx+1] != "/models/ple.gguf" {
		t.Fatalf("expected --ple in %v", args)
	}
	if mmIdx < 0 || mmIdx+1 >= len(args) || args[mmIdx+1] != "/models/mmproj.gguf" {
		t.Fatalf("expected --mmproj in %v", args)
	}
}
