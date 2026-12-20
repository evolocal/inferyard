package progress

import (
	"testing"

	"inferyard/internal/analysis"
)

func TestW4B_IsGroupCompleteMatchesUnfinishedAttemptLatest(t *testing.T) {
	// DB fast-path: attempt 1 complete, attempt 2 incomplete => group is NOT complete.
	dbGroup := []runRecord{
		{
			runID:        "r1",
			trialID:      "t1",
			planSHA256:   "p1",
			completeness: "complete",
			planTrials:   []string{"t1"},
		},
		{
			runID:        "r2",
			trialID:      "t1",
			planSHA256:   "p1",
			completeness: "incomplete",
			planTrials:   []string{"t1"},
		},
	}
	complete, err := isGroupComplete(dbGroup)
	if err != nil {
		t.Fatalf("isGroupComplete(db): %v", err)
	}
	if complete {
		t.Fatal("expected db fast-path isGroupComplete=false when latest attempt is incomplete")
	}
	attempt, err := unfinishedAttempt(dbGroup)
	if err != nil || attempt == nil || attempt.runID != "r2" {
		t.Fatalf("expected unfinishedAttempt=r2, got %+v err=%v", attempt, err)
	}

	// TrialData path agrees with DB fast-path.
	plan := map[string]any{
		"plan_sha256": "p1",
		"trials":      []any{map[string]any{"trial_id": "t1"}},
	}
	tdGroup := []runRecord{
		{
			runID:   "r1",
			trialID: "t1",
			data: &analysis.TrialData{
				Plan:    plan,
				Run:     map[string]any{"run_id": "r1", "trial_id": "t1", "plan_sha256": "p1"},
				Summary: map[string]any{"completeness": "complete"},
			},
			completeness: "complete",
		},
		{
			runID:   "r2",
			trialID: "t1",
			data: &analysis.TrialData{
				Plan:    plan,
				Run:     map[string]any{"run_id": "r2", "trial_id": "t1", "plan_sha256": "p1"},
				Summary: map[string]any{"completeness": "incomplete"},
			},
			completeness: "incomplete",
		},
	}
	complete, err = isGroupComplete(tdGroup)
	if err != nil {
		t.Fatalf("isGroupComplete(td): %v", err)
	}
	if complete {
		t.Fatal("expected TrialData isGroupComplete=false when latest attempt is incomplete")
	}
}
