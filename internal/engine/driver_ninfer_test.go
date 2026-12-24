package engine

import (
	"slices"
	"testing"
)

func TestNInferFormalCapabilitiesProtocolAndLaunchArgs(t *testing.T) {
	drv, ok := Lookup("ninfer")
	if !ok {
		t.Fatal("ninfer driver missing")
	}
	caps := drv.Capabilities()
	if !caps.SupportsFormalBenchmark || !caps.SupportsLiveQueue {
		t.Fatalf("ninfer capabilities must enable formal benchmark and live queue: %+v", caps)
	}
	proto := drv.Protocol()
	if proto.VersionPath != "/health" || proto.FormalAdapterID != "local_openai_v1" ||
		proto.Queue.PrometheusPath != "/metrics" || !slices.Equal(proto.Queue.MetricPrefixes, []string{"llamacpp:"}) {
		t.Fatalf("unexpected ninfer protocol: %+v", proto)
	}
	builder, ok := drv.(LaunchArgBuilder)
	if !ok {
		t.Fatal("ninfer driver does not implement LaunchArgBuilder")
	}
	formalReq := LaunchArgRequest{
		ModelPath: `C:\models\qwen3.ninfer`, ContextSize: 2048, ServedModel: "smollm2-gate",
		Standalone: false, HasMTP: true, NetworkArgs: []string{"--host", "127.0.0.1", "--port", "48999"},
	}
	args, err := builder.BuildLaunchArgs(formalReq)
	if err != nil {
		t.Fatalf("BuildLaunchArgs(formal): %v", err)
	}
	want := []string{
		`C:\models\qwen3.ninfer`, "--max-context", "2048", "--model-id", "smollm2-gate", "--kv-dtype", "int8",
		"--host-cache-mib", "1024", "--spec", "mtp", "--draft-tokens", "4", "--adaptive-mtp", "--host", "127.0.0.1", "--port", "48999",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("formal args = %#v, want %#v", args, want)
	}
	standalone, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath: `/models/qwen.ninfer`, ContextSize: 4096, ServedModel: "qwen", Standalone: true,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "18080"},
	})
	if err != nil || slices.Contains(standalone, "--spec") || slices.Contains(standalone, "--host-cache-mib") {
		t.Fatalf("standalone without MTP = (%#v, %v)", standalone, err)
	}
	largeContext, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath: `/models/qwen.ninfer`, ContextSize: 8192, ServedModel: "qwen", Standalone: false,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "18080"},
	})
	if err != nil || slices.Contains(largeContext, "--host-cache-mib") {
		t.Fatalf("large-context formal args = (%#v, %v)", largeContext, err)
	}
}
