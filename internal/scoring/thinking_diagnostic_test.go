package scoring

import (
	"io/fs"
	"testing"

	"inferyard/internal/embedded"
)

func loadSmokeScorerForThinkingTest(t *testing.T) (*Context, map[string]any, map[string]map[string]any) {
	t.Helper()
	raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-smoke.json")
	if err != nil {
		t.Fatalf("read zh-smoke.json: %v", err)
	}
	ctx := NewContext()
	doc, err := ctx.PrepareBundleBytes(raw)
	if err != nil {
		t.Fatalf("PrepareBundleBytes: %v", err)
	}
	cases := map[string]map[string]any{}
	for _, rc := range doc["cases"].([]any) {
		c := rc.(map[string]any)
		cases[stringField(c, "case_id")] = c
	}
	return ctx, mapField(doc, "answer_policy"), cases
}

func TestThinkingTagLeakDiagnostic(t *testing.T) {
	ctx, policy, cases := loadSmokeScorerForThinkingTest(t)

	extRef := stringField(cases["smoke-extraction-01"], "reference_answer")
	leakedExt := "<think>先分析房间号和人数</think>" + extRef
	res, err := ctx.Score("smoke-extraction-01", leakedExt, policy, ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("Score extraction leak: %v", err)
	}
	if res["quality_state"] != "fail" {
		t.Fatalf("quality_state = %v, want fail", res["quality_state"])
	}
	if res["format_ok"] != false || res["content_ok"] != false {
		t.Fatalf("format_ok=%v content_ok=%v, want false/false", res["format_ok"], res["content_ok"])
	}
	if res["scorer_version"] != ScorerVersion {
		t.Fatalf("scorer_version = %v, want %s", res["scorer_version"], ScorerVersion)
	}
	if res["reason"] != ReasonThinkingTagLeak {
		t.Fatalf("reason = %v, want %q", res["reason"], ReasonThinkingTagLeak)
	}

	unclosedInst := "<think>正在思考如何满足格式要求"
	resInst, err := ctx.Score("smoke-instruction-01", unclosedInst, policy, ScorerVersion, "length")
	if err != nil {
		t.Fatalf("Score instruction unclosed leak: %v", err)
	}
	if resInst["quality_state"] != "fail" || resInst["reason"] != ReasonThinkingTagLeak {
		t.Fatalf("instruction leak got state=%v reason=%v, want fail/%q", resInst["quality_state"], resInst["reason"], ReasonThinkingTagLeak)
	}

	orphanClose := "先思考一下</think>{\"a\":1}"
	resStruct, err := ctx.Score("smoke-structured-01", orphanClose, policy, ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("Score structured orphan close leak: %v", err)
	}
	if resStruct["quality_state"] != "fail" || resStruct["reason"] != ReasonThinkingTagLeak {
		t.Fatalf("structured orphan close got state=%v reason=%v, want fail/%q", resStruct["quality_state"], resStruct["reason"], ReasonThinkingTagLeak)
	}
}

func TestThinkingBudgetExhaustedDiagnostic(t *testing.T) {
	ctx, policy, _ := loadSmokeScorerForThinkingTest(t)

	resTokens, err := ctx.ScoreWithMetadata("smoke-qa-01", "", policy, ScorerVersion, ScoreMetadata{
		FinishReason:    "length",
		ReasoningTokens: 512,
	})
	if err != nil {
		t.Fatalf("ScoreWithMetadata reasoning tokens: %v", err)
	}
	if resTokens["quality_state"] != "fail" || resTokens["content_ok"] != false {
		t.Fatalf("unexpected state=%v content_ok=%v", resTokens["quality_state"], resTokens["content_ok"])
	}
	if resTokens["reason"] != ReasonThinkingBudgetExhausted {
		t.Fatalf("reason = %v, want %q", resTokens["reason"], ReasonThinkingBudgetExhausted)
	}

	resContentOnly, err := ctx.ScoreWithMetadata("smoke-math-01", "   \n\t ", policy, ScorerVersion, ScoreMetadata{
		FinishReason:     "stop",
		ReasoningContent: "让我逐步推导这道题...",
	})
	if err != nil {
		t.Fatalf("ScoreWithMetadata reasoning content: %v", err)
	}
	if resContentOnly["quality_state"] != "fail" || resContentOnly["reason"] != ReasonThinkingBudgetExhausted {
		t.Fatalf("reasoning content got state=%v reason=%v, want fail/%q", resContentOnly["quality_state"], resContentOnly["reason"], ReasonThinkingBudgetExhausted)
	}

	resLengthOnly, err := ctx.Score("smoke-extraction-01", "", policy, ScorerVersion, "length")
	if err != nil {
		t.Fatalf("Score empty length: %v", err)
	}
	if resLengthOnly["quality_state"] != "fail" || resLengthOnly["reason"] != ReasonThinkingBudgetExhausted {
		t.Fatalf("empty length got state=%v reason=%v, want fail/%q", resLengthOnly["quality_state"], resLengthOnly["reason"], ReasonThinkingBudgetExhausted)
	}
}

