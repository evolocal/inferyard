package evidence

import "slices"

// TokenBudgetDefinition is the current v2 token-budget observation schema identifier.
const TokenBudgetDefinition = "token-budgets.v2"

// TokenBudgetTarget identifies one planned (phase, case_id) token budget slot.
type TokenBudgetTarget struct {
	Phase  string
	CaseID string
}

// PlannedTokenBudgetInputs computes the expected ordered token budget inventory for a trial.
func PlannedTokenBudgetInputs(config map[string]any, selected []string, kind string) []TokenBudgetTarget {
	if kind == "check" {
		return []TokenBudgetTarget{{Phase: "probe"}}
	}
	var out []TokenBudgetTarget
	if execCfg, ok := asMap(config["execution"]); ok {
		if wc, ok := asInt64(execCfg["warmup_count"]); ok && wc > 0 {
			out = append(out, TokenBudgetTarget{Phase: "warmup"})
		}
	}
	for _, cid := range selected {
		out = append(out, TokenBudgetTarget{Phase: "formal", CaseID: cid})
	}
	return out
}

// TokenBudgetEntriesV2 validates a token-budgets.v2 observation object and returns its entries.
func TokenBudgetEntriesV2(value any) ([]map[string]any, error) {
	if err := RequireVersion(value, "definition", []any{TokenBudgetDefinition}, "token-budgets"); err != nil {
		return nil, err
	}
	m, ok := asMap(value)
	rawEntries, entriesOk := asSlice(m["entries"])
	if !ok || len(m) != 2 || m["definition"] != TokenBudgetDefinition || !entriesOk {
		return nil, NewEvidenceError("token_budget_definition_invalid")
	}
	seen := map[TokenBudgetTarget]bool{}
	entries := make([]map[string]any, 0, len(rawEntries))
	for _, raw := range rawEntries {
		entry, ok := asMap(raw)
		if !ok || len(entry) != 3 {
			return nil, NewEvidenceError("token_budget_entry_invalid")
		}
		if _, ok := asMap(entry["budget"]); !ok {
			return nil, NewEvidenceError("token_budget_entry_invalid")
		}
		phase, pOk := entry["phase"].(string)
		if !pOk || (phase != "probe" && phase != "warmup" && phase != "formal") {
			return nil, NewEvidenceError("token_budget_entry_invalid")
		}
		var cid string
		if phase == "formal" {
			s, sOk := entry["case_id"].(string)
			if !sOk || s == "" {
				return nil, NewEvidenceError("token_budget_entry_invalid")
			}
			cid = s
		} else if entry["case_id"] != nil {
			return nil, NewEvidenceError("token_budget_entry_invalid")
		}
		key := TokenBudgetTarget{Phase: phase, CaseID: cid}
		if seen[key] {
			return nil, NewEvidenceError("token_budget_inventory_mismatch")
		}
		seen[key] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// ValidateTokenBudgetInventory verifies that entries match the planned trial inputs.
func ValidateTokenBudgetInventory(value any, config map[string]any, selected []string, kind string) ([]map[string]any, error) {
	entries, err := TokenBudgetEntriesV2(value)
	if err != nil {
		return nil, err
	}
	observed := make([]TokenBudgetTarget, len(entries))
	for i, e := range entries {
		phase, _ := e["phase"].(string)
		cid, _ := e["case_id"].(string)
		observed[i] = TokenBudgetTarget{Phase: phase, CaseID: cid}
	}
	expected := PlannedTokenBudgetInputs(config, selected, kind)
	if slices.Equal(observed, expected) {
		return entries, nil
	}
	if kind != "check" {
		withProbe := append([]TokenBudgetTarget{{Phase: "probe"}}, expected...)
		if slices.Equal(observed, withProbe) {
			return entries, nil
		}
	}
	return nil, NewEvidenceError("token_budget_inventory_mismatch")
}

// ReadTokenBudgets reads, checks seal status, and validates token_budgets from trial.
func ReadTokenBudgets(trial *TrialEvidence, config map[string]any, selected []string, kind string) (string, map[string]any, error) {
	if kind == "" {
		kind = "run"
	}
	exists, err := trial.HasObservation("token_budgets", "", "")
	if err != nil {
		if IsEvidenceCode(err, "original_evidence_unsealed") {
			return "", nil, NewEvidenceError("token_budget_evidence_unsealed")
		}
		return "", nil, err
	}
	if !exists {
		return "", nil, nil
	}
	if trial.manifest != nil {
		sealed, sErr := trial.ObservationSealed("token_budgets", "", "")
		if sErr != nil {
			return "", nil, sErr
		}
		if !sealed {
			return "", nil, NewEvidenceError("token_budget_evidence_unsealed")
		}
	}
	val, err := trial.Observation("token_budgets", "", "")
	if err != nil {
		return "", nil, err
	}
	if _, err := ValidateTokenBudgetInventory(val, config, selected, kind); err != nil {
		return "", nil, err
	}
	return "token_budgets", val, nil
}

// ProbeTokenBudget extracts the probe budget record from a validated token-budgets.v2 map.
func ProbeTokenBudget(value any) (map[string]any, error) {
	entries, err := TokenBudgetEntriesV2(value)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e["phase"] == "probe" {
			b, _ := asMap(e["budget"])
			return b, nil
		}
	}
	return nil, NewEvidenceError("token_budget_inventory_mismatch")
}
