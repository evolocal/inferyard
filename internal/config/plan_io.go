package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// PlanFromExperiment previews (outDir == "") or freezes an experiment file into outDir.
func PlanFromExperiment(experimentPath, outDir string) (map[string]any, error) {
	if outDir == "" {
		plan, _, err := PreparePlan(experimentPath, "")
		return plan, err
	}
	return WritePlan(experimentPath, outDir, "")
}

func parseStructuredDoc(raw []byte, path, field, tomlMsg string) (map[string]any, error) {
	if strings.EqualFold(filepath.Ext(path), ".toml") {
		return ParseTOML(raw, field, tomlMsg)
	}
	return ParseJSONObject(raw, field)
}

// PreparePlan compiles an experiment file and gathers all frozen runtime bindings/artifacts.
func PreparePlan(sourcePath, sourceDirectory string) (map[string]any, map[string][]byte, error) {
	raw, err := ReadDocument(sourcePath)
	if err != nil {
		return nil, nil, err
	}
	incoming, err := parseStructuredDoc(raw, sourcePath, "experiment", "invalid input encoding or TOML")
	if err != nil {
		return nil, nil, err
	}
	plan, err := CompilePlan(incoming)
	if err != nil {
		return nil, nil, err
	}
	sourceParent := filepath.Dir(sourcePath)
	artifacts, positionFamilies, bindings := map[string][]byte{}, map[string][]byte{}, []any{}
	expProfile := stringVal(incoming["profile"])

	workloads, _ := asSlice(incoming["workloads"])
	for _, rw := range workloads {
		w := asMapOrEmpty(rw)
		loaded := map[string]map[string]any{}
		for _, kind := range []string{"config", "bundle"} {
			ref := asMapOrEmpty(w[kind])
			refPath := stringVal(ref["path"])
			if refPath == "plan.json" || refPath == "experiment.json" || refPath == "runtime-configs" || strings.HasPrefix(refPath, "runtime-configs/") {
				return nil, nil, planContractErr("experiment.workloads", "reserved artifact name")
			}
			fullPath, content, err := SourceBytes(sourceParent, ref)
			if err != nil {
				return nil, nil, err
			}
			switch {
			case kind == "config" && strings.EqualFold(filepath.Ext(fullPath), ".toml"):
				loaded[kind], err = LoadConfig(fullPath)
			case kind == "bundle":
				var obj map[string]any
				if obj, err = ParseJSONObject(content, "bundle"); err == nil {
					if err = requireInput(obj, "bundle"); err == nil {
						loaded[kind], err = bundles.ValidateBundleBytes(content)
					}
				}
			default:
				var obj map[string]any
				if obj, err = ParseJSONObject(content, "experiment.workloads"); err == nil {
					if err = requireInput(obj, kind); err == nil {
						if err = validateConfigDocument(kind, obj); err == nil {
							loaded[kind] = obj
						}
					}
				}
			}
			if err != nil {
				return nil, nil, err
			}
			if prev, exists := artifacts[refPath]; exists && !bytes.Equal(prev, content) {
				return nil, nil, evidence.NewEvidenceError("plan_reference_collision")
			}
			artifacts[refPath] = content
		}
		cfgDoc, bdoc := loaded["config"], loaded["bundle"]
		if err := ValidateRuntimeConfig(cfgDoc); err != nil {
			return nil, nil, err
		}
		if err := ValidateWorkloadInputs(w, cfgDoc, bdoc, expProfile); err != nil {
			return nil, nil, err
		}
		if err := registerPositionFamilies(w, bdoc, positionFamilies); err != nil {
			return nil, nil, err
		}
		cfgRef, bndRef := asMapOrEmpty(w["config"]), asMapOrEmpty(w["bundle"])
		cfgFullPath := filepath.Join(sourceParent, filepath.FromSlash(stringVal(cfgRef["path"])))
		corpusPath, err := resolveFrom(filepath.Dir(cfgFullPath), stringVal(asMapOrEmpty(cfgDoc["bundle"])["path"]))
		if err != nil {
			return nil, nil, err
		}
		corpusRaw, err := ReadDocument(corpusPath)
		if err != nil {
			return nil, nil, err
		}
		if evidence.SHA256Bytes(corpusRaw) != stringVal(bndRef["sha256"]) {
			return nil, nil, planContractErr("experiment.workloads.bundle", "config and bundle content differ")
		}
		origin := filepath.Dir(cfgFullPath)
		if sourceDirectory != "" {
			origin = sourceDirectory
		}
		resolvedOrigin, err := resolvePath(origin)
		if err != nil {
			return nil, nil, err
		}
		binding, snapshot, err := RuntimeSnapshot(w, artifacts[stringVal(cfgRef["path"])], resolvedOrigin)
		if err != nil {
			return nil, nil, err
		}
		bindings = append(bindings, binding)
		artifacts[stringVal(asMapOrEmpty(binding["config"])["path"])] = snapshot
	}

	plan["runtime_bindings"] = bindings
	plan, err = sealAndValidatePlan(plan)
	return plan, artifacts, err
}

