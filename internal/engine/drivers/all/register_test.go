package all

import (
	"slices"
	"testing"

	"inferyard/internal/engine"
)

func TestAllDriversRegisteredAndIsolated(t *testing.T) {
	reg := engine.NewRegistry()
	if err := RegisterAll(reg); err != nil {
		t.Fatalf("RegisterAll failed: %v", err)
	}

	wantIDs := []string{"llama-cpp", "mlx-lm", "ninfer", "omlx", "polystrata", "strata", "vllm"}
	if got := reg.IDs(); !slices.Equal(got, wantIDs) {
		t.Fatalf("registered IDs mismatch: got %v, want %v", got, wantIDs)
	}

	strataDrv, ok := reg.Get("strata")
	if !ok {
		t.Fatalf("missing strata driver")
	}
	polyDrv, ok := reg.Get("polystrata")
	if !ok {
		t.Fatalf("missing polystrata driver")
	}

	if strataDrv.Meta().EnvRootVar == polyDrv.Meta().EnvRootVar {
		t.Fatalf("strata and polystrata must not share root env var (%q)", strataDrv.Meta().EnvRootVar)
	}
	if strataDrv.Meta().DisplayName == polyDrv.Meta().DisplayName {
		t.Fatalf("strata and polystrata must have distinct display names")
	}
	if _, ok := engine.As[engine.GracefulUnloader](strataDrv); !ok {
		t.Fatalf("strata driver must implement GracefulUnloader")
	}
	if _, ok := engine.As[engine.GracefulUnloader](polyDrv); !ok {
		t.Fatalf("polystrata driver must implement GracefulUnloader")
	}
	if got, ok := reg.Lookup("polystrata-server"); !ok || got.ID() != "polystrata" {
		t.Fatalf("polystrata-server alias must resolve to polystrata, got ok=%v drv=%v", ok, got)
	}
}
