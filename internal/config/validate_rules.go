package config

import (
	"bytes"
	"regexp"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

var (
	revisionRe     = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	labEngineKinds = map[string]string{"kvmem": "gguf", "ninfer": "ninfer"}
	isRevision     = func(v any) bool { s, ok := v.(string); return ok && revisionRe.MatchString(s) }
	convRecRule    = objOf(fMap{
		"definition": reqF(strIn("conversion_receipt.v1")), "base_repo": reqStr, "base_revision": reqF(isRevision),
		"base_artifacts": namedArtListRule, "tokenizer_sha256": reqHex, "tool_sha256": reqHex, "recipe_sha256": reqHex,
		"output_sha256": reqHex, "exit_code": reqF(intIn(0)),
	})
	quantRecRule = objOf(fMap{
		"definition": reqF(strIn("quantization_receipt.v1")), "input_sha256": reqHex, "tool_sha256": reqHex,
		"recipe_sha256": reqHex, "output_sha256": reqHex, "packing": reqStr, "exit_code": reqF(intIn(0)),
	})
)

func hasKeys(m map[string]any, prefix, reason string, keys ...string) error {
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return planContractErr(prefix+k, reason)
		}
	}
	return nil
}

func validateLabConfig(cfg map[string]any) error {
	eng, model, gen, cond := mapAt(cfg, "engine"), mapAt(cfg, "model"), mapAt(cfg, "generation"), mapAt(cfg, "conditions")
	ident := strAt(eng, "adapter")
	for key := range mapAt(eng, "environment") {
		if key != "CUDA_VISIBLE_DEVICES" && key != "CUDA_CACHE_DISABLE" {
			return planContractErr("config.engine.environment", "only CUDA device/cache overrides may be frozen here")
		}
	}
	expectedKind, isLab := labEngineKinds[ident]
	if !isLab {
		_, hasSHA := model["sha256"]
		kind, hasKind := model["kind"]
		return runChecks([]contractCheck{
			{!hasSHA, "config.model.sha256", "model weight sha256 is only supported for mock lab adapters"},
			{!hasKind || kind == "gguf", "config.model.kind", "legacy adapter requires GGUF"},
		})
	}
	suffix, backend := ".ninfer", strAt(eng, "backend")
	if ident == "kvmem" {
		suffix = ".gguf"
	}
	var ledgerErr error
	if ident == "ninfer" {
		ledgerErr = hasKeys(model, "config.model.", "required for a native container", "component_ledger_path", "component_ledger_sha256")
	}
	return firstErr(
		hasKeys(model, "config.model.", "required for a lab adapter", "kind", "bytes", "sha256"),
		runChecks([]contractCheck{
			{model["kind"] == expectedKind, "config.model.kind", "engine/asset kind mismatch"},
			{pathSuffixLower(strAt(model, "local_path"), true) == suffix || (suffix == ".gguf" && HasGGUFMagic(strAt(model, "local_path"))), "config.model.local_path", "engine/asset extension mismatch"},
			{backend == "cpu" || backend == "cuda", "config.engine.backend", "Windows CPU/CUDA only"},
		}),
		hasKeys(eng, "config.engine.", "required for a lab adapter", "working_directory", "asset_manifest"),
		runChecks([]contractCheck{{isWindowsAbsPath(strAt(eng, "working_directory")), "config.engine.working_directory", "requires an absolute Windows path"}}),
		ledgerErr,
		runChecks([]contractCheck{
			{gen["seed_support"] == "supported", "config.generation.seed_support", "seed support must be frozen"},
			{gen["reasoning_mode"] == "off", "config.generation.reasoning_mode", "serial text baseline requires reasoning off"},
			{cond["cache_policy"] == "disabled", "config.conditions.cache_policy", "serial text baseline requires disabled cache"},
			{eng["slots_debug"] != true, "config.engine.slots_debug", "legacy slots diagnostics do not apply"},
		}),
		validateLabAssetManifest(ident, eng, model),
	)
}

