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
)

func validateLabConfig(cfg map[string]any) error {
	eng, model, gen, cond := asMapOrEmpty(cfg["engine"]), asMapOrEmpty(cfg["model"]), asMapOrEmpty(cfg["generation"]), asMapOrEmpty(cfg["conditions"])
	ident := stringVal(eng["adapter"])
	if env, ok := asMap(eng["environment"]); ok {
		for key := range env {
			if key != "CUDA_VISIBLE_DEVICES" && key != "CUDA_CACHE_DISABLE" {
				return planContractErr("config.engine.environment", "only CUDA device/cache overrides may be frozen here")
			}
		}
	}
	expectedKind, isLab := labEngineKinds[ident]
	if !isLab {
		if _, hasSHA := model["sha256"]; hasSHA {
			return planContractErr("config.model.sha256", "model weight sha256 is only supported for mock lab adapters")
		}
		if kind, hasKind := model["kind"]; hasKind && kind != "gguf" {
			return planContractErr("config.model.kind", "legacy adapter requires GGUF")
		}
		return nil
	}
	for _, key := range []string{"kind", "bytes", "sha256"} {
		if _, ok := model[key]; !ok {
			return planContractErr("config.model."+key, "required for a lab adapter")
		}
	}
	suffix := ".ninfer"
	if ident == "kvmem" {
		suffix = ".gguf"
	}
	if model["kind"] != expectedKind {
		return planContractErr("config.model.kind", "engine/asset kind mismatch")
	}
	if pathSuffixLower(stringVal(model["local_path"]), true) != suffix {
		return planContractErr("config.model.local_path", "engine/asset extension mismatch")
	}
	if backend := stringVal(eng["backend"]); backend != "cpu" && backend != "cuda" {
		return planContractErr("config.engine.backend", "Windows CPU/CUDA only")
	}
	for _, key := range []string{"working_directory", "asset_manifest"} {
		if _, ok := eng[key]; !ok {
			return planContractErr("config.engine."+key, "required for a lab adapter")
		}
	}
	if !isWindowsAbsPath(stringVal(eng["working_directory"])) {
		return planContractErr("config.engine.working_directory", "requires an absolute Windows path")
	}
	if ident == "ninfer" {
		for _, key := range []string{"component_ledger_path", "component_ledger_sha256"} {
			if _, ok := model[key]; !ok {
				return planContractErr("config.model."+key, "required for a native container")
			}
		}
	}
	if gen["seed_support"] != "supported" {
		return planContractErr("config.generation.seed_support", "seed support must be frozen")
	}
	if gen["reasoning_mode"] != "off" {
		return planContractErr("config.generation.reasoning_mode", "serial text baseline requires reasoning off")
	}
	if cond["cache_policy"] != "disabled" {
		return planContractErr("config.conditions.cache_policy", "serial text baseline requires disabled cache")
	}
	if sd, ok := eng["slots_debug"].(bool); ok && sd {
		return planContractErr("config.engine.slots_debug", "legacy slots diagnostics do not apply")
	}
	return validateLabAssetManifest(ident, eng, model)
}

