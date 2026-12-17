package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// IsTuningComparisonPlanFile reports whether planPath (or <planPath>/plan.json) is a
// tuning-comparison-plan.v1 document. Read or parse failures return false so legacy
// engine-comparison callers keep their exact error paths.
func IsTuningComparisonPlanFile(planPath string) bool {
	if strings.TrimSpace(planPath) == "" {
		return false
	}
	file := planPath
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		file = filepath.Join(file, "plan.json")
	}
	raw, err := os.ReadFile(file)
	if err != nil || !utf8.Valid(raw) {
		return false
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return false
	}
	doc, ok := asMap(parsed)
	return ok && stringVal(doc["definition"]) == TuningComparisonPlanDefinition
}

// ReadFrozenTuningPlan loads, hash-verifies, and validates a frozen tuning-comparison-plan.v1.
func ReadFrozenTuningPlan(planPath string) (*FrozenTuningPlan, error) {
	file := planPath
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		file = evidence.JoinRaw(file, "plan.json")
	}
	resolvedFile, err := resolvePath(file)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(resolvedFile)
	rawPlan, err := ReadDocument(resolvedFile)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(rawPlan) {
		return nil, &evidence.ContractError{Field: "document", Reason: "invalid UTF-8"}
	}
	parsedPlan, err := canonicaljson.ParseStrict(rawPlan)
	if err != nil {
		return nil, &evidence.ContractError{Field: "document", Reason: sanitizeJSONReason(err)}
	}
	plan, ok := asMap(parsedPlan)
	if !ok || !isStrictInt(plan["schema_version"]) {
		return nil, evidence.NewEvidenceError("invalid_artifact_version")
	}
	sv, okSV := asInt64(plan["schema_version"])
	if !okSV || sv != SchemaVersion {
		return nil, evidence.NewEvidenceError("invalid_artifact_version")
	}
	if stringVal(plan["definition"]) != TuningComparisonPlanDefinition {
		return nil, &evidence.ContractError{
			Field:  "plan.definition",
			Reason: "expected " + TuningComparisonPlanDefinition,
		}
	}
	wantHash, err := PlanHash(plan)
	if err != nil || !isHex64(plan["plan_sha256"]) || plan["plan_sha256"] != wantHash {
		return nil, evidence.NewEvidenceError("plan_content_hash_mismatch")
	}

	schedule, expectedSides, err := NormalizeTuningSchedule(stringVal(plan["schedule"]))
	if err != nil {
		return nil, err
	}
	sidesMap, okSides := asMap(plan["sides"])
	bundleMap, okBundle := asMap(plan["bundle"])
	if !okSides || !okBundle {
		return nil, &evidence.ContractError{Field: "plan", Reason: "missing sides or bundle metadata"}
	}
	sideA, okA := asMap(sidesMap["a"])
	sideB, okB := asMap(sidesMap["b"])
	if !okA || !okB {
		return nil, &evidence.ContractError{Field: "plan.sides", Reason: "both sides a and b are required"}
	}

	cfgA, shaA, err := readFrozenTuningConfig(root, sideA, "plan.sides.a")
	if err != nil {
		return nil, err
	}
	cfgB, shaB, err := readFrozenTuningConfig(root, sideB, "plan.sides.b")
	if err != nil {
		return nil, err
	}
	if blockers := ValidateTuningConfigPair(cfgA, cfgB); len(blockers) > 0 {
		return nil, &evidence.ContractError{
			Field:  "plan.tuning",
			Reason: strings.Join(blockers, "; "),
		}
	}

	bndRef := map[string]any{"path": bundleMap["path"], "sha256": bundleMap["sha256"]}
	if err := evidence.ValidateArtifactReference(bndRef, "plan.bundle"); err != nil {
		return nil, err
	}
	_, bndRaw, err := SourceBytes(root, bndRef)
	if err != nil {
		return nil, err
	}
	bndDoc, err := ParseJSONObject(bndRaw, "plan.bundle")
	if err != nil {
		return nil, err
	}
	bndKey := stringVal(bundleMap["key"])
	bndPath := stringVal(bundleMap["path"])
	bndSHA := stringVal(bundleMap["sha256"])

	slots, err := parseFrozenTuningSlots(plan["slots"], schedule, expectedSides, sideA, sideB, shaA, shaB, bndPath, bndSHA)
	if err != nil {
		return nil, err
	}

	return &FrozenTuningPlan{
		Root:         root,
		PlanPath:     resolvedFile,
		Plan:         plan,
		Schedule:     schedule,
		Slots:        slots,
		ConfigA:      cfgA,
		ConfigB:      cfgB,
		ConfigASHA:   shaA,
		ConfigBSHA:   shaB,
		Bundle:       bndDoc,
		BundleKey:    bndKey,
		BundleSHA256: bndSHA,
	}, nil
}

func readFrozenTuningConfig(root string, side map[string]any, field string) (map[string]any, string, error) {
	ref := map[string]any{"path": side["config_path"], "sha256": side["config_sha256"]}
	if err := evidence.ValidateArtifactReference(ref, field); err != nil {
		return nil, "", err
	}
	_, raw, err := SourceBytes(root, ref)
	if err != nil {
		return nil, "", err
	}
	cfg, err := ParseJSONObject(raw, field)
	if err != nil {
		return nil, "", err
	}
	return cfg, stringVal(side["config_sha256"]), nil
}

func parseFrozenTuningSlots(
	raw any,
	schedule string,
	expectedSides []string,
	sideA, sideB map[string]any,
	shaA, shaB, bndPath, bndSHA string,
) ([]TuningComparisonSlot, error) {
	rawSlots, okSlots := toMapSliceStrict(raw)
	if !okSlots || len(rawSlots) != len(expectedSides) {
		return nil, &evidence.ContractError{
			Field:  "plan.slots",
			Reason: fmt.Sprintf("schedule %s requires %d slots", schedule, len(expectedSides)),
		}
	}
	slots := make([]TuningComparisonSlot, len(rawSlots))
	for i, rs := range rawSlots {
		blockNum, okBlk := asInt64(rs["block"])
		side := stringVal(rs["side"])
		wantSide := expectedSides[i]
		wantCfgPath, wantCfgSHA := stringVal(sideA["config_path"]), shaA
		if wantSide == "b" {
			wantCfgPath, wantCfgSHA = stringVal(sideB["config_path"]), shaB
		}
		if !okBlk || int(blockNum) != i+1 || side != wantSide ||
			stringVal(rs["config_path"]) != wantCfgPath ||
			stringVal(rs["config_sha256"]) != wantCfgSHA ||
			stringVal(rs["bundle_path"]) != bndPath ||
			stringVal(rs["bundle_sha256"]) != bndSHA {
			return nil, &evidence.ContractError{
				Field:  fmt.Sprintf("plan.slots[%d]", i),
				Reason: "slot does not match frozen schedule or artifact hashes",
			}
		}
		slots[i] = TuningComparisonSlot{
			Block:        int(blockNum),
			Side:         side,
			BundleKey:    stringVal(rs["bundle_key"]),
			WorkloadID:   stringVal(rs["workload_id"]),
			ConfigPath:   wantCfgPath,
			ConfigSHA256: wantCfgSHA,
			BundlePath:   bndPath,
			BundleSHA256: bndSHA,
		}
	}
	return slots, nil
}
