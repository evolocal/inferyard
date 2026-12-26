package core

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
	"inferyard/internal/scoring"
)

// RuleCheck aliases reporting.RuleCheck (= scoring.RuleCheck) so ReportRequest.RuleChecks
// and CaseProgress.RuleChecks share the exact same type across Studio.
type RuleCheck = reporting.RuleCheck

func ruleCheckStringVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		if raw, err := json.Marshal(x); err == nil {
			return string(raw)
		}
		return ""
	}
}

func decodeRuleCheckMap(m map[string]any) (RuleCheck, bool) {
	if len(m) == 0 {
		return RuleCheck{}, false
	}
	rule := strings.TrimSpace(ruleCheckStringVal(m["rule"]))
	label := strings.TrimSpace(ruleCheckStringVal(m["label"]))
	if rule == "" && label == "" {
		return RuleCheck{}, false
	}
	passed, _ := m["passed"].(bool)
	actual := ruleCheckStringVal(m["actual"])
	if _, hasActual := m["actual"]; !hasActual {
		actual = ruleCheckStringVal(m["observed"])
	}
	msg := strings.TrimSpace(ruleCheckStringVal(m["message"]))
	if msg == "" {
		msg = strings.TrimSpace(ruleCheckStringVal(m["reason"]))
	}
	return RuleCheck{
		Rule:     cmp.Or(rule, label),
		Label:    cmp.Or(label, rule),
		Passed:   passed,
		Expected: ruleCheckStringVal(m["expected"]),
		Actual:   actual,
		Message:  msg,
	}, true
}

// DecodeRuleChecks parses a rule_checks (or legacy rule_results) array into []RuleCheck.
// Unknown or absent shapes return nil gracefully.
func DecodeRuleChecks(raw any) []RuleCheck {
	switch v := raw.(type) {
	case nil:
		return nil
	case []RuleCheck:
		return pick(len(v) > 0, slices.Clone(v), ([]RuleCheck)(nil))
	case []map[string]any:
		out := make([]RuleCheck, 0, len(v))
		for _, m := range v {
			if rc, ok := decodeRuleCheckMap(m); ok {
				out = append(out, rc)
			}
		}
		return pick(len(out) > 0, out, ([]RuleCheck)(nil))
	case []any:
		out := make([]RuleCheck, 0, len(v))
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if rc, ok := decodeRuleCheckMap(m); ok {
					out = append(out, rc)
				}
			}
		}
		return pick(len(out) > 0, out, ([]RuleCheck)(nil))
	case json.RawMessage:
		var list []any
		if json.Unmarshal(v, &list) == nil {
			return DecodeRuleChecks(list)
		}
	case []byte:
		var list []any
		if json.Unmarshal(v, &list) == nil {
			return DecodeRuleChecks(list)
		}
	}
	return nil
}

// DecodeRuleChecksFromScore decodes structured RuleChecks from a score event payload,
// preferring explicit "rule_checks" and falling back to scoring.ExtractRuleChecks / "rule_results".
func DecodeRuleChecksFromScore(score map[string]any) []RuleCheck {
	if len(score) == 0 {
		return nil
	}
	if checks := DecodeRuleChecks(score["rule_checks"]); len(checks) > 0 {
		return checks
	}
	if _, hasRR := score["rule_results"]; hasRR {
		if checks := scoring.ExtractRuleChecks(score, nil); len(checks) > 0 {
			return checks
		}
		return DecodeRuleChecks(score["rule_results"])
	}
	return nil
}

