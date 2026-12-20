package community

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// TestPropValidateVisibilityAndNoteNeverCoercesInvalidVisibility verifies INF-696-community-04:
// validateVisibilityAndNote succeeds iff Visibility is in {"", "public", "anonymous"}
// AND (TruncateNote || NoteUnits(TrimSpace(Note)) <= MaxNoteUnits); it NEVER silently
// coerces an invalid Visibility into "public" even when TruncateNote is true.
func TestPropValidateVisibilityAndNoteNeverCoercesInvalidVisibility(t *testing.T) {
	visGen := rapid.OneOf(
		rapid.SampledFrom([]string{"", "public", "anonymous", "private", "PUBLIC", "ANONYMOUS", " public ", "hidden"}),
		rapid.String(),
	)
	noteUnitGen := rapid.SampledFrom([]string{"a", "中", "🚀", " ", "\t", "\n", "é", "🎉"})

	rapid.Check(t, func(t *rapid.T) {
		vis := visGen.Draw(t, "visibility")
		truncate := rapid.Bool().Draw(t, "truncateNote")
		noteLen := rapid.IntRange(0, 320).Draw(t, "noteLen")
		var nb strings.Builder
		for range noteLen {
			nb.WriteString(noteUnitGen.Draw(t, "u"))
		}
		note := nb.String()

		gotVis, gotNote, err := validateVisibilityAndNote(ProjectOptions{
			Visibility:   vis,
			Note:         note,
			TruncateNote: truncate,
		})

		visValid := vis == "" || vis == "public" || vis == "anonymous"
		trimmedNote := strings.TrimSpace(note)
		noteFits := NoteUnits(trimmedNote) <= MaxNoteUnits
		wantOK := visValid && (truncate || noteFits)

		if wantOK {
			if err != nil {
				t.Fatalf("validateVisibilityAndNote(vis=%q, truncate=%v, units=%d) failed: %v", vis, truncate, NoteUnits(trimmedNote), err)
			}
			wantVis := vis
			if wantVis == "" {
				wantVis = "public"
			}
			if gotVis != wantVis {
				t.Fatalf("visibility = %q, want %q", gotVis, wantVis)
			}
			if NoteUnits(gotNote) > MaxNoteUnits {
				t.Fatalf("returned note exceeds MaxNoteUnits: %d > %d", NoteUnits(gotNote), MaxNoteUnits)
			}
			if !utf8.ValidString(gotNote) {
				t.Fatalf("returned note is not valid UTF-8: %q", gotNote)
			}
			if !truncate && gotNote != trimmedNote {
				t.Fatalf("non-truncated note modified: got=%q want=%q", gotNote, trimmedNote)
			}
		} else if err == nil {
			t.Fatalf(
				"validateVisibilityAndNote(vis=%q, truncate=%v, units=%d) unexpectedly succeeded -> (%q, %q)",
				vis, truncate, NoteUnits(trimmedNote), gotVis, gotNote,
			)
		}
	})
}

// TestPropExtractQualityEnforcesBoundsAndUnitPassRate verifies INF-696-community-05:
// extractQuality returns (nil, nil, nil) whenever !complete, rawPassed < 0,
// rawTotal <= 0, values exceed math.MaxInt, or rawPassed > rawTotal; whenever
// passRate != nil, 0 <= *passed <= *total, *total > 0, and 0.0 <= *passRate <= 1.0.
func TestPropExtractQualityEnforcesBoundsAndUnitPassRate(t *testing.T) {
	optInt64Gen := func(t *rapid.T, label string) *int64 {
		kind := rapid.IntRange(0, 6).Draw(t, label+"_kind")
		var v int64
		switch kind {
		case 0:
			return nil
		case 1:
			v = rapid.Int64Range(-1000, -1).Draw(t, label+"_neg")
		case 2:
			v = 0
		case 3:
			v = rapid.Int64Range(1, 500).Draw(t, label+"_small")
		case 4:
			v = math.MinInt64
		case 5:
			v = int64(math.MaxInt)
		default:
			v = math.MaxInt64
		}
		return &v
	}

	rapid.Check(t, func(t *rapid.T) {
		rawPassed := optInt64Gen(t, "passed")
		rawTotal := optInt64Gen(t, "total")
		complete := rapid.Bool().Draw(t, "complete")

		passed, total, passRate := extractQuality(rawPassed, rawTotal, complete)

		invalid := !complete ||
			(rawPassed != nil && (*rawPassed < 0 || *rawPassed > math.MaxInt)) ||
			(rawTotal != nil && (*rawTotal <= 0 || *rawTotal > math.MaxInt)) ||
			(rawPassed != nil && rawTotal != nil && *rawPassed > *rawTotal)

		if invalid {
			if passed != nil || total != nil || passRate != nil {
				t.Fatalf(
					"extractQuality(%v, %v, %v) = (%v, %v, %v), want (nil, nil, nil)",
					rawPassed, rawTotal, complete, passed, total, passRate,
				)
			}
			return
		}

		if (rawPassed == nil) != (passed == nil) || (rawTotal == nil) != (total == nil) {
			t.Fatalf("nil-ness mismatch for valid inputs (%v, %v)", rawPassed, rawTotal)
		}
		if rawPassed != nil && rawTotal != nil {
			if passRate == nil {
				t.Fatalf("expected non-nil passRate for valid (%d, %d)", *rawPassed, *rawTotal)
			}
			if *passed < 0 || *total <= 0 || *passed > *total {
				t.Fatalf("invalid bounds: passed=%d total=%d", *passed, *total)
			}
			if math.IsNaN(*passRate) || math.IsInf(*passRate, 0) || *passRate < 0.0 || *passRate > 1.0 {
				t.Fatalf("passRate out of [0,1]: %v (passed=%d total=%d)", *passRate, *passed, *total)
			}
		} else if passRate != nil {
			t.Fatalf("expected nil passRate when either passed or total is nil, got %v", *passRate)
		}
	})
}

