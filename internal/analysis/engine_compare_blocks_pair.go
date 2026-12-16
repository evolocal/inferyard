package analysis

import "inferyard/internal/contracts/canonicaljson"

func blockServiceKey(td *TrialData) (string, bool) {
	svc := asMap(pathGet(td.ComparisonMap(), "identity.local_engine.binding.service"))
	if svc == nil {
		return "", false
	}
	pid, okPID := strictInt(svc["pid"])
	ticks := svc["start_ticks"]
	if !okPID || ticks == nil {
		return "", false
	}
	raw, err := canonicaljson.MarshalCompact([]any{pid, ticks})
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func blockSideScope(td *TrialData) map[string]any {
	cfgPart := make(map[string]any, len(engineSideScopeKeys))
	for _, k := range engineSideScopeKeys {
		cfgPart[k] = td.Config[k]
	}
	return map[string]any{
		"config":        cfgPart,
		"bundle_sha256": td.Selection["bundle_sha256"],
		"case_ids":      td.Selection["case_ids"],
	}
}

func partitionBlockStructure(ordered []*TrialData, blockers *[]string) ([]*TrialData, []*TrialData) {
	if len(ordered) == 0 {
		return nil, nil
	}
	fams := make([]any, len(ordered))
	for i, d := range ordered {
		fams[i] = asMap(d.Config["engine"])["family"]
	}
	for i := 0; i+1 < len(fams); i++ {
		if deepEqualJSON(fams[i], fams[i+1]) {
			*blockers = append(*blockers, "blocks_not_interleaved")
			break
		}
	}
	left, right := []*TrialData{}, []*TrialData{}
	for i, d := range ordered {
		if deepEqualJSON(fams[i], fams[0]) {
			left = append(left, d)
		} else {
			right = append(right, d)
		}
	}
	if len(left) != len(right) || len(left) < engineComparisonMinBlocks {
		*blockers = append(*blockers, "insufficient_blocks")
	}
	for _, side := range [][]*TrialData{left, right} {
		if len(side) < 2 {
			continue
		}
		firstScope := blockSideScope(side[0])
		for _, d := range side[1:] {
			if !deepEqualJSON(blockSideScope(d), firstScope) {
				*blockers = append(*blockers, "side_configuration_changed")
				break
			}
		}
	}
	seenSvc := map[string]bool{}
	anyUnknown, anyDup := false, false
	for _, d := range ordered {
		sk, ok := blockServiceKey(d)
		if !ok {
			anyUnknown = true
			continue
		}
		if seenSvc[sk] {
			anyDup = true
		}
		seenSvc[sk] = true
	}
	if anyUnknown {
		*blockers = append(*blockers, "block_service_unknown")
	} else if anyDup {
		*blockers = append(*blockers, "block_service_not_replaced")
	}
	return left, right
}

func usageDetailInt(row map[string]any, field string) (int64, bool) {
	ud := asMap(row["usage_detail"])
	if ud == nil {
		return 0, false
	}
	return strictInt(ud[field])
}

func blockRequestMetrics(row map[string]any) map[string]any {
	tokens, _ := strictInt(row["completion_tokens"])
	sendNS, _ := strictInt(row["t_send_ns"])
	termNS, _ := strictInt(row["t_terminal_ns"])
	e2e := float64(termNS-sendNS) / 1e6
	var ttftVal any
	var ttftF float64
	hasTTFT := false
	if row["t_first_content_ns"] != nil {
		if firstNS, ok := strictInt(row["t_first_content_ns"]); ok {
			ttftF = float64(firstNS-sendNS) / 1e6
			ttftVal, hasTTFT = ttftF, true
		}
	}
	var bodyVal any
	if row["t_first_body_ns"] != nil {
		if bodyNS, ok := strictInt(row["t_first_body_ns"]); ok {
			bodyVal = float64(bodyNS-sendNS) / 1e6
		}
	}
	var tpsVal, decodeVal any
	if e2e > 0 {
		tpsVal = float64(tokens) / (e2e / 1e3)
	}
	if hasTTFT && tokens > 1 {
		decodeVal = (e2e - ttftF) / float64(tokens-1)
	}
	return map[string]any{
		"first_content_ms":          ttftVal,
		"first_body_text_ms":        bodyVal,
		"e2e_ms":                    e2e,
		"output_tokens_per_second":  tpsVal,
		"client_decode_interval_ms": decodeVal,
	}
}

func pairBlockRequests(
	left, right *TrialData,
	blockers *[]string,
	mismatches *[]map[string]any,
	cacheEvidence map[string]map[string]struct{},
	crossFormat bool,
) ([][2]map[string]any, map[string]any, int) {
	rightByIdx := map[int64]map[string]any{}
	for _, r := range right.Requests {
		if idx, ok := strictInt(r["plan_index"]); ok {
			rightByIdx[idx] = r
		}
	}
	pairs, excluded := [][2]map[string]any{}, map[string]any{}
	incExcluded := func(k string) {
		prev, _ := excluded[k].(int)
		excluded[k] = prev + 1
	}
	unmatched := 0
	sides := [2]struct {
		name string
		td   *TrialData
	}{{"left", left}, {"right", right}}

	for _, a := range left.Requests {
		idx, okIdx := strictInt(a["plan_index"])
		b := rightByIdx[idx]
		if !okIdx || b == nil || !deepEqualJSON(b["case_id"], a["case_id"]) {
			*blockers = append(*blockers, "request_order_differs")
			continue
		}
		if asString(a["execution_state"]) != "completed" || asString(b["execution_state"]) != "completed" {
			incExcluded("not_completed")
			continue
		}
		pA, okPA := usageDetailInt(a, "prompt_tokens")
		pB, okPB := usageDetailInt(b, "prompt_tokens")
		if !okPA || !okPB {
			*blockers = append(*blockers, "prompt_tokens_unobserved")
		} else if pA != pB {
			*blockers = append(*blockers, "prompt_tokens_differ")
			*mismatches = append(*mismatches, map[string]any{
				"case_id": a["case_id"], "prompt_tokens": []any{pA, pB},
			})
		}
		rows := [2]map[string]any{a, b}
		for i, s := range sides {
			cached, hasCached := usageDetailInt(rows[i], "cached_tokens")
			fam := asString(asMap(s.td.Config["engine"])["family"])
			structural := structuralColdCache[fam]
			if !hasCached && structural != "" {
				cacheEvidence[s.name][structural] = struct{}{}
			} else if !hasCached {
				*blockers = append(*blockers, s.name+".cold_cache_unverified")
			} else if cached > 0 {
				*blockers = append(*blockers, s.name+".cache_hit_observed")
			} else {
				cacheEvidence[s.name]["observed_zero_cached_tokens"] = struct{}{}
			}
		}
		cA, cB := a["completion_tokens"], b["completion_tokens"]
		if cA == nil || cB == nil {
			incExcluded("output_tokens_unobserved")
			continue
		}
		if !deepEqualJSON(cA, cB) {
			if !crossFormat {
				incExcluded("output_tokens_differ")
				continue
			}
			unmatched++
		}
		pairs = append(pairs, [2]map[string]any{blockRequestMetrics(a), blockRequestMetrics(b)})
	}
	return pairs, excluded, unmatched
}

func blockTuningComparison(left, right *TrialData) ([]map[string]any, string, error) {
	keys := comparisonTuningKeys(left.Config, right.Config)
	a, err := observeEngineTuningForTrial(left, keys)
	if err != nil {
		return nil, "", err
	}
	b, err := observeEngineTuningForTrial(right, keys)
	if err != nil {
		return nil, "", err
	}
	rows := make([]map[string]any, 0, len(keys))
	allSame := true
	for _, k := range keys {
		st := "different"
		if a[k]["value"] == nil || b[k]["value"] == nil {
			st = "unknown"
		} else if asString(a[k]["verification"]) != "mismatch" &&
			asString(b[k]["verification"]) != "mismatch" &&
			deepEqualJSON(a[k]["value"], b[k]["value"]) {
			st = "same"
		}
		if st != "same" {
			allSame = false
		}
		rows = append(rows, map[string]any{"key": k, "left": a[k], "right": b[k], "status": st})
	}
	scope := "product_configuration"
	if allSame {
		scope = "engine_implementation"
	}
	return rows, scope, nil
}