func validateLabAssetManifest(ident string, eng, model map[string]any) error {
	const field, maxManifestBytes = "config.engine.asset_manifest", int64(64 << 30)
	entries, _ := asSlice(eng["asset_manifest"])
	var totalBytes int64
	byPath, roleCounts := make(map[string]map[string]any, len(entries)), map[string]int{}
	for _, reItem := range entries {
		em, ok := asMap(reItem)
		if !ok {
			continue
		}
		if b, ok := asInt64(em["bytes"]); !ok || b < 0 || b > maxManifestBytes-totalBytes {
			return planContractErr(field, "manifest exceeds resource bounds")
		} else {
			totalBytes += b
		}
		rawPath := strAt(em, "path")
		if !isWindowsAbsPath(rawPath) {
			return planContractErr(field, "requires absolute Windows asset paths")
		}
		folded := strings.ToLower(normalizeWindowsPath(rawPath))
		if _, dup := byPath[folded]; dup {
			return planContractErr(field, "duplicate asset path")
		}
		byPath[folded], roleCounts[strAt(em, "role")] = em, roleCounts[strAt(em, "role")]+1
	}
	if len(byPath) > 256 || totalBytes > maxManifestBytes {
		return planContractErr(field, "manifest exceeds resource bounds")
	}
	modelBytes := intAt(model, "bytes")
	type assetBind struct {
		path, role, digest string
		size               *int64
	}
	bindings := []assetBind{
		{strAt(model, "local_path"), "model", strAt(model, "sha256"), &modelBytes},
		{strAt(eng, "binary_path"), "engine", strAt(eng, "binary_sha256"), nil},
		{strAt(model, "template_path"), "template", strAt(model, "template_sha256"), nil},
	}
	if ident == "ninfer" {
		bindings = append(bindings, assetBind{strAt(model, "component_ledger_path"), "component_ledger", strAt(model, "component_ledger_sha256"), nil})
	}
	for _, b := range bindings {
		em := byPath[strings.ToLower(normalizeWindowsPath(b.path))]
		if em == nil || em["role"] != b.role || em["sha256"] != b.digest || (b.size != nil && intAt(em, "bytes") != *b.size) {
			return planContractErr(field, "asset binding missing or inconsistent")
		}
	}
	wantLedger := 0
	if ident == "ninfer" {
		wantLedger = 1
	}
	if roleCounts["model"] != 1 || roleCounts["engine"] != 1 || roleCounts["template"] != 1 || roleCounts["component_ledger"] != wantLedger {
		return planContractErr(field, "ambiguous asset role")
	}
	return nil
}

func validatePositionCases(workload, bundle map[string]any) (map[string][]byte, error) {
	records, _ := asSlice(workload["position_cases"])
	if workload["purpose"] != "position" {
		if len(records) > 0 {
			return nil, planContractErr("position_cases", "requires position purpose")
		}
		return map[string][]byte{}, nil
	}
	selected, _ := stringSlice(mapAt(workload, "protocol")["case_ids"])
	recIDs := mapSlice(records, func(rr any) string { return strAt(asMapOrEmpty(rr), "case_id") })
	if checkUniqueStrings(recIDs, "position_cases") != nil || !sameStringSet(recIDs, selected) {
		return nil, planContractErr("position_cases", "must cover each frozen case exactly once")
	}
	caseMap := map[string]map[string]any{}
	rawCases, _ := asSlice(bundle["cases"])
	for _, rc := range rawCases {
		cm := asMapOrEmpty(rc)
		caseMap[strAt(cm, "case_id")] = cm
	}
	families := map[string][]byte{}
	for _, rr := range records {
		rec := asMapOrEmpty(rr)
		cm := caseMap[strAt(rec, "case_id")]
		if cm == nil {
			return nil, planContractErr("position_cases", "must cover each frozen case exactly once")
		}
		cat, prompt := strAt(cm, "category"), strAt(cm, "prompt")
		runes, start, end := []rune(prompt), intAt(rec, "body_start"), intAt(rec, "body_end")
		spans, _ := asSlice(rec["evidence_spans"])
		wantSpans := 2
		if rec["task_kind"] == "retrieval" {
			wantSpans = 1
		}
		if err := runChecks([]contractCheck{
			{cat != "performance" && cat != "svg", "position_cases", "requires a quality-scored case"},
			{evidence.SHA256Bytes([]byte(prompt)) == strAt(rec, "prompt_sha256"), "position_cases.prompt_sha256", "differs from frozen text"},
			{start >= 0 && start < end && end <= int64(len(runes)), "position_cases.body", "invalid character bounds"},
			{len(spans) == wantSpans, "position_cases.evidence_spans", "wrong evidence count"},
		}); err != nil {
			return nil, err
		}
		prev, evHashes := start, make([]any, 0, len(spans))
		for _, rs := range spans {
			sp := asMapOrEmpty(rs)
			sStart, sEnd := intAt(sp, "start"), intAt(sp, "end")
			if sStart < prev || sStart >= sEnd || sEnd > end {
				return nil, planContractErr("position_cases.evidence_spans", "unordered or overlapping spans")
			}
			if evidence.SHA256Bytes([]byte(string(runes[sStart:sEnd]))) != strAt(sp, "sha256") {
				return nil, planContractErr("position_cases.evidence_spans", "evidence text hash mismatch")
			}
			prev, evHashes = sEnd, append(evHashes, sp["sha256"])
		}
		sig, err := canonicaljson.MarshalCompact(map[string]any{
			"category": cat, "rules": cm["rules"], "reference_answer": strAt(cm, "reference_answer"),
			"answer_policy": bundle["answer_policy"], "prefix": string(runes[:start]),
			"suffix": string(runes[end:]), "kind": rec["task_kind"], "evidence": evHashes,
		})
		if err != nil {
			return nil, err
		}
		fid := strAt(rec, "family_id")
		if existing, ok := families[fid]; ok && !bytes.Equal(existing, sig) {
			return nil, planContractErr("position_cases.family_id", "family changes evidence or scoring rules")
		}
		families[fid] = sig
	}
	return families, nil
}

