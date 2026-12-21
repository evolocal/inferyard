package config

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const defaultScorerVersion = "phase2.v3"

var (
	defaultPlanLimitations = []any{"live_identity_and_capability_checks_required", "template_token_budget_requires_live_preflight", "operator_service_preparation_time_excluded", "overhead_is_a_declared_budget_not_a_measured_prediction"}
	experimentIDSanitizeRe = regexp.MustCompile(`[^A-Za-z0-9_.:-]+`)
)

func DefaultDefinitionVersions() map[string]any {
	return map[string]any{"measurement": "phase2.v1", "scoring": defaultScorerVersion, "comparison": "phase2.v1"}
}
func FixedSerialExecution() map[string]any {
	return map[string]any{"concurrency": int64(1), "automatic_retries": int64(0), "order": "fixed", "seed": nil, "service_transition": "operator_verified"}
}
func RequireBundleReview(bundle map[string]any) error {
	_, err := validateBundleForPlan(bundle)
	return err
}
func LocalSafety(safety map[string]any) map[string]any {
	out := deepCopyMap(safety)
	if out == nil {
		out = map[string]any{}
	}
	out["max_external_cpu_percent"] = nil
	return out
}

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

func verifyPlanHash(plan map[string]any) error {
	if want, err := PlanHash(plan); err != nil || !isHex64(plan["plan_sha256"]) || plan["plan_sha256"] != want {
		return evidence.NewEvidenceError("plan_content_hash_mismatch")
	}
	return nil
}

func workloadBudgetNums(workload map[string]any) (int64, pyNum, pyNum, error) {
	proto, ok := asMap(workload["protocol"])
	if !ok {
		return 0, pyNum{}, pyNum{}, planContractErr("workload.protocol", "invalid type or non-finite number")
	}
	limit := intAt(proto, "max_requests")
	if proto["kind"] == "fixed" {
		cases, _ := asSlice(proto["case_ids"])
		limit = int64(len(cases))
	}
	timeout, e1 := reqPyNum(workload, "timeout_seconds", "workload.timeout_seconds")
	overhead, e2 := reqPyNum(workload, "overhead_budget_seconds", "workload.overhead_budget_seconds")
	if err := firstErr(e1, e2); err != nil {
		return 0, pyNum{}, pyNum{}, err
	}
	reqSec := pyInt(limit).mul(timeout)
	activeSec := reqSec
	if proto["kind"] != "fixed" {
		dur, e1 := reqPyNum(proto, "duration_seconds", "workload.protocol")
		drain, e2 := reqPyNum(proto, "drain_timeout_seconds", "workload.protocol")
		if err := firstErr(e1, e2); err != nil {
			return 0, pyNum{}, pyNum{}, err
		}
		activeSec = dur.add(drain)
	}
	return limit, reqSec, activeSec.add(overhead), nil
}

func WorkloadBudget(workload map[string]any) (int64, any, any, error) {
	lim, req, tot, err := workloadBudgetNums(workload)
	return lim, req.toAny(), tot.toAny(), err
}

func ComparisonOverhead(cfg map[string]any, count int) (any, error) {
	n, err := comparisonOverheadNum(cfg, int64(count))
	return n.toAny(), err
}

func trialOverheadNums(cfg map[string]any, aux, idle int64) (pyNum, pyNum, error) {
	ex, ok1 := asMap(cfg["execution"])
	tel, ok2 := asMap(cfg["telemetry"])
	if !ok1 {
		return pyNum{}, pyNum{}, planContractErr("config.execution", "required field missing")
	}
	if !ok2 {
		return pyNum{}, pyNum{}, planContractErr("config.telemetry", "required field missing")
	}
	timeout, e1 := reqPyNum(ex, "timeout_seconds", "config.execution.timeout_seconds")
	idleWait, e2 := reqPyNum(ex, "idle_wait_seconds", "config.execution.idle_wait_seconds")
	baseline, e3 := reqPyNum(tel, "baseline_seconds", "config.telemetry.baseline_seconds")
	return timeout, pyInt(aux).mul(timeout).add(pyInt(idle).mul(idleWait)).add(baseline), firstErr(e1, e2, e3)
}

func comparisonOverheadNum(cfg map[string]any, count int64) (pyNum, error) {
	ex, ok := asMap(cfg["execution"])
	if !ok {
		return pyNum{}, planContractErr("config.execution", "required field missing")
	}
	warmup, ok := asInt64(ex["warmup_count"])
	if !ok {
		return pyNum{}, planContractErr("config.execution.warmup_count", "invalid type or non-finite number")
	}
	_, overhead, err := trialOverheadNums(cfg, 2+warmup, count+3+warmup)
	return overhead, err
}

func validateBundleForPlan(bundle map[string]any) ([]byte, error) {
	if err := checkSchemaVer(bundle, "bundle"); err != nil {
		return nil, err
	}
	raw, err := canonicaljson.MarshalCompact(bundle)
	if err != nil {
		return nil, planContractErr("bundle", "invalid type or non-finite number")
	}
	_, err = bundles.ValidateBundleBytes(raw)
	return raw, err
}

