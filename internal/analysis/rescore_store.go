package analysis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

// CategoryScoreSummary summarizes passed/total/pass_rate for one scored category after rescoring.
type CategoryScoreSummary struct {
	Passed   int     `json:"passed"`
	Total    int     `json:"total"`
	PassRate float64 `json:"pass_rate"`
}

// RescoreResult captures the recomputed quality totals and category scores of a stored run.
type RescoreResult struct {
	RunID          string
	RunDigest      string
	ScorerVersion  string
	ScorerSHA256   string
	Passed         int64
	Valid          int64
	Total          int64
	Unscorable     int64
	PassRate       *float64
	CategoryScores map[string]CategoryScoreSummary
	CasesRescored  int
}

// CustomCaseScorer optionally overrides scoring.Context.Score for custom scorer logic tests.
type CustomCaseScorer func(caseDoc map[string]any, answer string, policy map[string]any, version, finishReason string) (map[string]any, error)

// RescoreRunInStore reads run_cases and the deduplicated frozen bundle directly from workspace.db,
// re-evaluates every formal case in memory with scoring.Context.Score (no disk .jsonl.gz reads),
// and atomically updates run_cases.passed / quality_state / score_detail_json along with runs
// aggregate totals and per-category scores while preserving runs.run_digest.
func RescoreRunInStore(ctx context.Context, wsDB *store.WorkspaceDB, runID, scorerVersion string) (RescoreResult, error) {
	return RescoreRunInStoreWithScorer(ctx, wsDB, runID, scorerVersion, nil)
}

