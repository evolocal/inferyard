package tuning

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeExecutableFile(t *testing.T, p, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func makeFakeStrataEnv(t *testing.T, stubBody string) (map[string]any, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub requires /bin/sh")
	}
	tmp := t.TempDir()
	root := filepath.Join(tmp, "strata-v0.2.30")
	termDir := filepath.Join(root, "terminal", "0.2.30")
	writeExecutableFile(t, filepath.Join(termDir, "serve", "server.py"), "# stub\n")
	writeExecutableFile(t, filepath.Join(termDir, "setup.py"), "# stub\n")
	writeExecutableFile(t, filepath.Join(termDir, "strata.py"), "# stub\n")
	if err := os.MkdirAll(filepath.Join(root, "components"), 0o755); err != nil {
		t.Fatal(err)
	}
	py := writeExecutableFile(t, filepath.Join(root, ".venv", "bin", "python"), "#!/bin/sh\nset -eu\n"+stubBody+"\n")
	cfg := filepath.Join(tmp, "strata-qwen4.json")
	if err := os.WriteFile(cfg, []byte(`{"exe":"component:strata-q4-lite","args":["--max-context","8192"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"working_directory": root, "executable": py}, cfg
}

func TestResolveStrataCLICommandAndKVClassify(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "strata-v0.2.30")
	termDir := filepath.Join(root, "terminal", "0.2.30")
	writeExecutableFile(t, filepath.Join(termDir, "serve", "server.py"), "#")
	writeExecutableFile(t, filepath.Join(termDir, "setup.py"), "#")
	strataPy := writeExecutableFile(t, filepath.Join(termDir, "strata.py"), "#")
	if err := os.MkdirAll(filepath.Join(root, "components"), 0o755); err != nil {
		t.Fatal(err)
	}
	py := writeExecutableFile(t, filepath.Join(root, ".venv", "bin", "python"), "#!/bin/sh\nexit 0\n")

	cmd, err := ResolveStrataCLICommand(root, py)
	if err != nil {
		t.Fatalf("ResolveStrataCLICommand: %v", err)
	}
	if cmd.Executable != py || !slices.Equal(cmd.PrefixArgs, []string{strataPy}) || cmd.TermDir != termDir || cmd.Components != filepath.Join(root, "components") {
		t.Fatalf("unexpected CLI command: %+v", cmd)
	}

	// Fallback to bin/strata when python executable is missing.
	fallbackBin := writeExecutableFile(t, filepath.Join(termDir, "bin", "strata"), "#!/bin/sh\nexit 0\n")
	cmdBin, err := ResolveStrataCLICommand(root, "")
	if err != nil || cmdBin.Executable != fallbackBin || len(cmdBin.PrefixArgs) != 0 {
		t.Fatalf("fallback bin resolution failed: %+v err=%v", cmdBin, err)
	}

	// Verify Strata --kv KVQuantRules classification via ClassifyArgs / ClassifyObserved.
	if c := ClassifyArgs("strata", []string{"--kv", "f16"}); c.Lossy {
		t.Fatalf("f16 should be lossless: %+v", c)
	}
	if c := ClassifyArgs("strata", []string{"--kv", "fp16"}); c.Lossy {
		t.Fatalf("fp16 should be lossless: %+v", c)
	}
	if c := ClassifyArgs("strata", []string{"--kv", "q8_0"}); !c.Lossy || !slices.Equal(c.Reasons, []string{"kv_cache_quantized:q8_0"}) {
		t.Fatalf("q8_0 should be lossy: %+v", c)
	}
	if c := ClassifyObserved("strata", nil, map[string]any{"kv_cache": "q4_0"}); !c.Lossy || !slices.Equal(c.Reasons, []string{"kv_cache_quantized:q4_0"}) {
		t.Fatalf("observed q4_0 should be lossy: %+v", c)
	}
}

func TestPlanStrataTuneSupportedAndUnsupported(t *testing.T) {
	inst, cfg := makeFakeStrataEnv(t, `
[ "$STRATA_NO_PRESET" = "1" ] || exit 21
[ -n "$STRATA_PRESET_DIR" ] || exit 22
[ -n "$STRATA_COMPONENTS_DIR" ] || exit 23
case ":${PYTHONPATH:-}:" in *"/terminal/0.2.30:"*) ;; *) exit 24 ;; esac
printf 'stray log line before json\n'
cat <<'EOF'
{"ok":true,"plan":{"model":"Qwen4-35B-A3B","mode":"quick","goal":"speed","use":"coding","estimated_minutes":4.5,"try":[{"name":"kv_grow","knob":"--kv-grow","value":true,"answer_class":"exact"}],"skipped":[{"name":"kv_q8","reason":"requires --allow-small-differences"}]}}
EOF
`)
	plan, err := PlanStrataTune(context.Background(), inst, cfg, StrataTuneOptions{
		Mode: "quick", Goal: "speed", Use: "coding", Minutes: 5,
	})
	if err != nil {
		t.Fatalf("PlanStrataTune: %v", err)
	}
	if !plan.Supported || plan.Model != "Qwen4-35B-A3B" || len(plan.Try) != 1 || plan.Try[0].Name != "kv_grow" || len(plan.Skipped) != 1 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if plan.EstimatedMinutes == nil || *plan.EstimatedMinutes != 4.5 {
		t.Fatalf("unexpected estimated minutes: %v", plan.EstimatedMinutes)
	}

	// Unsupported model returns Supported=false and err==nil.
	instUnsup, cfgUnsup := makeFakeStrataEnv(t, `
printf '{"ok":false,"error":{"code":"no_tuning_needed","message":"Hy4-Flash needs no tuning on this hardware"}}\n'
exit 1
`)
	unsup, err := PlanStrataTune(context.Background(), instUnsup, cfgUnsup, StrataTuneOptions{Mode: "quick"})
	if err != nil {
		t.Fatalf("unsupported plan must return err==nil, got: %v", err)
	}
	if unsup.Supported || unsup.ErrorCode != "no_tuning_needed" || !strings.Contains(unsup.UnsupportedReason, "needs no tuning") {
		t.Fatalf("unexpected unsupported plan: %+v", unsup)
	}

	// Upstream Strata v0.2.40 shape: `try[].label` + `left_out[].label` + `minutes`.
	instUp, cfgUp := makeFakeStrataEnv(t, `
cat <<'EOF'
{"schema_version":1,"ok":true,"plan":{"model":"Qwen3.8-Flash-Next","mode":"quick","minutes":14,"try":[{"id":"kv_resident_64k","label":"Keep more of the conversation in graphics memory"}],"left_out":[{"label":"Trim stage weights on two cards","reason":"needs two GPUs"}]}}
EOF
`)
	upPlan, err := PlanStrataTune(context.Background(), instUp, cfgUp, StrataTuneOptions{Mode: "quick"})
	if err != nil {
		t.Fatalf("PlanStrataTune upstream shape: %v", err)
	}
	if !upPlan.Supported || len(upPlan.Try) != 1 || upPlan.Try[0].Description != "Keep more of the conversation in graphics memory" || len(upPlan.Skipped) != 1 || upPlan.Skipped[0].Name != "Trim stage weights on two cards" || upPlan.Skipped[0].Reason != "needs two GPUs" {
		t.Fatalf("unexpected upstream plan parse: %+v", upPlan)
	}
}

func TestRunStrataTuneProgressOverlayAndCancellation(t *testing.T) {
	inst, cfg := makeFakeStrataEnv(t, `
status_file=""
args_dump="$*"
while [ $# -gt 0 ]; do
  case "$1" in
    --status-file) status_file="$2"; shift 2 ;;
    *) shift ;;
  esac
