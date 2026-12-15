package reporting

import (
	"context"
	"strconv"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const publicPolicy = "public-summary.v5"

var (
	publicLimitsList = []string{
		"candidate_summary_only_not_full_evidence_package",
		"integrity_hashes_are_not_source_authentication",
		"raw_evidence_required_for_independent_score_recomputation",
		"no_performance_comparison_or_automatic_recommendation",
	}

	publicOmitted = []string{
		"local_paths",
		"endpoint_and_credentials",
		"process_and_host_identifiers",
		"raw_prompts_answers_and_events",
		"free_text_labels_and_notes",
		"source_file_references",
		"unreviewed_metric_labels_and_sensor_source_text",
		"absolute_sample_clocks_and_raw_request_identifiers",
	}
)

const publicInstructions = `# Public candidate summary

This package is generated locally. No upload or publication is performed.
Verify with: inferyard verify --path PACKAGE_DIRECTORY

Match engine, template, bundle and scorer hashes in candidate.json before
reproduction. Obtain those artifacts separately; the package contains no model,
prompts, answers, credentials, endpoint, local paths or raw execution evidence.
Use the numeric recipe with your own local paths, endpoint and bound service PID.
Freeze a new plan, preflight the service and run the same approved bundle. Preserve
failed requests in denominators. This summary does not replace the frozen plan or
the original raw evidence and cannot independently reproduce the original scores.

redactions.json enumerates omitted sections. manifest.json hashes every payload.
Hashes detect changes, not publisher identity or truth of model measurements.

## Reproduction conditions

The reproduction section includes cache/reasoning mode, power policy, execution and telemetry settings, workload timing, order and budgets, and the frozen goodput thresholds when the experiment declared them. Absence means no thresholds were preregistered, not a default. case_order uses zero-based indices into the hash-matched bundle; verify each case_sha256 using canonical JSON before running.

locally_required_sha256 lists redacted values that must be supplied from local artifacts. Null policy labels mean undisclosed/unknown, not default. A missing safety section means no periodic safety policy was frozen. Do not treat this as a ready-to-run configuration or infer equivalence when any required local value is unavailable.

## Local binding check

Run: inferyard verify --path PACKAGE_DIRECTORY --config LOCAL_CONFIG

Model/template paths and loopback host/port can change. The portable startup fingerprint retains all other arguments and their order; duplicate local bindings are rejected. Artifact hashes remain bound separately. This checks declared configuration only, not artifact bytes or a running service. A match still requires a new frozen plan and runtime preflight.

## Freeze the reproduced workload

Run: inferyard public plan --run PACKAGE_DIRECTORY --config LOCAL_CONFIG --out NEW_PRIVATE_DIRECTORY

This creates a private input snapshot and frozen/plan.json, with all repeats and exact per-repeat case orders for the selected workload. Other workloads from the original experiment are not included. No generation is performed. Local model files, service preparation and live preflight are still required; run the frozen plan only after those checks. The private output contains local configuration and task text; it is not a public package.

## Public metric observations

metrics preserves every source observation and numeric value, null, denominator, sample count and exclusion. Text descriptors contain value, sha256 and redacted; unknown labels and sensor paths are hashed, never silently combined. A redacted missing reason is distinct from no missing reason. Request/workload identities are hashed; absolute clocks and raw evidence references are omitted. Hashes are linkable and do not guarantee anonymity. Source eligibility does not authorize public performance comparisons. Source-backed verification requires original evidence.
`

// PublicLimits returns a fresh copy of the 4 standard public candidate package limitations,
// matching cli/src/inferyard/reporting/public_package.py:LIMITS.
func PublicLimits() []string {
	return append([]string(nil), publicLimitsList...)
}

func publicProjection(data *analysis.TrialData, policy string) (map[string]any, error) {
	if err := evidence.RequireVersion(
		map[string]any{"policy": policy}, "policy", []any{publicPolicy}, "public-summary",
	); err != nil {
		return nil, err
	}
	cfg, summary := data.Config, data.Summary
	if evidence.IsLocalConfig(cfg) {
		return nil, evidence.NewEvidenceError("local_engine_public_export_not_supported")
	}
	countsSrc := asMap(summary["counts"])
	counts := make(map[string]any, 6)
	for _, k := range []string{"planned", "completed", "failed", "invalid", "cancelled", "not_executed"} {
		nv, err := publicNumber(countsSrc[k])
		if err != nil {
			return nil, err
		}
		counts[k] = nv
	}
	q01 := asMap(asMap(summary["quality"])["Q01"])
	quality := make(map[string]any)
	for _, cat := range []string{"instruction", "extraction", "qa", "math", "classification", "structured", "os_windows", "os_linux", "os_macos"} {
		catObj := asMap(q01[cat])
		if catObj == nil {
			continue
		}
		rate := asMap(catObj["rate"])
		qRow := make(map[string]any, 4)
		for _, k := range []string{"numerator", "denominator", "excluded", "value"} {
			nv, err := publicNumber(rate[k])
			if err != nil {
				return nil, err
			}
			qRow[k] = nv
		}
		quality[cat] = qRow
	}
	srcManifestSHA, err := publicDigest(data.SourceRef["manifest_sha256"])
	if err != nil {
		return nil, err
	}
	engineSHA, err := publicDigest(asMap(cfg["engine"])["binary_sha256"])
	if err != nil {
		return nil, err
	}
	templateSHA, err := publicDigest(asMap(cfg["model"])["template_sha256"])
	if err != nil {
		return nil, err
	}
	bundleSHA, err := publicDigest(data.Selection["bundle_sha256"])
	if err != nil {
		return nil, err
	}
	scorerSHA, err := publicDigest(data.Selection["scorer_sha256"])
	if err != nil {
		return nil, err
	}
	genRecipe := make(map[string]any, 8)
	genCfg := asMap(cfg["generation"])
	for _, k := range []string{
		"seed", "temperature", "top_k", "top_p", "min_p", "max_tokens", "presence_penalty", "repeat_penalty",
	} {
		nv, err := publicNumber(genCfg[k])
		if err != nil {
			return nil, err
		}
		genRecipe[k] = nv
	}
	condRecipe := make(map[string]any, 4)
	condCfg := asMap(cfg["conditions"])
	for _, k := range []string{"threads", "threads_batch", "context_size", "slots"} {
		nv, err := publicNumber(condCfg[k])
		if err != nil {
			return nil, err
		}
		condRecipe[k] = nv
	}
	repro, err := reproductionRecipe(data)
	if err != nil {
		return nil, err
	}
	metrics, err := projectMetrics(asMapSlice(summary["metric_observations"]))
	if err != nil {
		return nil, err
	}
	verIdx := strings.LastIndex(policy, "v")
	fmtVer, err := strconv.Atoi(policy[verIdx+1:])
	if err != nil {
		return nil, evidence.NewEvidenceError("public_policy_mismatch")
	}
	scopeComplete, okSC := summary["scope_complete"].(bool)
	candidate := map[string]any{
		"format_version":         fmtVer,
		"policy":                 policy,
		"source_manifest_sha256": srcManifestSHA,
		"identities": map[string]any{
			"engine_sha256":   engineSHA,
			"template_sha256": templateSHA,
			"bundle_sha256":   bundleSHA,
			"scorer_sha256":   scorerSHA,
		},
		"recipe": map[string]any{
			"generation": genRecipe,
			"conditions": condRecipe,
		},
		"scope_complete": okSC && scopeComplete,
		"counts":         counts,
		"quality_Q01":    quality,
		"limitations":    PublicLimits(),
		"reproduction":   repro,
		"metrics":        metrics,
	}
	candDigest, err := canonicalDigest(candidate)
	if err != nil {
		return nil, err
	}
	candidate["candidate_id"] = "candidate-" + candDigest[:32]
	return candidate, nil
}

func publicPayloads(candidate map[string]any) (map[string][]byte, error) {
	candBytes, err := canonicaljson.MarshalCompact(candidate)
	if err != nil {
		return nil, err
	}
	redBytes, err := canonicaljson.MarshalCompact(map[string]any{
		"policy":           candidate["policy"],
		"omitted_sections": append([]string(nil), publicOmitted...),
	})
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		"candidate.json":  candBytes,
		"redactions.json": redBytes,
		"REPRODUCE.md":    []byte(publicInstructions),
	}, nil
}

