//go:build darwin

package proctree

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestPropDarwinPSStateClassification covers INF-SBE-2bcdc481-01:
// ClassifyDarwinPSState classifies zombie/dead, exiting, and live Darwin ps states disjointly.
func TestPropDarwinPSStateClassification(t *testing.T) {
	wsGen := rapid.SampledFrom([]string{"", " ", "  ", "\t", "\n", " \t\n "})
	primaryGen := rapid.SampledFrom([]string{"", "R", "S", "I", "T", "U", "Z", "D", "X", "z", "e"})
	modGen := rapid.SampledFrom([]string{"+", "s", "E", "<", "N", "W", "L", "X", "Z"})

	rapid.Check(t, func(rt *rapid.T) {
		var raw string
		if rapid.Bool().Draw(rt, "structured") {
			lead := wsGen.Draw(rt, "lead")
			primary := primaryGen.Draw(rt, "primary")
			mods := rapid.SliceOfN(modGen, 0, 5).Draw(rt, "mods")
			trail := wsGen.Draw(rt, "trail")
			raw = lead + primary + strings.Join(mods, "") + trail
		} else {
			raw = rapid.String().Draw(rt, "arbitrary")
		}

		deadOrZombie, exiting := ClassifyDarwinPSState(raw)

		if deadOrZombie && exiting {
			rt.Fatalf("ClassifyDarwinPSState(%q) returned deadOrZombie=true and exiting=true simultaneously", raw)
		}

		trimmed := strings.TrimSpace(raw)
		wantDead := trimmed == "" || strings.HasPrefix(trimmed, "Z")
		wantExiting := !wantDead && strings.Contains(trimmed, "E")

		if deadOrZombie != wantDead || exiting != wantExiting {
			rt.Fatalf("ClassifyDarwinPSState(%q) = (dead=%v, exiting=%v), want (dead=%v, exiting=%v)",
				raw, deadOrZombie, exiting, wantDead, wantExiting)
		}
	})
}