func validateLineage(workload, cfg map[string]any) error {
	if err := validateLineageRecords(workload); err != nil {
		return err
	}
	lineage, ok := asMap(workload["model_lineage"])
	if !ok {
		return nil
	}
	model := mapAt(cfg, "model")
	if sha, hasSHA := model["sha256"]; lineage["packing"] != model["packing"] || (hasSHA && lineage["output_sha256"] != sha) {
		return planContractErr("experiment.workloads.model_lineage", "output differs from config")
	}
	arts, _ := asSlice(lineage["base_artifacts"])
	if checkUniqueStrings(mapSlice(arts, func(ra any) string { return strAt(asMapOrEmpty(ra), "name") }), "") != nil {
		return planContractErr("experiment.workloads.model_lineage", "duplicate base artifact name")
	}
	return nil
}

func validateLineageRecords(workload map[string]any) error {
	const recPath = "experiment.workloads.model_lineage_records"
	recs, hasRecs := asMap(workload["model_lineage_records"])
	if !hasRecs {
		return nil
	}
	lineage, hasLineage := asMap(workload["model_lineage"])
	if !hasLineage {
		return planContractErr(recPath, "receipts require lineage declaration")
	}
	parseRec := func(raw any, rule func(any) bool) (map[string]any, error) {
		rm, ok := asMap(raw)
		if !ok {
			return nil, planContractErr(recPath, "invalid receipt JSON")
		}
		text := strAt(rm, "text")
		if evidence.SHA256Bytes([]byte(text)) != strAt(rm, "sha256") {
			return nil, planContractErr(recPath, "record bytes differ from hash")
		}
		parsed, err := canonicaljson.ParseStrict([]byte(text))
		if err != nil {
			return nil, planContractErr(recPath, "invalid receipt JSON")
		}
		rec, ok := asMap(parsed)
		if !ok {
			return nil, planContractErr(recPath, "invalid type or non-finite number")
		}
		if !rule(rec) {
			return nil, planContractErr(recPath, "invalid receipt schema")
		}
		return rec, nil
	}
	conv, e1 := parseRec(recs["conversion"], convRecRule)
	quant, e2 := parseRec(recs["quantization"], quantRecRule)
	if err := firstErr(e1, e2); err != nil {
		return err
	}
	return runChecks([]contractCheck{
		{conv["base_repo"] == lineage["base_repo"] && conv["base_revision"] == lineage["base_revision"] && conv["tokenizer_sha256"] == lineage["tokenizer_sha256"], recPath, "conversion source differs from declaration"},
		{sameArtifactList(conv["base_artifacts"], lineage["base_artifacts"]), recPath, "conversion artifacts differ from declaration"},
		{conv["tool_sha256"] == lineage["conversion_tool_sha256"] && conv["recipe_sha256"] == lineage["conversion_recipe_sha256"] && quant["tool_sha256"] == lineage["quantization_tool_sha256"] && quant["recipe_sha256"] == lineage["quantization_recipe_sha256"], recPath, "tool or recipe differs from declaration"},
		{quant["input_sha256"] == conv["output_sha256"], recPath, "conversion and quantization chain broken"},
		{quant["output_sha256"] == lineage["output_sha256"] && quant["packing"] == lineage["packing"], recPath, "quantized output differs from declaration"},
	})
}

func sameArtifactList(rawA, rawB any) bool {
	slA, okA := asSlice(rawA)
	slB, okB := asSlice(rawB)
	if !okA || !okB || len(slA) != len(slB) {
		return false
	}
	mapA := make(map[string]string, len(slA))
	for _, item := range slA {
		if m, ok := asMap(item); !ok || mapA[strAt(m, "name")] != "" {
			return false
		} else {
			mapA[strAt(m, "name")] = strAt(m, "sha256")
		}
	}
	for _, item := range slB {
		if m, ok := asMap(item); !ok || mapA[strAt(m, "name")] != strAt(m, "sha256") {
			return false
		}
	}
	return true
}
