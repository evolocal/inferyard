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
		"e\u0301",
		"👩\u200d💻",
		"👨\u200d👩\u200d👧\u200d👦",
		"🇺🇸",
		"👍🏽",
		"한",
		"\u1100\u1161\u11A8",
		"Qwen3-235B-A22B-Q4_K_M",
	})
	return rapid.Custom(func(rt *rapid.T) string {
		parts := rapid.SliceOfN(atomGen, 0, 40).Draw(rt, "atoms")
		return strings.Join(parts, "")
	})
}

func TestPropTrayTooltipAndLabelUTF16GraphemeBounds(t *testing.T) {
	restoreLocale := l10n.SetTestLocale(l10n.LanguageEn)
	defer restoreLocale()

	rapid.Check(t, func(rt *rapid.T) {
		s := genRichUnicodeString().Draw(rt, "s")
		maxRunes := rapid.IntRange(3, 100).Draw(rt, "maxRunes")

		trimmed := strings.TrimSpace(s)
		mid := trayMiddleTruncate(s, maxRunes)
		if !utf8.ValidString(mid) {
			rt.Fatalf("trayMiddleTruncate produced invalid UTF-8: %q", mid)
		}
		origRunes := len([]rune(trimmed))
		gotRunes := len([]rune(mid))
		if origRunes <= maxRunes {
			if mid != trimmed {
				rt.Fatalf("trayMiddleTruncate altered string already within budget (%d <= %d): got %q, want %q",
					origRunes, maxRunes, mid, trimmed)
			}
		} else {
			if gotRunes > maxRunes {
				rt.Fatalf("trayMiddleTruncate exceeded budget: got %d runes > %d for %q", gotRunes, maxRunes, mid)
			}
			if !strings.Contains(mid, "…") {
				rt.Fatalf("trayMiddleTruncate did not insert ellipsis when truncating %q -> %q", trimmed, mid)
			}
		}

		loc := rapid.SampledFrom([]string{l10n.LanguageEn, l10n.LanguageZhHans}).Draw(rt, "locale")
		restore := l10n.SetTestLocale(loc)
		defer restore()

		stateGen := rapid.SampledFrom([]string{
			"", "idle", "starting", "running",
			"stopping", "failed", "orphaned",
		})
		numServices := rapid.IntRange(0, 3).Draw(rt, "numServices")
		services := make([]trayServiceItem, numServices)
		for i := range services {
			services[i] = trayServiceItem{
				ServiceID:  "svc-" + string(rune('a'+i)),
				ModelName:  genRichUnicodeString().Draw(rt, "svcModel"),
				EngineName: rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(rt, "eng"),
				State:      stateGen.Draw(rt, "svcState"),
				Port:       rapid.IntRange(0, 65535).Draw(rt, "port"),
				Endpoint:   rapid.SampledFrom([]string{"", "http://127.0.0.1:8080", "http://[::1]:18080"}).Draw(rt, "ep"),
			}
		}
		numTunnels := rapid.IntRange(0, 3).Draw(rt, "numTunnels")
		tunnels := make([]trayTunnelItem, numTunnels)
		for i := range tunnels {
			tunnels[i] = trayTunnelItem{
				TunnelID:  "tun-" + string(rune('a'+i)),
				NodeName:  genRichUnicodeString().Draw(rt, "tunNode"),
				ModelName: genRichUnicodeString().Draw(rt, "tunModel"),
				LocalURL:  "http://127.0.0.1:19090",
			}
			lbl := trayTunnelLabel(tunnels[i])
			if !utf8.ValidString(lbl) {
				rt.Fatalf("trayTunnelLabel produced invalid UTF-8: %q", lbl)
			}
		}
		status := traySnapshot{
			State:               stateGen.Draw(rt, "state"),
			ActiveCount:         rapid.IntRange(0, 10).Draw(rt, "activeCount"),
			ExitedCount:         rapid.IntRange(0, 5).Draw(rt, "exitedCount"),
			Services:            services,
			DownloadsActive:     rapid.IntRange(0, 5).Draw(rt, "dlActive"),
			DownloadsProgress:   rapid.IntRange(-1, 100).Draw(rt, "dlPct"),
			DownloadPrimaryName: genRichUnicodeString().Draw(rt, "dlName"),
			BenchRunning:        rapid.IntRange(0, 3).Draw(rt, "bmRun"),
			BenchQueued:         rapid.IntRange(0, 5).Draw(rt, "bmQueue"),
			Tunnels:             tunnels,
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
