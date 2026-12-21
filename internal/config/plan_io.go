package config

import (
	"bytes"
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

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

func loadPlanArtifact(kind, fullPath string, content []byte) (map[string]any, error) {
	if kind == "config" && strings.EqualFold(filepath.Ext(fullPath), ".toml") {
		return LoadConfig(fullPath)
	}
	if kind == "bundle" {
		return parseAndValidateBundle(content, "bundle", false)
	}
	obj, err := ParseJSONObject(content, "experiment.workloads")
	if err != nil {
		return nil, err
	}
	return obj, firstErr(requireInput(obj, kind), validateConfigDocument(kind, obj))
}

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
	sourceParent, expProfile := filepath.Dir(sourcePath), strAt(incoming, "profile")
	artifacts, positionFamilies, bindings := map[string][]byte{}, map[string][]byte{}, []any{}

	workloads, _ := asSlice(incoming["workloads"])
	for _, rw := range workloads {
		w, loaded := asMapOrEmpty(rw), map[string]map[string]any{}
		for _, kind := range []string{"config", "bundle"} {
			ref := mapAt(w, kind)
			refPath := strAt(ref, "path")
			if refPath == "plan.json" || refPath == "experiment.json" || refPath == "runtime-configs" || strings.HasPrefix(refPath, "runtime-configs/") {
				return nil, nil, planContractErr("experiment.workloads", "reserved artifact name")
			}
			fullPath, content, err := SourceBytes(sourceParent, ref)
			if err != nil {
				return nil, nil, err
			}
			if loaded[kind], err = loadPlanArtifact(kind, fullPath, content); err != nil {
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
		if err := validateWorkloadWithFamilies(w, cfgDoc, bdoc, expProfile, positionFamilies); err != nil {
			return nil, nil, err
		}
		cfgRel, bndSHA := strAt(mapAt(w, "config"), "path"), strAt(mapAt(w, "bundle"), "sha256")
		cfgFullPath := filepath.Join(sourceParent, filepath.FromSlash(cfgRel))
		corpusPath, err := resolveFrom(filepath.Dir(cfgFullPath), strAt(mapAt(cfgDoc, "bundle"), "path"))
		if err != nil {
			return nil, nil, err
		}
		corpusRaw, err := ReadDocument(corpusPath)
		if err != nil {
			return nil, nil, err
		}
		if evidence.SHA256Bytes(corpusRaw) != bndSHA {
			return nil, nil, planContractErr("experiment.workloads.bundle", "config and bundle content differ")
		}
		resolvedOrigin, err := resolvePath(cmp.Or(sourceDirectory, filepath.Dir(cfgFullPath)))
		if err != nil {
			return nil, nil, err
		}
		binding, snapshot, err := RuntimeSnapshot(w, artifacts[cfgRel], resolvedOrigin)
		if err != nil {
			return nil, nil, err
		}
		bindings, artifacts[strAt(mapAt(binding, "config"), "path")] = append(bindings, binding), snapshot
	}
	plan["runtime_bindings"] = bindings
	plan, err = sealAndValidatePlan(plan)
	return plan, artifacts, err
}

func WritePlan(sourcePath, destination, sourceDirectory string) (map[string]any, error) {
	plan, artifacts, err := PreparePlan(sourcePath, sourceDirectory)
	if err != nil {
		return nil, err
	}
	resDest, e1 := resolvePath(destination)
	resSrcParent, e2 := resolvePath(filepath.Dir(sourcePath))
	if err := firstErr(e1, e2); err != nil {
		return nil, err
	}
	if resDest == resSrcParent {
		return nil, evidence.NewEvidenceError("plan_output_overlaps_inputs")
	}
	artifacts["experiment.json"], e1 = canonicaljson.MarshalCompact(plan["experiment"])
	artifacts["plan.json"], e2 = canonicaljson.MarshalCompact(plan)
	if err := firstErr(e1, e2); err != nil {
		return nil, err
	}
	return plan, writePlanDir(destination, artifacts)
}

func writePlanDir(destination string, artifacts map[string][]byte) error {
	if err := firstErr(os.MkdirAll(filepath.Dir(destination), 0o755), os.Mkdir(destination, 0o755)); err != nil {
		return err
	}
	for rel, content := range artifacts {
		dst := filepath.Join(destination, filepath.FromSlash(rel))
		if err := firstErr(os.MkdirAll(filepath.Dir(dst), 0o755), evidence.AtomicBytesWithOverwrite(dst, content, false)); err != nil {
			return err
		}
	}
	return nil
}

func NormalizedConfig(raw []byte, filename, sourceDirectory, bundlePath string) (map[string]any, error) {
	incoming, err := parseStructuredDoc(raw, filename, "plan.config", "invalid source encoding or TOML")
	if err != nil {
		return nil, err
	}
	cfg, err := normalizeConfigDict(incoming, sourceDirectory, strings.HasSuffix(filename, ".toml"), true)
	if err != nil {
		return nil, err
	}
	mapAt(cfg, "bundle")["path"] = bundlePath
	return cfg, nil
}

func RuntimeSnapshot(workload map[string]any, raw []byte, sourceDirectory string) (map[string]any, []byte, error) {
	cfg, err := NormalizedConfig(raw, strAt(mapAt(workload, "config"), "path"), sourceDirectory, strAt(mapAt(workload, "bundle"), "path"))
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

func SourceBytes(root string, ref map[string]any) (string, []byte, error) {
	fullPath := filepath.Join(root, filepath.FromSlash(strAt(ref, "path")))
	resPath, e1 := resolvePath(fullPath)
	resRoot, e2 := resolvePath(root)
	if e1 != nil || e2 != nil || !fileio.IsWithinRoot(resPath, resRoot) {
		return "", nil, evidence.NewEvidenceError("plan_reference_escapes_input_directory")
	}
	raw, err := ReadDocument(fullPath)
	if err != nil {
		return "", nil, err
	}
	if evidence.SHA256Bytes(raw) != strAt(ref, "sha256") {
		return "", nil, evidence.NewEvidenceError("plan_source_hash_mismatch")
	}
	return fullPath, raw, nil
}

func ValidateWorkloadInputs(workload, cfg, bundle map[string]any, expProfile string) error {
	return validateWorkloadWithFamilies(workload, cfg, bundle, expProfile, nil)
}

func validateWorkloadWithFamilies(workload, cfg, bundle map[string]any, expProfile string, across map[string][]byte) error {
	if _, err := ClassifyWorkloadInputs(workload, cfg, bundle, expProfile); err != nil {
		return err
	}
	proto := mapAt(workload, "protocol")
	if isLabAdapter(strAt(mapAt(cfg, "engine"), "adapter")) && (workload["purpose"] != "quality" || proto["kind"] != "fixed") {
		return planContractErr("workload", "lab adapters currently support fixed serial quality text")
	}
	if err := firstErr(validateFixedOutput(workload, cfg, bundle), evidence.ValidateCacheInputs(workload, cfg), validateLineage(workload, cfg)); err != nil {
		return err
	}
	fams, err := validatePositionCases(workload, bundle)
	if err != nil {
		return err
	}
	bundleCases := extractCaseIDs(bundle)
	caseIDs, _ := stringSlice(proto["case_ids"])
	outBudget := intAt(workload, "output_budget_tokens")
	if err := runChecks([]contractCheck{
		{mapAt(cfg, "bundle")["version"] == bundle["version"], "experiment.workloads.bundle", "config and bundle version differ"},
		{!slices.ContainsFunc(caseIDs, func(cid string) bool { return !slices.Contains(bundleCases, cid) }), "experiment.workloads.protocol.case_ids", "case absent from bundle"},
		{outBudget == intAt(mapAt(cfg, "generation"), "max_tokens"), "experiment.workloads.output_budget_tokens", "differs from config"},
		{intAt(workload, "input_target_tokens")+intAt(workload, "input_tolerance_tokens")+outBudget <= intAt(mapAt(cfg, "conditions"), "context_size"), "experiment.workloads", "declared context budget exceeded"},
		{evidence.ValuesEqual(workload["timeout_seconds"], mapAt(cfg, "execution")["timeout_seconds"]), "experiment.workloads.timeout_seconds", "differs from config"},
		{!(workload["purpose"] == "quality" && bundle["task_protocol"] == "performance"), "experiment.workloads.purpose", "performance corpus has no quality"},
	}); err != nil {
		return err
	}
	if across != nil {
		for fid, sig := range fams {
			if existing, ok := across[fid]; ok && !bytes.Equal(existing, sig) {
				return planContractErr("position_cases.family_id", "family changes question, evidence or scoring across workloads")
			}
			across[fid] = sig
		}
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

func ReadFrozenPlan(planPath string) (*FrozenPlan, error) {
	_, root, plan, err := readVerifiedPlanHeader(planPath)
	if err != nil {
		return nil, err
	}
	if _, hasHash := plan["plan_sha256"]; hasHash {
		if err := verifyPlanHash(plan); err != nil {
			return nil, err
		}
	}
	if expRaw, hasExp := plan["experiment"]; hasExp {
		if exp, ok := asMap(expRaw); !ok || !isStrictInt(exp["schema_version"]) {
			return nil, evidence.NewEvidenceError("invalid_artifact_version")
		} else if intAt(exp, "schema_version") != intAt(plan, "schema_version") {
			return nil, evidence.NewEvidenceError("plan_version_conflict")
		}
	}
	exp := mapAt(plan, "experiment")
	if err := firstErr(evidence.RequireCore(plan, "plan"), evidence.RequireCore(exp, "experiment"), validatePlanDocument(plan)); err != nil {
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
		workloads[strAt(wm, "workload_id")] = wm
	}
	loaded, artifacts, positionFamilies, bundleCache := map[string]*LoadedConfig{}, map[string][]byte{}, map[string][]byte{}, map[string]map[string]any{}
	expProfile := strAt(exp, "profile")

	for _, rb := range bindings {
		binding := asMapOrEmpty(rb)
		wid := strAt(binding, "workload_id")
		workload := workloads[wid]
		cfgRef, bndRef, bindCfgRef := mapAt(workload, "config"), mapAt(workload, "bundle"), mapAt(binding, "config")
		var raws [3][]byte
		for i, ref := range []map[string]any{cfgRef, bndRef, bindCfgRef} {
			if _, raws[i], err = SourceBytes(root, ref); err != nil {
				return nil, err
			}
			artifacts[strAt(ref, "path")] = raws[i]
		}
		cfgRaw, bndRaw, snapRaw := raws[0], raws[1], raws[2]
		cfgRel, bndRel, bindCfgRel, bndSHA := strAt(cfgRef, "path"), strAt(bndRef, "path"), strAt(bindCfgRef, "path"), strAt(bndRef, "sha256")
		bundleDoc, cached := bundleCache[bndSHA]
		if !cached {
			if bundleDoc, err = parseAndValidateBundle(bndRaw, "document", true); err != nil {
				return nil, err
			}
			bundleCache[bndSHA] = bundleDoc
		}
		snapshot, e1 := ParseJSONObject(snapRaw, "document")
		expected, e2 := NormalizedConfig(cfgRaw, cfgRel, strAt(binding, "source_directory"), bndRel)
		if err := firstErr(e1, e2); err != nil {
			return nil, err
		}
		if err := verifySnapshotMatchesExpected(snapshot, expected, cfgRaw, cfgRel); err != nil {
			return nil, err
		}
		if err := validateWorkloadWithFamilies(workload, snapshot, bundleDoc, expProfile, positionFamilies); err != nil {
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
	snapBytes, e1 := canonicaljson.MarshalCompact(snapshot)
	if expBytes, e2 := canonicaljson.MarshalCompact(expected); e1 == nil && e2 == nil && bytes.Equal(snapBytes, expBytes) {
		return nil
	}
	if source, err := parseStructuredDoc(cfgRaw, cfgRel, "plan.config", "invalid source encoding or TOML"); e1 == nil && err == nil {
		if rawLedger, exists := mapAt(source, "model")["component_ledger_path"]; exists {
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
