package evidence

import "strings"

func bundleCasesMap(bundle map[string]any) map[string]map[string]any {
	cases := map[string]map[string]any{}
	if sl, ok := asSlice(bundle["cases"]); ok {
		for _, item := range sl {
			if m, ok := asMap(item); ok {
				if cid, ok := m["case_id"].(string); ok {
					cases[cid] = m
				}
			}
		}
	}
	return cases
}

// ExpectedPrompt returns the frozen prompt text for an event (formal case or probe/warmup prompt).
func ExpectedPrompt(config map[string]any, cases map[string]map[string]any, event map[string]any) (string, error) {
	phase, _ := event["phase"].(string)
	if phase == "formal" {
		data, _ := asMap(event["data"])
		cid, _ := data["case_id"].(string)
		c, ok := cases[cid]
		if !ok {
			return "", NewEvidenceError("formal_plan_identity_mismatch")
		}
		p, ok := c["prompt"].(string)
		if !ok {
			return "", NewEvidenceError("formal_plan_identity_mismatch")
		}
		return p, nil
	}
	execCfg, _ := asMap(config["execution"])
	p, ok := execCfg[phase+"_prompt"].(string)
	if !ok {
		return "", NewEvidenceError("invalid_request_phase")
	}
	return p, nil
}

// RequestBodyForAdapter builds the deterministic request JSON body for an adapter.
func RequestBodyForAdapter(config map[string]any, prompt string, stream bool) (map[string]any, error) {
	eng, _ := asMap(config["engine"])
	gen, _ := asMap(config["generation"])
	adapter, _ := eng["adapter"].(string)
	messages := []any{map[string]any{"role": "user", "content": prompt}}
	switch adapter {
	case "prism_llama_server_v1", "llama_cpp_b11146_v1":
		model, _ := asMap(config["model"])
		cond, _ := asMap(config["conditions"])
		body := map[string]any{
			"model":                model["display_name"],
			"messages":             messages,
			"n":                    int64(1),
			"stream":               stream,
			"cache_prompt":         cond["cache_policy"] == "enabled",
			"chat_template_kwargs": map[string]any{"enable_thinking": gen["reasoning_mode"] == "on"},
		}
		for k, v := range gen {
			if k != "seed_support" && k != "reasoning_mode" {
				body[k] = deepCopyValue(v)
			}
		}
		if stream {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
		return body, nil
	case "kvmem", "ninfer":
		model, _ := asMap(config["model"])
		body := map[string]any{
			"model":    model["display_name"],
			"messages": messages,
			"n":        int64(1),
			"stream":   stream,
		}
		for k, v := range gen {
			if k != "seed_support" && k != "reasoning_mode" {
				body[k] = deepCopyValue(v)
			}
		}
		if stream {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
		return body, nil
	case LocalAdapter:
		family, _ := eng["family"].(string)
		body := map[string]any{
			"model":       eng["served_model"],
			"messages":    messages,
			"temperature": gen["temperature"],
			"max_tokens":  gen["max_tokens"],
			"stream":      stream,
		}
		if stream {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
		if PromptCacheDisabled(config) {
			body["cache_prompt"] = false
		}
		if evidenceUsesReasoningEffort(family) {
			model, _ := asMap(config["model"])
			served, _ := eng["served_model"].(string)
			disp, _ := model["display_name"].(string)
			lpath, _ := model["local_path"].(string)
			ident := strings.ToLower(served + " " + disp + " " + lpath)
			if mode, exists := gen["reasoning_mode"]; exists && mode != nil {
				if mode == "on" {
					if strings.Contains(ident, "qwen4-35b-a3b") {
						body["reasoning_effort"] = "high"
					} else {
						body["reasoning_effort"] = "medium"
					}
				} else {
					body["reasoning_effort"] = "none"
				}
			}
		} else if mode, exists := gen["reasoning_mode"]; exists {
			body["chat_template_kwargs"] = map[string]any{"enable_thinking": mode == "on"}
		}
		return body, nil
	default:
		return nil, &ContractError{Field: "config.engine.adapter", Reason: "adapter is not implemented"}
	}
}

func requirePrismEngine(trial *TrialEvidence, manifestFiles map[string]any, caps *EngineCapabilities, unsealedReason, unverifiedReason string) error {
	if manifestFiles != nil {
		sealed, err := ObservationSealed(trial, "service_properties", "", "", manifestFiles)
		if err != nil {
			return err
		}
		if !sealed {
			return NewEvidenceError(unsealedReason)
		}
	}
	var c EngineCapabilities
	if caps != nil {
		c = *caps
	} else {
		var err error
		c, err = BoundCapabilities(trial.root, manifestFiles, trial)
		if err != nil {
			return err
		}
	}
	if !c.PrismDefinition {
		return NewEvidenceError(unverifiedReason)
	}
	return nil
}