// WritePlan prepares and atomically writes a frozen plan directory.
func WritePlan(sourcePath, destination, sourceDirectory string) (map[string]any, error) {
	plan, artifacts, err := PreparePlan(sourcePath, sourceDirectory)
	if err != nil {
		return nil, err
	}
	resDest, err := resolvePath(destination)
	if err != nil {
		return nil, err
	}
	resSrcParent, err := resolvePath(filepath.Dir(sourcePath))
	if err != nil {
		return nil, err
	}
	if resDest == resSrcParent {
		return nil, evidence.NewEvidenceError("plan_output_overlaps_inputs")
	}
	if artifacts["experiment.json"], err = canonicaljson.MarshalCompact(plan["experiment"]); err != nil {
		return nil, err
	}
	if artifacts["plan.json"], err = canonicaljson.MarshalCompact(plan); err != nil {
		return nil, err
	}
	return plan, writePlanDir(destination, artifacts)
}

func writePlanDir(destination string, artifacts map[string][]byte) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(destination, 0o755); err != nil {
		return err
	}
	for rel, content := range artifacts {
		dst := filepath.Join(destination, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := evidence.AtomicBytesWithOverwrite(dst, content, false); err != nil {
			return err
		}
	}
	return nil
}

// NormalizedConfig parses and normalizes a config snapshot for a frozen plan.
func NormalizedConfig(raw []byte, filename, sourceDirectory, bundlePath string) (map[string]any, error) {
	isTOML := strings.HasSuffix(filename, ".toml")
	incoming, err := parseStructuredDoc(raw, filename, "plan.config", "invalid source encoding or TOML")
	if err != nil {
		return nil, err
	}
	cfg, err := normalizeConfigDict(incoming, sourceDirectory, isTOML, true)
	if err != nil {
		return nil, err
	}
	asMapOrEmpty(cfg["bundle"])["path"] = bundlePath
	return cfg, nil
}

// RuntimeSnapshot builds one runtime_bindings entry and its canonical config JSON bytes.
func RuntimeSnapshot(workload map[string]any, raw []byte, sourceDirectory string) (map[string]any, []byte, error) {
	cfgRef, bndRef := asMapOrEmpty(workload["config"]), asMapOrEmpty(workload["bundle"])
	cfg, err := NormalizedConfig(raw, stringVal(cfgRef["path"]), sourceDirectory, stringVal(bndRef["path"]))
	if err != nil {
		return nil, nil, err
	}
	content, err := canonicaljson.MarshalCompact(cfg)
	if err != nil {
		return nil, nil, err
	}
	digest := evidence.SHA256Bytes(content)
	return map[string]any{
		"workload_id": workload["workload_id"], "source_directory": sourceDirectory,
		"config": map[string]any{"path": "runtime-configs/" + digest + ".json", "sha256": digest},
	}, content, nil
}

// SourceBytes reads and hash-verifies a relative artifact ref under root without escaping root.
func SourceBytes(root string, ref map[string]any) (string, []byte, error) {
	fullPath := filepath.Join(root, filepath.FromSlash(stringVal(ref["path"])))
	resolvedPath, err1 := resolvePath(fullPath)
	resolvedRoot, err2 := resolvePath(root)
	if err1 != nil || err2 != nil || !isWithinRoot(resolvedPath, resolvedRoot) {
		return "", nil, evidence.NewEvidenceError("plan_reference_escapes_input_directory")
	}
	raw, err := ReadDocument(fullPath)
	if err != nil {
		return "", nil, err
	}
	if evidence.SHA256Bytes(raw) != stringVal(ref["sha256"]) {
		return "", nil, evidence.NewEvidenceError("plan_source_hash_mismatch")
	}
	return fullPath, raw, nil
}

