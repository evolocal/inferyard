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

type RuleCheck = reporting.RuleCheck

func obj(v any) object           { m, _ := v.(map[string]any); return m }
func document(raw []byte) object { var m object; _ = json.Unmarshal(raw, &m); return m }
func payload(raw []byte, name string) object {
	return obj(obj(obj(document(raw)["documents"])[name])["payload"])
}
func text(v any) *string { s, ok := v.(string); return pick(ok && s != "", &s, (*string)(nil)) }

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

func extractBundleCaseDocs(raw []byte) map[string]map[string]any {
	out := map[string]map[string]any{}
	cases, _ := payload(raw, "bundle")["cases"].([]any)
	for _, entry := range cases {
		m := obj(entry)
		if id := str(text(m["case_id"])); id != "" {
			out[id] = m
		}
	}
	return out
}

func DecodeRuleChecksFromScore(score map[string]any) []RuleCheck {
	return DecodeRuleChecksFromScoreWithCase(score, nil)
}

func DecodeRuleChecksFromScoreWithCase(score, caseDoc map[string]any) []RuleCheck {
	if len(score) == 0 {
		return nil
	}
	if checks := DecodeRuleChecks(score["rule_checks"]); len(checks) > 0 {
		return checks
	}
	if _, hasRR := score["rule_results"]; hasRR {
		if checks := scoring.ExtractRuleChecks(score, caseDoc); len(checks) > 0 {
			return checks
		}
		return DecodeRuleChecks(score["rule_results"])
	}
	return nil
}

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
	var caseDocs map[string]map[string]any
	if inRaw, rErr := os.ReadFile(filepath.Join(dir, "inputs.json")); rErr == nil {
		caseDocs = extractBundleCaseDocs(inRaw)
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
			if checks := DecodeRuleChecksFromScoreWithCase(d, caseDocs[cid]); len(checks) > 0 {
				out[cid] = checks
			}
		}
	}
	return out
}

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
