package extensions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/bundles"
)

const (
	evalHelperEnvKey     = "INFERYARD_EVAL_HELPER_PROCESS"
	evalHelperModeEnvKey = "INFERYARD_EVAL_HELPER_MODE"
)

func TestEvalHelperProcess(_ *testing.T) {
	if os.Getenv(evalHelperEnvKey) != "1" {
		return
	}
	defer os.Exit(0)

	mode := os.Getenv(evalHelperModeEnvKey)
	reader := bufio.NewReader(os.Stdin)
	enc := json.NewEncoder(os.Stdout)

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			_, _ = fmt.Fprintf(os.Stderr, "eval helper read error: %v\n", err)
			os.Exit(2)
		}
		var req struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "eval helper decode error: %v\n", err)
			os.Exit(2)
		}

		switch req.Method {
		case "manifest":
			if mode == "null_manifest" {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": nil})
				continue
			}
			_ = enc.Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"id": "ext:demo-eval", "version": "1.2.3", "pid": os.Getpid()},
			})
		case "list_cases":
			var res any
			switch mode {
			case "missing_cases":
				res = map[string]any{"total": 0}
			case "empty_case_id":
				res = map[string]any{"cases": []map[string]any{{"case_id": "  ", "prompt": "hi"}}}
			case "non_string_case_id":
				res = map[string]any{"cases": []map[string]any{{"case_id": 42, "prompt": "hi"}}}
			default:
				res = map[string]any{"cases": []map[string]any{
					{"case_id": "case-1", "prompt": "What is 2+2?", "helper_pid": os.Getpid()},
					{"case_id": "case-2", "prompt": "Capital of France?", "helper_pid": os.Getpid()},
				}}
			}
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		case "score_case":
			var sreq EvalScoreRequest
			if err := json.Unmarshal(req.Params, &sreq); err != nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": &RPCError{Code: -32602, Message: err.Error()}})
				continue
			}
			if res, rpcErr := evalHelperHandleScore(mode, sreq); rpcErr != nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": rpcErr})
			} else {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
			}
		default:
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": &RPCError{Code: -32601, Message: "method not found"}})
		}
	}
}

func evalHelperHandleScore(mode string, req EvalScoreRequest) (any, *RPCError) {
	switch mode {
	case "score_too_high":
		return EvalScoreResult{Passed: true, Score: 1.5}, nil
	case "score_negative":
		return EvalScoreResult{Passed: false, Score: -0.25}, nil
	case "score_null":
		return nil, nil
	case "inspect_judge":
		if req.Judge == nil {
			return nil, &RPCError{Code: -32001, Message: "missing judge info"}
		}
		return EvalScoreResult{
			Passed: true, Score: 1.0, Category: "inspect",
			Metrics: map[string]any{
				"judge_base_url": req.Judge.BaseURL, "judge_token": req.Judge.Token,
				"judge_model": req.Judge.Model, "helper_pid": os.Getpid(),
			},
		}, nil
	case "judge":
		if req.Judge == nil || req.Judge.BaseURL == "" || req.Judge.Token == "" {
			return nil, &RPCError{Code: -32001, Message: "missing judge info in score_case"}
		}
		payload, _ := json.Marshal(map[string]any{
			"model":    "client-ignored-model",
			"messages": []map[string]string{{"role": "user", "content": fmt.Sprintf("case=%s prompt=%s answer=%s", req.CaseID, req.Prompt, req.Answer)}},
		})
		httpReq, err := http.NewRequest(http.MethodPost, req.Judge.BaseURL+"/chat/completions", strings.NewReader(string(payload)))
		if err != nil {
			return nil, &RPCError{Code: -32002, Message: err.Error()}
		}
		httpReq.Header.Set("Authorization", "Bearer "+req.Judge.Token)
		httpReq.Header.Set("Content-Type", "application/json")
		cli := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
		resp, err := cli.Do(httpReq)
		if err != nil {
			return nil, &RPCError{Code: -32003, Message: err.Error()}
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return nil, &RPCError{Code: -32004, Message: fmt.Sprintf("judge status %d: %s", resp.StatusCode, string(raw))}
		}
		var chatResp struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(raw, &chatResp); err != nil || len(chatResp.Choices) == 0 {
			return nil, &RPCError{Code: -32005, Message: "invalid judge response"}
		}
		var verdict struct {
			Passed bool    `json:"passed"`
			Score  float64 `json:"score"`
			Reason string  `json:"reason"`
		}
		if err := json.Unmarshal([]byte(chatResp.Choices[0].Message.Content), &verdict); err != nil {
			return nil, &RPCError{Code: -32006, Message: "invalid judge verdict json"}
		}
		return EvalScoreResult{
			Passed: verdict.Passed, Score: verdict.Score, Category: "llm_judge", Reason: verdict.Reason,
			Metrics: map[string]any{
				"judge_base_url": req.Judge.BaseURL, "judge_token": req.Judge.Token,
				"judge_model": req.Judge.Model, "helper_pid": os.Getpid(),
			},
		}, nil
	default:
		passed := strings.TrimSpace(req.Answer) == "4"
		score := 0.0
		if passed {
			score = 1.0
		}
		return EvalScoreResult{
			Passed: passed, Score: score, Category: "exact_match", Reason: "checked answer",
			Metrics: map[string]any{"finish_reason": req.FinishReason, "had_judge": req.Judge != nil},
		}, nil
	}
}

