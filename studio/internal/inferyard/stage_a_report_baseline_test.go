package inferyard

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestStageAStudioReportValidV3PreservesNullMetrics(t *testing.T) {
	t.Run("embedded v3 fixture", func(t *testing.T) {
		report, err := ParseStudioReport(studioReportFixture)
		if err != nil {
			t.Fatalf("ParseStudioReport(fixture) unexpected error: %v", err)
		}
		if report.SchemaVersion != StudioReportSchemaVersion || report.Kind != StudioReportKind {
			t.Fatalf("unexpected header: schema_version=%d kind=%q", report.SchemaVersion, report.Kind)
		}
		if len(report.Runs) != 1 {
			t.Fatalf("expected 1 run, got %d", len(report.Runs))
		}
		run := report.Runs[0]
		if run.Source.RunID != "fixture-run" || run.Source.Path != "/synthetic/run" {
			t.Fatalf("unexpected source: %+v", run.Source)
		}
		if run.Model != "fixture-model" || run.Threads == nil || *run.Threads != 8 || run.ContextSize != nil || run.Diagnostic {
			t.Fatalf("unexpected run metadata: %+v", run)
		}
		if run.Facets.BundleLabel != "zh-core · 1.0" || run.Profile.Engine.Adapter != "prism_llama_server_v1" || run.Profile.Engine.Backend != "metal" {
			t.Fatalf("unexpected facets/engine: %+v %+v", run.Facets, run.Profile.Engine)
		}
		if run.Profile.Title == nil || *run.Profile.Title != "Fixture Model Q4" || run.Profile.Engine.Family != nil {
			t.Fatalf("unexpected profile optional fields: %+v", run.Profile)
		}
		if run.Summary.StopReason != "plan_finished" || *run.Summary.CompletionRate.Numerator != 2 || *run.Summary.CompletionRate.Denominator != 3 {
			t.Fatalf("unexpected summary: %+v", run.Summary)
		}
		d := run.Dashboard
		if *d.Quality.Numerator != 1 || *d.Quality.Denominator != 2 || *d.Quality.Excluded != 1 || d.Quality.Complete || d.Quality.Reason == nil {
			t.Fatalf("unexpected quality: %+v", d.Quality)
		}
		if *d.Latency.SampleCount != 2 || *d.Latency.Excluded != 1 || *d.Latency.Min != 842 || *d.Latency.P50 != 842 || *d.Latency.Max != 1204 {
			t.Fatalf("unexpected measured latency: %+v", d.Latency)
		}
		if d.Latency.P95 != nil {
			t.Fatalf("expected nil p95 below 20 samples, got %v", *d.Latency.P95)
		}
		if d.SampledPeakRSSBytes != nil || d.SampledPeakRSSReason == nil || *d.SampledPeakRSSReason != "no_samples" {
			t.Fatalf("expected nil peak RSS with reason, got val=%v reason=%v", d.SampledPeakRSSBytes, d.SampledPeakRSSReason)
		}
		if d.SampledMinimumAvailableBytes != nil || d.MinimumAvailableReason == nil || *d.MinimumAvailableReason != "no_samples" {
			t.Fatalf("expected nil min available bytes with reason, got val=%v reason=%v", d.SampledMinimumAvailableBytes, d.MinimumAvailableReason)
		}
		if len(run.Requests) != 3 {
			t.Fatalf("expected 3 requests, got %d", len(run.Requests))
		}
		if run.Requests[0].CaseID != "null-case" || run.Requests[0].Quality != nil || run.Requests[0].LatencyMS != nil {
			t.Fatalf("expected failed request null quality/latency, got %+v", run.Requests[0])
		}
		if run.Requests[1].Quality == nil || *run.Requests[1].Quality != "pass" || run.Requests[1].LatencyMS == nil || *run.Requests[1].LatencyMS != 842 {
			t.Fatalf("unexpected completed request: %+v", run.Requests[1])
		}
	})

	t.Run("null unmeasured throughput intervals and machine pointers", func(t *testing.T) {
		raw := studioPatch(t, studioReportFixture, []string{"runs", "0", "threads"}, json.RawMessage("null"))
		raw = studioPatch(t, raw, []string{"runs", "0", "profile", "title"}, json.RawMessage("null"))
		raw = studioPatch(t, raw, []string{"runs", "0", "profile", "engine", "binary_path"}, json.RawMessage("null"))
		raw = studioPatch(t, raw, []string{"runs", "0", "profile", "machine"}, json.RawMessage(`{"cpu":null,"logical_cpus":null,"memory_total_bytes":null}`))
		raw = studioPatch(t, raw, []string{"runs", "0", "dashboard", "throughput"}, json.RawMessage(
			`{"requests_per_second":null,"requests_per_second_reason":"incomplete_run",`+
				`"output_tokens_per_second":null,"output_tokens_per_second_reason":"incomplete_run",`+
				`"goodput_per_second":null,"goodput_per_second_reason":"incomplete_run",`+
				`"decode_tokens_per_second":null,"decode_tokens_per_second_reason":"no_decode_samples"}`,
		))
		raw = studioPatch(t, raw, []string{"runs", "0", "dashboard", "output_block_intervals"}, json.RawMessage(
			`{"interval_count":0,"request_count":0,"min":null,"p50":null,"p95":null,"p95_reason":"insufficient_samples","max":null,"reason":"no_intervals"}`,
		))

		report, err := ParseStudioReport(raw)
		if err != nil {
			t.Fatalf("ParseStudioReport(null optional metrics) unexpected error: %v", err)
		}
		run := report.Runs[0]
		if run.Threads != nil || run.Profile.Title != nil || run.Profile.Engine.BinaryPath != nil {
			t.Fatalf("expected nil run/profile pointers, got threads=%v title=%v bin=%v", run.Threads, run.Profile.Title, run.Profile.Engine.BinaryPath)
		}
		if run.Profile.Machine.CPU != nil || run.Profile.Machine.LogicalCPUs != nil || run.Profile.Machine.MemoryTotalBytes != nil {
			t.Fatalf("expected nil machine pointers, got %+v", run.Profile.Machine)
		}
		tp := run.Dashboard.Throughput
		if tp == nil || tp.RequestsPerSecond != nil || tp.OutputTokensPerSecond != nil || tp.GoodputPerSecond != nil || tp.DecodeTokensPerSecond != nil {
			t.Fatalf("expected nil unmeasured throughput pointers, got %+v", tp)
		}
		if tp.DecodeTokensPerSecondReason == nil || *tp.DecodeTokensPerSecondReason != "no_decode_samples" {
			t.Fatalf("expected decode reason preserved, got %+v", tp)
		}
		iv := run.Dashboard.OutputBlockIntervals
		if iv == nil || iv.IntervalCount != 0 || iv.Min != nil || iv.P50 != nil || iv.P95 != nil || iv.Max != nil {
			t.Fatalf("expected nil unmeasured interval quantiles, got %+v", iv)
		}
		if iv.P95Reason == nil || *iv.P95Reason != "insufficient_samples" || iv.Reason == nil || *iv.Reason != "no_intervals" {
			t.Fatalf("expected interval missing reasons preserved, got %+v", iv)
		}
	})
}