func normalizeIntValue(v any) any {
	if iv, ok := asInt64(v); ok {
		return iv
	}
	return deepCopyValue(v)
}

func buildFixedWorkloadDef(wid, cfgPath, cfgSHA, bndPath, bndSHA string, cfg, bundle map[string]any, caseIDs []string) (map[string]any, int64, pyNum, error) {
	limit := int64(len(caseIDs))
	overhead, e1 := comparisonOverheadNum(cfg, limit)
	timeout, e2 := reqPyNum(mapAt(cfg, "execution"), "timeout_seconds", "config.execution.timeout_seconds")
	if err := firstErr(e1, e2); err != nil {
		return nil, 0, pyNum{}, err
	}
	purpose := "quality"
	if strAt(bundle, "task_protocol") == "performance" {
		purpose = "performance"
	}
	return map[string]any{
		"workload_id": wid, "purpose": purpose, "config": map[string]any{"path": cfgPath, "sha256": cfgSHA}, "bundle": map[string]any{"path": bndPath, "sha256": bndSHA},
		"protocol": map[string]any{"kind": "fixed", "case_ids": stringSliceToAny(caseIDs)}, "repeats": int64(1),
		"timeout_seconds": timeout.toAny(), "overhead_budget_seconds": overhead.toAny(), "input_target_tokens": nil,
		"output_budget_tokens": normalizeIntValue(mapAt(cfg, "generation")["max_tokens"]),
	}, limit, pyInt(limit).mul(timeout).add(overhead), nil
}

func CompilePlan(experiment map[string]any) (map[string]any, error) {
	if err := requireInput(experiment, "experiment"); err != nil {
		return nil, err
	}
	if err := validateExperimentDocument(experiment); err != nil {
		return nil, err
	}
	workloads, _ := asSlice(experiment["workloads"])
	if experiment["capacity_stop"] != nil && slices.ContainsFunc(workloads, func(rw any) bool {
		w := asMapOrEmpty(rw)
		return mapAt(w, "protocol")["kind"] != "fixed" || w["purpose"] != "performance" || w["input_target_tokens"] == nil
	}) {
		return nil, planContractErr("experiment.capacity_stop", "requires fixed performance length workloads")
	}
	maxReqs, ex := intAt(mapAt(experiment, "budget"), "max_requests"), mapAt(experiment, "execution")
	orderMode, expID, seedInt := strAt(ex, "order"), strAt(experiment, "experiment_id"), intAt(ex, "seed")
	var trials []any
	var entries, sumReqLimit int64
	var sumReqSec, sumTotSec pyNum
	for _, rw := range workloads {
		w := asMapOrEmpty(rw)
		wid, repeats := strAt(w, "workload_id"), intAt(w, "repeats")
		cases, _ := stringSlice(mapAt(w, "protocol")["case_ids"])
		var explicitOrders [][]string
		if rawExp := w["repeat_case_orders"]; rawExp != nil {
			sl, _ := asSlice(rawExp)
			if int64(len(sl)) != repeats {
				return nil, planContractErr("experiment.workloads.repeat_case_orders", "one exact permutation per repeat required")
			}
			explicitOrders = make([][]string, len(sl))
			for idx, ro := range sl {
				if ord, ok := stringSlice(ro); !ok || checkUniqueStrings(ord, "") != nil || !sameStringSet(ord, cases) {
					return nil, planContractErr("experiment.workloads.repeat_case_orders", "one exact permutation per repeat required")
				} else {
					explicitOrders[idx] = ord
				}
			}
		}
		entries += int64(len(cases)) * repeats
		limit, reqSec, totSec, err := workloadBudgetNums(w)
		if err != nil {
			return nil, err
		}
		if err := runChecks([]contractCheck{
			{entries <= 100_000, "experiment.workloads", "plan case expansion limit exceeded"},
			{sumReqLimit+limit*repeats <= maxReqs, "experiment.budget.max_requests", "request budget exceeded"},
			{int64(len(trials))+repeats <= 10_000, "experiment.workloads.repeats", "plan expansion limit exceeded"},
		}); err != nil {
			return nil, err
		}
		for rep := range repeats {
			key, order := fmt.Sprintf("%s:%s:%d", expID, wid, rep), slices.Clone(cases)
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
				"request_budget_seconds": reqSec.toAny(), "total_budget_seconds": totSec.toAny(), "requires_service_handoff": true,
			})
			sumReqLimit, sumReqSec, sumTotSec = sumReqLimit+limit, sumReqSec.add(reqSec), sumTotSec.add(totSec)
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
	return plan, firstErr(evidence.RequireCore(plan, "plan"), evidence.RequireCore(plan["experiment"], "experiment"), validatePlanDocument(plan))
}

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
	workload, count, maxWall, err := buildFixedWorkloadDef("single", "config.frozen.json", evidence.SHA256Bytes(cfgBytes), "bundle.json", evidence.SHA256Bytes(bundleBytes), cfg, bundle, extractCaseIDs(bundle))
	if err != nil {
		return nil, err
	}
	if experimentID == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, fmt.Errorf("generate uuid: %w", err)
		}
		b[6], b[8] = (b[6]&0x0f)|0x40, (b[8]&0x3f)|0x80
		experimentID = "single-" + hex.EncodeToString(b[:])
	}
	outCfg := mapAt(cfg, "output")
	experiment := map[string]any{
		"schema_version": int64(SchemaVersion), "experiment_id": experimentID, "name": "Single service measurement",
		"definition_versions": DefaultDefinitionVersions(), "execution": FixedSerialExecution(), "comparison": map[string]any{"mode": "side-by-side", "factor": nil},
		"budget":    map[string]any{"max_requests": count, "max_wall_seconds": maxWall.toAny(), "min_disk_bytes": normalizeIntValue(outCfg["min_disk_bytes"]), "min_available_memory_bytes": normalizeIntValue(outCfg["min_available_memory_bytes"])},
		"workloads": []any{workload},
	}
	if IsLocalConfig(cfg) {
		experiment["safety"] = LocalSafety(mapAt(cfg, "safety"))
	}
	if envAdm, exists := mapAt(cfg, "conditions")["environment_admission"]; exists {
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
	return cfgCopy, payload, evidence.SHA256Bytes(payload), err
}

