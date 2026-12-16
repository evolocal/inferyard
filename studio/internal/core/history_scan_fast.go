package core

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"inferyard/internal/evidence"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

type optString struct {
	s     string
	valid bool
}

func (o *optString) UnmarshalJSON(b []byte) error {
	o.s, o.valid = "", false
	if len(b) >= 2 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		o.s, o.valid = s, s != ""
	}
	return nil
}

func (o optString) ptr() *string {
	if !o.valid || o.s == "" {
		return nil
	}
	v := o.s
	return &v
}

type optBool bool

func (o *optBool) UnmarshalJSON(b []byte) error {
	*o = optBool(bytes.Equal(bytes.TrimSpace(b), []byte("true")))
	return nil
}

type fastRunInputsDoc struct {
	Documents struct {
		Run struct {
			Payload struct {
				Kind        optString `json:"kind"`
				Diagnostic  optBool   `json:"diagnostic"`
				TrialID     optString `json:"trial_id"`
				Relation    optString `json:"relation"`
				ParentRunID optString `json:"parent_run_id"`
			} `json:"payload"`
		} `json:"run"`
		Config struct {
			Payload struct {
				Model struct {
					DisplayName optString `json:"display_name"`
					LocalPath   optString `json:"local_path"`
				} `json:"model"`
				Engine struct {
					Adapter     optString `json:"adapter"`
					Family      optString `json:"family"`
					Backend     optString `json:"backend"`
					ServedModel optString `json:"served_model"`
				} `json:"engine"`
				Generation struct {
					ReasoningMode optString `json:"reasoning_mode"`
				} `json:"generation"`
				Conditions struct {
					ContextSize *float64 `json:"context_size"`
				} `json:"conditions"`
			} `json:"payload"`
		} `json:"config"`
		Bundle struct {
			Payload struct {
				BundleID optString `json:"bundle_id"`
				Cases    []struct {
					CaseID   optString `json:"case_id"`
					Category optString `json:"category"`
				} `json:"cases"`
			} `json:"payload"`
		} `json:"bundle"`
		Selection struct {
			Payload struct {
				CaseIDs json.RawMessage `json:"case_ids"`
			} `json:"payload"`
		} `json:"selection"`
		Plan struct {
			Payload struct {
				Experiment struct {
					Profile optString `json:"profile"`
				} `json:"experiment"`
				Trials json.RawMessage `json:"trials"`
			} `json:"payload"`
		} `json:"plan"`
	} `json:"documents"`
}

type parsedRunInputs struct {
	isContextSpeed, diagnostic                 bool
	kind, trialID, reasoningMode               string
	contextSize                                int64
	relation, parentRunID                      optString
	modelName, modelPath                       optString
	engine, engineFamily, backend, servedModel optString
	bundleID                                   optString
	categories                                 map[string]string
	selectionTotal                             *int64
	selectionCaseIDs, planTrials               []string
}

func parseRunInputsFast(raw []byte) (parsedRunInputs, bool) {
	var doc fastRunInputsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return parsedRunInputs{}, false
	}
	r, cfg := doc.Documents.Run.Payload, doc.Documents.Config.Payload
	var ctxSize int64
	if cfg.Conditions.ContextSize != nil && int64(*cfg.Conditions.ContextSize) > 0 {
		ctxSize = int64(*cfg.Conditions.ContextSize)
	}
	out := parsedRunInputs{
		isContextSpeed: doc.Documents.Plan.Payload.Experiment.Profile.s == "context-speed.v1",
		kind:           r.Kind.s, diagnostic: bool(r.Diagnostic), trialID: r.TrialID.s,
		reasoningMode: strings.TrimSpace(cfg.Generation.ReasoningMode.s), contextSize: ctxSize,
		relation: r.Relation, parentRunID: r.ParentRunID,
		modelName: cfg.Model.DisplayName, modelPath: cfg.Model.LocalPath,
		engine: cfg.Engine.Adapter, engineFamily: cfg.Engine.Family,
		backend: cfg.Engine.Backend, servedModel: cfg.Engine.ServedModel,
		bundleID: doc.Documents.Bundle.Payload.BundleID,
	}
	if out.isContextSpeed {
		return out, true
	}
	cases := doc.Documents.Bundle.Payload.Cases
	out.categories = make(map[string]string, len(cases))
	for _, c := range cases {
		if c.CaseID.s != "" {
			out.categories[c.CaseID.s] = c.Category.s
		}
	}
	if rawIDs := bytes.TrimSpace(doc.Documents.Selection.Payload.CaseIDs); len(rawIDs) > 0 && rawIDs[0] == '[' {
		var ids []string
		if json.Unmarshal(rawIDs, &ids) == nil {
			out.selectionTotal = ptr(int64(len(ids)))
			out.selectionCaseIDs = ids
		} else {
			var anyIDs []any
			if json.Unmarshal(rawIDs, &anyIDs) == nil {
				out.selectionTotal = ptr(int64(len(anyIDs)))
				out.selectionCaseIDs = make([]string, 0, len(anyIDs))
				for _, item := range anyIDs {
					if cid, ok := item.(string); ok {
						out.selectionCaseIDs = append(out.selectionCaseIDs, cid)
					}
				}
			}
		}
	}
	if rawTrials := bytes.TrimSpace(doc.Documents.Plan.Payload.Trials); len(rawTrials) > 0 && rawTrials[0] == '[' {
		var items []json.RawMessage
		if json.Unmarshal(rawTrials, &items) == nil {
			out.planTrials = make([]string, 0, len(items))
			for _, rawTr := range items {
				var tr struct {
					TrialID optString `json:"trial_id"`
				}
				if json.Unmarshal(rawTr, &tr) == nil {
					out.planTrials = append(out.planTrials, tr.TrialID.s)
				} else {
					out.planTrials = append(out.planTrials, "")
				}
			}
		}
	}
	return out, true
}

