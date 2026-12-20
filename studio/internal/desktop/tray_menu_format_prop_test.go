package desktop

import (
	"strings"
	"testing"
	"unicode/utf8"

	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

func genRichUnicodeString() *rapid.Generator[string] {
	atomGen := rapid.SampledFrom([]string{
		"a", "Z", "0", "-", "_", "/", ":", " ", "  ",
		"中", "文", "模", "型", "🚀", "🔥", "🎉",
		"e\u0301",               // combining acute accent
		"👩\u200d💻",              // ZWJ emoji sequence
		"👨\u200d👩\u200d👧\u200d👦", // multi-ZWJ family emoji
		"🇺🇸",                    // regional indicator pair
		"👍🏽",                    // emoji + skin tone modifier
		"한",                     // Hangul LVT
		"\u1100\u1161\u11A8",    // Hangul Jamo L+V+T
		"Qwen3-235B-A22B-Q4_K_M",
	})
	return rapid.Custom(func(rt *rapid.T) string {
		parts := rapid.SliceOfN(atomGen, 0, 40).Draw(rt, "atoms")
		return strings.Join(parts, "")
	})
}

// TestPropTrayTooltipAndLabelUTF16GraphemeBounds covers INF-SUI1-f012de6e-37:
// trayMiddleTruncate, trayMiddleTruncateUTF16, trayClampTooltipUTF16, and trayToolTip
// always produce valid UTF-8, obey UTF-16 and grapheme budgets (<= 127 UTF-16 code units for tooltips),
// and return strings already within budget intact without inserting an ellipsis.
func TestPropTrayTooltipAndLabelUTF16GraphemeBounds(t *testing.T) {
	restoreLocale := l10n.SetTestLocale(l10n.LanguageEn)
	defer restoreLocale()

	rapid.Check(t, func(rt *rapid.T) {
		s := genRichUnicodeString().Draw(rt, "s")
		maxUTF16 := rapid.IntRange(2, 200).Draw(rt, "maxUTF16")
		maxGraphemes := rapid.IntRange(3, 100).Draw(rt, "maxGraphemes")

		// Check trayGraphemeOffsets invariants: valid rune boundaries, monotonic 0..len(s).
		offsets := trayGraphemeOffsets(s)
		if len(offsets) < 1 || offsets[0] != 0 || offsets[len(offsets)-1] != len(s) {
			rt.Fatalf("trayGraphemeOffsets(%q) bad endpoints: %v", s, offsets)
		}
		for i := 1; i < len(offsets); i++ {
			if offsets[i] < offsets[i-1] || !utf8.ValidString(s[offsets[i-1]:offsets[i]]) {
				rt.Fatalf("trayGraphemeOffsets(%q) invalid cluster boundary at %d: %v", s, i, offsets)
			}
		}

		// 1. trayMiddleTruncate
		trimmed := strings.TrimSpace(s)
		midG := trayMiddleTruncate(s, maxGraphemes)
		if !utf8.ValidString(midG) {
			rt.Fatalf("trayMiddleTruncate produced invalid UTF-8: %q", midG)
		}
		origGraphemes := len(trayGraphemeOffsets(trimmed)) - 1
		gotGraphemes := len(trayGraphemeOffsets(midG)) - 1
		if origGraphemes <= maxGraphemes {
			if midG != trimmed {
				rt.Fatalf("trayMiddleTruncate altered string already within budget (%d <= %d): got %q, want %q",
					origGraphemes, maxGraphemes, midG, trimmed)
			}
		} else {
			if gotGraphemes > maxGraphemes {
				rt.Fatalf("trayMiddleTruncate exceeded budget: got %d graphemes > %d for %q", gotGraphemes, maxGraphemes, midG)
			}
			if !strings.Contains(midG, "…") {
				rt.Fatalf("trayMiddleTruncate did not insert ellipsis when truncating %q -> %q", trimmed, midG)
			}
		}

		// 2. trayMiddleTruncateUTF16
		mid16 := trayMiddleTruncateUTF16(s, maxUTF16)
		if !utf8.ValidString(mid16) {
			rt.Fatalf("trayMiddleTruncateUTF16 produced invalid UTF-8: %q", mid16)
		}
		if trayUTF16Len(mid16) > maxUTF16 {
			rt.Fatalf("trayMiddleTruncateUTF16(%q, %d) len=%d > %d: %q", s, maxUTF16, trayUTF16Len(mid16), maxUTF16, mid16)
		}
		if trayUTF16Len(trimmed) <= maxUTF16 && mid16 != trimmed {
			rt.Fatalf("trayMiddleTruncateUTF16 altered string already within UTF-16 budget: got %q, want %q", mid16, trimmed)
		}

		// 3. trayClampTooltipUTF16
		clamped := trayClampTooltipUTF16(s, maxUTF16)
		if !utf8.ValidString(clamped) {
			rt.Fatalf("trayClampTooltipUTF16 produced invalid UTF-8: %q", clamped)
		}
		if trayUTF16Len(clamped) > maxUTF16 {
			rt.Fatalf("trayClampTooltipUTF16(%q, %d) len=%d > %d: %q", s, maxUTF16, trayUTF16Len(clamped), maxUTF16, clamped)
		}
		if trayUTF16Len(s) <= maxUTF16 && clamped != s {
			rt.Fatalf("trayClampTooltipUTF16 altered string already within UTF-16 budget: got %q, want %q", clamped, s)
		}

		// 4. trayToolTip across arbitrary TrayEngineStatus (both en and zh-Hans).
		loc := rapid.SampledFrom([]string{l10n.LanguageEn, l10n.LanguageZhHans}).Draw(rt, "locale")
		restore := l10n.SetTestLocale(loc)
		defer restore()

		stateGen := rapid.SampledFrom([]TrayEngineState{
			"", TrayEngineIdle, TrayEngineStarting, TrayEngineRunning,
			TrayEngineStopping, TrayEngineFailed, TrayEngineOrphaned,
		})
		numServices := rapid.IntRange(0, 3).Draw(rt, "numServices")
		services := make([]TrayServiceSummary, numServices)
		for i := range services {
			services[i] = TrayServiceSummary{
				ServiceID:  "svc-" + string(rune('a'+i)),
				ModelName:  genRichUnicodeString().Draw(rt, "svcModel"),
				EngineName: rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(rt, "eng"),
				State:      stateGen.Draw(rt, "svcState"),
				Port:       rapid.IntRange(0, 65535).Draw(rt, "port"),
				Endpoint:   rapid.SampledFrom([]string{"", "http://127.0.0.1:8080", "http://[::1]:18080"}).Draw(rt, "ep"),
			}
		}
		numTunnels := rapid.IntRange(0, 3).Draw(rt, "numTunnels")
		tunnels := make([]TrayTunnelSummary, numTunnels)
		for i := range tunnels {
			tunnels[i] = TrayTunnelSummary{
				TunnelID:  "tun-" + string(rune('a'+i)),
				NodeName:  genRichUnicodeString().Draw(rt, "tunNode"),
				ModelName: genRichUnicodeString().Draw(rt, "tunModel"),
				LocalURL:  "http://127.0.0.1:19090",
			}
		}
		status := TrayEngineStatus{
			State:       stateGen.Draw(rt, "state"),
			ActiveCount: rapid.IntRange(0, 10).Draw(rt, "activeCount"),
			ExitedCount: rapid.IntRange(0, 5).Draw(rt, "exitedCount"),
			Services:    services,
			Downloads: TrayDownloadSummary{
				ActiveCount: rapid.IntRange(0, 5).Draw(rt, "dlActive"),
				ProgressPct: rapid.IntRange(-1, 100).Draw(rt, "dlPct"),
				PrimaryName: genRichUnicodeString().Draw(rt, "dlName"),
			},
			Benchmarks: TrayBenchmarkSummary{
				RunningCount: rapid.IntRange(0, 3).Draw(rt, "bmRun"),
				QueuedCount:  rapid.IntRange(0, 5).Draw(rt, "bmQueue"),
			},
			Tunnels: tunnels,
		}

		tip := trayToolTip(status)
		if !utf8.ValidString(tip) {
			rt.Fatalf("trayToolTip produced invalid UTF-8: %q", tip)
		}
		if n16 := trayUTF16Len(tip); n16 > 127 {
			rt.Fatalf("trayToolTip UTF-16 length %d > 127 (locale=%s): %q", n16, loc, tip)
		}
	})
}
