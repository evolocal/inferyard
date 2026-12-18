package pages

import (
	"fmt"
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func TestLeaderboardToolbarControlsMatchHeightAndCenterAlignment(t *testing.T) {
	if svg := remixicon.ArrowDown(); svg == nil {
		t.Fatal("expected kubai.ArrowDown SVG to load")
	} else if name, ok := remixicon.NameOf(svg); !ok || name != "arrow-down" {
		t.Fatalf("expected ArrowDown icon name %q, got %q (ok=%v)", "arrow-down", name, ok)
	}

	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))

			s := readyState("leaderboard")
			s.ctx = t.Context()
			lb := s.ensureLeaderboardInited()
			lb.officialLoaded = true
			lb.officialRows = []leaderboardRow{{
				Key: "row-1", ArtifactID: "qwen4-35b", ModelTitle: "Qwen4-35B-A3B",
				Quantization: "Q4_K_M", Engine: "llama-cpp", Backend: "metal",
				HardwareLabel: "Apple M5 Pro 64GB", Suite: "zh-core", BundleVersion: "3.1.0",
				ReasoningMode: leaderboardReasonOn, Passed: ptrInt(120), Total: ptrInt(120),
				PassRate: ptrFloat(1.0), SpeedTPS: ptrFloat(71.1),
				PeakMemBytes: ptrInt64(54500000000), LatencyP50Ms: ptrFloat(1880),
			}}

			tt := renderThemed(s.leaderboardView, 1329, 812)
			settleFrames(tt)

			searchB := requireFind(t, tt, l10n.TR("community.leaderboard.search_placeholder"))
			suiteB := requireFind(t, tt, l10n.TR("community.leaderboard.filter.suite"))
			sortB := requireFind(t, tt, l10n.TR("community.leaderboard.filter.sort"))
			sortDirB := requireFind(t, tt, l10n.TR("community.leaderboard.sort.desc"))
			filtersB := requireFind(t, tt, l10n.TR("common.filters"))

			for name, box := range map[string]ui.Rect{
				"lb-suite":       suiteB,
				"lb-sort":        sortB,
				"lb-sort-dir":    sortDirB,
				"lb-filters-btn": filtersB,
			} {
				if math.Abs(float64(box.H-sortB.H)) > 2 {
					t.Fatalf("%s height %.1f differs from lb-sort height %.1f", name, box.H, sortB.H)
				}
				cyBox := box.Y + box.H/2
				cySearch := searchB.Y + searchB.H/2
				if math.Abs(float64(cyBox-cySearch)) > 1.5 {
					t.Fatalf("%s centerY %.1f misaligned with search centerY %.1f (top=%.1f vs %.1f)",
						name, cyBox, cySearch, box.Y, searchB.Y)
				}
			}

			click(t, tt, l10n.TR("community.leaderboard.sort.desc"))
			settleFrames(tt)
			if !lb.filters.SortAsc {
				t.Fatal("expected clicking sort-direction button to toggle SortAsc=true")
			}
			ascB := requireRole(t, tt, ui.RoleButton, l10n.TR("community.leaderboard.sort.asc")).Bounds
			if math.Abs(float64((ascB.Y+ascB.H/2)-(sortB.Y+sortB.H/2))) > 1.5 {
				t.Fatalf("toggled sort-direction button centerY %.1f misaligned with lb-sort %.1f",
					ascB.Y+ascB.H/2, sortB.Y+sortB.H/2)
			}

			click(t, tt, l10n.TR("common.filters"))
			settleFrames(tt)
			requireTexts(t, tt,
				l10n.TR("community.leaderboard.filter.hardware"),
				l10n.TR("community.leaderboard.filter.reasoning"),
				l10n.TR("community.leaderboard.filter.group"),
			)
		})
	}
}

