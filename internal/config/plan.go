package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const defaultScorerVersion = "phase2.v3"

var (
	defaultPlanLimitations = []any{
		"live_identity_and_capability_checks_required",
		"template_token_budget_requires_live_preflight",
		"operator_service_preparation_time_excluded",
		"overhead_is_a_declared_budget_not_a_measured_prediction",
	}
	experimentIDSanitizeRe = regexp.MustCompile(`[^A-Za-z0-9_.:-]+`)
)

func DefaultDefinitionVersions() map[string]any {
	return map[string]any{"measurement": "phase2.v1", "scoring": defaultScorerVersion, "comparison": "phase2.v1"}
}

func FixedSerialExecution() map[string]any {
	return map[string]any{"concurrency": int64(1), "automatic_retries": int64(0), "order": "fixed", "seed": nil, "service_transition": "operator_verified"}
}

func LocalSafety(safety map[string]any) map[string]any {
	out := deepCopyMap(safety)
	if out == nil {
		out = map[string]any{}
	}
	out["max_external_cpu_percent"] = nil
	return out
}

func RequireBundleReview(bundle map[string]any) error {
	_, err := validateBundleForPlan(bundle)
	return err
}

// PlanHash computes the canonical SHA-256 hex digest of plan with plan_sha256 stripped.
func PlanHash(plan map[string]any) (string, error) {
	if plan == nil {
		return "", planContractErr("plan", "invalid type or non-finite number")
	}
	payload := make(map[string]any, len(plan))
	for k, v := range plan {
		if k != "plan_sha256" {
			payload[k] = v
		}
	}
	return canonicaljson.Digest(payload, false)
}

func workloadBudgetNums(workload map[string]any) (int64, pyNum, pyNum, error) {
	proto, ok := asMap(workload["protocol"])
	if !ok {
		return 0, pyNum{}, pyNum{}, planContractErr("workload.protocol", "invalid type or non-finite number")
	}
	var limit int64
	if proto["kind"] == "fixed" {
		cases, _ := asSlice(proto["case_ids"])
		limit = int64(len(cases))
	} else {
		limit, _ = asInt64(proto["max_requests"])
	}
	timeout, ok1 := toPyNum(workload["timeout_seconds"])
	overhead, ok2 := toPyNum(workload["overhead_budget_seconds"])
	if !ok1 {
		return 0, pyNum{}, pyNum{}, planContractErr("workload.timeout_seconds", "invalid type or non-finite number")
	}
	if !ok2 {
		return 0, pyNum{}, pyNum{}, planContractErr("workload.overhead_budget_seconds", "invalid type or non-finite number")
	}
	reqSec := mulPyNum(pyNum{i: limit, f: float64(limit)}, timeout)
	activeSec := reqSec
	if proto["kind"] != "fixed" {
		dur, okD := toPyNum(proto["duration_seconds"])
		drain, okDr := toPyNum(proto["drain_timeout_seconds"])
		if !okD || !okDr {
			return 0, pyNum{}, pyNum{}, planContractErr("workload.protocol", "invalid type or non-finite number")
		}
		activeSec = addPyNum(dur, drain)
	}
	return limit, reqSec, addPyNum(activeSec, overhead), nil
}

// WorkloadBudget mirrors contracts/plan_math.py:workload_budget.
func WorkloadBudget(workload map[string]any) (int64, any, any, error) {
	lim, req, tot, err := workloadBudgetNums(workload)
	if err != nil {
		return 0, nil, nil, err
	}
	return lim, req.toAny(), tot.toAny(), nil
}

// ComparisonOverhead computes the declared trial overhead budget in seconds.
func ComparisonOverhead(cfg map[string]any, count int) (any, error) {
	n, err := comparisonOverheadNum(cfg, int64(count))
	if err != nil {
		return nil, err
	}
	return n.toAny(), nil
}