func TestThinkingDiagnosticPreservesPassNormalFailuresAndExistingReason(t *testing.T) {
	ctx, policy, cases := loadSmokeScorerForThinkingTest(t)

	ref := stringField(cases["smoke-qa-01"], "reference_answer")
	passRes, err := ctx.ScoreWithMetadata("smoke-qa-01", ref, policy, ScorerVersion, ScoreMetadata{
		FinishReason:    "stop",
		ReasoningTokens: 128,
	})
	if err != nil {
		t.Fatalf("Score pass: %v", err)
	}
	if passRes["quality_state"] != "pass" || passRes["reason"] != nil {
		t.Fatalf("passing case changed: state=%v reason=%v", passRes["quality_state"], passRes["reason"])
	}

	normalFail, err := ctx.Score("smoke-qa-01", "错误答案", policy, ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("Score normal fail: %v", err)
	}
	if normalFail["quality_state"] != "fail" || normalFail["reason"] != nil {
		t.Fatalf("normal failure reason = %v, want nil", normalFail["reason"])
	}

	emptyStopNoReasoning, err := ctx.Score("smoke-qa-01", "", policy, ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("Score empty stop: %v", err)
	}
	if emptyStopNoReasoning["quality_state"] != "fail" || emptyStopNoReasoning["reason"] != nil {
		t.Fatalf("empty stop without reasoning reason = %v, want nil", emptyStopNoReasoning["reason"])
	}

	truncatedNonEmpty, err := ctx.Score("smoke-math-01", "130箱", policy, ScorerVersion, "length")
	if err != nil {
		t.Fatalf("Score truncated non-empty: %v", err)
	}
	if truncatedNonEmpty["quality_state"] != "fail" || truncatedNonEmpty["reason"] != nil {
		t.Fatalf("non-empty truncated failure reason = %v, want nil", truncatedNonEmpty["reason"])
	}

	preset := map[string]any{"quality_state": "fail", "reason": "custom_existing_reason"}
	AnnotateThinkingDiagnostic(preset, "<think>leak</think>", ScoreMetadata{FinishReason: "length", ReasoningTokens: 99})
	if preset["reason"] != "custom_existing_reason" {
		t.Fatalf("existing reason overwritten: got %v", preset["reason"])
	}

	leakRes, err := ctx.Score("smoke-extraction-01", `<think>plan</think>{"room":"305"}`, policy, ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("Score leak for rule checks: %v", err)
	}
	leakChecks := ExtractRuleChecks(leakRes, cases["smoke-extraction-01"])
	if len(leakChecks) == 0 || leakChecks[0].Rule != ReasonThinkingTagLeak || leakChecks[0].Passed || leakChecks[0].Message != ReasonThinkingTagLeak {
		t.Fatalf("expected thinking_tag_leak rule check first, got %+v", leakChecks)
	}

	exhaustRes, err := ctx.ScoreWithMetadata("smoke-qa-01", "", policy, ScorerVersion, ScoreMetadata{FinishReason: "length", ReasoningContent: "long thoughts"})
	if err != nil {
		t.Fatalf("Score exhausted for rule checks: %v", err)
	}
	exhaustChecks := ExtractRuleChecks(exhaustRes, cases["smoke-qa-01"])
	if len(exhaustChecks) == 0 || exhaustChecks[0].Rule != ReasonThinkingBudgetExhausted || exhaustChecks[0].Passed || exhaustChecks[0].Message != ReasonThinkingBudgetExhausted {
		t.Fatalf("expected thinking_budget_exhausted rule check first, got %+v", exhaustChecks)
	}
}