func sanitizeExpIDPart(s string) string {
	return cmp.Or(strings.Trim(experimentIDSanitizeRe.ReplaceAllString(s, "-"), "-"), "engine")
}

func deriveExperimentID(override string, hasOverride bool, defaultID string) (string, error) {
	if hasOverride || override != "" {
		if !identifierRe.MatchString(override) {
			return "", planContractErr("compare_plan.experiment_id", "invalid experiment id")
		}
		return override, nil
	}
	return defaultID[:min(len(defaultID), 128)], nil
}

func resolveNewPlanDest(dest, field string) (string, error) {
	if dest == "" {
		return "", nil
	}
	if _, err := os.Stat(dest); err == nil {
		return "", planContractErr(field, "output directory must not exist")
	}
	return evidence.ResolvePath(dest)
}

func stageExperimentAndWrite(prefix, expName string, files map[string][]byte, experiment map[string]any, origin, destination string, verify func(*FrozenPlan) error) (map[string]any, error) {
	tmpDir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	root, sourcePath := filepath.Join(tmpDir, "source"), filepath.Join(tmpDir, "source", expName)
	expBytes, err := canonicaljson.MarshalCompact(experiment)
	if err = firstErr(err, os.MkdirAll(root, 0o755)); err != nil {
		return nil, err
	}
	files[expName] = expBytes
	for name, raw := range files {
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o644); err != nil {
			return nil, err
		}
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

func pySeededShuffle(seedBytes []byte, items []string) {
	if len(items) <= 1 {
		return
	}
	h := sha512.Sum512(seedBytes)
	combined := append(slices.Clone(seedBytes), h[:]...)
	padded := make([]byte, ((len(combined)+3)/4)*4)
	copy(padded[len(padded)-len(combined):], combined)
	key := make([]uint32, len(padded)/4)
	for i := range key {
		key[i] = binary.BigEndian.Uint32(padded[len(padded)-(i+1)*4:])
	}
	for len(key) > 1 && key[len(key)-1] == 0 {
		key = key[:len(key)-1]
	}
	var mt [624]uint32
	mt[0] = 19650218
	for i := 1; i < 624; i++ {
		mt[i] = 1812433253*(mt[i-1]^(mt[i-1]>>30)) + uint32(i)
	}
	i, j := 1, 0
	step := func() {
		if i++; i >= 624 {
			mt[0], i = mt[623], 1
		}
	}
	for k := max(624, len(key)); k > 0; k-- {
		mt[i] = (mt[i] ^ ((mt[i-1] ^ (mt[i-1] >> 30)) * 1664525)) + key[j] + uint32(j)
		step()
		j = (j + 1) % len(key)
	}
	for k := 623; k > 0; k-- {
		mt[i] = (mt[i] ^ ((mt[i-1] ^ (mt[i-1] >> 30)) * 1566083941)) - uint32(i)
		step()
	}
	mt[0] = 0x80000000
	mti := 624
	for idx := len(items) - 1; idx >= 1; idx-- {
		k := bits.Len(uint(idx + 1))
		for {
			if mti >= 624 {
				for kk := range 624 {
					y := (mt[kk] & 0x80000000) | (mt[(kk+1)%624] & 0x7fffffff)
					mt[kk] = mt[(kk+397)%624] ^ (y >> 1) ^ ((y & 1) * 0x9908b0df)
				}
				mti = 0
			}
			y := mt[mti]
			mti++
			y ^= y >> 11
			y ^= (y << 7) & 0x9d2c5680
			y ^= (y << 15) & 0xefc60000
			if r := int((y ^ (y >> 18)) >> uint(32-k)); r <= idx {
				items[idx], items[r] = items[r], items[idx]
				break
			}
		}
	}
}