var (
	seqPrefixBytes     = []byte(`{"seq":`)
	seqKeyBytes        = []byte(`"seq"`)
	contentEventMarker = []byte(`,"event_type":"content"`)
	eventTypeKeyBytes  = []byte(`"event_type"`)
)

// fastTrySkipContentEvent validates and skips a standard top-level "content"
// streaming event without reflection or heap allocation.
// When handled is false, callers fall back to full typed JSON unmarshaling.
func fastTrySkipContentEvent(trimmed []byte, prevSeq int64) (seq int64, handled bool, err error) {
	if !bytes.HasPrefix(trimmed, seqPrefixBytes) {
		return 0, false, nil
	}
	i := len(seqPrefixBytes)
	start := i
	var parsedSeq int64
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		if i-start >= 18 {
			return 0, false, nil
		}
		parsedSeq = parsedSeq*10 + int64(trimmed[i]-'0')
		i++
	}
	if i == start || i >= len(trimmed) || trimmed[i] != ',' {
		return 0, false, nil
	}
	relIdx := bytes.Index(trimmed[i:], contentEventMarker)
	if relIdx < 0 {
		return 0, false, nil
	}
	etIdx := i + relIdx
	afterET := etIdx + len(contentEventMarker)
	if afterET >= len(trimmed) || (trimmed[afterET] != ',' && trimmed[afterET] != '}') {
		return 0, false, nil
	}
	if bytes.IndexByte(trimmed[i:etIdx], '{') >= 0 || bytes.IndexByte(trimmed[i:etIdx], '[') >= 0 {
		return 0, false, nil
	}
	if bytes.Index(trimmed[i:], seqKeyBytes) >= 0 || bytes.Index(trimmed[afterET:], eventTypeKeyBytes) >= 0 {
		return 0, false, nil
	}
	if !json.Valid(trimmed) {
		return 0, true, fmt.Errorf("invalid JSONL")
	}
	if parsedSeq <= prevSeq {
		return 0, true, fmt.Errorf("non-increasing seq %d", parsedSeq)
	}
	return parsedSeq, true, nil
}

func readLineReusable(br *bufio.Reader, scratch *[]byte) ([]byte, error) {
	chunk, err := br.ReadSlice('\n')
	if err != bufio.ErrBufferFull {
		return chunk, err
	}
	*scratch = append((*scratch)[:0], chunk...)
	for err == bufio.ErrBufferFull {
		chunk, err = br.ReadSlice('\n')
		*scratch = append(*scratch, chunk...)
	}
	return *scratch, err
}

type fastEventRow struct {
	Seq       int64           `json:"seq"`
	Phase     string          `json:"phase"`
	UTC       optString       `json:"utc"`
	RequestID optString       `json:"request_id"`
	EventType string          `json:"event_type"`
	Data      json.RawMessage `json:"data"`
}

type fastEventsOutcome struct {
	cases                                      []CaseProgress
	done                                       int64
	stop, started, finished                    *string
	durationStarted, durationComplete          bool
}