func evalNewTestExtension(t *testing.T, dir string, needsJudge bool, mode string) *EvalExtension {
	t.Helper()
	env := map[string]string{evalHelperEnvKey: "1"}
	if mode != "" {
		env[evalHelperModeEnvKey] = mode
	}
	ext, err := NewEvalExtension(dir, &EvalManifest{
		SchemaVersion: EvalManifestSchemaVersion, ID: "ext:demo-eval", Version: "1.2.3",
		DisplayName: "Demo Eval", Description: "Unit test eval extension",
		PredictsWorkload: "Unit test arithmetic verification workload",
		Tags:             []string{"math", "unit"}, Command: os.Args[0],
		Args: []string{"-test.run=^TestEvalHelperProcess$"}, NeedsJudge: needsJudge, Env: env,
	})
	if err != nil {
		t.Fatalf("NewEvalExtension failed: %v", err)
	}
	return ext
}

func TestEvalParseManifest(t *testing.T) {
	t.Run("valid_auto_scorer_version", func(t *testing.T) {
		raw := []byte(`{"schema_version":1,"id":"ext:my_eval.v1-a","version":"1.0.0","display_name":"My Eval","predicts_workload":"Strict SQL generation workflow","command":"python3","args":["scorer.py"],"env":{"EVAL_MODE":"strict","_A1":"ok"}}`)
		m, err := ParseEvalManifest(raw)
		if err != nil {
			t.Fatalf("ParseEvalManifest failed: %v", err)
		}
		if m.ScorerVersion != "ext:my_eval.v1-a@1.0.0" {
			t.Fatalf("ScorerVersion = %q, want ext:my_eval.v1-a@1.0.0", m.ScorerVersion)
		}
	})

	t.Run("valid_explicit_scorer_version", func(t *testing.T) {
		raw := []byte(`{"schema_version":1,"id":"ext:judge-suite","version":"2.1.0","display_name":"Judge Suite","description":"LLM judge","predicts_workload":"Customer support reply grading","tags":["judge"],"scorer_version":"ext:custom-scorer@2","command":"/usr/bin/env","needs_judge":true}`)
		m, err := ParseEvalManifest(raw)
		if err != nil {
			t.Fatalf("ParseEvalManifest failed: %v", err)
		}
		if m.ScorerVersion != "ext:custom-scorer@2" || !m.NeedsJudge {
			t.Fatalf("unexpected manifest: %+v", m)
		}
	})

	invalid := []struct{ name, raw, want string }{
		{"empty", "   ", "empty"},
		{"unknown_field", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"w","command":"x","extra":true}`, "unknown field"},
		{"trailing_json", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"w","command":"x"} {"y":1}`, "trailing"},
		{"bad_schema", `{"schema_version":2,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"w","command":"x"}`, "schema_version"},
		{"missing_ext_prefix", `{"schema_version":1,"id":"official","version":"1","display_name":"A","predicts_workload":"w","command":"x"}`, "invalid id"},
		{"uppercase_id", `{"schema_version":1,"id":"ext:BadName","version":"1","display_name":"A","predicts_workload":"w","command":"x"}`, "invalid id"},
		{"id_too_long", `{"schema_version":1,"id":"ext:` + strings.Repeat("a", 41) + `","version":"1","display_name":"A","predicts_workload":"w","command":"x"}`, "invalid id"},
		{"empty_version", `{"schema_version":1,"id":"ext:a","version":" ","display_name":"A","predicts_workload":"w","command":"x"}`, "required"},
		{"empty_display_name", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"","predicts_workload":"w","command":"x"}`, "required"},
		{"empty_predicts_workload", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"  ","command":"x"}`, "required"},
		{"empty_command", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"w","command":""}`, "required"},
		{"bad_scorer_prefix", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"w","command":"x","scorer_version":"v1"}`, "scorer_version"},
		{"bare_scorer_prefix", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"w","command":"x","scorer_version":"ext: "}`, "scorer_version"},
		{"invalid_env_key", `{"schema_version":1,"id":"ext:a","version":"1","display_name":"A","predicts_workload":"w","command":"x","env":{"BAD-KEY":"1"}}`, "env key"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseEvalManifest([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestEvalSuiteExternalBridgeAndShortLivedLoad(t *testing.T) {
	dir := t.TempDir()
	ext := evalNewTestExtension(t, dir, true, "")
	if ext.Dir() != dir || ext.ScorerVersion() != "ext:demo-eval@1.2.3" {
		t.Fatalf("unexpected accessors: dir=%q scorer=%q", ext.Dir(), ext.ScorerVersion())
	}
	mCopy := ext.Manifest()
	mCopy.Tags[0] = "mutated"
	if ext.Manifest().Tags[0] != "math" {
		t.Fatal("Manifest() did not return a defensive copy")
	}

	suite := ext.Suite()
	t.Cleanup(func() { bundles.SetExternalSuites(nil) })
	if errs := bundles.SetExternalSuites([]bundles.ExternalSuite{suite}); len(errs) != 0 {
		t.Fatalf("SetExternalSuites rejected suite: %v", errs)
	}
	got, ok := bundles.LookupExternalSuite("ext:demo-eval")
	if !ok || got.ScorerVersion != "ext:demo-eval@1.2.3" || !got.NeedsJudge {
		t.Fatalf("LookupExternalSuite mismatch: ok=%v suite=%+v", ok, got)
	}

	cases, err := got.LoadCases(context.Background())
	if err != nil {
		t.Fatalf("Suite().LoadCases failed: %v", err)
	}
	if len(cases) != 2 || cases[0]["case_id"] != "case-1" || cases[1]["case_id"] != "case-2" {
		t.Fatalf("unexpected cases: %+v", cases)
	}
	rpcTestWaitProcessGone(t, int(cases[0]["helper_pid"].(float64)), 2*time.Second)
}

func TestEvalSessionEndToEndWithoutJudge(t *testing.T) {
	ext := evalNewTestExtension(t, t.TempDir(), false, "")
	sess, err := ext.OpenSession(context.Background(), nil)
	if err != nil {
		t.Fatalf("OpenSession failed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	manifestRes, err := sess.ManifestRPC(context.Background())
	if err != nil || manifestRes["id"] != "ext:demo-eval" {
		t.Fatalf("ManifestRPC failed: res=%+v err=%v", manifestRes, err)
	}
	pid := int(manifestRes["pid"].(float64))

	cases, err := sess.ListCases(context.Background())
	if err != nil || len(cases) != 2 {
		t.Fatalf("ListCases failed: len=%d err=%v", len(cases), err)
	}

	scoreRes, err := sess.ScoreCase(context.Background(), EvalScoreRequest{
		CaseID: "case-1", Prompt: "What is 2+2?", Answer: "4", FinishReason: "stop",
	})
	if err != nil {
		t.Fatalf("ScoreCase failed: %v", err)
	}
	if !scoreRes.Passed || scoreRes.Score != 1.0 || scoreRes.Category != "exact_match" || scoreRes.Metrics["had_judge"] != false {
		t.Fatalf("unexpected ScoreCase result: %+v", scoreRes)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	rpcTestWaitProcessGone(t, pid, 2*time.Second)
	if _, err := sess.ManifestRPC(context.Background()); err == nil {
		t.Fatal("expected ManifestRPC after Close to fail")
	}
}

func TestEvalSessionValidationAndJudgeInjection(t *testing.T) {
	t.Run("needs_judge_without_config", func(t *testing.T) {
		ext := evalNewTestExtension(t, t.TempDir(), true, "")
		if sess, err := ext.OpenSession(context.Background(), nil); sess != nil || err == nil || !strings.Contains(err.Error(), "eval extension requires judge configuration") {
			if sess != nil {
				_ = sess.Close()
			}
			t.Fatalf("got sess=%v err=%v", sess, err)
		}
	})

	t.Run("judge_proxy_injection_and_spawn_failure_cleanup", func(t *testing.T) {
		const secret = "sk-upstream-secret-never-passed-to-child"
		ext := evalNewTestExtension(t, t.TempDir(), true, "inspect_judge")
		sess, err := ext.OpenSession(context.Background(), &JudgeProxyConfig{
			UpstreamURL: "http://127.0.0.1:1/v1", APIKey: secret, Model: "judge-m1",
		})
		if err != nil {
			t.Fatalf("OpenSession failed: %v", err)
		}
		res, err := sess.ScoreCase(context.Background(), EvalScoreRequest{CaseID: "c1", Prompt: "p", Answer: "a"})
		if err != nil {
			_ = sess.Close()
			t.Fatalf("ScoreCase failed: %v", err)
		}
		tok, _ := res.Metrics["judge_token"].(string)
		url, _ := res.Metrics["judge_base_url"].(string)
		if !strings.HasPrefix(url, "http://127.0.0.1:") || !strings.HasSuffix(url, "/v1") || len(tok) != 64 || strings.Contains(tok, secret) || res.Metrics["judge_model"] != "judge-m1" {
			_ = sess.Close()
			t.Fatalf("unexpected injected judge info: %+v", res.Metrics)
		}
		_ = sess.Close()
		rpcTestWaitProcessGone(t, int(res.Metrics["helper_pid"].(float64)), 2*time.Second)

		badExt, err := NewEvalExtension(t.TempDir(), &EvalManifest{
			SchemaVersion: 1, ID: "ext:bad-cmd", Version: "1.0.0", DisplayName: "Bad",
			PredictsWorkload: "Negative spawn test workload",
			Command:          "/nonexistent/eval/binary", NeedsJudge: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if s, err := badExt.OpenSession(context.Background(), &JudgeProxyConfig{UpstreamURL: "http://127.0.0.1:1/v1"}); s != nil || err == nil {
			if s != nil {
				_ = s.Close()
			}
			t.Fatalf("expected spawn error with judge cleanup, got sess=%v err=%v", s, err)
		}
	})

	for _, mode := range []string{"missing_cases", "empty_case_id", "non_string_case_id"} {
		t.Run("list_cases_"+mode, func(t *testing.T) {
			sess, err := evalNewTestExtension(t, t.TempDir(), false, mode).OpenSession(context.Background(), nil)
			if err != nil {
				t.Fatalf("OpenSession failed: %v", err)
			}
			defer func() { _ = sess.Close() }()
			if _, err := sess.ListCases(context.Background()); err == nil {
				t.Fatalf("expected ListCases error for %s", mode)
			}
		})
	}

	for _, mode := range []string{"score_too_high", "score_negative", "score_null"} {
		t.Run("score_case_"+mode, func(t *testing.T) {
			sess, err := evalNewTestExtension(t, t.TempDir(), false, mode).OpenSession(context.Background(), nil)
			if err != nil {
				t.Fatalf("OpenSession failed: %v", err)
			}
			defer func() { _ = sess.Close() }()
			if _, err := sess.ScoreCase(context.Background(), EvalScoreRequest{CaseID: "c1", Prompt: "p", Answer: "a"}); err == nil {
				t.Fatalf("expected ScoreCase error for %s", mode)
			}
		})
	}
}

func TestEvalSessionWithJudgeProxyEndToEnd(t *testing.T) {
	const upstreamSecret, forcedModel = "sk-eval-upstream-secret-never-exposed", "fake-judge-v1"
	var upstreamHits atomic.Int32
	var gotAuth, gotModel, gotPrompt atomic.Value

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		upstreamHits.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotModel.Store(req.Model)
		if len(req.Messages) > 0 {
			gotPrompt.Store(req.Messages[0].Content)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cmpl-1","choices":[{"message":{"content":"{\"passed\":true,\"score\":0.85,\"reason\":\"judge approved\"}"}}]}`))
	}))
	defer upstream.Close()

	sess, err := evalNewTestExtension(t, t.TempDir(), true, "judge").OpenSession(context.Background(), &JudgeProxyConfig{
		UpstreamURL: upstream.URL + "/v1", APIKey: upstreamSecret, Model: forcedModel,
	})
	if err != nil {
		t.Fatalf("OpenSession with judge failed: %v", err)
	}
	defer func() { _ = sess.Close() }()

	res, err := sess.ScoreCase(context.Background(), EvalScoreRequest{
		CaseID: "case-judge-1", Prompt: "Explain gravity.", Answer: "Mass curves spacetime.", FinishReason: "stop",
	})
	if err != nil {
		t.Fatalf("ScoreCase with judge failed: %v", err)
	}
	if !res.Passed || res.Score != 0.85 || res.Reason != "judge approved" || upstreamHits.Load() != 1 {
		t.Fatalf("unexpected result=%+v hits=%d", res, upstreamHits.Load())
	}
	if gotAuth.Load() != "Bearer "+upstreamSecret || gotModel.Load() != forcedModel || !strings.Contains(fmt.Sprint(gotPrompt.Load()), "case-judge-1") {
		t.Fatalf("upstream mismatch: auth=%v model=%v prompt=%v", gotAuth.Load(), gotModel.Load(), gotPrompt.Load())
	}

	judgeURL, _ := res.Metrics["judge_base_url"].(string)
	judgeTok, _ := res.Metrics["judge_token"].(string)
	helperPID := int(res.Metrics["helper_pid"].(float64))
	if judgeURL == "" || judgeTok == "" || strings.Contains(judgeTok, upstreamSecret) || res.Metrics["judge_model"] != forcedModel {
		t.Fatalf("unexpected child judge metrics: %+v", res.Metrics)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	rpcTestWaitProcessGone(t, helperPID, 2*time.Second)

	req, _ := http.NewRequest(http.MethodPost, judgeURL+"/chat/completions", strings.NewReader(`{"model":"x"}`))
	req.Header.Set("Authorization", "Bearer "+judgeTok)
	cli := &http.Client{Timeout: 500 * time.Millisecond, Transport: &http.Transport{Proxy: nil}}
	if resp, err := cli.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected closed JudgeProxy to reject connections, got HTTP %d", resp.StatusCode)
	}
}
