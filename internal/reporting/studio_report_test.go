package reporting

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func validateStudioSchema(t *testing.T, raw []byte) {
	t.Helper()
	sch, err := schemas.Compile("studio_report")
	if err != nil {
		t.Fatalf("compile studio_report schema: %v", err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal studio.json: %v", err)
	}
	if err := sch.Validate(generic); err != nil {
		t.Fatalf("studio_report schema validation failed: %v", err)
	}
}

func TestWriteAndReadStudioReportSchemaAndNulls(t *testing.T) {
	roots := []string{filepath.Join("testdata", "sealed_run"), filepath.Join("testdata", "sealed_run_b")}
	outDir := filepath.Join(t.TempDir(), "studio-out")
	res, err := WriteStudioReport(roots, outDir)
	if err != nil || res.Runs != 2 {
		t.Fatalf("WriteStudioReport err=%v runs=%d", err, res.Runs)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "studio.json"))
	if err != nil {
		t.Fatal(err)
	}
	validateStudioSchema(t, raw)

	// ReadStudioReport via dir, file, pinned fixture, and symlink rejection.
	fromDir, err := ReadStudioReport(outDir)
	if err != nil {
		t.Fatalf("ReadStudioReport(dir): %v", err)
	}
	fromFile, err := ReadStudioReport(filepath.Join(outDir, "studio.json"))
	if err != nil {
		t.Fatalf("ReadStudioReport(file): %v", err)
	}
	if !evidence.ValuesEqual(fromDir, fromFile) {
		t.Fatal("ReadStudioReport dir vs file mismatch")
	}
	sym := filepath.Join(t.TempDir(), "sym.json")
	if err := os.Symlink(filepath.Join(outDir, "studio.json"), sym); err == nil {
		if _, err := ReadStudioReport(sym); err == nil {
			t.Fatal("expected symlink rejection")
		}
	}
	pinned := filepath.Join("..", "..", "studio", "internal", "inferyard", "testdata", "studio-report.json")
	if doc, err := ReadStudioReport(pinned); err != nil || asString(doc["kind"]) != StudioReportKind {
		t.Fatalf("ReadStudioReport(pinned) err=%v kind=%v", err, doc["kind"])
	}

	// Typed conversion + null preservation on missing measurements (never backfill 0).
	typed, err := StudioReportFromMap(res.Document)
	if err != nil || len(typed.Runs) != 2 || typed.Runs[0].Dashboard.SampledPeakRSSBytes == nil {
		t.Fatalf("StudioReportFromMap err=%v typed=%+v", err, typed)
	}
	if typed.Runs[0].Dashboard.SampledPeakGPUMemoryBytes != nil {
		t.Fatalf("expected nil GPU peak when fixture has no GPU samples, got %v", *typed.Runs[0].Dashboard.SampledPeakGPUMemoryBytes)
	}
	if _, err := BuildStudioReport(nil); err == nil {
		t.Fatal("expected error for 0 roots")
	}
	if _, err := BuildStudioReport([]string{roots[0], roots[0]}); err == nil {
		t.Fatal("expected duplicate_report_run error")
	}
}

func TestMemoryPeaksDashboardViewAndModelTitle(t *testing.T) {
	// Missing samples -> nil values (never 0) with explicit reason.
	dash := DashboardView(map[string]any{}, nil, nil)
	if dash["sampled_peak_rss_bytes"] != nil || dash["sampled_peak_gpu_memory_bytes"] != nil ||
		dash["sampled_peak_rss_reason"] != "resource_samples_missing" {
		t.Fatalf("empty dashboard must preserve nulls: %#v", dash)
	}
	lat := dash["latency"].(map[string]any)
	if lat["min"] != nil || lat["p50"] != nil || lat["p95"] != nil || lat["max"] != nil {
		t.Fatalf("empty latency must preserve nulls: %#v", lat)
	}

	// Single-source RSS + GPU memory peaks + clock mismatch / multi-source null behavior.
	samples := []map[string]any{
		{"metric_name": "service_rss", "phase": "formal", "clock_id": "c1", "source": "proc", "value": int64(1024)},
		{"metric_name": "service_rss", "phase": "formal", "clock_id": "c1", "source": "proc", "value": int64(2048)},
		{"metric_name": "service_rss", "phase": "residual", "clock_id": "c1", "source": "proc", "value": int64(9999)},
		{"metric_name": "service_gpu_memory", "phase": "formal", "clock_id": "c1", "source": "nvidia-smi:query-compute-apps:used_memory", "value": int64(4096)},
	}
	rss, gpu := MemoryPeaks(samples)
	if rss == nil || *rss != 2048 || gpu == nil || *gpu != 4096 {
		t.Fatalf("MemoryPeaks = (%v, %v), want (2048, 4096)", rss, gpu)
	}
	// Multi-source GPU yields nil with reason "multiple_sources".
	samples = append(samples, map[string]any{"metric_name": "service_gpu_memory", "phase": "formal", "clock_id": "c1", "source": "other", "value": int64(8192)})
	d2 := DashboardView(map[string]any{}, nil, samples)
	if d2["sampled_peak_gpu_memory_bytes"] != nil || d2["sampled_peak_gpu_memory_reason"] != "multiple_sources" || d2["sampled_peak_rss_bytes"] != float64(2048) {
		t.Fatalf("unexpected multi-source dashboard: %#v", d2)
	}
	// Generic model title derives readable name from local_path.
	if got := modelTitle(map[string]any{"display_name": "local", "local_path": "/m/Qwen3-8B-Q4_K_M.gguf", "packing": "Q4_K_M"}); got == nil || *got != "Qwen3 8B" {
		t.Fatalf("modelTitle = %v, want Qwen3 8B", got)
	}
}

