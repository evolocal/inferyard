package analysis

import (
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

var (
	lineageRevisionRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	lineageBaseFields = []string{
		"base_repo", "base_revision", "base_artifacts", "tokenizer_sha256",
		"conversion_tool_sha256", "conversion_recipe_sha256", "quantization_tool_sha256",
	}
)

func isNonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

func validateArtifactList(raw any, fieldPath string) ([]map[string]any, error) {
	items, ok := toAnySlice(raw)
	if !ok || len(items) == 0 {
		return nil, &ContractError{Field: fieldPath, Reason: "invalid base_artifacts"}
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		m, okM := it.(map[string]any)
		if !okM || !hasExactMapKeys(m, "name", "sha256") || !isNonEmptyString(m["name"]) || !IsHex(m["sha256"], 64) {
			return nil, &ContractError{Field: fieldPath, Reason: "invalid base_artifact entry"}
		}
		out = append(out, m)
	}
	return out, nil
}

func validateLineageDecl(decl map[string]any) error {
	if decl == nil || !hasExactMapKeys(decl,
		"definition", "base_repo", "base_revision", "base_artifacts",
		"tokenizer_sha256", "conversion_tool_sha256", "conversion_recipe_sha256",
		"quantization_tool_sha256", "quantization_recipe_sha256", "output_sha256", "packing",
	) {
		return &ContractError{Field: "lineage.declaration", Reason: "invalid lineage declaration"}
	}
	if asString(decl["definition"]) != "declared_quantization_lineage.v1" ||
		!isNonEmptyString(decl["base_repo"]) ||
		!lineageRevisionRe.MatchString(asString(decl["base_revision"])) ||
		!IsHex(decl["tokenizer_sha256"], 64) ||
		!IsHex(decl["conversion_tool_sha256"], 64) ||
		!IsHex(decl["conversion_recipe_sha256"], 64) ||
		!IsHex(decl["quantization_tool_sha256"], 64) ||
		!IsHex(decl["quantization_recipe_sha256"], 64) ||
		!IsHex(decl["output_sha256"], 64) ||
		!isNonEmptyString(decl["packing"]) {
		return &ContractError{Field: "lineage.declaration", Reason: "invalid lineage fields"}
	}
	_, err := validateArtifactList(decl["base_artifacts"], "lineage.declaration")
	return err
}

func validateRawRecord(raw any, fieldPath string) (map[string]any, error) {
	m, ok := raw.(map[string]any)
	text, okT := m["text"].(string)
	if !ok || !hasExactMapKeys(m, "sha256", "text") || !IsHex(m["sha256"], 64) || !okT || len(text) == 0 || len(text) > 1_000_000 {
		return nil, &ContractError{Field: fieldPath, Reason: "invalid raw record"}
	}
	return m, nil
}

func parseLineageReceipt(raw any, isConversion bool) (map[string]any, error) {
	const recPath = "experiment.workloads.model_lineage_records"
	rm, err := validateRawRecord(raw, recPath)
	if err != nil {
		return nil, err
	}
	text := asString(rm["text"])
	if evidence.SHA256Bytes([]byte(text)) != asString(rm["sha256"]) {
		return nil, &ContractError{Field: recPath, Reason: "record bytes differ from hash"}
	}
	parsed, err := canonicaljson.ParseStrict([]byte(text))
	if err != nil {
		return nil, &ContractError{Field: recPath, Reason: "invalid receipt JSON"}
	}
	rec, ok := parsed.(map[string]any)
	if !ok {
		return nil, &ContractError{Field: recPath, Reason: "invalid receipt object"}
	}
	ec, okEC := strictInt(rec["exit_code"])
	if isConversion {
		if !hasExactMapKeys(rec, "definition", "base_repo", "base_revision", "base_artifacts",
			"tokenizer_sha256", "tool_sha256", "recipe_sha256", "output_sha256", "exit_code") ||
			asString(rec["definition"]) != "conversion_receipt.v1" ||
			!isNonEmptyString(rec["base_repo"]) ||
			!lineageRevisionRe.MatchString(asString(rec["base_revision"])) ||
			!IsHex(rec["tokenizer_sha256"], 64) || !IsHex(rec["tool_sha256"], 64) ||
			!IsHex(rec["recipe_sha256"], 64) || !IsHex(rec["output_sha256"], 64) || !okEC || ec != 0 {
			return nil, &ContractError{Field: recPath, Reason: "invalid conversion receipt"}
		}
		if _, err := validateArtifactList(rec["base_artifacts"], recPath); err != nil {
			return nil, err
		}
		return rec, nil
	}
	if !hasExactMapKeys(rec, "definition", "input_sha256", "tool_sha256", "recipe_sha256",
		"output_sha256", "packing", "exit_code") ||
		asString(rec["definition"]) != "quantization_receipt.v1" ||
		!IsHex(rec["input_sha256"], 64) || !IsHex(rec["tool_sha256"], 64) ||
		!IsHex(rec["recipe_sha256"], 64) || !IsHex(rec["output_sha256"], 64) ||
		!isNonEmptyString(rec["packing"]) || !okEC || ec != 0 {
		return nil, &ContractError{Field: recPath, Reason: "invalid quantization receipt"}
	}
	return rec, nil
}

func sortArtifactsByName(raw any) []map[string]any {
	list := asMapSlice(raw)
	out := make([]map[string]any, len(list))
	copy(out, list)
	slices.SortFunc(out, func(a, b map[string]any) int {
		return strings.Compare(asString(a["name"]), asString(b["name"]))
	})
	return out
}

func validateLineageRecords(workload map[string]any) (map[string]any, error) {
	const recPath = "experiment.workloads.model_lineage_records"
	recs := asMap(workload["model_lineage_records"])
	if recs == nil {
		return nil, nil
	}
	lineage := asMap(workload["model_lineage"])
	if lineage == nil {
		return nil, &ContractError{Field: recPath, Reason: "receipts require lineage declaration"}
	}
	if !hasExactMapKeys(recs, "conversion", "quantization") {
		return nil, &ContractError{Field: "lineage.records", Reason: "invalid lineage records"}
	}
	conv, err := parseLineageReceipt(recs["conversion"], true)
	if err != nil {
		return nil, err
	}
	quant, err := parseLineageReceipt(recs["quantization"], false)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"base_repo", "base_revision", "tokenizer_sha256"} {
		if !deepEqualJSON(conv[k], lineage[k]) {
			return nil, &ContractError{Field: recPath, Reason: "conversion source differs from declaration"}
		}
	}
	convArts := asMapSlice(conv["base_artifacts"])
	seenNames := make(map[string]bool, len(convArts))
	for _, a := range convArts {
		n := asString(a["name"])
		if seenNames[n] {
			return nil, &ContractError{Field: recPath, Reason: "conversion artifacts differ from declaration"}
		}
		seenNames[n] = true
	}
	if !deepEqualJSON(sortArtifactsByName(convArts), sortArtifactsByName(lineage["base_artifacts"])) {
		return nil, &ContractError{Field: recPath, Reason: "conversion artifacts differ from declaration"}
	}
	for _, st := range []struct {
		name string
		rec  map[string]any
	}{{"conversion", conv}, {"quantization", quant}} {
		for _, f := range []string{"tool_sha256", "recipe_sha256"} {
			if !deepEqualJSON(st.rec[f], lineage[st.name+"_"+f]) {
				return nil, &ContractError{Field: recPath, Reason: "tool or recipe differs from declaration"}
			}
		}
	}
	if !deepEqualJSON(quant["input_sha256"], conv["output_sha256"]) {
		return nil, &ContractError{Field: recPath, Reason: "conversion and quantization chain broken"}
	}
	if !deepEqualJSON(quant["output_sha256"], lineage["output_sha256"]) ||
		!deepEqualJSON(quant["packing"], lineage["packing"]) {
		return nil, &ContractError{Field: recPath, Reason: "quantized output differs from declaration"}
	}
	return conv, nil
}

