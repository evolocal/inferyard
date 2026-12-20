package analysis

import (
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func sealTestTrialWithStartupParams(
	t *testing.T,
	root string,
	runID string,
	cfg map[string]any,
	startupObs map[string]any,
) *TrialData {
	t.Helper()
	zeroHash := strings.Repeat("a", 64)
	fullCfg := map[string]any{
		"schema_version": evidence.SchemaVersion,
		"engine":         cfg["engine"],
		"conditions":     cfg["conditions"],
		"model":          map[string]any{"display_name": "unit-model"},
		"generation":     map[string]any{"max_tokens": 16, "temperature": 0.0},
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: root,
		RunID:      runID,
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "experiment_id": "exp-unit",
			"trial_id": "trial-unit", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan: map[string]any{
			"schema_version": evidence.SchemaVersion, "plan_sha256": zeroHash,
			"experiment": map[string]any{"experiment_id": "exp-unit"},
		},
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "trial-unit",
			"case_ids": []string{"case-0"}, "scorer_sha256": zeroHash,
		},
		Config: fullCfg,
		Bundle: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"cases":          []any{map[string]any{"case_id": "case-0"}},
		},
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(%s): %v", runID, err)
	}
	if startupObs != nil {
		if err := j.Observe("startup_parameters", "pre_idle", "", startupObs); err != nil {
			t.Fatalf("Observe startup_parameters(%s): %v", runID, err)
		}
	}
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal(%s): %v", runID, err)
	}
	ev, err := evidence.LoadTrialEvidence(j.Dir(), evidence.LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(%s): %v", runID, err)
	}
	return &TrialData{Config: fullCfg, Evidence: ev}
}

func TestBlockTuningComparisonProjectsSealedMLXTuningParams(t *testing.T) {
	root := t.TempDir()
	mlxCfg := map[string]any{
		"engine": map[string]any{
			"family":  "mlx-lm",
			"adapter": evidence.LocalAdapter,
			"startup_args": []any{
				"/tmp/mlx_server.py", "--model", "/models/qwen4", "--max-model-len", "32768",
				"--kv-bits", "4", "--kv-group-size", "64", "--quantized-kv-start", "0", "--prefill-step-size", "1024",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	mlxCaps := map[string]any{
		"endpoints": map[string]any{
			"/version": map[string]any{
				"available": true,
				"body":      `{"version":"0.32.2","max_model_len":32768,"verified_tuning":{"kv_bits":4,"kv_group_size":64,"quantized_kv_start":0}}`,
			},
		},
	}
	mlxStartup := evidence.VerifyStartupParameters(mlxCfg, mlxCaps, "")
	omlxCfg := map[string]any{
		"engine": map[string]any{
			"family":       "omlx",
			"adapter":      evidence.LocalAdapter,
			"startup_args": []any{"serve", "--model-dir", "/models/qwen4", "--no-cache"},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}

	left := sealTestTrialWithStartupParams(t, root, "run-mlx", mlxCfg, mlxStartup)
	right := sealTestTrialWithStartupParams(t, root, "run-omlx", omlxCfg, nil)

	rows, scope, err := blockTuningComparison(left, right)
	if err != nil {
		t.Fatalf("blockTuningComparison err = %v", err)
	}
	if scope != "product_configuration" {
		t.Fatalf("scope = %q, want product_configuration", scope)
	}

	byKey := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		byKey[asString(row["key"])] = row
	}
	for _, key := range []string{"kv_bits", "kv_group_size", "quantized_kv_start"} {
		row := byKey[key]
		if len(row) == 0 {
			t.Fatalf("missing MLX tuning row %q", key)
		}
		if row["status"] != "unknown" {
			t.Fatalf("row %q status = %v, want unknown", key, row["status"])
		}
		lSide := asMap(row["left"])
		rSide := asMap(row["right"])
		if lSide["value"] == nil || lSide["source"] != "http_version" || lSide["verification"] != "verified" || lSide["missing_reason"] != nil {
			t.Fatalf("left side for %q = %#v, want verified http_version value", key, lSide)
		}
		if rSide["value"] != nil || rSide["missing_reason"] != "omlx_load_parameters_not_exposed" {
			t.Fatalf("right side for %q = %#v, want nil/omlx_load_parameters_not_exposed", key, rSide)
		}
	}

	// prefill_step_size was requested but absent from verified_tuning -> must remain nil/unverified.
	prefillRow := byKey["prefill_step_size"]
	lPrefill := asMap(prefillRow["left"])
	if lPrefill["value"] != nil || lPrefill["verification"] != "unverified" || lPrefill["requested"] != "1024" || lPrefill["missing_reason"] != "startup_parameter_unverified" {
		t.Fatalf("unverified prefill_step_size left = %#v", lPrefill)
	}
	if prefillRow["status"] != "unknown" {
		t.Fatalf("prefill_step_size status = %v, want unknown", prefillRow["status"])
	}

	// Non-configured max_kv_size stays present for MLX comparisons with nil on both sides.
	maxKVRow := byKey["max_kv_size"]
	if len(maxKVRow) == 0 || asMap(maxKVRow["left"])["value"] != nil || maxKVRow["status"] != "unknown" {
		t.Fatalf("max_kv_size row = %#v", maxKVRow)
	}

	// Summary reflects verified & unverified counts from sealed observations.
	summary, hasMismatch := summarizeStartupVerification([]*TrialData{left, right})
	if hasMismatch || summary == nil {
		t.Fatalf("summarizeStartupVerification = (%#v, %v), want non-nil and no mismatch", summary, hasMismatch)
	}
	if got, _ := strictInt(summary["verified_count"]); got != 4 {
		t.Fatalf("verified_count = %d, want 4 (%#v)", got, summary)
	}
	if got, _ := strictInt(summary["unverified_count"]); got != 1 {
		t.Fatalf("unverified_count = %d, want 1 (%#v)", got, summary)
	}
}