// WritePublicPackage writes a redacted local public-summary.v5 package from a sealed trial run
// and returns its manifest map, matching cli/src/inferyard/reporting/public_package.py:write_public.
func WritePublicPackage(ctx context.Context, runDir, outDir string) (map[string]any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	td, err := analysis.ComparisonInput(runDir, false)
	if err != nil {
		return nil, err
	}
	candidate, err := publicProjection(td, publicPolicy)
	if err != nil {
		return nil, err
	}
	files, err := publicPayloads(candidate)
	if err != nil {
		return nil, err
	}
	fileHashes := make(map[string]any, len(files))
	for name, content := range files {
		fileHashes[name] = evidence.SHA256Bytes(content)
	}
	manifest := map[string]any{
		"policy":       publicPolicy,
		"candidate_id": candidate["candidate_id"],
		"files":        fileHashes,
	}
	manifestBytes, err := canonicaljson.MarshalCompact(manifest)
	if err != nil {
		return nil, err
	}
	allFiles := make(map[string][]byte, len(files)+1)
	for name, content := range files {
		allFiles[name] = content
	}
	allFiles["manifest.json"] = manifestBytes
	if err := WriteFiles(outDir, []string{td.Root}, allFiles); err != nil {
		return nil, err
	}
	return manifest, nil
}