func TestStageAStudioReportRejectsDuplicateJSONKeys(t *testing.T) {
	cases := map[string]struct {
		target      string
		replacement string
	}{
		"duplicate top-level schema_version": {
			target:      `"schema_version": 3,`,
			replacement: `"schema_version": 3, "schema_version": 3,`,
		},
		"duplicate nested source run_id": {
			target:      `"run_id": "fixture-run",`,
			replacement: `"run_id": "fixture-run", "run_id": "fixture-run",`,
		},
		"duplicate nested latency sample_count": {
			target:      `"sample_count": 2,`,
			replacement: `"sample_count": 2, "sample_count": 2,`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if !bytes.Contains(studioReportFixture, []byte(tc.target)) {
				t.Fatalf("fixture does not contain target %q", tc.target)
			}
			raw := bytes.Replace(studioReportFixture, []byte(tc.target), []byte(tc.replacement), 1)
			_, err := ParseStudioReport(raw)
			if err == nil {
				t.Fatal("duplicate JSON key was accepted")
			}
			if !strings.Contains(err.Error(), "duplicate JSON key") {
				t.Fatalf("expected duplicate JSON key error, got %q", err.Error())
			}
		})
	}
}

func TestStageAStudioReportRejectsInvalidUTF8(t *testing.T) {
	cases := map[string][]byte{
		"invalid 0xff 0xfe bytes": bytes.Replace(
			studioReportFixture,
			[]byte("fixture-model"),
			append([]byte("fixture-"), 0xff, 0xfe),
			1,
		),
		"truncated multibyte sequence": bytes.Replace(
			studioReportFixture,
			[]byte("Fixture CPU"),
			append([]byte("CPU-"), 0xc3, 0x28),
			1,
		),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseStudioReport(raw)
			if err == nil {
				t.Fatal("invalid UTF-8 payload was accepted")
			}
			if !strings.Contains(err.Error(), "invalid UTF-8") {
				t.Fatalf("expected invalid UTF-8 error, got %q", err.Error())
			}
		})
	}
}

func TestStageAStudioReportRejectsTrailingGarbage(t *testing.T) {
	cases := map[string][]byte{
		"trailing plain text":  append(bytes.Clone(studioReportFixture), []byte(" garbage")...),
		"trailing json object": append(bytes.Clone(studioReportFixture), []byte("\n{\"extra\":1}")...),
		"trailing number":      append(bytes.Clone(studioReportFixture), []byte(" 42")...),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseStudioReport(raw)
			if err == nil {
				t.Fatal("trailing garbage after root JSON object was accepted")
			}
			if !strings.Contains(err.Error(), "trailing JSON") {
				t.Fatalf("expected trailing JSON error, got %q", err.Error())
			}
		})
	}
}