// ValidateWorkloadInputs validates cross-artifact consistency for one workload.
func ValidateWorkloadInputs(workload, cfg, bundle map[string]any, expProfile string) error {
	if _, err := ClassifyWorkloadInputs(workload, cfg, bundle, expProfile); err != nil {
		return err
	}
	proto := asMapOrEmpty(workload["protocol"])
	if isLabAdapter(stringVal(asMapOrEmpty(cfg["engine"])["adapter"])) && (workload["purpose"] != "quality" || proto["kind"] != "fixed") {
		return planContractErr("workload", "lab adapters currently support fixed serial quality text")
	}
	for _, err := range []error{validateFixedOutput(workload, cfg, bundle), evidence.ValidateCacheInputs(workload, cfg), validateLineage(workload, cfg)} {
		if err != nil {
			return err
		}
	}
	if _, err := validatePositionCases(workload, bundle); err != nil {
		return err
	}
	if asMapOrEmpty(cfg["bundle"])["version"] != bundle["version"] {
		return planContractErr("experiment.workloads.bundle", "config and bundle version differ")
	}
	bundleCases := map[string]bool{}
	rawCases, _ := asSlice(bundle["cases"])
	for _, rc := range rawCases {
		bundleCases[stringVal(asMapOrEmpty(rc)["case_id"])] = true
	}
	caseIDs, _ := stringSlice(proto["case_ids"])
	for _, cid := range caseIDs {
		if !bundleCases[cid] {
			return planContractErr("experiment.workloads.protocol.case_ids", "case absent from bundle")
		}
	}
	outBudget, _ := asInt64(workload["output_budget_tokens"])
	if maxTok, _ := asInt64(asMapOrEmpty(cfg["generation"])["max_tokens"]); outBudget != maxTok {
		return planContractErr("experiment.workloads.output_budget_tokens", "differs from config")
	}
	inTarget, _ := asInt64(workload["input_target_tokens"])
	inTol, _ := asInt64(workload["input_tolerance_tokens"])
	if ctxSize, _ := asInt64(asMapOrEmpty(cfg["conditions"])["context_size"]); inTarget+inTol+outBudget > ctxSize {
		return planContractErr("experiment.workloads", "declared context budget exceeded")
	}
	if !evidence.ValuesEqual(workload["timeout_seconds"], asMapOrEmpty(cfg["execution"])["timeout_seconds"]) {
		return planContractErr("experiment.workloads.timeout_seconds", "differs from config")
	}
	if workload["purpose"] == "quality" && bundle["task_protocol"] == "performance" {
		return planContractErr("experiment.workloads.purpose", "performance corpus has no quality")
	}
	return nil
}

func readVerifiedPlanHeader(planPath string) (string, string, map[string]any, error) {
	planFile, err := resolvePath(planPath)
	if err != nil {
		return "", "", nil, err
	}
	rawPlan, err := ReadDocument(planFile)
	if err != nil {
		return "", "", nil, err
	}
	if !utf8.Valid(rawPlan) {
		return "", "", nil, planContractErr("document", "invalid UTF-8")
	}
	parsedPlan, err := canonicaljson.ParseStrict(rawPlan)
	if err != nil {
		return "", "", nil, planContractErr("document", sanitizeJSONReason(err))
	}
	plan, ok := asMap(parsedPlan)
	if !ok || !isStrictInt(plan["schema_version"]) {
		return "", "", nil, evidence.NewEvidenceError("invalid_artifact_version")
	}
	return planFile, filepath.Dir(planFile), plan, nil
}