done
case "$args_dump" in *"--no-save"*) ;; *) exit 30 ;; esac
[ "$STRATA_NO_PRESET" = "1" ] || exit 31
printf '{"phase":"baseline","step":1,"total_steps":3,"elapsed_seconds":12,"message":"measuring baseline"}\n' > "$status_file"
sleep 0.45
printf '{"phase":"evaluating","step":2,"total_steps":3,"elapsed_seconds":25,"current_arm":"kv_grow","best_gain_pct":11.5}\n' > "$status_file"
sleep 0.45
printf 'boot noise\n{"ok":true,"result":{"gain_pct":14.2,"pairs":6,"faster_pairs":5,"base":{"decode_tok_s":28.5},"chosen":{"decode_tok_s":32.55},"answers":{"class":"placement","notice":"Same logits up to placement order"},"settings":{"args":{"--kv-grow":true,"--prefill":8192},"env":{"STRATA_CUDA_GRAPHS":"1"},"per_request":{"draft_len":4}}}}\n'
`)
	var mu sync.Mutex
	var events []StrataTuneProgress
	res, err := RunStrataTune(context.Background(), inst, cfg, StrataTuneOptions{
		Mode: "quick", Goal: "speed", Use: "chat", Concurrency: 1, NoQuietCheck: true, BootTimeoutSeconds: 90,
	}, func(p StrataTuneProgress) {
		mu.Lock()
		events = append(events, p)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("RunStrataTune: %v", err)
	}
	if res.Outcome != "tuned" || !res.Supported || res.AnswerClass != "placement" || res.Pairs != 6 || res.FasterPairs != 5 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.GainPct == nil || *res.GainPct != 14.2 || res.Overlay.Env["STRATA_CUDA_GRAPHS"] != "1" || res.Overlay.Args["--kv-grow"] != true {
		t.Fatalf("unexpected overlay: %+v", res.Overlay)
	}
	mu.Lock()
	gotEvents := len(events)
	mu.Unlock()
	if gotEvents < 1 {
		t.Fatalf("expected live progress updates from status.json, got %d", gotEvents)
	}

	// Context cancellation kills process cleanly and returns Outcome="cancelled".
	instSlow, cfgSlow := makeFakeStrataEnv(t, fmt.Sprintf(`sleep 30`))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	cancelRes, err := RunStrataTune(ctx, instSlow, cfgSlow, StrataTuneOptions{Mode: "quick"}, nil)
	if err != nil || cancelRes.Outcome != "cancelled" {
		t.Fatalf("expected Outcome=cancelled err=nil, got res=%+v err=%v", cancelRes, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("cancellation took too long: %v", time.Since(start))
	}
}

func TestSanitizeStrataTuneOverlayRejectsSecretsAndForbiddenFlags(t *testing.T) {
	gain := 12.5
	good, err := SanitizeStrataTuneOverlay(StrataTuneOverlay{
		Source:      "strata_auto",
		AnswerClass: "exact",
		Mode:        "quick",
		Use:         "chat",
		Goal:        "room:2048",
		GainPct:     &gain,
		Args:        map[string]any{"--kv-grow": true, "--prefill": 8192, "--kv": "q8_0"},
		Env:         map[string]string{"STRATA_CUDA_GRAPHS": "1"},
		PerRequest:  map[string]any{"draft_len": 4, "fast_path": true},
	})
	if err != nil || good.Source != "strata_auto" || good.Env["STRATA_CUDA_GRAPHS"] != "1" {
		t.Fatalf("valid overlay rejected: %+v err=%v", good, err)
	}
	plain, err := SanitizeStrataTuneOverlay(StrataTuneOverlay{
		Args: map[string]any{"--prefill": 4096},
	})
	if err != nil || plain.Source != "" || plain.Args["--prefill"] != int64(4096) {
		t.Fatalf("plain overlay should keep empty source: %+v err=%v", plain, err)
	}

	badCases := []struct {
		name string
		ov   StrataTuneOverlay
	}{
		{"secret_env_key", StrataTuneOverlay{Env: map[string]string{"OPENAI_API_KEY": "abc"}}},
		{"token_env_key", StrataTuneOverlay{Env: map[string]string{"HF_TOKEN": "abc"}}},
		{"secret_env_val_sk", StrataTuneOverlay{Env: map[string]string{"STRATA_OPT": "sk-123456"}}},
		{"url_cred_env", StrataTuneOverlay{Env: map[string]string{"STRATA_PROXY": "http://u:p@host:8080"}}},
		{"forbidden_port", StrataTuneOverlay{Args: map[string]any{"--port": 8080}}},
		{"forbidden_model", StrataTuneOverlay{Args: map[string]any{"--model": "/tmp/a.gguf"}}},
		{"forbidden_config", StrataTuneOverlay{Args: map[string]any{"--config": "/tmp/c.json"}}},
		{"forbidden_native", StrataTuneOverlay{Args: map[string]any{"--native": "/tmp/m"}}},
		{"forbidden_pack", StrataTuneOverlay{Args: map[string]any{"--pack": "/tmp/p"}}},
		{"cred_flag", StrataTuneOverlay{Args: map[string]any{"--api-key": "abc"}}},
		{"bad_per_req_key", StrataTuneOverlay{PerRequest: map[string]any{"BAD-KEY": 1}}},
		{"bad_answer_class", StrataTuneOverlay{AnswerClass: "bogus"}},
	}
	for _, tc := range badCases {
		if _, err := SanitizeStrataTuneOverlay(tc.ov); err == nil {
			t.Errorf("%s: expected sanitization error", tc.name)
		}
	}
}

func TestReadStrataStatusFileParsesUpstreamProgressAndETA(t *testing.T) {
	statusPath := filepath.Join(t.TempDir(), "status.json")
	raw := `{"stage":"evaluating","runs_done":3,"runs_planned":4,"elapsed_s":210,"eta_s":240,"best_gain_pct":9.4,"message":"Testing prefill"}`
	if err := os.WriteFile(statusPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	prog, _, ok := readStrataStatusFile(statusPath)
	if !ok {
		t.Fatal("expected status file to parse")
	}
	if prog.Step != 3 || prog.TotalSteps != 4 || prog.ElapsedSeconds != 210 || prog.ETASeconds != 240 || prog.BestGainPct == nil || *prog.BestGainPct != 9.4 {
		t.Fatalf("unexpected parsed progress: %+v", prog)
	}
}

func TestStrataTuneUpstreamFailureCancelAndUnsupportedOutcomes(t *testing.T) {
	// Plan exit 5 (engine missing) must fail, not masquerade as unsupported.
	instMiss, cfgMiss := makeFakeStrataEnv(t, `printf '{"ok":false,"error":{"code":5,"message":"no engine was found"}}\n'; exit 5`)
	if _, err := PlanStrataTune(context.Background(), instMiss, cfgMiss, StrataTuneOptions{Mode: "quick"}); err == nil {
		t.Fatal("expected error for missing engine plan (exit 5)")
	}
	// Plan exit 2 explicit HY4/Inkling message maps cleanly to Supported=false.
	instHY4, cfgHY4 := makeFakeStrataEnv(t, `printf '{"ok":false,"error":{"code":2,"message":"Tencent Hy4-Flash needs no tuning"}}\n'; exit 2`)
	if plan, err := PlanStrataTune(context.Background(), instHY4, cfgHY4, StrataTuneOptions{Mode: "quick"}); err != nil || plan.Supported {
		t.Fatalf("expected Supported=false err=nil for HY4, got plan=%+v err=%v", plan, err)
	}
	// Upstream base_failed / inconclusive / runtime error must fail; cancelled (130) must map to cancelled.
	for _, tc := range []struct {
		name, script, wantOutcome string
		wantErr                   bool
	}{
		{"base_failed", `printf '{"ok":true,"result":{"outcome":"base_failed","code":"failed","message":"Start failed","settings":{}}}\n'; exit 6`, "failed", true},
		{"inconclusive", `printf '{"ok":true,"result":{"outcome":"inconclusive","code":"busy_pc","message":"Noisy","settings":{}}}\n'; exit 6`, "failed", true},
		{"runtime_error", `printf '{"ok":false,"error":{"code":6,"message":"The tune stopped on an error"}}\n'; exit 6`, "failed", true},
		{"cancelled", `printf '{"ok":true,"result":{"outcome":"cancelled","code":"stopped","message":"Stopped.","settings":{}}}\n'; exit 130`, "cancelled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, cfg := makeFakeStrataEnv(t, tc.script)
			res, err := RunStrataTune(context.Background(), inst, cfg, StrataTuneOptions{Mode: "quick"}, nil)
			if (err != nil) != tc.wantErr || res.Outcome != tc.wantOutcome {
				t.Fatalf("%s: got outcome=%q err=%v, want outcome=%q wantErr=%v", tc.name, res.Outcome, err, tc.wantOutcome, tc.wantErr)
			}
		})
	}
}

func TestStrataDecodeSkipsLeadingLogJSONAndFailsClosedOnNonResult(t *testing.T) {
	// Leading non-result log JSON object must not shadow a subsequent failure JSON object.
	stdout := []byte("{\"event\":\"loading\",\"model\":\"qwen\"}\n{\"outcome\":\"failed\",\"code\":\"oom\",\"message\":\"out of memory\"}\n")
	doc, err := decodeFirstJSONObject(stdout)
	if err != nil {
		t.Fatalf("decodeFirstJSONObject: %v", err)
	}
	res, err := parseStrataTuneResultObj(doc, StrataTuneOptions{Mode: "quick", Use: "chat", Goal: "speed"}, 0)
	if err == nil || res.Outcome != "failed" || res.ErrorCode != "oom" {
		t.Fatalf("expected failed/oom with error, got res=%+v err=%v", res, err)
	}

	// Trailing log JSON object after a valid tune result must not shadow the result.
	withTrailing := []byte("{\"event\":\"loading\"}\n{\"ok\":true,\"result\":{\"outcome\":\"tuned\",\"gain_pct\":12.5,\"settings\":{\"args\":{\"--kv-grow\":true}}}}\n{\"event\":\"shutdown\"}\n")
	docTrail, err := decodeFirstJSONObject(withTrailing)
	if err != nil {
		t.Fatalf("decodeFirstJSONObject(withTrailing): %v", err)
	}
	if okVal, _ := docTrail["ok"].(bool); !okVal {
		t.Fatalf("expected ok=true envelope, got %#v", docTrail)
	}

	// Unrecognized non-result JSON object must fail closed instead of returning no_gain.
	nonRes, err := parseStrataTuneResultObj(map[string]any{"event": "loading", "model": "qwen"}, StrataTuneOptions{Mode: "quick"}, 0)
	if err == nil || nonRes.Outcome != "failed" {
		t.Fatalf("expected fail-closed error for non-result object, got res=%+v err=%v", nonRes, err)
	}

	// End-to-end RunStrataTune with leading JSON log object before failure envelope.
	inst, cfg := makeFakeStrataEnv(t, `
printf '{"event":"loading","model":"qwen"}\n'
printf '{"ok":true,"result":{"outcome":"failed","code":"oom","message":"out of memory"}}\n'
exit 0
`)
	runRes, runErr := RunStrataTune(context.Background(), inst, cfg, StrataTuneOptions{Mode: "quick"}, nil)
	if runErr == nil || runRes.Outcome != "failed" || runRes.ErrorCode != "oom" {
		t.Fatalf("RunStrataTune with leading log JSON: got res=%+v err=%v, want failed/oom", runRes, runErr)
	}
}
