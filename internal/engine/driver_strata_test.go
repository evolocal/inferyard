package engine

import "testing"

func TestStrataAndPolystrataAutoTuneSpec(t *testing.T) {
	strataSpec, ok := AutoTuneSpecOf("strata")
	wantStrata := AutoTuneSpec{
		Supported:               true,
		SourceID:                "strata_auto",
		UsesOverlayConfig:       true,
		SupportsAllowSmallDiffs: true,
		SupportsAllowLossy:      false,
		DefaultPresetName:       "strata-tuned",
	}
	if !ok || strataSpec != wantStrata {
		t.Fatalf("AutoTuneSpecOf(strata) = (%+v, %v), want (%+v, true)", strataSpec, ok, wantStrata)
	}

	polySpec, ok := AutoTuneSpecOf("polystrata")
	if !ok || polySpec != (AutoTuneSpec{}) {
		t.Fatalf("AutoTuneSpecOf(polystrata) = (%+v, %v), want zero AutoTuneSpec", polySpec, ok)
	}
	if polyAlias, aliasOK := AutoTuneSpecOf("polystrata-server"); !aliasOK || polyAlias.Supported {
		t.Fatalf("AutoTuneSpecOf(polystrata-server) = (%+v, %v), want unsupported", polyAlias, aliasOK)
	}

	if llamaSpec, llamaOK := AutoTuneSpecOf("llama-cpp"); llamaOK || llamaSpec.Supported {
		t.Fatalf("AutoTuneSpecOf(llama-cpp) = (%+v, %v), want (zero, false)", llamaSpec, llamaOK)
	}
	if unkSpec, unkOK := AutoTuneSpecOf("nonexistent-engine"); unkOK || unkSpec.Supported {
		t.Fatalf("AutoTuneSpecOf(nonexistent) = (%+v, %v), want (zero, false)", unkSpec, unkOK)
	}

	for _, drv := range All() {
		spec, _ := AutoTuneSpecOf(drv.ID())
		if spec.Supported != drv.Capabilities().SupportsNativeAutoTune {
			t.Errorf("driver %q AutoTuneSpec.Supported (%v) != Capabilities.SupportsNativeAutoTune (%v)",
				drv.ID(), spec.Supported, drv.Capabilities().SupportsNativeAutoTune)
		}
	}
}