// ReadFrozenPlan loads and hash-verifies a frozen plan.json and all its workload artifacts.
func ReadFrozenPlan(planPath string) (*FrozenPlan, error) {
	_, root, plan, err := readVerifiedPlanHeader(planPath)
	if err != nil {
		return nil, err
	}
	if digestRaw, hasHash := plan["plan_sha256"]; hasHash {
		if wantHash, hErr := PlanHash(plan); hErr != nil || !isHex64(digestRaw) || digestRaw != wantHash {
			return nil, evidence.NewEvidenceError("plan_content_hash_mismatch")
		}
	}
	if expRaw, hasExp := plan["experiment"]; hasExp {
		exp, ok := asMap(expRaw)
		if !ok || !isStrictInt(exp["schema_version"]) {
			return nil, evidence.NewEvidenceError("invalid_artifact_version")
		}
		if pVer, _ := asInt64(plan["schema_version"]); func() int64 { e, _ := asInt64(exp["schema_version"]); return e }() != pVer {
			return nil, evidence.NewEvidenceError("plan_version_conflict")
		}
	}
	if err := evidence.RequireCore(plan, "plan"); err != nil {
		return nil, err
	}
	exp := asMapOrEmpty(plan["experiment"])
	if err := evidence.RequireCore(exp, "experiment"); err != nil {
		return nil, err
	}
	if err := validatePlanDocument(plan); err != nil {
		return nil, err
	}
	bindings, _ := asSlice(plan["runtime_bindings"])
	if len(bindings) == 0 {
		return nil, evidence.NewEvidenceError("plan_runtime_bindings_missing")
	}
	if recompiled, err := CompilePlan(exp); err != nil {
		return nil, err
	} else if !evidence.ValuesEqual(plan["trials"], recompiled["trials"]) {
		return nil, evidence.NewEvidenceError("plan_trials_differ_from_frozen_expansion")
	}

	workloads := map[string]map[string]any{}
	rawWorkloads, _ := asSlice(exp["workloads"])
	for _, rw := range rawWorkloads {
		wm := asMapOrEmpty(rw)
		workloads[stringVal(wm["workload_id"])] = wm
	}
	loaded, artifacts, positionFamilies, bundleCache := map[string]*LoadedConfig{}, map[string][]byte{}, map[string][]byte{}, map[string]map[string]any{}
	expProfile := stringVal(exp["profile"])

	for _, rb := range bindings {
		binding := asMapOrEmpty(rb)
		wid := stringVal(binding["workload_id"])
		workload := workloads[wid]
		cfgRef, bndRef, bindCfgRef := asMapOrEmpty(workload["config"]), asMapOrEmpty(workload["bundle"]), asMapOrEmpty(binding["config"])
		_, cfgRaw, err := SourceBytes(root, cfgRef)
		if err != nil {
			return nil, err
		}
		_, bndRaw, err := SourceBytes(root, bndRef)
		if err != nil {
			return nil, err
		}
		_, snapRaw, err := SourceBytes(root, bindCfgRef)
		if err != nil {
			return nil, err
		}
		cfgRel, bndRel, bindCfgRel := stringVal(cfgRef["path"]), stringVal(bndRef["path"]), stringVal(bindCfgRef["path"])
		artifacts[cfgRel], artifacts[bndRel], artifacts[bindCfgRel] = cfgRaw, bndRaw, snapRaw

		bndSHA := stringVal(bndRef["sha256"])
		bundleDoc, cached := bundleCache[bndSHA]
		if !cached {
			parsedBnd, err := ParseJSONObject(bndRaw, "document")
			if err != nil {
				return nil, err
			}
			if err := evidence.RequireCore(parsedBnd, "bundle"); err != nil {
				return nil, err
			}
			if bundleDoc, err = bundles.ValidateBundleBytes(bndRaw); err != nil {
				return nil, err
			}
			bundleCache[bndSHA] = bundleDoc
		}
		snapshot, err := ParseJSONObject(snapRaw, "document")
		if err != nil {
			return nil, err
		}
		expected, err := NormalizedConfig(cfgRaw, cfgRel, stringVal(binding["source_directory"]), bndRel)
		if err != nil {
			return nil, err
		}
		if err := verifySnapshotMatchesExpected(snapshot, expected, cfgRaw, cfgRel); err != nil {
			return nil, err
		}
		if err := ValidateWorkloadInputs(workload, snapshot, bundleDoc, expProfile); err != nil {
			return nil, err
		}
		if err := registerPositionFamilies(workload, bundleDoc, positionFamilies); err != nil {
			return nil, err
		}
		cfgCopy := deepCopyMap(expected)
		cfgCopy["bundle"].(map[string]any)["path"] = filepath.Join(root, filepath.FromSlash(bndRel))
		if err := validateConfigDocument("config", cfgCopy); err != nil {
			return nil, err
		}
		mediaType := "application/json"
		if strings.HasSuffix(cfgRel, ".toml") {
			mediaType = "application/toml"
		}
		loaded[wid] = &LoadedConfig{Source: filepath.Join(root, filepath.FromSlash(bindCfgRel)), Config: cfgCopy, Bundle: deepCopyMap(bundleDoc), SourceData: cfgRaw, SourceMediaType: mediaType}
	}
	return &FrozenPlan{Plan: plan, Workloads: loaded, Artifacts: artifacts}, nil
}

func verifySnapshotMatchesExpected(snapshot, expected map[string]any, cfgRaw []byte, cfgRel string) error {
	snapBytes, err1 := canonicaljson.MarshalCompact(snapshot)
	expBytes, err2 := canonicaljson.MarshalCompact(expected)
	if err1 != nil || err2 != nil {
		return evidence.NewEvidenceError("plan_runtime_snapshot_differs_from_source")
	}
	if bytes.Equal(snapBytes, expBytes) {
		return nil
	}
	if source, err := parseStructuredDoc(cfgRaw, cfgRel, "plan.config", "invalid source encoding or TOML"); err == nil {
		if rawLedger, exists := asMapOrEmpty(source["model"])["component_ledger_path"]; exists {
			legacy := deepCopyMap(expected)
			if legModel, ok := asMap(legacy["model"]); ok {
				legModel["component_ledger_path"] = rawLedger
				if legBytes, err := canonicaljson.MarshalCompact(legacy); err == nil && bytes.Equal(snapBytes, legBytes) {
					return nil
				}
			}
		}
	}
	return evidence.NewEvidenceError("plan_runtime_snapshot_differs_from_source")
}