func TestStudioReportFromStoreParityZeroDiskAndFallback(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	runCopy := filepath.Join(tmp, "run_copy")
	copyDir(t, filepath.Join("testdata", "sealed_run"), runCopy)

	diskDoc, err := BuildStudioReportContext(ctx, []string{runCopy})
	if err != nil {
		t.Fatalf("BuildStudioReportContext: %v", err)
	}
	td, err := analysis.ReadTrial(runCopy, analysis.ReadTrialOptions{})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	wdb, err := store.OpenWorkspaceDB(tmp, store.OpenOptions{RootDir: tmp})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	if _, err := analysis.BackfillTrialToStore(ctx, wdb, td, runCopy, ""); err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}

	// Delete disk evidence to prove BuildStudioReportFromStore serves 100% from SQLite.
	if err := os.RemoveAll(runCopy); err != nil {
		t.Fatal(err)
	}
	storeDoc, snaps, err := BuildStudioReportFromStore(ctx, wdb, []string{runCopy})
	if err != nil || len(snaps) != 1 {
		t.Fatalf("BuildStudioReportFromStore err=%v snaps=%d", err, len(snaps))
	}
	rawStore, err := canonicaljson.MarshalCompact(storeDoc)
	if err != nil {
		t.Fatal(err)
	}
	validateStudioSchema(t, rawStore)
	if !evidence.ValuesEqual(asMapSlice(diskDoc["runs"])[0]["dashboard"], asMapSlice(storeDoc["runs"])[0]["dashboard"]) {
		t.Fatalf("disk vs store dashboard mismatch:\ndisk:  %#v\nstore: %#v", asMapSlice(diskDoc["runs"])[0]["dashboard"], asMapSlice(storeDoc["runs"])[0]["dashboard"])
	}

	// Nil DB returns ErrStoreRunIncomplete from BuildStudioReportFromStore, and WriteStudioReportWithStoreContext falls back to disk.
	if _, _, err := BuildStudioReportFromStore(ctx, nil, []string{runCopy}); !errors.Is(err, ErrStoreRunIncomplete) {
		t.Fatalf("expected ErrStoreRunIncomplete, got %v", err)
	}
	fbOut := filepath.Join(tmp, "fallback-out")
	res, rawFB, err := WriteStudioReportWithStoreContext(ctx, wdb, []string{filepath.Join("testdata", "sealed_run_b")}, fbOut)
	if err != nil || res.Runs != 1 {
		t.Fatalf("WriteStudioReportWithStoreContext fallback err=%v runs=%d", err, res.Runs)
	}
	validateStudioSchema(t, rawFB)
}