// RescoreRunInStoreWithScorer is like RescoreRunInStore but allows injecting a custom scorer function.
func RescoreRunInStoreWithScorer(
	ctx context.Context,
	wsDB *store.WorkspaceDB,
	runID, scorerVersion string,
	customScorer CustomCaseScorer,
) (RescoreResult, error) {
	if wsDB == nil {
		return RescoreResult{}, errors.New("analysis: workspace db is nil")
	}
	if strings.TrimSpace(runID) == "" {
		return RescoreResult{}, errors.New("analysis: run_id is required")
	}
	if strings.TrimSpace(scorerVersion) == "" {
		scorerVersion = scoring.ScorerVersion
	}
	if ctx == nil {
		ctx = context.Background()
	}

	run, found, err := wsDB.GetRun(ctx, runID)
	if err != nil {
		return RescoreResult{}, err
	}
	if !found {
		return RescoreResult{}, fmt.Errorf("analysis: run %q not found in workspace.db", runID)
	}

	bundleRec, found, err := wsDB.GetBundle(ctx, run.BundleSHA256)
	if err != nil {
		return RescoreResult{}, err
	}
	if !found && run.BundleID != "" {
		bundleRec, found, err = wsDB.GetBundleByID(ctx, run.BundleID, run.BundleVersion)
		if err != nil {
			return RescoreResult{}, err
		}
	}
	if !found || len(bundleRec.PayloadJSON) == 0 {
		return RescoreResult{}, fmt.Errorf("analysis: bundle %q (%s) not found in workspace.db", run.BundleID, run.BundleSHA256)
	}

	sctx := scoring.NewContext()
	bundleDoc, err := sctx.PrepareBundleBytes(bundleRec.PayloadJSON)
	if err != nil {
		return RescoreResult{}, fmt.Errorf("analysis: prepare bundle: %w", err)
	}
	var scorerSHA string
	if customScorer == nil {
		scorerSHA, err = sctx.Identity(scorerVersion)
		if err != nil {
			return RescoreResult{}, err
		}
	} else {
		scorerSHA = scoring.ScorerHash(scorerVersion)
	}

	cases, err := wsDB.ListRunCases(ctx, runID, store.Budget{})
	if err != nil {
		return RescoreResult{}, err
	}

	policy := asMap(bundleDoc["answer_policy"])
	caseByID := map[string]map[string]any{}
	orderedCaseDocs := make([]map[string]any, 0, len(cases))
	for _, rawCase := range asMapSlice(bundleDoc["cases"]) {
		cid := asString(rawCase["case_id"])
		if cid != "" {
			caseByID[cid] = rawCase
		}
	}

	type catAgg struct{ passed, valid int }
	catGroups := map[string]*catAgg{}
	updates := make([]store.RunCaseScoreUpdate, 0, len(cases))
	reqMaps := make([]map[string]any, 0, len(cases))

	var passedTotal, validTotal, unscorableTotal int64
	allQualityReady := true
	seenCases := map[string]bool{}

	for _, rc := range cases {
		caseDoc := caseByID[rc.CaseID]
		if caseDoc != nil && !seenCases[rc.CaseID] {
			seenCases[rc.CaseID] = true
			orderedCaseDocs = append(orderedCaseDocs, caseDoc)
		}
		cat := strings.TrimSpace(rc.Category)
		if cat == "" && caseDoc != nil {
			cat = asString(caseDoc["category"])
		}
		isNonQuality := slices.Contains(nonQualityCategories, cat)

		var (
			scoreDoc     map[string]any
			qualityState string
			passedPtr    *bool
		)
		switch rc.ExecutionState {
		case "completed":
			if rc.Redacted {
				scoreDoc, err = sctx.Missing(cat, "redacted_scoring_input", scorerVersion)
				if err != nil {
					return RescoreResult{}, err
				}
			} else if customScorer != nil {
				if caseDoc == nil {
					return RescoreResult{}, fmt.Errorf("analysis: unknown case_id %q in bundle", rc.CaseID)
				}
				scoreDoc, err = customScorer(caseDoc, rc.ResponseText, policy, scorerVersion, rc.RawFinishReason)
				if err != nil {
					return RescoreResult{}, err
				}
			} else {
				scoreDoc, err = sctx.Score(rc.CaseID, rc.ResponseText, policy, scorerVersion, rc.RawFinishReason)
				if err != nil {
					return RescoreResult{}, err
				}
			}
			qualityState = asString(scoreDoc["quality_state"])
			switch qualityState {
			case "pass":
				b := true
				passedPtr = &b
			case "fail":
				b := false
				passedPtr = &b
			case "unscorable":
				allQualityReady = false
			}
		case "failed":
			if isNonQuality {
				qualityState = "not_applicable"
			} else {
				qualityState = "fail"
				b := false
				passedPtr = &b
			}
		default:
			qualityState = "not_scored"
			if !isNonQuality {
				allQualityReady = false
			}
		}

		scoreJSON := "{}"
		if scoreDoc != nil {
			if rawScore, mErr := canonicaljson.MarshalCompact(scoreDoc); mErr == nil {
				scoreJSON = string(rawScore)
			}
		}
		updates = append(updates, store.RunCaseScoreUpdate{
			Ord:             rc.Ord,
			CaseID:          rc.CaseID,
			QualityState:    qualityState,
			Passed:          passedPtr,
			ScoreDetailJSON: scoreJSON,
		})

		reqRow := map[string]any{
			"case_id":         rc.CaseID,
			"category":        cat,
			"execution_state": rc.ExecutionState,
			"quality_state":   qualityState,
		}
		if scoreDoc != nil {
			reqRow["score"] = scoreDoc
		}
		reqMaps = append(reqMaps, reqRow)

		if isNonQuality || cat == "" {
			continue
		}
		grp := catGroups[cat]
		if grp == nil {
			grp = &catAgg{}
			catGroups[cat] = grp
		}
		if rc.ExecutionState != "completed" && rc.ExecutionState != "failed" {
			allQualityReady = false
			continue
		}
		grp.valid++
		validTotal++
		if rc.ExecutionState == "completed" && qualityState == "unscorable" {
			unscorableTotal++
			allQualityReady = false
			continue
		}
		if qualityState == "pass" {
			grp.passed++
			passedTotal++
		}
	}

	complete := run.Completeness == "complete" && allQualityReady && unscorableTotal == 0 && validTotal > 0
	var passRate *float64
	if validTotal > 0 && complete {
		r := math.RoundToEven(float64(passedTotal)/float64(validTotal)*1e6) / 1e6
		passRate = &r
	}
	catScores := make(map[string]CategoryScoreSummary, len(catGroups))
	for cat, g := range catGroups {
		if g.valid <= 0 {
			continue
		}
		catScores[cat] = CategoryScoreSummary{
			Passed:   g.passed,
			Total:    g.valid,
			PassRate: math.Round(float64(g.passed)/float64(g.valid)*10000) / 10000,
		}
	}
	catScoresJSON := "{}"
	if len(catScores) > 0 {
		if rawCats, mErr := json.Marshal(catScores); mErr == nil {
			catScoresJSON = string(rawCats)
		}
	}

	updatedSummaryJSON := ""
	if strings.TrimSpace(run.SummaryJSON) != "" && strings.TrimSpace(run.SummaryJSON) != "{}" {
		if parsed, pErr := canonicaljson.ParseStrict([]byte(run.SummaryJSON)); pErr == nil {
			if sumMap, ok := parsed.(map[string]any); ok {
				if qDoc, qErr := SummarizeQuality(orderedCaseDocs, reqMaps, complete); qErr == nil {
					sumMap["quality"] = qDoc
				}
				if rawSum, mErr := canonicaljson.MarshalCompact(sumMap); mErr == nil {
					updatedSummaryJSON = string(rawSum)
				}
			}
		}
	}

	totalCases := int64(len(cases))
	if run.TotalCases > totalCases {
		totalCases = run.TotalCases
	}
	if err := wsDB.UpdateRunScores(
		ctx, runID, scorerVersion,
		passedTotal, validTotal, totalCases,
		passRate, catScoresJSON, updatedSummaryJSON,
		updates,
	); err != nil {
		return RescoreResult{}, err
	}

	return RescoreResult{
		RunID:          runID,
		RunDigest:      run.RunDigest,
		ScorerVersion:  scorerVersion,
		ScorerSHA256:   scorerSHA,
		Passed:         passedTotal,
		Valid:          validTotal,
		Total:          totalCases,
		Unscorable:     unscorableTotal,
		PassRate:       passRate,
		CategoryScores: catScores,
		CasesRescored:  len(updates),
	}, nil
}