// ExtractReportRuleChecksFromJSON extracts optional per-run, per-case rule_checks from a raw
// studio.json document without rejecting older reports that omit rule_checks.
func ExtractReportRuleChecksFromJSON(raw []byte) map[string]map[string][]RuleCheck {
	out := map[string]map[string][]RuleCheck{}
	var doc struct {
		Runs []struct {
			Source struct {
				RunID string `json:"run_id"`
			} `json:"source"`
			Requests []struct {
				CaseID     string          `json:"case_id"`
				RuleChecks json.RawMessage `json:"rule_checks,omitempty"`
			} `json:"requests"`
		} `json:"runs"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return out
	}
	for _, run := range doc.Runs {
		rid := strings.TrimSpace(run.Source.RunID)
		if rid == "" {
			continue
		}
		for _, req := range run.Requests {
			cid := strings.TrimSpace(req.CaseID)
			if cid == "" || len(req.RuleChecks) == 0 {
				continue
			}
			if checks := DecodeRuleChecks(req.RuleChecks); len(checks) > 0 {
				if out[rid] == nil {
					out[rid] = map[string][]RuleCheck{}
				}
				out[rid][cid] = checks
			}
		}
	}
	return out
}

// ReadRunRuleChecks reads per-case RuleChecks from a local run directory's events.jsonl
// score records (gracefully returning an empty map if unavailable).
func ReadRunRuleChecks(runDir string) map[string][]RuleCheck {
	out := map[string][]RuleCheck{}
	dir := strings.TrimSpace(runDir)
	if dir == "" {
		return out
	}
	rows, _, err := evidence.TailLog(dir, "events.jsonl", evidence.Cursor{})
	if err != nil {
		return out
	}
	reqToCase := map[string]string{}
	for _, rec := range rows {
		m := document(rec.Raw)
		reqID := str(text(m["request_id"]))
		d := obj(m["data"])
		switch rec.EventType {
		case "request_started":
			if cid := str(text(d["case_id"])); reqID != "" && cid != "" {
				reqToCase[reqID] = cid
			}
		case "score":
			cid := reqToCase[reqID]
			if cid == "" {
				continue
			}
			if checks := DecodeRuleChecksFromScore(d); len(checks) > 0 {
				out[cid] = checks
			}
		}
	}
	return out
}

// ReportRuleChecks resolves per-run, per-case RuleChecks for a report reference.
// It reads embedded rule_checks from studio.json when present and falls back to local run
// events.jsonl score records for older reports whose raw runs are still on disk.
func (s *Service) ReportRuleChecks(reference string) (map[string]map[string][]RuleCheck, *ApiError) {
	if nodeID, repID, isRem := parseRemoteReportRef(reference); isRem {
		if !validNodeID(nodeID) || !validRemoteCacheID(repID) {
			return nil, Err("invalid_request")
		}
		var blob []byte
		_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
			b, _, found, qErr := queryRemoteReportField[[]byte](sdb, ctx, "studio_json", s.remoteReportsScopeKey(), nodeID, repID)
			if qErr == nil && found {
				blob = b
			}
			return nil
		})
		if len(blob) == 0 {
			if p := s.remoteDiskPath(nodeID, repID, "studio.json"); p != "" {
				blob, _ = os.ReadFile(p)
			}
		}
		if len(blob) == 0 {
			return nil, Err("not_found")
		}
		return ExtractReportRuleChecksFromJSON(blob), nil
	}
	p, apiErr := s.resolveReportStudioJSON(reference)
	if apiErr != nil {
		return nil, apiErr
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, reportUnreadable()
	}
	out := ExtractReportRuleChecksFromJSON(raw)
	if idx, _, lErr := s.loadStudioReport(p); lErr == nil {
		repDir := filepath.Dir(p)
		for _, run := range idx.Runs {
			rid := strings.TrimSpace(run.Source.RunID)
			if rid == "" || len(out[rid]) > 0 {
				continue
			}
			src := strings.TrimSpace(run.Source.Path)
			if src == "" {
				continue
			}
			if !filepath.IsAbs(src) {
				src = filepath.Join(repDir, src)
			}
			if checks := ReadRunRuleChecks(src); len(checks) > 0 {
				out[rid] = checks
			}
		}
	}
	return out, nil
}
