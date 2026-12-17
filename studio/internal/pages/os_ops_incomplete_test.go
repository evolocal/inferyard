package pages

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestBuildSubmissionFromReportRunCarriesOSOpsCategoryScores(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "sealed-os-ops")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evBytes := []byte("")
	sum := sha256.Sum256(evBytes)
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), evBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]any{
		"schema_version": 3, "run_id": "sealed-os-ops", "sealed": true,
		"files": map[string]any{
			"events.jsonl": map[string]any{"sha256": hex.EncodeToString(sum[:]), "bytes": 0, "derived": false},
		},
	})
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}

	run := core.ReportRun{
		Model:  "model-qwen3-0.6b-q8",
		Facets: core.ReportFacets{BundleLabel: "zh-os-ops · 1.0.0"},
		Profile: core.ReportProfile{
			Engine:  core.ReportEngine{Family: ptr("llama-cpp"), Backend: "metal"},
			Machine: core.ReportMachine{CPU: ptr("Apple M5 Pro")},
		},
		Dashboard: core.ReportDashboard{
			Quality: core.ReportQuality{
				StudioCounts: core.ReportCounts{Numerator: ptr(int64(23)), Denominator: ptr(int64(30)), Excluded: ptr(int64(0))},
				Complete:     true,
			},
			Categories: makeOSOpsCategories(ptr(int64(6)), ptr(int64(8)), ptr(int64(9))),
		},
	}
	payload, err := buildSubmissionFromReportRun(runDir, run, "public", "")
	if err != nil {
		t.Fatalf("buildSubmissionFromReportRun: %v", err)
	}
	if payload.Suite != "zh-os-ops" || len(payload.CategoryScores) != 3 {
		t.Fatalf("unexpected payload suite=%q category_scores=%+v", payload.Suite, payload.CategoryScores)
	}
	if payload.CategoryScores["os_windows"].Passed != 6 || payload.CategoryScores["os_linux"].Passed != 8 || payload.CategoryScores["os_macos"].Passed != 9 {
		t.Fatalf("unexpected OS scores in submission payload: %+v", payload.CategoryScores)
	}
	if strings.TrimSpace(payload.SourceManifestSHA256) == "" {
		t.Fatal("expected non-empty manifest sha256")
	}
}

func TestOSOpsIncompleteRunHidesInvalidPercentagesAndDelta(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	svc, root := newTestService(t, core.UserSettings{})
	baseRaw := reportFixture(t)

	buildRun := func(id, model string, complete bool, winNum, winDen, otherNum, otherDen *int64) core.ReportRun {
		idx, err := inferyard.ParseStudioReport(baseRaw)
		if err != nil {
			t.Fatal(err)
		}
		run := idx.Runs[0]
		run.Source.RunID, run.Source.Path = id, filepath.Join(root, "results", id)
		run.Model, run.Profile.Title = model, ptr(model)
		run.Facets.BundleLabel = "zh-os-ops · 1.0.0"
		var totalNum, totalDen, totalExcl int64
		var cats []core.ReportCategory
		addCat := func(catID, label string, num, den *int64) {
			if num == nil || den == nil {
				excl := int64(10)
				totalExcl += excl
				cats = append(cats, core.ReportCategory{
					ID:    catID,
					Label: label,
					Rate:  core.ReportCounts{Numerator: ptr(int64(0)), Denominator: ptr(int64(0)), Excluded: ptr(excl)},
				})
				return
			}
			excl := int64(10) - *den
			totalNum += *num
			totalDen += *den
			totalExcl += excl
			cats = append(cats, core.ReportCategory{
				ID:    catID,
				Label: label,
				Rate:  core.ReportCounts{Numerator: num, Denominator: den, Excluded: ptr(excl)},
			})
		}
		addCat("os_windows", "Windows Ops", winNum, winDen)
		addCat("os_linux", "Linux Ops", otherNum, otherDen)
		addCat("os_macos", "macOS Ops", otherNum, otherDen)
		q := core.ReportQuality{
			StudioCounts: core.ReportCounts{Numerator: ptr(totalNum), Denominator: ptr(totalDen), Excluded: ptr(totalExcl)},
			Complete:     complete,
		}
		if !complete {
			q.Reason = ptr("incomplete_run")
		}
		run.Dashboard.Quality = q
		run.Dashboard.Categories = cats
		return run
	}

	partialRun := buildRun("r-partial", "Partial-Model", false, ptr(int64(0)), ptr(int64(1)), nil, nil)
	completeZeroRun := buildRun("r-zero", "Zero-Model", true, ptr(int64(0)), ptr(int64(10)), ptr(int64(0)), ptr(int64(10)))

	writeReportIndexFixture(t, root, "os-ops-partial-batch", &core.ReportIndex{
		SchemaVersion: inferyard.StudioReportSchemaVersion,
		Kind:          inferyard.StudioReportKind,
		Runs:          []core.ReportRun{partialRun, completeZeroRun},
	})
	writeReportIndexFixture(t, root, "os-ops-partial", &core.ReportIndex{
		SchemaVersion: inferyard.StudioReportSchemaVersion,
		Kind:          inferyard.StudioReportKind,
		Runs:          []core.ReportRun{partialRun},
	})
	writeReportIndexFixture(t, root, "os-ops-complete-zero", &core.ReportIndex{
		SchemaVersion: inferyard.StudioReportSchemaVersion,
		Kind:          inferyard.StudioReportKind,
		Runs:          []core.ReportRun{completeZeroRun},
	})

	// Batch Overview: partial run keeps count "0/1" without bogus percentage; complete zero keeps "0/10 · 0%".
	s := readyState("reports")
	s.ctx, s.service = t.Context(), svc
	s.openReport("os-ops-partial-batch")
	ttBatch := renderThemed(s.view, 1400, 1600)
	requireTexts(t, ttBatch, "0/1", "0/10 · 0%")
	for _, forbidden := range []string{"0/1 · 0%", "0/1 · 0.0%"} {
		if ttBatch.HasText(forbidden) {
			t.Fatalf("incomplete run must not display measured percentage %q in batch overview", forbidden)
		}
	}

	// Report Compare: partial side shows "0/1", complete zero shows "0.0% (0/10)", delta stays "—".
	cmpRes, apiErr := svc.CompareReports("os-ops-partial", "os-ops-complete-zero")
	if apiErr != nil {
		t.Fatalf("CompareReports: %v", apiErr)
	}
	if len(cmpRes.Runs) != 1 {
		t.Fatalf("expected 1 compared run, got %d", len(cmpRes.Runs))
	}
	ttCmp := renderThemed(func() {
		s.compareRunCategoriesCard(0, cmpRes.Runs[0], "Partial", "Complete")
	}, 1280, 900)
	requireTexts(t, ttCmp, "Windows", "0/1", "0.0% (0/10)", "—")
	for _, nodeText := range ttCmp.Texts() {
		trimmed := strings.TrimSpace(nodeText)
		if trimmed == "0.0%" {
			t.Fatalf("incomplete run comparison must not render numeric delta %q", nodeText)
		}
	}
	if ttCmp.HasText("0.0% (0/1)") {
		t.Fatal("incomplete run must not display measured percentage \"0.0% (0/1)\" in report compare")
	}
}
