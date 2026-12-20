//go:build darwin

package platforms

import (
	"math"
	"math/big"
	"testing"

	"pgregory.net/rapid"
)

// Bug ID: INF-CORE-8afa7d8c-02
// Property: darwin_host_ticks_to_micros_exact_arithmetic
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

		// 1. Non-positive clkTck must fail closed.
		if clkTck <= 0 {
			if ok || got != 0 {
				rt.Fatalf("clkTck=%d: got (%d, %v), want (0, false)", clkTck, got, ok)
			}
			return
		}

		// 2 & 3. Exact math/big integer division without float64 rounding drift.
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

		// 4. Monotonicity in ticks for fixed valid clkTck, and exact 100Hz delta identity.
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

// Bug ID: INF-CORE-2d539cfc-03
// Property: darwin_power_policy_empty_map_normalizes_to_nil
func TestPropDarwinPowerPolicyEmptyMapNormalizesToNil(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		kind := rapid.SampledFrom([]string{"nil", "empty", "nonempty"}).Draw(rt, "mapKind")
		var input map[string]any
		switch kind {
		case "nil":
			input = nil
		case "empty":
			input = map[string]any{}
		case "nonempty":
			n := rapid.IntRange(1, 6).Draw(rt, "nKeys")
			input = make(map[string]any, n)
			for i := 0; i < n; i++ {
				k := rapid.StringMatching(`[a-z_]{2,14}`).Draw(rt, "key")
				if rapid.Bool().Draw(rt, "isInt") {
					input[k] = rapid.Int64Range(0, 10).Draw(rt, "ival")
				} else {
					input[k] = rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(rt, "sval")
				}
			}
		}

		got := normalizeDarwinPowerPolicy(input)
		if len(input) == 0 {
			if got != nil {
				rt.Fatalf("len==0 map (%s) normalized to %#v, want untyped nil", kind, got)
			}
			return
		}
		gotMap, ok := got.(map[string]any)
		if !ok || len(gotMap) != len(input) {
			rt.Fatalf("non-empty map normalized to %#v, want map of len %d", got, len(input))
		}
		for k, v := range input {
			if gotMap[k] != v {
				rt.Fatalf("key %q mismatch: got %v, want %v", k, gotMap[k], v)
			}
		}
	})
}