func quantizationQualification(left, right *TrialData) map[string]any {
	reasons := map[string]struct{}{}
	lineages := make([]map[string]any, 0, 2)
	files := []map[string]any{}

	for _, pair := range []struct {
		label string
		td    *TrialData
	}{{"left", left}, {"right", right}} {
		workload, ok := trialWorkload(pair.td)
		if !ok {
			reasons[pair.label+":lineage_invalid"] = struct{}{}
			continue
		}
		lineage := asMap(workload["model_lineage"])
		if len(lineage) == 0 || !isTruthy(workload["model_lineage_records"]) {
			reasons[pair.label+":lineage_or_receipts_missing"] = struct{}{}
			continue
		}
		if _, err := validateLineageRecords(workload); err != nil {
			reasons[pair.label+":lineage_invalid"] = struct{}{}
			continue
		}
		model := asMap(pair.td.Config["model"])
		if model == nil {
			reasons[pair.label+":lineage_invalid"] = struct{}{}
			continue
		}
		if sha, hasSHA := model["sha256"]; (hasSHA && !deepEqualJSON(lineage["output_sha256"], sha)) ||
			!deepEqualJSON(lineage["packing"], model["packing"]) {
			reasons[pair.label+":output_binding_mismatch"] = struct{}{}
		}
		binding := asMap(pair.td.Config["quantization_artifact_binding"])
		if binding == nil || !hasExactMapKeys(binding, "root", "files") {
			reasons[pair.label+":artifact_file_bindings_missing"] = struct{}{}
		} else {
			bindingFiles := asMap(binding["files"])
			bindingRoot, okRoot := binding["root"].(string)
			localPath, okLocal := model["local_path"].(string)
			matched := false
			if okRoot && okLocal && bindingFiles != nil {
				if outRef, okOut := bindingFiles["output"].(string); okOut {
					resRoot, err1 := evidence.ResolvePath(bindingRoot)
					resOut, err2 := evidence.ResolvePath(evidence.JoinRaw(resRoot, outRef))
					resModel, err3 := evidence.ResolvePath(localPath)
					matched = err1 == nil && err2 == nil && err3 == nil && resOut == resModel
				}
			}
			if !matched {
				reasons[pair.label+":output_binding_mismatch"] = struct{}{}
			}
			if !okRoot {
				reasons[pair.label+":lineage_invalid"] = struct{}{}
				continue
			}
			verified, err := verifyLineageFiles(workload, bindingFiles, bindingRoot)
			if err != nil {
				reasons[pair.label+":lineage_invalid"] = struct{}{}
				continue
			}
			entry := shallowCopyMap(verified)
			entry["side"] = pair.label
			files = append(files, entry)
			if !asBool(verified["all_files_verified"]) {
				reasons[pair.label+":artifact_files_not_verified"] = struct{}{}
			}
		}
		lineages = append(lineages, lineage)
	}

	if len(lineages) != 2 {
		reasons["two_complete_lineages_required"] = struct{}{}
	} else {
		for _, key := range lineageBaseFields {
			a, b := lineages[0][key], lineages[1][key]
			if key == "base_artifacts" {
				a, b = sortArtifactsByName(a), sortArtifactsByName(b)
			}
			if !deepEqualJSON(a, b) {
				reasons["same_base_mismatch:"+key] = struct{}{}
			}
		}
		if deepEqualJSON(lineages[0]["packing"], lineages[1]["packing"]) ||
			deepEqualJSON(lineages[0]["output_sha256"], lineages[1]["output_sha256"]) {
			reasons["quantization_factor_not_different"] = struct{}{}
		}
	}
	return map[string]any{
		"definition":        "same_base_quantization.v1",
		"eligible":          len(reasons) == 0,
		"reasons":           sortedKeys(reasons),
		"file_verification": files,
		"limitations": []string{
			"local_file_and_receipt_identity_not_author_authentication",
			"performance_qualification_is_separate",
		},
	}
}
