//go:build darwin

package platforms

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"testing"

	"pgregory.net/rapid"
)

func TestPropDarwinHostTicksToMicrosExactArithmetic(t *testing.T) {
	maxInt64Big := big.NewInt(math.MaxInt64)
	scaleBig := big.NewInt(MacOSTicksPerSecond)

	rapid.Check(t, func(rt *rapid.T) {
		ticks := rapid.Uint32().Draw(rt, "ticks")
		clkTck := rapid.OneOf(
			rapid.Just(int64(100)),
			rapid.Int64Range(-10, 0),
			rapid.Int64Range(1, 10_000_000),
		).Draw(rt, "clkTck")

		got, ok := darwinHostTicksToMicros(ticks, clkTck)

		if clkTck <= 0 {
			if ok || got != 0 {
				rt.Fatalf("clkTck=%d: got (%d, %v), want (0, false)", clkTck, got, ok)
			}
			return
		}

		num := new(big.Int).Mul(new(big.Int).SetUint64(uint64(ticks)), scaleBig)
		exact := new(big.Int).Quo(num, big.NewInt(clkTck))
		if exact.Cmp(maxInt64Big) > 0 {
			if ok || got != 0 {
				rt.Fatalf("overflow case ticks=%d clkTck=%d: got (%d, %v), want (0, false)", ticks, clkTck, got, ok)
			}
			return
		}
		if !ok || got != exact.Int64() {
			rt.Fatalf("ticks=%d clkTck=%d: got (%d, %v), want (%d, true)", ticks, clkTck, got, ok, exact.Int64())
		}

		ticks2 := rapid.Uint32Range(ticks, math.MaxUint32).Draw(rt, "ticks2")
		got2, ok2 := darwinHostTicksToMicros(ticks2, clkTck)
		if ok2 && got2 < got {
			rt.Fatalf("non-monotonic for clkTck=%d: ticks1=%d -> %d > ticks2=%d -> %d", clkTck, ticks, got, ticks2, got2)
		}
		if clkTck == 100 {
			if !ok2 {
				rt.Fatalf("clkTck=100 must never overflow for uint32 ticks2=%d", ticks2)
			}
			wantDelta := int64(ticks2-ticks) * 10_000
			if got2-got != wantDelta {
				rt.Fatalf("100Hz delta drift: ticks1=%d ticks2=%d gotDelta=%d wantDelta=%d", ticks, ticks2, got2-got, wantDelta)
			}
		}
	})
}

func TestPropDarwinPowerPolicyEmptyMapNormalizesToNil(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var constants map[string]any
		switch rapid.SampledFrom([]string{"nil", "empty", "populated"}).Draw(rt, "constKind") {
		case "empty":
			constants = map[string]any{}
		case "populated":
			constants = map[string]any{
				"os_release": map[string]any{"ID": "macOS", "VERSION_ID": rapid.StringMatching(`[0-9]{2}\.[0-9]`).Draw(rt, "ver")},
				"cpu_model":  "Apple M" + rapid.StringMatching(`[1-9]`).Draw(rt, "gen"),
				"boot_id":    "00000000-0000-0000-0000-000000000001",
			}
		}

		env, err := EnvironmentSnapshot(context.Background(), constants)
		if err != nil {
			rt.Fatalf("EnvironmentSnapshot failed: %v", err)
		}

		rawPP, hasKey := env["macos_power_policy"]
		if !hasKey {
			rt.Fatalf("EnvironmentSnapshot missing macos_power_policy key")
		}
		if rawPP == nil {
			if env["profile"] != nil {
				rt.Fatalf("nil macos_power_policy must not set profile, got %#v", env["profile"])
			}
		} else {
			rv := reflect.ValueOf(rawPP)
			if rv.Kind() != reflect.Map || rv.IsNil() || rv.Len() == 0 {
				rt.Fatalf("macos_power_policy normalized to typed-nil or empty map %#v, want untyped nil", rawPP)
			}
			ppMap, ok := rawPP.(map[string]any)
			if !ok || ppMap["source"] != PowerPolicySource {
				rt.Fatalf("unexpected macos_power_policy payload: %#v", rawPP)
			}
			if low, okLow := strictInt(ppMap["low_power_mode"]); okLow {
				wantProfile := fmt.Sprintf("macos-low-power:%d", low)
				if env["profile"] != wantProfile {
					rt.Fatalf("profile = %#v, want %q", env["profile"], wantProfile)
				}
			}
		}

		if ac, okAC := env["ac_online"].(bool); okAC {
			acSources := asMap(env["ac_sources"])
			wantSrc := "0"
			if ac {
				wantSrc = "1"
			}
			if acSources["iokit:providing-power"] != wantSrc {
				rt.Fatalf("ac_online=%v but ac_sources=%#v, want %q", ac, acSources, wantSrc)
			}
		}

		kind := rapid.SampledFrom([]string{"nil", "empty", "nonempty"}).Draw(rt, "overrideKind")
		var ppInput map[string]any
		var normalized any
		switch kind {
		case "empty":
			ppInput = map[string]any{}
		case "nonempty":
			n := rapid.IntRange(1, 5).Draw(rt, "nKeys")
			ppInput = make(map[string]any, n)
			for i := 0; i < n; i++ {
				k := rapid.StringMatching(`[a-z_]{2,12}`).Draw(rt, "key")
				ppInput[k] = rapid.Int64Range(0, 10).Draw(rt, "val")
			}
			normalized = ppInput
		}
		snap := baseEnvironmentSnapshot(constants, "Darwin", nil, nil, nil, nil, map[string]any{"macos_power_policy": normalized})
		if len(ppInput) == 0 {
			if snap["macos_power_policy"] != nil {
				rt.Fatalf("baseEnvironmentSnapshot with nil policy produced %#v, want untyped nil", snap["macos_power_policy"])
			}
		} else {
			gotMap, ok := snap["macos_power_policy"].(map[string]any)
			if !ok || len(gotMap) != len(ppInput) {
				rt.Fatalf("baseEnvironmentSnapshot non-empty policy = %#v, want len %d", snap["macos_power_policy"], len(ppInput))
			}
		}
	})
}