func comparisonOverheadNum(cfg map[string]any, count int64) (pyNum, error) {
	ex, ok := asMap(cfg["execution"])
	if !ok {
		return pyNum{}, planContractErr("config.execution", "required field missing")
	}
	tel, ok := asMap(cfg["telemetry"])
	if !ok {
		return pyNum{}, planContractErr("config.telemetry", "required field missing")
	}
	warmup, ok := asInt64(ex["warmup_count"])
	if !ok || !isStrictInt(ex["warmup_count"]) {
		return pyNum{}, planContractErr("config.execution.warmup_count", "invalid type or non-finite number")
	}
	timeout, okT := toPyNum(ex["timeout_seconds"])
	idleWait, okI := toPyNum(ex["idle_wait_seconds"])
	baseline, okB := toPyNum(tel["baseline_seconds"])
	if !okT {
		return pyNum{}, planContractErr("config.execution.timeout_seconds", "invalid type or non-finite number")
	}
	if !okI {
		return pyNum{}, planContractErr("config.execution.idle_wait_seconds", "invalid type or non-finite number")
	}
	if !okB {
		return pyNum{}, planContractErr("config.telemetry.baseline_seconds", "invalid type or non-finite number")
	}
	aux := 2 + warmup
	idle := count + aux + 1
	return addPyNum(addPyNum(mulPyNum(pyNum{i: aux, f: float64(aux)}, timeout), mulPyNum(pyNum{i: idle, f: float64(idle)}, idleWait)), baseline), nil
}