func TestDashboardViewFloat64FallbackMissingCountsAndCustomCategories(t *testing.T) {
	// 1. parseStrictJSONMap fallback on duplicate-key JSON preserves integers via UseNumber().
	dupJSON := `{
		"dup": 1, "dup": 2,
		"quality": {"Q01": {"math": {"rate": {"value": 0.9, "numerator": 9, "denominator": 10, "excluded": 1}}}}
	}`
	parsed := parseStrictJSONMap(dupJSON)
	if parsed == nil {
		t.Fatal("parseStrictJSONMap returned nil for duplicate-key JSON")
	}
	dash := buildStudioDashboard(parsed, nil, nil)
	if !dash.Quality.Complete || dash.Quality.Reason != nil ||
		*dash.Quality.Numerator != 9 || *dash.Quality.Denominator != 10 || *dash.Quality.Excluded != 1 {
		t.Fatalf("unexpected dashboard after duplicate-key fallback: %+v", dash.Quality)
	}
	if parseStrictJSONMap(`{"a":1} trailing`) != nil {
		t.Fatal("parseStrictJSONMap must reject trailing tokens")
	}

	// 2. DashboardView with standard json.Unmarshal map (float64 numbers) must not silently zero counts.
	var stdMap map[string]any
	if err := json.Unmarshal([]byte(`{"quality":{"Q01":{"math":{"rate":{"value":1.0,"numerator":10,"denominator":10,"excluded":0}}}}}`), &stdMap); err != nil {
		t.Fatal(err)
	}
	view := DashboardView(stdMap, nil, nil)
	qual := view["quality"].(map[string]any)
	if qual["complete"] != true || qual["numerator"] != float64(10) || qual["denominator"] != float64(10) {
		t.Fatalf("DashboardView(std json.Unmarshal) = %#v, want complete=true 10/10", qual)
	}

	// 3. Missing or unparseable required integer fields must not emit &0 with complete=true.
	badCountsMap := map[string]any{
		"quality": map[string]any{
			"Q01": map[string]any{
				"math": map[string]any{
					"rate": map[string]any{"value": 1.0, "numerator": "bad", "denominator": 10.5, "excluded": -1},
				},
			},
		},
	}
	dashBad := buildStudioDashboard(badCountsMap, nil, nil)
	if dashBad.Quality.Complete || dashBad.Quality.Reason == nil {
		t.Fatalf("expected Complete=false with reason for unparseable counts, got %+v", dashBad.Quality)
	}
	if len(dashBad.Categories) != 1 ||
		dashBad.Categories[0].Rate.Numerator != nil ||
		dashBad.Categories[0].Rate.Denominator != nil ||
		dashBad.Categories[0].Rate.Excluded != nil {
		t.Fatalf("unparseable counts must remain nil, got %+v", dashBad.Categories)
	}

	// 4. Additional non-hardcoded categories are included in deterministic sorted order after canonical ones.
	customMap := map[string]any{
		"quality": map[string]any{
			"Q01": map[string]any{
				"math":        map[string]any{"rate": map[string]any{"value": 0.9, "numerator": int64(9), "denominator": int64(10), "excluded": int64(0)}},
				"custom_zeta": map[string]any{"rate": map[string]any{"value": 0.5, "numerator": int64(5), "denominator": int64(10), "excluded": int64(0)}},
				"custom_eval": map[string]any{"rate": map[string]any{"value": 0.2, "numerator": int64(2), "denominator": int64(10), "excluded": int64(1)}},
			},
		},
	}
	dashCustom := buildStudioDashboard(customMap, nil, nil)
	if !dashCustom.Quality.Complete || len(dashCustom.Categories) != 3 {
		t.Fatalf("expected 3 complete categories, got complete=%v cats=%+v", dashCustom.Quality.Complete, dashCustom.Categories)
	}
	if dashCustom.Categories[0].ID != "math" || dashCustom.Categories[1].ID != "custom_eval" || dashCustom.Categories[2].ID != "custom_zeta" {
		t.Fatalf("unexpected category order: %+v", dashCustom.Categories)
	}
	if *dashCustom.Quality.Numerator != 16 || *dashCustom.Quality.Denominator != 30 || *dashCustom.Quality.Excluded != 1 {
		t.Fatalf("unexpected totals with custom categories: %d/%d excl=%d", *dashCustom.Quality.Numerator, *dashCustom.Quality.Denominator, *dashCustom.Quality.Excluded)
	}
}

func TestStrictFiniteFloatRejectsNonFinite(t *testing.T) {
	badInputs := []any{
		math.NaN(), math.Inf(1), math.Inf(-1),
		float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)),
		json.Number("NaN"), json.Number("Inf"), json.Number("-Inf"), json.Number("1e999"), json.Number("bad"),
		"1.5", nil, true,
	}
	for _, bad := range badInputs {
		if f, ok := strictFiniteFloat(bad); ok || f != 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			t.Fatalf("strictFiniteFloat(%#v) = (%v, %v), want (0, false)", bad, f, ok)
		}
		if p := optFloat64Ptr(bad); p != nil {
			t.Fatalf("optFloat64Ptr(%#v) = %v, want nil", bad, *p)
		}
	}

	goodInputs := []struct {
		in   any
		want float64
	}{
		{int(7), 7},
		{int64(-3), -3},
		{float64(1.25), 1.25},
		{float32(2.5), 2.5},
		{json.Number("3.5"), 3.5},
	}
	for _, tc := range goodInputs {
		if f, ok := strictFiniteFloat(tc.in); !ok || f != tc.want {
			t.Fatalf("strictFiniteFloat(%#v) = (%v, %v), want (%v, true)", tc.in, f, ok, tc.want)
		}
	}
}
