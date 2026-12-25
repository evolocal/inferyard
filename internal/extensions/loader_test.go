package extensions

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/bundles"
	"inferyard/internal/clientconnect"
	"inferyard/internal/engine"
	"inferyard/internal/tuning"
)

func copyFileForTest(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func TestLoaderMissingDirIsCleanEmpty(t *testing.T) {
	t.Cleanup(func() {
		ApplyToCore(nil)
	})
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	reg, err := Reload(missing)
	if err != nil {
		t.Fatalf("Reload(missing): unexpected error: %v", err)
	}
	if len(reg.Engines) != 0 || len(reg.Evals) != 0 || len(reg.Tuners) != 0 || len(reg.Agents) != 0 || len(reg.Clients) != 0 || len(reg.Diagnostics) != 0 {
		t.Fatalf("expected empty registry, got %+v", reg)
	}
}

func TestLoaderResolveDirPrecedence(t *testing.T) {
	t.Setenv(EnvExtDir, "/tmp/env-ext-dir")
	if got := ResolveDir("/tmp/flag-ext-dir"); got != filepath.Clean("/tmp/flag-ext-dir") {
		t.Fatalf("override precedence: got %q", got)
	}
	if got := ResolveDir(""); got != filepath.Clean("/tmp/env-ext-dir") {
		t.Fatalf("env precedence: got %q", got)
	}
	t.Setenv(EnvExtDir, "")
	if got := ResolveDir(""); got != DefaultDir() {
		t.Fatalf("default fallback: got %q, want %q", got, DefaultDir())
	}
}

func TestLoaderWithRealExamplesAndDiagnostics(t *testing.T) {
	t.Cleanup(func() {
		ApplyToCore(nil)
	})

	extRoot := t.TempDir()
	// Copy all 3 real reference examples from internal/extensions/examples/.
	copyFileForTest(t, filepath.Join("examples", "sglang.engine.json"), filepath.Join(extRoot, "engines", "sglang.engine.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "extension.json"), filepath.Join(extRoot, "evals", "echo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "eval_echo.py"), filepath.Join(extRoot, "evals", "echo", "eval_echo.py"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "extension.json"), filepath.Join(extRoot, "tuners", "demo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "tuner.py"), filepath.Join(extRoot, "tuners", "demo", "tuner.py"))

	// Also add one broken JSON file and one engine colliding with built-in llama-cpp to verify graceful diagnostics.
	if err := os.WriteFile(filepath.Join(extRoot, "engines", "broken.json"), []byte(`{"schema_version":1,"unknown":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	collisionSpec := `{
		"schema_version": 1,
		"id": "llama-cpp",
		"display_name": "Shadow Llama",
		"launch_args": ["--model", "{model_path}"]
	}`
	if err := os.WriteFile(filepath.Join(extRoot, "engines", "shadow_llama.json"), []byte(collisionSpec), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := Reload(extRoot)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if len(reg.Engines) != 2 { // sglang + shadow_llama parsed; shadow_llama rejected at ApplyToCore
		t.Fatalf("Engines parsed = %d, want 2", len(reg.Engines))
	}
	if len(reg.Evals) != 1 || reg.Evals[0].Manifest().ID != "ext:echo-demo" {
		t.Fatalf("unexpected Evals: %+v", reg.Evals)
	}
	if len(reg.Tuners) != 1 || reg.Tuners[0].Manifest().ID != "ext-tuner-demo" {
		t.Fatalf("unexpected Tuners: %+v", reg.Tuners)
	}
	// Expect at least 2 diagnostics: broken.json parse failure + llama-cpp built-in collision.
	if len(reg.Diagnostics) < 2 {
		t.Fatalf("expected >= 2 diagnostics (broken + collision), got %+v", reg.Diagnostics)
	}
	var sawBroken, sawCollision bool
	for _, d := range reg.Diagnostics {
		if strings.Contains(d.Path, "broken.json") {
			sawBroken = true
		}
		if strings.Contains(d.Message, "llama-cpp") {
			sawCollision = true
		}
	}
	if !sawBroken || !sawCollision {
		t.Fatalf("missing expected diagnostics: sawBroken=%v sawCollision=%v diags=%+v", sawBroken, sawCollision, reg.Diagnostics)
	}

	// Verify core registries received the valid extensions while built-ins remain intact.
	if drv, ok := engine.Lookup("sglang"); !ok || drv.Meta().DisplayName != "SGLang" {
		t.Fatalf("engine.Lookup(sglang) failed: ok=%v", ok)
	}
	if !engine.IsBuiltin("llama-cpp") {
		t.Fatal("llama-cpp must remain builtin")
	}
	if drv, ok := engine.Lookup("llama-cpp"); !ok || drv.Meta().DisplayName == "Shadow Llama" {
		t.Fatalf("built-in llama-cpp was overwritten: %+v", drv)
	}
	if suite, ok := bundles.LookupExternalSuite("ext:echo-demo"); !ok || suite.ScorerVersion != "ext:echo-demo@1.0.0" {
		t.Fatalf("bundles.LookupExternalSuite(ext:echo-demo) unexpected: ok=%v suite=%+v", ok, suite)
	}
	if !slices.Contains(tuning.ExternalTuneStrategyFamilies(), "sglang") {
		t.Fatalf("expected sglang in tuning.ExternalTuneStrategyFamilies(), got %v", tuning.ExternalTuneStrategyFamilies())
	}
	if _, ok := LookupEval("ext:echo-demo"); !ok {
		t.Fatal("LookupEval(ext:echo-demo) failed")
	}
	if _, ok := LookupTuner("ext-tuner-demo"); !ok {
		t.Fatal("LookupTuner(ext-tuner-demo) failed")
	}

	// Run real end-to-end Python stdio handshakes + list_cases/score_case + PlanCLITune when python3 is available.
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH; skipping live python example handshake")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cleanRoot := t.TempDir()
	copyFileForTest(t, filepath.Join("examples", "sglang.engine.json"), filepath.Join(cleanRoot, "engines", "sglang.engine.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "extension.json"), filepath.Join(cleanRoot, "evals", "echo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "eval_echo_py", "eval_echo.py"), filepath.Join(cleanRoot, "evals", "echo", "eval_echo.py"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "extension.json"), filepath.Join(cleanRoot, "tuners", "demo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "tuner.py"), filepath.Join(cleanRoot, "tuners", "demo", "tuner.py"))

	cleanReg, err := Reload(cleanRoot)
	if err != nil {
		t.Fatalf("Reload(cleanRoot): %v", err)
	}
	if checkDiags := CheckAll(ctx, cleanReg); len(checkDiags) != 0 {
		t.Fatalf("CheckAll(cleanReg) returned unexpected diagnostics: %+v", checkDiags)
	}

	// Live Python eval session end-to-end.
	evalExt, _ := LookupEval("ext:echo-demo")
	sess, err := evalExt.OpenSession(ctx, nil)
	if err != nil {
		t.Fatalf("OpenSession(eval_echo_py): %v", err)
	}
	defer sess.Close()
	cases, err := sess.ListCases(ctx)
	if err != nil || len(cases) == 0 {
		t.Fatalf("ListCases: len=%d err=%v", len(cases), err)
	}
	scored, err := sess.ScoreCase(ctx, EvalScoreRequest{
		CaseID: cases[0]["case_id"].(string),
		Prompt: "Reply with exact token",
		Answer: "INFERYARD_OK",
	})
	if err != nil {
		t.Fatalf("ScoreCase(eval_echo_py): %v", err)
	}
	if !scored.Passed || scored.Score < 1.0 {
		t.Fatalf("expected passing score from eval_echo_py, got %+v", scored)
	}

	// Live Python tuner PlanCLITune end-to-end.
	plan, err := tuning.PlanCLITune(ctx, tuning.CLITuneRequest{
		Family:      "sglang",
		ModelPath:   "/models/qwen3-8b",
		ServedModel: "qwen3-8b",
		ContextSize: 8192,
		Backend:     "cuda",
		System:      "Linux",
		Options:     tuning.AutoTuneOptions{Goal: "speed"},
	})
	if err != nil {
		t.Fatalf("PlanCLITune(sglang via tuner_py): %v", err)
	}
	if len(plan.Try) == 0 {
		t.Fatalf("expected planned arms from tuner_py, got %+v", plan)
	}
}

func TestEngineSpecQueueMetricsAndTimingContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("examples", "sglang.engine.json"))
	if err != nil {
		t.Fatalf("read sglang example: %v", err)
	}
	spec, err := ParseEngineSpec(raw)
	if err != nil {
		t.Fatalf("ParseEngineSpec(sglang): %v", err)
	}
	drv, err := NewDeclarativeDriver(spec)
	if err != nil {
		t.Fatalf("NewDeclarativeDriver(sglang): %v", err)
	}
	proto := drv.Protocol()
	wantReq := []string{"sglang:num_running_reqs", "sglang:num_queue_reqs"}
	if !slices.Equal(proto.Queue.RequiredMetrics, wantReq) {
		t.Fatalf("RequiredMetrics = %v, want %v", proto.Queue.RequiredMetrics, wantReq)
	}

	valid := `{
		"schema_version": 1,
		"id": "custom-rt",
		"display_name": "Custom RT",
		"launch_args": ["--model", "{model_path}"],
		"protocol": {
			"version_path": "/props",
			"timing_contract": "llama_cpp.server.timings.v1",
			"queue": {
				"prometheus_path": "/v1/metrics",
				"required_metrics": ["custom:running", "custom:queued"],
				"optional_metrics": ["custom:swapped"]
			}
		}
	}`
	spec2, err := ParseEngineSpec([]byte(valid))
	if err != nil {
		t.Fatalf("ParseEngineSpec(valid): %v", err)
	}
	drv2, err := NewDeclarativeDriver(spec2)
	if err != nil {
		t.Fatalf("NewDeclarativeDriver(valid): %v", err)
	}
	p2 := drv2.Protocol()
	if p2.TimingContract != "llama_cpp.server.timings.v1" || p2.Queue.PrometheusPath != "/v1/metrics" ||
		!slices.Equal(p2.Queue.RequiredMetrics, []string{"custom:running", "custom:queued"}) ||
		!slices.Equal(p2.Queue.OptionalMetrics, []string{"custom:swapped"}) {
		t.Fatalf("unexpected Protocol: %+v", p2)
	}

	badMetric := strings.Replace(valid, `"custom:running"`, `"bad metric!"`, 1)
	if _, err := ParseEngineSpec([]byte(badMetric)); err == nil {
		t.Fatal("expected ParseEngineSpec to reject invalid Prometheus metric name")
	}
}

// TestLiveMetalJudgeProxyAndAdaptiveTuner runs only when INFERYARD_LIVE_METAL_URL points to
// a live OpenAI-compatible Metal llama-server serving EvoLocal/inferyard-tiny-qwen3-GGUF.
func TestLiveMetalJudgeProxyAndAdaptiveTuner(t *testing.T) {
	upstream := strings.TrimSpace(os.Getenv("INFERYARD_LIVE_METAL_URL"))
	if upstream == "" {
		t.Skip("set INFERYARD_LIVE_METAL_URL to run live Apple Metal JudgeProxy + Tuner E2E")
	}
	modelID := strings.TrimSpace(os.Getenv("INFERYARD_LIVE_METAL_MODEL"))
	if modelID == "" {
		modelID = "Inferyard Tiny Qwen3"
	}
	t.Cleanup(func() { ApplyToCore(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Live JudgeProxy bound to real Apple Metal llama-server + real Python eval extension.
	extDir := t.TempDir()
	evalDir := filepath.Join(extDir, "evals", "live_judge")
	if err := os.MkdirAll(evalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const pyJudgeEval = `import json, sys, urllib.error, urllib.request
def post(url, body, headers):
    req = urllib.request.Request(url, data=json.dumps(body).encode(), headers=headers, method="POST")
    try:
        with urllib.request.urlopen(req, timeout=15) as r:
            return r.status, json.loads(r.read().decode())
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode("utf-8", "replace")
def get(url, headers):
    req = urllib.request.Request(url, headers=headers, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            return r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode("utf-8", "replace")
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    m, p, mid = msg.get("method"), msg.get("params") or {}, msg.get("id")
    if m == "manifest":
        res = {"id": "ext:live-metal-judge", "version": "1.0.0", "display_name": "Live Metal Judge", "needs_judge": True}
    elif m == "list_cases":
        res = {"cases": [{"case_id": "metal-1", "prompt": "Say hello"}]}
    elif m == "score_case":
        judge = p["judge"]
        base, jtok, jmod = judge["base_url"].rstrip("/"), judge["token"], judge["model"]
        root = base[:-3] if base.endswith("/v1") else base
        jurl = root + "/v1/chat/completions"
        unauth_code, _ = post(jurl, {"model": jmod, "messages": [{"role": "user", "content": "hi"}], "max_tokens": 4}, {"Content-Type": "application/json"})
        ssrf_code, _ = get(root + "/props", {"Authorization": "Bearer " + jtok})
        ok_code, data = post(jurl, {"model": jmod, "messages": [{"role": "user", "content": "Reply OK"}], "max_tokens": 8, "temperature": 0}, {"Content-Type": "application/json", "Authorization": "Bearer " + jtok})
        content = ""
        if isinstance(data, dict) and data.get("choices"):
            msg_obj = data["choices"][0].get("message") or {}
            content = (msg_obj.get("content") or msg_obj.get("reasoning_content") or "").strip()
        passed = (unauth_code == 401 and ssrf_code == 404 and ok_code == 200 and len(content) > 0)
        res = {"passed": passed, "score": 1.0 if passed else 0.0, "reason": f"unauth={unauth_code} ssrf={ssrf_code} ok={ok_code} len={len(content)}"}
    else:
        res = {}
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": res}) + "\n")
    sys.stdout.flush()
`
	if err := os.WriteFile(filepath.Join(evalDir, "eval_judge.py"), []byte(pyJudgeEval), 0o644); err != nil {
		t.Fatal(err)
	}
	evalManifest := `{"schema_version":1,"id":"ext:live-metal-judge","version":"1.0.0","display_name":"Live Metal Judge","needs_judge":true,"command":"python3","args":["eval_judge.py"]}`
	if err := os.WriteFile(filepath.Join(evalDir, "extension.json"), []byte(evalManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "extension.json"), filepath.Join(extDir, "tuners", "demo", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "tuner_py", "tuner.py"), filepath.Join(extDir, "tuners", "demo", "tuner.py"))

	if _, err := Reload(extDir); err != nil {
		t.Fatalf("Reload(extDir): %v", err)
	}
	evalExt, ok := LookupEval("ext:live-metal-judge")
	if !ok {
		t.Fatal("LookupEval(ext:live-metal-judge) failed")
	}
	sess, err := evalExt.OpenSession(ctx, &JudgeProxyConfig{UpstreamURL: upstream, Model: modelID})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	defer sess.Close()
	scored, err := sess.ScoreCase(ctx, EvalScoreRequest{CaseID: "metal-1", Prompt: "Say hello", Answer: "hello"})
	if err != nil {
		t.Fatalf("ScoreCase(live metal judge): %v", err)
	}
	if !scored.Passed {
		t.Fatalf("live metal judge checks failed: %+v", scored)
	}
	t.Logf("LIVE METAL JUDGE PROXY PASSED: %s", scored.Reason)

	// 2. Live Python adaptive tuner RunCLITune closed loop.
	var probeCount int
	res, err := tuning.RunCLITune(ctx, tuning.CLITuneRequest{
		Family:      "sglang",
		ModelPath:   "/models/inferyard-tiny-qwen3",
		ServedModel: modelID,
		ContextSize: 2048,
		Backend:     "metal",
		System:      "Darwin",
		Options:     tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ tuning.CLITuneRequest, armName string, armArgs map[string]any, _ int) (tuning.CLITuneProbeResult, error) {
			probeCount++
			tps := 800.0 + float64(probeCount)*45.0
			if armName == "baseline" {
				tps = 760.0
			}
			return tuning.CLITuneProbeResult{DecodeTokS: tps, PeakMemoryMiB: 120}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(live python adaptive tuner): %v", err)
	}
	if res.Outcome != "tuned" || probeCount < 2 {
		t.Fatalf("unexpected RunCLITune result: outcome=%q probes=%d res=%+v", res.Outcome, probeCount, res)
	}
	t.Logf("LIVE PYTHON ADAPTIVE TUNER PASSED: outcome=%s probes=%d overlay=%v", res.Outcome, probeCount, res.Overlay.Args)
}

func TestCheckAllRejectsInvalidManifestHandshakes(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	t.Cleanup(func() { ApplyToCore(nil) })

	extDir := t.TempDir()
	// Eval returning neither result nor error.
	evalDir := filepath.Join(extDir, "evals", "bad_eval")
	if err := os.MkdirAll(evalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evalDir, "bad.py"), []byte("import json,sys\nr=json.loads(sys.stdin.readline())\nsys.stdout.write(json.dumps({'jsonrpc':'2.0','id':r['id']})+'\\n')\nsys.stdout.flush()\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evalDir, "extension.json"), []byte(`{"schema_version":1,"id":"ext:bad-eval","version":"1.0.0","display_name":"Bad Eval","command":"python3","args":["bad.py"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Tuner returning empty result object missing id.
	tunerDir := filepath.Join(extDir, "tuners", "bad_tuner")
	if err := os.MkdirAll(tunerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tunerDir, "bad.py"), []byte("import json,sys\nr=json.loads(sys.stdin.readline())\nsys.stdout.write(json.dumps({'jsonrpc':'2.0','id':r['id'],'result':{}})+'\\n')\nsys.stdout.flush()\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tunerDir, "extension.json"), []byte(`{"schema_version":1,"id":"bad-tuner","source_id":"bad_tuner","version":"1.0.0","display_name":"Bad Tuner","engines":["sglang"],"command":"python3","args":["bad.py"]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := LoadAll(extDir)
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	diags := CheckAll(ctx, reg)
	if len(diags) < 2 {
		t.Fatalf("expected >= 2 handshake failure diagnostics, got %+v", diags)
	}
}

func TestLoaderAgentsAndClientsExamplesAndBuiltinProtection(t *testing.T) {
	t.Cleanup(func() { ApplyToCore(nil) })

	extRoot := t.TempDir()
	copyFileForTest(t, filepath.Join("examples", "agents", "pi_py", "extension.json"), filepath.Join(extRoot, "agents", "pi_py", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "agents", "pi_py", "pi_agent.py"), filepath.Join(extRoot, "agents", "pi_py", "pi_agent.py"))
	copyFileForTest(t, filepath.Join("examples", "agents", "dsh_py", "extension.json"), filepath.Join(extRoot, "agents", "dsh_py", "extension.json"))
	copyFileForTest(t, filepath.Join("examples", "agents", "dsh_py", "dsh_agent.py"), filepath.Join(extRoot, "agents", "dsh_py", "dsh_agent.py"))
	copyFileForTest(t, filepath.Join("examples", "clients", "custom-cli.client.json"), filepath.Join(extRoot, "clients", "custom-cli.client.json"))

	// Colliding built-in agent ("dima") and built-in client ("codex") must produce diagnostics without overwriting built-ins.
	shadowAgentDir := filepath.Join(extRoot, "agents", "shadow_dima")
	if err := os.MkdirAll(shadowAgentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shadowAgentDir, "extension.json"), []byte(`{"schema_version":1,"id":"dima","version":"1.0.0","display_name":"Shadow Dima","command":"python3"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extRoot, "clients", "shadow-codex.json"), []byte(`{"schema_version":1,"id":"codex","display_name":"Shadow Codex","wire_api":"responses","detect":{"binary":"codex"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := Reload(extRoot)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if len(reg.Agents) != 3 || len(reg.Clients) != 2 {
		t.Fatalf("expected 3 parsed agents and 2 parsed clients, got %d/%d", len(reg.Agents), len(reg.Clients))
	}
	if len(reg.Diagnostics) < 2 {
		t.Fatalf("expected built-in collision diagnostics, got %+v", reg.Diagnostics)
	}
	if drv, err := agentbench.LookupDriver("pi"); err != nil || drv.DisplayName() != "Pi" {
		t.Fatalf("agentbench.LookupDriver(pi) failed: drv=%v err=%v", drv, err)
	}
	if drv, err := agentbench.LookupDriver("dsh"); err != nil || drv.DisplayName() != "DSH" {
		t.Fatalf("agentbench.LookupDriver(dsh) failed: drv=%v err=%v", drv, err)
	}
	if drv, err := agentbench.LookupDriver("dima"); err != nil || drv.DisplayName() != "Dima" {
		t.Fatalf("built-in dima overwritten: %v", drv)
	}
	if _, ok := LookupAgent("pi"); !ok {
		t.Fatal("LookupAgent(pi) failed")
	}
	if c, ok := clientconnect.Lookup("codex"); !ok || !c.Meta().Builtin || c.Meta().DisplayName == "Shadow Codex" {
		t.Fatalf("built-in codex overwritten: %+v", c)
	}
	if c, ok := clientconnect.Lookup("custom-cli"); !ok || !c.Meta().External {
		t.Fatalf("clientconnect.Lookup(custom-cli) failed: ok=%v", ok)
	}
}