func validateBundleForPlan(bundle map[string]any) ([]byte, error) {
	if bundle == nil || !isStrictInt(bundle["schema_version"]) {
		return nil, planContractErr("bundle.schema_version", "unsupported schema version; explicit migration required")
	}
	if iv, ok := asInt64(bundle["schema_version"]); !ok || iv != SchemaVersion {
		return nil, planContractErr("bundle.schema_version", "unsupported schema version; explicit migration required")
	}
	raw, err := canonicaljson.MarshalCompact(bundle)
	if err != nil {
		return nil, planContractErr("bundle", "invalid type or non-finite number")
	}
	if _, err := bundles.ValidateBundleBytes(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func newUUIDv4Hex() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	b[6], b[8] = (b[6]&0x0f)|0x40, (b[8]&0x3f)|0x80
	return hex.EncodeToString(b[:]), nil
}

func normalizeIntValue(v any) any {
	if isStrictInt(v) {
		if iv, ok := asInt64(v); ok {
			return iv
		}
	}
	return deepCopyValue(v)
}

func buildFixedWorkloadDef(wid, cfgPath, cfgSHA, bndPath, bndSHA string, cfg, bundle map[string]any, caseIDs []string) (map[string]any, int64, pyNum, error) {
	limit := int64(len(caseIDs))
	overhead, err := comparisonOverheadNum(cfg, limit)
	if err != nil {
		return nil, 0, pyNum{}, err
	}
	timeout, ok := toPyNum(asMapOrEmpty(cfg["execution"])["timeout_seconds"])
	if !ok {
		return nil, 0, pyNum{}, planContractErr("config.execution.timeout_seconds", "invalid type or non-finite number")
	}
	purpose := "quality"
	if stringVal(bundle["task_protocol"]) == "performance" {
		purpose = "performance"
	}
	def := map[string]any{
		"workload_id": wid, "purpose": purpose,
		"config": map[string]any{"path": cfgPath, "sha256": cfgSHA},
		"bundle": map[string]any{"path": bndPath, "sha256": bndSHA},
		"protocol": map[string]any{"kind": "fixed", "case_ids": stringSliceToAny(caseIDs)},
		"repeats": int64(1), "timeout_seconds": timeout.toAny(), "overhead_budget_seconds": overhead.toAny(),
		"input_target_tokens": nil, "output_budget_tokens": normalizeIntValue(asMapOrEmpty(cfg["generation"])["max_tokens"]),
	}
	return def, limit, addPyNum(mulPyNum(pyNum{i: limit, f: float64(limit)}, timeout), overhead), nil
}

// CompilePlan compiles an experiment document into a verified trial plan.
func CompilePlan(experiment map[string]any) (map[string]any, error) {
	if err := requireInput(experiment, "experiment"); err != nil {
		return nil, err
	}
	if err := validateExperimentDocument(experiment); err != nil {
		return nil, err
	}
	workloads, _ := asSlice(experiment["workloads"])
	if experiment["capacity_stop"] != nil {
		for _, rw := range workloads {
			w := asMapOrEmpty(rw)
			if asMapOrEmpty(w["protocol"])["kind"] != "fixed" || w["purpose"] != "performance" || w["input_target_tokens"] == nil {
				return nil, planContractErr("experiment.capacity_stop", "requires fixed performance length workloads")
			}
		}
	}
	maxReqs, _ := asInt64(asMapOrEmpty(experiment["budget"])["max_requests"])
	ex := asMapOrEmpty(experiment["execution"])
	orderMode, expID := stringVal(ex["order"]), stringVal(experiment["experiment_id"])
	seedInt, _ := asInt64(ex["seed"])

	trials := make([]any, 0)
	var entries, sumReqLimit int64
	var sumReqSec, sumTotSec pyNum
	for _, rw := range workloads {
		w := asMapOrEmpty(rw)
		wid := stringVal(w["workload_id"])
		repeats, _ := asInt64(w["repeats"])
		cases, _ := stringSlice(asMapOrEmpty(w["protocol"])["case_ids"])
		var explicitOrders [][]string
		if rawExp := w["repeat_case_orders"]; rawExp != nil {
			sl, _ := asSlice(rawExp)
			if int64(len(sl)) != repeats {
				return nil, planContractErr("experiment.workloads.repeat_case_orders", "one exact permutation per repeat required")
			}
			sortedCases := slices.Clone(cases)
			sort.Strings(sortedCases)
			explicitOrders = make([][]string, len(sl))
			for idx, ro := range sl {
				ord, ok := stringSlice(ro)
				sortedOrd := slices.Clone(ord)
				sort.Strings(sortedOrd)
				if !ok || !slices.Equal(sortedOrd, sortedCases) {
					return nil, planContractErr("experiment.workloads.repeat_case_orders", "one exact permutation per repeat required")
				}
				explicitOrders[idx] = ord
			}
		}
		entries += int64(len(cases)) * repeats
		if entries > 100_000 {
			return nil, planContractErr("experiment.workloads", "plan case expansion limit exceeded")
		}
		limit, reqSec, totSec, err := workloadBudgetNums(w)
		if err != nil {
			return nil, err
		}
		if sumReqLimit+limit*repeats > maxReqs {
			return nil, planContractErr("experiment.budget.max_requests", "request budget exceeded")
		}
		if int64(len(trials))+repeats > 10_000 {
			return nil, planContractErr("experiment.workloads.repeats", "plan expansion limit exceeded")
		}
		for rep := int64(0); rep < repeats; rep++ {
			key := fmt.Sprintf("%s:%s:%d", expID, wid, rep)
			order := slices.Clone(cases)
			if explicitOrders != nil {
				order = slices.Clone(explicitOrders[rep])
			} else if orderMode == "seeded" {
				seedSum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", seedInt, key)))
				pySeededShuffle(seedSum[:], order)
			}
			idSum := sha256.Sum256([]byte(key))
			trials = append(trials, map[string]any{
				"trial_id": "trial-" + hex.EncodeToString(idSum[:])[:32], "workload_id": wid, "repeat_index": rep,
				"case_order": stringSliceToAny(order), "request_limit": limit,
				"request_budget_seconds": reqSec.toAny(), "total_budget_seconds": totSec.toAny(),
				"requires_service_handoff": true,
			})
			sumReqLimit += limit
			sumReqSec, sumTotSec = addPyNum(sumReqSec, reqSec), addPyNum(sumTotSec, totSec)
		}
	}
	return sealAndValidatePlan(map[string]any{
		"schema_version": int64(SchemaVersion), "plan_sha256": strings.Repeat("0", 64),
		"experiment": deepCopyMap(experiment), "runtime_bindings": []any{}, "trials": trials,
		"request_limit": sumReqLimit, "request_budget_seconds": sumReqSec.toAny(),
		"total_budget_seconds": sumTotSec.toAny(), "limitations": deepCopyValue(defaultPlanLimitations),
	})
}

func sealAndValidatePlan(plan map[string]any) (map[string]any, error) {
	digest, err := PlanHash(plan)
	if err != nil {
		return nil, err
	}
	plan["plan_sha256"] = digest
	if err := evidence.RequireCore(plan, "plan"); err != nil {
		return nil, err
	}
	if err := evidence.RequireCore(plan["experiment"], "experiment"); err != nil {
		return nil, err
	}
	return plan, validatePlanDocument(plan)
}

// CompileSinglePlan freezes an in-memory single-service workload into a trial plan.
func CompileSinglePlan(cfg, bundle map[string]any, experimentID string) (map[string]any, error) {
	if err := validateConfigDocument("config", cfg); err != nil {
		return nil, err
	}
	cfgBytes, err := canonicaljson.MarshalCompact(cfg)
	if err != nil {
		return nil, planContractErr("config", "invalid type or non-finite number")
	}
	bundleBytes, err := validateBundleForPlan(bundle)
	if err != nil {
		return nil, err
	}
	rawCases, _ := asSlice(bundle["cases"])
	caseIDs := make([]string, len(rawCases))
	for i, rc := range rawCases {
		caseIDs[i] = stringVal(asMapOrEmpty(rc)["case_id"])
	}
	workload, count, maxWall, err := buildFixedWorkloadDef("single", "config.frozen.json", evidence.SHA256Bytes(cfgBytes), "bundle.json", evidence.SHA256Bytes(bundleBytes), cfg, bundle, caseIDs)
	if err != nil {
		return nil, err
	}
	if experimentID == "" {
		u, err := newUUIDv4Hex()
		if err != nil {
			return nil, err
		}
		experimentID = "single-" + u
	}
	outCfg := asMapOrEmpty(cfg["output"])
	experiment := map[string]any{
		"schema_version": int64(SchemaVersion), "experiment_id": experimentID, "name": "Single service measurement",
		"definition_versions": DefaultDefinitionVersions(), "execution": FixedSerialExecution(),
		"comparison": map[string]any{"mode": "side-by-side", "factor": nil},
		"budget":     map[string]any{"max_requests": count, "max_wall_seconds": maxWall.toAny(), "min_disk_bytes": normalizeIntValue(outCfg["min_disk_bytes"]), "min_available_memory_bytes": normalizeIntValue(outCfg["min_available_memory_bytes"])},
		"workloads":  []any{workload},
	}
	if IsLocalConfig(cfg) {
		experiment["safety"] = LocalSafety(asMapOrEmpty(cfg["safety"]))
	}
	if envAdm, exists := asMapOrEmpty(cfg["conditions"])["environment_admission"]; exists {
		experiment["environment_admission"] = deepCopyValue(envAdm)
	}
	return CompilePlan(experiment)
}

func freezeSideConfig(orig map[string]any, bundleRel string) (map[string]any, []byte, string, error) {
	cfgCopy := deepCopyMap(orig)
	if cfgBundle, ok := asMap(cfgCopy["bundle"]); ok {
		cfgBundle["path"] = bundleRel
	}
	if cfgExec, ok := asMap(cfgCopy["execution"]); ok {
		cfgExec["require_fresh_process"] = true
	}
	payload, err := canonicaljson.MarshalCompact(cfgCopy)
	if err != nil {
		return nil, nil, "", err
	}
	return cfgCopy, payload, evidence.SHA256Bytes(payload), nil
}

func deriveExperimentID(override string, hasOverride bool, defaultID string) (string, error) {
	if hasOverride || override != "" {
		if !identifierRe.MatchString(override) {
			return "", planContractErr("compare_plan.experiment_id", "invalid experiment id")
		}
		return override, nil
	}
	if len(defaultID) > 128 {
		return defaultID[:128], nil
	}
	return defaultID, nil
}

func stageExperimentAndWrite(prefix, expName string, files map[string][]byte, experiment map[string]any, origin, destination string, verify func(*FrozenPlan) error) (map[string]any, error) {
	tmpDir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	root := filepath.Join(tmpDir, "source")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	for name, raw := range files {
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o644); err != nil {
			return nil, err
		}
	}
	expBytes, err := canonicaljson.MarshalCompact(experiment)
	if err != nil {
		return nil, err
	}
	sourcePath := filepath.Join(root, expName)
	if err := os.WriteFile(sourcePath, expBytes, 0o644); err != nil {
		return nil, err
	}
	if verify != nil {
		previewDir := filepath.Join(tmpDir, "plan")
		if _, err := WritePlan(sourcePath, previewDir, origin); err != nil {
			return nil, err
		}
		fp, err := ReadFrozenPlan(filepath.Join(previewDir, "plan.json"))
		if err != nil {
			return nil, err
		}
		if err := verify(fp); err != nil {
			return nil, err
		}
		if destination == "" {
			return fp.Plan, nil
		}
	}
	if destination == "" {
		plan, _, err := PreparePlan(sourcePath, origin)
		return plan, err
	}
	return WritePlan(sourcePath, destination, origin)
}