func scanRunEventsFast(dir string, in parsedRunInputs) (fastEventsOutcome, error) {
	out := fastEventsOutcome{
		cases: make([]CaseProgress, len(in.selectionCaseIDs)),
	}
	caseIndex := make(map[string]int, len(in.selectionCaseIDs))
	for i, cid := range in.selectionCaseIDs {
		out.cases[i] = CaseProgress{CaseId: cid, State: "pending"}
		if _, exists := caseIndex[cid]; !exists {
			caseIndex[cid] = i
		}
	}
	rc, _, err := evidence.OpenLog(dir, "events.jsonl")
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	br := bufio.NewReaderSize(rc, 64*1024)
	var scratch []byte
	requests := make(map[string]int, len(in.selectionCaseIDs))
	var prevSeq int64
	var readErr error
	for {
		line, lErr := readLineReusable(br, &scratch)
		if lErr == io.EOF {
			break
		}
		if lErr != nil {
			readErr = lErr
			break
		}
		trimmed := bytes.TrimSpace(line)
		if !utf8.Valid(trimmed) || len(trimmed) == 0 || trimmed[0] != '{' {
			readErr = fmt.Errorf("invalid JSONL")
			break
		}
		if out.started != nil {
			if seq, handled, skipErr := fastTrySkipContentEvent(trimmed, prevSeq); handled {
				if skipErr != nil {
					readErr = skipErr
					break
				}
				prevSeq = seq
				continue
			}
		}
		var row fastEventRow
		if uErr := json.Unmarshal(trimmed, &row); uErr != nil {
			readErr = uErr
			break
		}
		if row.Seq <= prevSeq {
			readErr = fmt.Errorf("non-increasing seq %d", row.Seq)
			break
		}
		prevSeq = row.Seq
		if out.started == nil {
			out.started = row.UTC.ptr()
		}
		switch row.EventType {
		case "request_started":
			var d struct {
				CaseID optString `json:"case_id"`
			}
			_ = json.Unmarshal(row.Data, &d)
			if d.CaseID.s == "" {
				continue
			}
			i, ok := caseIndex[d.CaseID.s]
			if !ok {
				i = len(out.cases)
				out.cases = append(out.cases, CaseProgress{CaseId: d.CaseID.s})
				caseIndex[d.CaseID.s] = i
			}
			requests[row.RequestID.s] = i
			out.cases[i].State = "running"
		case "request_finished":
			if i, ok := requests[row.RequestID.s]; ok {
				var d struct {
					ExecutionState optString `json:"execution_state"`
				}
				_ = json.Unmarshal(row.Data, &d)
				out.cases[i].State = d.ExecutionState.s
			}
		case "score":
			if i, ok := requests[row.RequestID.s]; ok {
				var d struct {
					Category     optString `json:"category"`
					QualityState optString `json:"quality_state"`
				}
				_ = json.Unmarshal(row.Data, &d)
				out.cases[i].Category, out.cases[i].QualityState = d.Category.ptr(), d.QualityState.ptr()
			}
		case "run_stopped":
			var d struct {
				Reason optString `json:"reason"`
			}
			_ = json.Unmarshal(row.Data, &d)
			out.stop, out.finished = d.Reason.ptr(), row.UTC.ptr()
		case "duration_started":
			out.durationStarted = true
		case "duration_closed":
			var d struct {
				Reason optString `json:"reason"`
			}
			_ = json.Unmarshal(row.Data, &d)
			out.durationComplete = d.Reason.s == "duration_elapsed"
		}
	}
	closeErr := rc.Close()
	if readErr != nil {
		return out, readErr
	}
	if closeErr != nil {
		return out, closeErr
	}
	for _, c := range out.cases {
		switch c.State {
		case "completed", "failed", "cancelled", "invalid":
			out.done++
		}
	}
	return out, nil
}

func runCompleteFast(total *int64, done int64, cases []CaseProgress, sealed bool, in parsedRunInputs, stop *string) bool {
	if str(stop) != "plan_finished" || in.kind != "run" || in.diagnostic ||
		in.relation.s == "resume" || !sealed || total == nil || done != *total {
		return false
	}
	for _, c := range cases {
		if c.State != "failed" && (c.State != "completed" || (str(c.QualityState) != "pass" && str(c.QualityState) != "fail" && str(c.QualityState) != "not_applicable")) {
			return false
		}
	}
	return true
}