// TestPropHardwareLabelIntegratedChipDedupAndRuneBound verifies INF-CORE-ad51a97c-02:
// formatHardwareLabel always returns valid UTF-8 with <= 160 runes, deduplicates
// integrated chips where gpu == cpu or gpu == cpu + " GPU" (case-insensitive) via
// isSameIntegratedChip, and preserves both GPU and CPU when distinct.
func TestPropHardwareLabelIntegratedChipDedupAndRuneBound(t *testing.T) {
	chipGen := rapid.SampledFrom([]string{
		"Apple M4", "Apple M4 Max", "Apple M3 Ultra", "Apple M2 Pro", "AMD Ryzen AI Max+ 395",
	})
	discreteGPUGen := rapid.SampledFrom([]string{
		"NVIDIA RTX 5090", "NVIDIA RTX 4090", "AMD Radeon RX 7900 XTX", "Intel Arc B580", "",
	})
	discreteCPUGen := rapid.SampledFrom([]string{
		"AMD Ryzen 9 9950X", "Intel Core i9-14900K", "AMD EPYC 9654", "",
	})

	rapid.Check(t, func(t *rapid.T) {
		mode := rapid.SampledFrom([]string{"integrated_same", "integrated_gpu_suffix", "distinct", "long_utf8"}).Draw(t, "mode")
		var gpu, cpu, ramLabel, profileLabel string
		var memBytes *int64

		switch mode {
		case "integrated_same":
			c := chipGen.Draw(t, "chip")
			cpu = c
			gpu = c
			if rapid.Bool().Draw(t, "lowerGPU") {
				gpu = strings.ToLower(gpu)
			}
		case "integrated_gpu_suffix":
			c := chipGen.Draw(t, "chip")
			cpu = c
			suffix := rapid.SampledFrom([]string{" GPU", " gpu", " Gpu"}).Draw(t, "gpuSuffix")
			gpu = c + suffix
		case "distinct":
			gpu = discreteGPUGen.Draw(t, "dGPU")
			cpu = discreteCPUGen.Draw(t, "dCPU")
		case "long_utf8":
			unit := rapid.SampledFrom([]string{"处理器", "GPU显卡", "🚀", "A"}).Draw(t, "unit")
			gpu = strings.Repeat(unit, rapid.IntRange(40, 120).Draw(t, "gpuRep"))
			cpu = strings.Repeat(unit, rapid.IntRange(40, 120).Draw(t, "cpuRep"))
			profileLabel = strings.Repeat(unit, rapid.IntRange(50, 120).Draw(t, "profRep"))
		}

		if rapid.Bool().Draw(t, "hasRAMLabel") {
			ramLabel = rapid.SampledFrom([]string{"64GB", "128GB", "32GB Unified", ""}).Draw(t, "ramLabel")
		}
		if rapid.Bool().Draw(t, "hasMemBytes") {
			b := rapid.SampledFrom([]int64{-1, 0, 16 << 30, 64 << 30, 192 << 30}).Draw(t, "memBytes")
			memBytes = &b
		}

		label := formatHardwareLabel(gpu, cpu, ramLabel, memBytes, profileLabel)

		if !utf8.ValidString(label) {
			t.Fatalf("formatHardwareLabel produced invalid UTF-8: %q", label)
		}
		if rc := utf8.RuneCountInString(label); rc > 160 {
			t.Fatalf("formatHardwareLabel rune count = %d > 160: %q", rc, label)
		}

		g, c := strings.TrimSpace(gpu), strings.TrimSpace(cpu)
		if mode == "integrated_same" || mode == "integrated_gpu_suffix" {
			if !isSameIntegratedChip(g, c) {
				t.Fatalf("isSameIntegratedChip(%q, %q) = false, want true", g, c)
			}
			// CPU name must not be duplicated in "gpu · cpu" form.
			if strings.Count(strings.ToLower(label), strings.ToLower(c)) != 1 {
				t.Fatalf("integrated chip duplicated in hardware label: gpu=%q cpu=%q -> %q", gpu, cpu, label)
			}
		}

		if g != "" && c != "" && !isSameIntegratedChip(g, c) && utf8.RuneCountInString(g)+utf8.RuneCountInString(c)+3 <= 160 {
			if !strings.Contains(label, g) || !strings.Contains(label, c) {
				t.Fatalf("distinct gpu=%q and cpu=%q must both appear in label=%q", g, c, label)
			}
		}
	})
}