func validateLabAssetManifest(ident string, eng, model map[string]any) error {
	const field = "config.engine.asset_manifest"
	const maxManifestBytes int64 = 64 * 1024 * 1024 * 1024
	entries, _ := asSlice(eng["asset_manifest"])
	var totalBytes int64
	seenNames := make(map[string]bool, len(entries))
	parsed := make([]map[string]any, 0, len(entries))
	for _, reItem := range entries {
		em, ok := asMap(reItem)
		if !ok {
			continue
		}
		parsed = append(parsed, em)
		b, ok := asInt64(em["bytes"])
		if !ok || b < 0 || b > maxManifestBytes-totalBytes {
			return planContractErr(field, "manifest exceeds resource bounds")
		}
		totalBytes += b
		rawPath := stringVal(em["path"])
		if !isWindowsAbsPath(rawPath) {
			return planContractErr(field, "requires absolute Windows asset paths")
		}
		folded := strings.ToLower(normalizeWindowsPath(rawPath))
		if seenNames[folded] {
			return planContractErr(field, "duplicate asset path")
		}
		seenNames[folded] = true
	}
	if len(parsed) > 256 || totalBytes > maxManifestBytes {
		return planContractErr(field, "manifest exceeds resource bounds")
	}

	type binding struct {
		path, role, digest string
		size               *int64
	}
	modelBytes, _ := asInt64(model["bytes"])
	bindings := []binding{
		{stringVal(model["local_path"]), "model", stringVal(model["sha256"]), &modelBytes},
		{stringVal(eng["binary_path"]), "engine", stringVal(eng["binary_sha256"]), nil},
		{stringVal(model["template_path"]), "template", stringVal(model["template_sha256"]), nil},
	}
	if ident == "ninfer" {
		bindings = append(bindings, binding{stringVal(model["component_ledger_path"]), "component_ledger", stringVal(model["component_ledger_sha256"]), nil})
	}
	for _, b := range bindings {
		wantFolded := strings.ToLower(normalizeWindowsPath(b.path))
		var matches []map[string]any
		for _, em := range parsed {
			if strings.ToLower(normalizeWindowsPath(stringVal(em["path"]))) == wantFolded {
				matches = append(matches, em)
			}
		}
		if len(matches) != 1 || matches[0]["role"] != b.role || matches[0]["sha256"] != b.digest {
			return planContractErr(field, "asset binding missing or inconsistent")
		}
		if b.size != nil {
			if eb, _ := asInt64(matches[0]["bytes"]); eb != *b.size {
				return planContractErr(field, "asset binding missing or inconsistent")
			}
		}
	}
	for _, role := range []string{"model", "engine", "template", "component_ledger"} {
		count := 0
		for _, em := range parsed {
			if em["role"] == role {
				count++
			}
		}
		want := 1
		if role == "component_ledger" && ident != "ninfer" {
			want = 0
		}
		if count != want {
			return planContractErr(field, "ambiguous asset role")
		}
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
	selected, _ := stringSlice(asMapOrEmpty(workload["protocol"])["case_ids"])
	selSet, recSet := make(map[string]bool, len(selected)), make(map[string]bool, len(records))
	for _, id := range selected {
		selSet[id] = true
	}
	for _, rr := range records {
		recSet[stringVal(asMapOrEmpty(rr)["case_id"])] = true
	}
	if len(records) != len(selected) || len(recSet) != len(selSet) {
		return nil, planContractErr("position_cases", "must cover each frozen case exactly once")
	}
	for id := range recSet {
		if !selSet[id] {
			return nil, planContractErr("position_cases", "must cover each frozen case exactly once")
		}
	}
	caseMap := map[string]map[string]any{}
	rawCases, _ := asSlice(bundle["cases"])
	for _, rc := range rawCases {
		cm := asMapOrEmpty(rc)
		caseMap[stringVal(cm["case_id"])] = cm
	}
	families := map[string][]byte{}
	for _, rr := range records {
		rec := asMapOrEmpty(rr)
		cm := caseMap[stringVal(rec["case_id"])]
		if cm == nil {
			return nil, planContractErr("position_cases", "must cover each frozen case exactly once")
		}
		cat := stringVal(cm["category"])
		if cat == "performance" || cat == "svg" {
			return nil, planContractErr("position_cases", "requires a quality-scored case")
		}
		prompt := stringVal(cm["prompt"])
		if evidence.SHA256Bytes([]byte(prompt)) != stringVal(rec["prompt_sha256"]) {
			return nil, planContractErr("position_cases.prompt_sha256", "differs from frozen text")
		}
		runes := []rune(prompt)
		start, _ := asInt64(rec["body_start"])
		end, _ := asInt64(rec["body_end"])
		if start < 0 || start >= end || end > int64(len(runes)) {
			return nil, planContractErr("position_cases.body", "invalid character bounds")
		}
		spans, _ := asSlice(rec["evidence_spans"])
		wantSpans := 2
		if rec["task_kind"] == "retrieval" {
			wantSpans = 1
		}
		if len(spans) != wantSpans {
			return nil, planContractErr("position_cases.evidence_spans", "wrong evidence count")
		}
		prev := start
		evHashes := make([]any, 0, len(spans))
		for _, rs := range spans {
			sp := asMapOrEmpty(rs)
			sStart, _ := asInt64(sp["start"])
			sEnd, _ := asInt64(sp["end"])
			if sStart < prev || sStart >= sEnd || sEnd > end {
				return nil, planContractErr("position_cases.evidence_spans", "unordered or overlapping spans")
			}
			if evidence.SHA256Bytes([]byte(string(runes[sStart:sEnd]))) != stringVal(sp["sha256"]) {
				return nil, planContractErr("position_cases.evidence_spans", "evidence text hash mismatch")
			}
			prev = sEnd
			evHashes = append(evHashes, sp["sha256"])
		}
		sig, err := canonicaljson.MarshalCompact(map[string]any{
			"category": cat, "rules": cm["rules"], "reference_answer": stringVal(cm["reference_answer"]),
			"answer_policy": bundle["answer_policy"], "prefix": string(runes[:start]),
			"suffix": string(runes[end:]), "kind": rec["task_kind"], "evidence": evHashes,
		})
		if err != nil {
			return nil, err
		}
		fid := stringVal(rec["family_id"])
		if existing, ok := families[fid]; ok && !bytes.Equal(existing, sig) {
			return nil, planContractErr("position_cases.family_id", "family changes evidence or scoring rules")
		}
		families[fid] = sig
	}
	return families, nil
}

func registerPositionFamilies(workload, bundle map[string]any, families map[string][]byte) error {
	fams, err := validatePositionCases(workload, bundle)
	if err != nil {
		return err
	}
	for fid, sig := range fams {
		if existing, ok := families[fid]; ok && !bytes.Equal(existing, sig) {
			return planContractErr("position_cases.family_id", "family changes question, evidence or scoring across workloads")
		}
		families[fid] = sig
	}
	return nil
}

func validateLineage(workload, cfg map[string]any) error {
	if err := validateLineageRecords(workload); err != nil {
		return err
	}
	lineage, ok := asMap(workload["model_lineage"])
	if !ok {
		return nil
	}
	model := asMapOrEmpty(cfg["model"])
	if lineage["packing"] != model["packing"] {
		return planContractErr("experiment.workloads.model_lineage", "output differs from config")
	}
	if sha, hasSHA := model["sha256"]; hasSHA && lineage["output_sha256"] != sha {
		return planContractErr("experiment.workloads.model_lineage", "output differs from config")
	}
	arts, _ := asSlice(lineage["base_artifacts"])
	seen := make(map[string]bool, len(arts))
	for _, ra := range arts {
		name := stringVal(asMapOrEmpty(ra)["name"])
		if seen[name] {
			return planContractErr("experiment.workloads.model_lineage", "duplicate base artifact name")
		}
		seen[name] = true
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
	parseRec := func(raw any, isConv bool) (map[string]any, error) {
		rm, ok := asMap(raw)
		if !ok {
			return nil, planContractErr(recPath, "invalid receipt JSON")
		}
		text := stringVal(rm["text"])
		if evidence.SHA256Bytes([]byte(text)) != stringVal(rm["sha256"]) {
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
		ec, ecOk := asInt64(rec["exit_code"])
		if !ecOk || !isStrictInt(rec["exit_code"]) || ec != 0 || !isHex64(rec["tool_sha256"]) || !isHex64(rec["recipe_sha256"]) || !isHex64(rec["output_sha256"]) {
			return nil, planContractErr(recPath, "invalid receipt schema")
		}
		if isConv {
			arts, aOk := asSlice(rec["base_artifacts"])
			if !hasExactKeys(rec, []string{"definition", "base_repo", "base_revision", "base_artifacts", "tokenizer_sha256", "tool_sha256", "recipe_sha256", "output_sha256", "exit_code"}) ||
				rec["definition"] != "conversion_receipt.v1" || stringVal(rec["base_repo"]) == "" ||
				!revisionRe.MatchString(stringVal(rec["base_revision"])) || !aOk || len(arts) == 0 || !isHex64(rec["tokenizer_sha256"]) {
				return nil, planContractErr(recPath, "invalid receipt schema")
			}
			for _, ra := range arts {
				if am, ok := asMap(ra); !ok || !hasExactKeys(am, []string{"name", "sha256"}) || stringVal(am["name"]) == "" || !isHex64(am["sha256"]) {
					return nil, planContractErr(recPath, "invalid receipt schema")
				}
			}
		} else if !hasExactKeys(rec, []string{"definition", "input_sha256", "tool_sha256", "recipe_sha256", "output_sha256", "packing", "exit_code"}) ||
			rec["definition"] != "quantization_receipt.v1" || !isHex64(rec["input_sha256"]) || stringVal(rec["packing"]) == "" {
			return nil, planContractErr(recPath, "invalid receipt schema")
		}
		return rec, nil
	}
	conv, err := parseRec(recs["conversion"], true)
	if err != nil {
		return err
	}
	quant, err := parseRec(recs["quantization"], false)
	if err != nil {
		return err
	}
	for _, k := range []string{"base_repo", "base_revision", "tokenizer_sha256"} {
		if conv[k] != lineage[k] {
			return planContractErr(recPath, "conversion source differs from declaration")
		}
	}
	if !sameArtifactList(conv["base_artifacts"], lineage["base_artifacts"]) {
		return planContractErr(recPath, "conversion artifacts differ from declaration")
	}
	for _, pair := range []struct {
		stage string
		rec   map[string]any
	}{{"conversion", conv}, {"quantization", quant}} {
		for _, f := range []string{"tool_sha256", "recipe_sha256"} {
			if pair.rec[f] != lineage[pair.stage+"_"+f] {
				return planContractErr(recPath, "tool or recipe differs from declaration")
			}
		}
	}
	if quant["input_sha256"] != conv["output_sha256"] {
		return planContractErr(recPath, "conversion and quantization chain broken")
	}
	if quant["output_sha256"] != lineage["output_sha256"] || quant["packing"] != lineage["packing"] {
		return planContractErr(recPath, "quantized output differs from declaration")
	}
	return nil
}

func sameArtifactList(rawA, rawB any) bool {
	slA, okA := asSlice(rawA)
	slB, okB := asSlice(rawB)
	if !okA || !okB || len(slA) != len(slB) {
		return false
	}
	mapA := make(map[string]string, len(slA))
	for _, item := range slA {
		m, ok := asMap(item)
		if !ok {
			return false
		}
		name := stringVal(m["name"])
		if _, dup := mapA[name]; dup {
			return false
		}
		mapA[name] = stringVal(m["sha256"])
	}
	for _, item := range slB {
		m, ok := asMap(item)
		if !ok || mapA[stringVal(m["name"])] != stringVal(m["sha256"]) {
			return false
		}
	}
	return true
}