func TestLeaderboardTableColumnsAlignAcrossSingleAndExpandableRows(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("leaderboard")
	s.ctx = t.Context()
	lb := s.ensureLeaderboardInited()
	lb.officialLoaded = true

	rows := make([]leaderboardRow, 0, 29)
	for i := range 28 {
		rows = append(rows, leaderboardRow{
			Key: fmt.Sprintf("multi-%d", i), ArtifactID: "qwen4-35b",
			ModelTitle: "Qwen4-35B-A3B-Fable-5-Coding-Distilled", Quantization: "Q4_K_M",
			Engine: "llama-cpp", Backend: "metal", HardwareLabel: "Apple M5 Pro 64GB",
			Suite: "zh-core", BundleVersion: "3.1.0", ReasoningMode: leaderboardReasonOn,
			Passed: ptrInt(120 - i), Total: ptrInt(120),
			PassRate:     ptrFloat(float64(120-i) / 120.0),
			SpeedTPS:     ptrFloat(152.4 - float64(i)),
			SpeedRange:   "148-156",
			PeakMemBytes: ptrInt64(38976828211),
			LatencyP50Ms: ptrFloat(2630),
			Date:         "2026-12-16",
		})
	}
	rows = append(rows, leaderboardRow{
		Key: "single-0", ArtifactID: "qwen4-27b-heretic",
		ModelTitle: "Qwen4-27B-A3B-Heretic-REAP", Quantization: "IQ4_XS",
		Engine: "llama-cpp", Backend: "cpu", HardwareLabel: "Intel Core i7-1255U + 38.8 GiB RAM",
		Suite: "zh-core", BundleVersion: "3.1.0", ReasoningMode: leaderboardReasonOn,
		Passed: ptrInt(114), Total: ptrInt(120), PassRate: ptrFloat(0.95),
		SpeedTPS: ptrFloat(6.0), PeakMemBytes: ptrInt64(25232932864),
		LatencyP50Ms: ptrFloat(34370),
		Submitter:    "alice",
	})
	lb.officialRows = rows

	var measured leaderboardTableLayout
	tt := renderThemed(func() {
		measured = computeLeaderboardTableLayout(1100, true, true)
		s.leaderboardView()
	}, 1329, 812)
	settleFrames(tt)

	// Right edges of metric cells must match between the expandable lead row and the single-entry row.
	leadPass := requireFind(t, tt, "100.0% (120/120)")
	singlePass := requireFind(t, tt, "95.0% (114/120)")
	if diff := math.Abs(float64((leadPass.X + leadPass.W) - (singlePass.X + singlePass.W))); diff > 1.5 {
		t.Fatalf("single-entry pass-rate right edge %.1f misaligned with expandable row %.1f (diff=%.1f)",
			singlePass.X+singlePass.W, leadPass.X+leadPass.W, diff)
	}
	leadMem := requireFind(t, tt, "36.3 GiB")
	singleMem := requireFind(t, tt, "23.5 GiB")
	if diff := math.Abs(float64((leadMem.X + leadMem.W) - (singleMem.X + singleMem.W))); diff > 1.5 {
		t.Fatalf("single-entry memory right edge %.1f misaligned with expandable row %.1f (diff=%.1f)",
			singleMem.X+singleMem.W, leadMem.X+leadMem.W, diff)
	}

	// Column widths must accommodate real formatted worst-case strings without clipping.
	if leadPass.W > measured.passW+0.5 {
		t.Fatalf("pass-rate text width %.1f overflows passW %.1f", leadPass.W, measured.passW)
	}
	leadSpeed := requireFind(t, tt, "152.4 tok/s (148-156)")
	if leadSpeed.W > measured.speedW+0.5 {
		t.Fatalf("aggregate speed text width %.1f overflows speedW %.1f", leadSpeed.W, measured.speedW)
	}

	// Submitter link in metadata caption must stay vertically aligned and compact (not 28px tall).
	hwB := requireFind(t, tt, "Intel Core i7-1255U + 38.8 GiB RAM")
	subB := requireFind(t, tt, "@alice")
	if subB.H >= 26 {
		t.Fatalf("expected compact inline @submitter button, got height %.1f", subB.H)
	}
	if diff := math.Abs(float64((subB.Y + subB.H/2) - (hwB.Y + hwB.H/2))); diff > 2.5 {
		t.Fatalf("@submitter centerY %.1f misaligned with hardware caption %.1f", subB.Y+subB.H/2, hwB.Y+hwB.H/2)
	}
}

func ptrFloat(v float64) *float64 { return &v }
func ptrInt(v int) *int           { return &v }
func ptrInt64(v int64) *int64     { return &v }
