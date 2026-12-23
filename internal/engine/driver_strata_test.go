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

	if omlxSpec, omlxOK := AutoTuneSpecOf("omlx"); omlxOK || omlxSpec.Supported {
		t.Fatalf("AutoTuneSpecOf(omlx) = (%+v, %v), want (zero, false)", omlxSpec, omlxOK)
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

func TestAllDriversAutoTuneSpec(t *testing.T) {
	wantByEngine := map[string]struct {
		spec AutoTuneSpec
		ok   bool
	}{
		"strata": {
			spec: AutoTuneSpec{
				Supported:               true,
				SourceID:                "strata_auto",
				UsesOverlayConfig:       true,
				SupportsAllowSmallDiffs: true,
				SupportsAllowLossy:      false,
				DefaultPresetName:       "strata-tuned",
			},
			ok: true,
		},
		"splash": {
			spec: AutoTuneSpec{
				Supported:               true,
				SourceID:                "splash_auto",
				UsesOverlayConfig:       false,
				SupportsAllowSmallDiffs: true,
				SupportsAllowLossy:      true,
				DefaultPresetName:       "splash-tuned",
			},
			ok: true,
		},
		"llama-cpp": {
			spec: AutoTuneSpec{
				Supported:               true,
				SourceID:                "llama_cpp_auto",
				UsesOverlayConfig:       false,
				SupportsAllowSmallDiffs: false,
				SupportsAllowLossy:      true,
				DefaultPresetName:       "llama-cpp-tuned",
			},
			ok: true,
		},
		"mlx-lm": {
			spec: AutoTuneSpec{
				Supported:               true,
				SourceID:                "mlx_lm_auto",
				UsesOverlayConfig:       false,
				SupportsAllowSmallDiffs: false,
				SupportsAllowLossy:      true,
				DefaultPresetName:       "mlx-lm-tuned",
			},
			ok: true,
		},
		"vllm": {
			spec: AutoTuneSpec{
				Supported:               true,
				SourceID:                "vllm_auto",
				UsesOverlayConfig:       false,
				SupportsAllowSmallDiffs: false,
				SupportsAllowLossy:      true,
				DefaultPresetName:       "vllm-tuned",
			},
			ok: true,
		},
		"polystrata": {spec: AutoTuneSpec{}, ok: true},
		"omlx":       {spec: AutoTuneSpec{}, ok: false},
		"ninfer":     {spec: AutoTuneSpec{}, ok: false},
	}

	if len(wantByEngine) != len(All()) {
		t.Fatalf("test table covers %d engines, registry has %d", len(wantByEngine), len(All()))
	}

	for id, want := range wantByEngine {
		got, ok := AutoTuneSpecOf(id)
		if ok != want.ok || got != want.spec {
			t.Errorf("AutoTuneSpecOf(%q) = (%+v, %v), want (%+v, %v)", id, got, ok, want.spec, want.ok)
		}
	}

	// Alias resolution checks.
	if polyAlias, aliasOK := AutoTuneSpecOf("polystrata-server"); !aliasOK || polyAlias.Supported {
		t.Fatalf("AutoTuneSpecOf(polystrata-server) = (%+v, %v), want unsupported", polyAlias, aliasOK)
	}
	if llamaAlias, aliasOK := AutoTuneSpecOf("llama.cpp"); !aliasOK || llamaAlias != wantByEngine["llama-cpp"].spec {
		t.Fatalf("AutoTuneSpecOf(llama.cpp) = (%+v, %v), want %+v", llamaAlias, aliasOK, wantByEngine["llama-cpp"].spec)
	}
	if mlxAlias, aliasOK := AutoTuneSpecOf("mlx"); !aliasOK || mlxAlias != wantByEngine["mlx-lm"].spec {
		t.Fatalf("AutoTuneSpecOf(mlx) = (%+v, %v), want %+v", mlxAlias, aliasOK, wantByEngine["mlx-lm"].spec)
	}
	if vllmAlias, aliasOK := AutoTuneSpecOf("vllm-metal"); !aliasOK || vllmAlias != wantByEngine["vllm"].spec {
		t.Fatalf("AutoTuneSpecOf(vllm-metal) = (%+v, %v), want %+v", vllmAlias, aliasOK, wantByEngine["vllm"].spec)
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
