package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/embedded"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

var testAnswerPolicy = M{"ignore_empty_lines": true, "instruction_newlines": "crlf_to_lf", "reasoning": "separate_channel_excluded_content_unchanged", "strip_line_edges": true, "unicode_normalization": "none"}

func assertT(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func mustNoErr(t *testing.T, err error) { t.Helper(); assertT(t, err == nil, "%v", err) }
func assertPreflightCode(t *testing.T, err error, want string) {
	t.Helper()
	pe, ok := errors.AsType[*evidence.PreflightError](err)
	assertT(t, ok && pe.Code == want, "expected PreflightError %q, got %T (%v)", want, err, err)
}
func ticksFor(pid int, ticks int64) func(int) (int64, error) {
	return func(p int) (int64, error) {
		return pick(p == pid, ticks, int64(0)), pick(p == pid, error(nil), os.ErrNotExist)
	}
}
func mathCase(id, prompt string, exp int, ref string) M {
	return M{"case_id": id, "category": "math", "prompt": prompt, "reference_answer": ref, "rules": M{"expected": exp, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}}
}
func mockEnvSnapshot(_ context.Context) (M, error) {
	return M{"platform": "Linux", "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "mem_available_bytes": int64(8 << 30)}, nil
}
func tcpListenerStub(h string, p, rp int, _ bool) (int, string, error) {
	return rp, fmt.Sprintf("tcp://%s:%d/pid:%d", h, p, rp), nil
}
func mockMemorySampler(sink platforms.TrialSamplerSink, cfg, startEnv M, _ bool) platforms.LiveSampler {
	return platforms.NewMemorySampler(platforms.LiveSamplerOptions{Sink: sink, Config: cfg, StartEnvironment: startEnv, DisableGPU: true, DisableSensors: true, EnvironmentFn: func(ctx context.Context, _ M) (M, error) { return mockEnvSnapshot(ctx) }})
}
func writeTempRegularFile(t *testing.T, dir, name, content string) (string, string) {
	t.Helper()
	p := filepath.Join(dir, name)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	mustNoErr(t, os.WriteFile(p, []byte(content), 0o755))
	res, err := evidence.ResolvePath(p)
	mustNoErr(t, err)
	return res, evidence.SHA256Bytes([]byte(content))
}
func writeJSONFile(t *testing.T, path string, doc any) (string, []byte) {
	t.Helper()
	raw, err := canonicaljson.MarshalCompact(doc)
	mustNoErr(t, err)
	mustNoErr(t, os.WriteFile(path, raw, 0o644))
	return evidence.SHA256Bytes(raw), raw
}
func writeSSE(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	for _, c := range chunks {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
		if fl != nil {
			fl.Flush()
		}
	}
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}
func writeMidStreamCancel(w http.ResponseWriter, r *http.Request, cancel func()) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n"))
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	cancel()
	<-r.Context().Done()
}
func writeDefaultChat(w http.ResponseWriter, body M, ans string, pTok, cTok int) {
	timings := M{"cache_n": 0, "prompt_n": pTok, "prompt_ms": 10.0, "predicted_n": cTok, "predicted_ms": 20.0}
	if asBool(body["stream"]) {
		c1, _ := json.Marshal(M{"choices": []any{M{"index": 0, "delta": M{"content": ans}, "finish_reason": nil}}})
		c2, _ := json.Marshal(M{"choices": []any{M{"index": 0, "delta": M{}, "finish_reason": "stop"}}, "timings": timings})
		writeSSE(w, string(c1), string(c2), fmt.Sprintf(`{"choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":%d}}`, pTok, cTok))
		return
	}
	_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": ans}, "finish_reason": "stop"}}, "usage": M{"prompt_tokens": pTok, "completion_tokens": cTok}, "timings": timings})
}
func baseTrialSections(outDir, bundlePath, bundleVer string, warmupCount, maxTok int64, local bool) M {
	cond := M{"context_size": int64(4096), "cache_policy": pick(local, "unknown", "disabled"), "model_loaded": true, "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "background_load": "synthetic"}
	gen := M{"temperature": 0.0, "max_tokens": maxTok, "reasoning_mode": "off"}
	if !local {
		cond["threads"], cond["threads_batch"], cond["slots"] = int64(4), int64(8), int64(1)
		gen["seed"], gen["seed_support"], gen["top_k"], gen["top_p"], gen["min_p"], gen["presence_penalty"], gen["repeat_penalty"], gen["stop"] = int64(42), "supported", int64(40), 1.0, 0.0, 0.0, 1.0, []any{}
	}
	return M{"schema_version": int64(3), "conditions": cond, "generation": gen, "execution": M{"concurrency": int64(1), "repeats": int64(1), "order": "fixed", "timeout_seconds": int64(30), "warmup_count": warmupCount, "warmup_prompt": "准备就绪", "probe_prompt": "请回答北京", "idle_wait_seconds": int64(5)}, "telemetry": M{"interval_ms": int64(50), "baseline_seconds": int64(0), "system_memory_required": true, "service_rss_required": false, "window_definition": "v1"}, "evidence": M{"parameter_evidence": []any{}, "service_evidence": []any{}}, "output": M{"root": outDir, "min_disk_bytes": int64(5 << 30), "min_available_memory_bytes": int64(1 << 30)}, "bundle": M{"path": bundlePath, "version": bundleVer}}
}
func firstMsgPrompt(body M) string {
	if msgs, _ := body["messages"].([]any); len(msgs) > 0 {
		return asString(asMap(msgs[0])["content"])
	}
	return ""
}

type fakePrismServer struct {
	srv       *httptest.Server
	onChat    func(w http.ResponseWriter, r *http.Request, body M) bool
	chatCount atomic.Int32
}

func newFakePrismServer(t *testing.T, modelPath string) *fakePrismServer {
	t.Helper()
	fp, ansMap := &fakePrismServer{}, map[string]string{"计算1+1米": "2米", "计算2+2米": "4米", "请回答北京": "北京", "准备就绪": "准备就绪"}
	fp.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			_ = json.NewEncoder(w).Encode(M{"build_info": evidence.PrismBuild, "total_slots": 1, "model_path": modelPath, "chat_template": "{{ messages }}", "default_generation_settings": M{"n_ctx": 4096}})
		case "/slots":
			_ = json.NewEncoder(w).Encode([]any{M{"id": 0, "is_processing": false, "params": M{"seed": 42, "temperature": 0.0, "top_k": 40, "top_p": 1.0, "min_p": 0.0, "presence_penalty": 0.0, "repeat_penalty": 1.0, "max_tokens": 64, "ignore_eos": false}}})
		case "/apply-template":
			var req M
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(M{"prompt": "rendered:" + firstMsgPrompt(req)})
		case "/tokenize":
			_ = json.NewEncoder(w).Encode(M{"tokens": []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}})
		case "/v1/chat/completions":
			var body M
			_ = json.NewDecoder(r.Body).Decode(&body)
			fp.chatCount.Add(1)
			if fp.onChat != nil && fp.onChat(w, r, body) {
				return
			}
			p := firstMsgPrompt(body)
			writeDefaultChat(w, body, pick(ansMap[p] != "", ansMap[p], "2米"), 10, 4)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fp.srv.Close)
	return fp
}

type prismTestEnv struct {
	dir, configPath, bundlePath, outDir, lockDir, modelPath string
	server                                                  *fakePrismServer
	pid                                                     int
	ticks                                                   int64
}

func mockPreflightFn(_ context.Context, cfg M, _ PreflightOptions) (PreflightResult, error) {
	origin, pid, ticks := endpointProc(cfg)
	env, _ := mockEnvSnapshot(context.Background())
	proc := M{"pid": pid, "start_ticks": ticks, "binary": "verified", "endpoint": "verified"}
	return PreflightResult{Identity: M{"origin": origin, "process": proc, "environment": env, "verification": "verified"}, Origin: origin, Process: proc, Environment: env, RuntimeLibraryHashes: M{}}, nil
}
func setupPrismTestEnv(t *testing.T, warmupCount int64) *prismTestEnv {
	t.Helper()
	dir := t.TempDir()
	modelPath, _ := writeTempRegularFile(t, dir, "model.gguf", "gguf-data")
	binPath, binSHA := writeTempRegularFile(t, dir, "bin/llama-server", "#!/bin/sh\n")
	tmplPath, tmplSHA := writeTempRegularFile(t, dir, "chat.jinja", "{{ messages }}\n")
	srv := newFakePrismServer(t, modelPath)
	parsed, _ := url.Parse(srv.srv.URL)
	pid := os.Getpid()
	ticks, err := platforms.ProcessStartTicks(pid)
	ticks = pick(err == nil && ticks > 0, ticks, int64(777001))
	bundlePath, outDir, lockDir := filepath.Join(dir, "bundle.json"), filepath.Join(dir, "runs"), filepath.Join(dir, "locks")
	_ = os.MkdirAll(lockDir, 0o700)
	writeJSONFile(t, bundlePath, M{"schema_version": int64(3), "bundle_id": "test-prism-v3", "version": "3.1.0", "language": "zh-CN", "task_protocol": "quality", "license_note": "synthetic", "answer_policy": testAnswerPolicy, "cases": []any{mathCase("math-01", "计算1+1米", 2, "2米"), mathCase("math-02", "计算2+2米", 4, "4米")}})
	cfg := baseTrialSections(outDir, bundlePath, "3.1.0", warmupCount, 64, false)
	cfg["device"], cfg["endpoint"] = M{"id": "TEST-HOST-1", "client_position": "same_host_native"}, M{"url": srv.srv.URL, "server_pid": int64(pid), "process_start_ticks": ticks}
	cfg["model"] = M{"display_name": "demo-prism", "repo": "test/demo", "revision": "v1", "packing": "Q4_K_M", "local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA}
	cfg["engine"] = M{"adapter": adapters.PrismAdapterID, "release": "prism-" + evidence.PrismBuild, "backend": "cpu", "binary_path": binPath, "binary_sha256": binSHA, "startup_args": []any{"-m", modelPath, "--host", parsed.Hostname(), "--port", parsed.Port(), "-ngl", "0", "-t", "4", "-tb", "8", "--reasoning", "off", "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0"}}
	cfgPath := filepath.Join(dir, "config.json")
	writeJSONFile(t, cfgPath, cfg)
	return &prismTestEnv{dir, cfgPath, bundlePath, outDir, lockDir, modelPath, srv, pid, ticks}
}
func (e *prismTestEnv) lockPaths() (string, string) {
	return filepath.Join(e.lockDir, hostlock.LockFileName), filepath.Join(e.lockDir, hostlock.StateFileName)
}
func (e *prismTestEnv) singleOpts(muts ...func(*SingleRunOptions)) SingleRunOptions {
	lp, sp := e.lockPaths()
	o := SingleRunOptions{ConfigPath: e.configPath, LockPath: lp, StatePath: sp, PreflightFn: mockPreflightFn, SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot}
	for _, fn := range muts {
		fn(&o)
	}
	return o
}
func (e *prismTestEnv) batchOpts(planDir, outDir string, muts ...func(*BatchRunOptions)) BatchRunOptions {
	lp, sp := e.lockPaths()
	o := BatchRunOptions{PlanDir: planDir, OutputRoot: outDir, LockPath: lp, StatePath: sp, PreflightFn: mockPreflightFn, SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot, ProcessStartTicksFn: ticksFor(e.pid, e.ticks)}
	for _, fn := range muts {
		fn(&o)
	}
	return o
}

func writeTestPlan(t *testing.T, env *prismTestEnv, repeatsA int64, twoWorkloads, freshProcess bool, wallSeconds ...float64) string {
	t.Helper()
	if env == nil {
		env = setupPrismTestEnv(t, 0)
	}
	srcDir := t.TempDir()
	bBytes, _ := os.ReadFile(env.bundlePath)
	bdoc, _ := bundles.ValidateBundleBytes(bBytes)
	ch, _ := bundles.ContentHash(bdoc)
	bdoc["review_records"] = []any{M{"reviewer": "test", "reviewed_at": "2026-12-20", "content_sha256": ch, "conclusion": "approved"}}
	bndSHA, _ := writeJSONFile(t, filepath.Join(srcDir, "bundle.json"), bdoc)
	cBytes, _ := os.ReadFile(env.configPath)
	parsedCfg, _ := canonicaljson.ParseStrict(cBytes)
	asMap(asMap(parsedCfg)["bundle"])["path"] = "bundle.json"
	if freshProcess {
		asMap(asMap(parsedCfg)["execution"])["require_fresh_process"] = true
	}
	cfgSHA, _ := writeJSONFile(t, filepath.Join(srcDir, "config.json"), parsedCfg)
	caseIDs, maxWall, overhead := []any{"math-01", "math-02"}, any(int64(50000)), int64(60)
	if len(wallSeconds) > 0 && wallSeconds[0] > 0 {
		maxWall, overhead, caseIDs = wallSeconds[0], 5, []any{"math-01"}
	}
	mkWL := func(id string, reps int64) M {
		return M{"workload_id": id, "purpose": "quality", "config": M{"path": "config.json", "sha256": cfgSHA}, "bundle": M{"path": "bundle.json", "sha256": bndSHA}, "protocol": M{"kind": "fixed", "case_ids": caseIDs}, "repeats": reps, "timeout_seconds": int64(30), "overhead_budget_seconds": overhead, "input_target_tokens": nil, "output_budget_tokens": int64(64)}
	}
	wls := append([]any{mkWL("wl-a", repeatsA)}, pick(twoWorkloads, []any{mkWL("wl-b", 1)}, nil)...)
	expPath, planDir := filepath.Join(srcDir, "experiment.json"), filepath.Join(t.TempDir(), "frozen-plan")
	writeJSONFile(t, expPath, M{"schema_version": int64(3), "experiment_id": "exp-batch-test", "name": "Batch Test", "definition_versions": M{"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1"}, "execution": M{"concurrency": int64(1), "automatic_retries": int64(0), "order": "fixed", "seed": nil, "service_transition": "operator_verified"}, "comparison": M{"mode": "model", "factor": nil}, "workloads": wls, "budget": M{"max_requests": int64(100), "max_wall_seconds": maxWall, "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)}})
	_, err := config.WritePlan(expPath, planDir, "")
	mustNoErr(t, err)
	return planDir
}

func sealBatchRunFixture(t *testing.T, state *BatchState, trial M, runID string, elapsedSeconds float64, complete bool, interruptLast ...bool) string {
	t.Helper()
	loaded := state.Workloads[asString(trial["workload_id"])]
	cfgCopy, bndCopy, caseIDs := compactCopyMap(loaded.Config), compactCopyMap(loaded.Bundle), toStringSlice(trial["case_order"])
	cfgSHA, _ := canonicaljson.Digest(cfgCopy, true)
	bndSHA, _ := canonicaljson.Digest(bndCopy, true)
	exp, intLast := asMap(state.Plan["experiment"]), len(interruptLast) > 0 && interruptLast[0]
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: state.RunsDir, RunID: runID, Plan: state.Plan, Config: cfgCopy, Bundle: bndCopy,
		RunMeta:   M{"schema_version": evidence.SchemaVersion, "run_id": runID, "kind": "run", "execution_mode": "experiment", "origin": "measured", "experiment_id": exp["experiment_id"], "trial_id": trial["trial_id"], "plan_sha256": state.PlanSHA256, "parent_run_id": nil, "relation": "initial", "tool_version": "0.0.50", "tool_source_sha256": state.SourceID, "definition_versions": exp["definition_versions"], "resumed_case_ids": []any{}, "diagnostic": state.Diagnostic},
		Selection: M{"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": trial["trial_id"], "case_ids": caseIDs, "scorer_sha256": strings.Repeat("b", 64), "config_sha256": cfgSHA, "bundle_sha256": bndSHA, "parent_events_sha256": nil},
	})
	mustNoErr(t, err)
	_ = j.Observe("service_binding", "prepare", "", M{"schema_version": int64(evidence.SchemaVersion), "source": "frozen_configuration", "previous_endpoint": cfgCopy["endpoint"], "effective_endpoint": cfgCopy["endpoint"]})
	var mono int64 = 1_000_000_000
	for idx, cid := range pick(complete || intLast, caseIDs, nil) {
		reqID, body := runID+":formal:"+cid, M{"model": "fixture-model", "messages": []any{M{"role": "user", "content": "hi"}}, "stream": true, "generation": M{"max_tokens": int64(512), "temperature": 0.0}}
		_ = j.PrepareRequest(M{"request_id": reqID, "phase": "formal", "body": body})
		msgSHA, _ := canonicaljson.Digest(body["messages"], true)
		startNS, endNS := mono+100, mono+150
		mono = endNS + 10
		_ = j.AppendEvent(M{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": startNS, "data": M{"case_id": cid, "plan_index": int64(idx), "attempt": int64(1), "body": M{"model": "fixture-model", "stream": true, "generation": body["generation"], "messages_sha256": msgSHA}}})
		if !intLast || idx < len(caseIDs)-1 {
			_ = j.AppendEvent(M{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": mono, "data": M{"execution_state": "completed", "budget_exhausted": false, "protocol_complete": true, "raw_finish_reason": "stop", "error_category": nil, "completion_tokens": int64(4), "token_source": "usage", "token_scope": "completion", "t_send_ns": startNS, "t_first_content_ns": startNS + 10, "t_first_answer_ns": startNS + 10, "t_terminal_ns": endNS, "content": "ok", "reasoning": ""}})
		}
	}
	_ = j.AppendEvent(M{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": mono + 100, "data": M{"reason": pick(complete && !intLast, "plan_finished", "user_cancelled")}})
	if elapsedSeconds >= 0 {
		_ = j.Observe("execution_budget", "finalizing", "", M{"run_id": runID, "elapsed_seconds": elapsedSeconds})
	}
	_, err = j.Seal(evidence.TrialSealOptions{})
	mustNoErr(t, err)
	_ = j.Close()
	return j.Dir()
}

func verifyRunDir(t *testing.T, runDir string, checkStudioReport bool) *analysis.TrialData {
	t.Helper()
	reasons, err := evidence.VerifyManifest(runDir)
	assertT(t, err == nil && len(reasons) == 0, "VerifyManifest(%s): %v %v", runDir, err, reasons)
	td, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{AllowUnsealed: false})
	mustNoErr(t, err)
	if checkStudioReport {
		repDir := filepath.Join(t.TempDir(), "rep")
		_, err = reporting.WriteStudioReportContext(context.Background(), []string{runDir}, repDir)
		_, sErr := os.Stat(filepath.Join(repDir, "studio.json"))
		assertT(t, err == nil && sErr == nil, "studio report: %v %v", err, sErr)
	}
	ver, err := analysis.VerifyRun(runDir)
	assertT(t, err == nil && ver.ExitCode == 0 && ver.Status == "verified", "VerifyRun(%s): %v %#v", runDir, err, ver)
	return td
}

type localLlamaOpts struct {
	bundleID, version      string
	cases                  []any
	warmupCount, maxTokens int64
	onRequest, onMetrics   func()
	onChat                 func(w http.ResponseWriter, r *http.Request, body M) bool
}
type localLlamaTestEnv struct {
	cfgDoc  M
	runOpts func() SingleRunOptions
}

func setupLocalLlamaTestEnv(t *testing.T, opt localLlamaOpts) localLlamaTestEnv {
	t.Helper()
	if _, _, err := config.CheckFamilyPlatform("llama-cpp"); err != nil {
		t.Skipf("platform unsupported: %v", err)
	}
	workDir, _ := evidence.ResolvePath(t.TempDir())
	exePath, exeSHA := writeTempRegularFile(t, workDir, "llama-server", "#!/bin/sh\necho local\n")
	modelPath, _ := writeTempRegularFile(t, workDir, "model.gguf", "gguf-local")
	tmplPath, tmplSHA := writeTempRegularFile(t, workDir, "chat.jinja", "{{ messages }}\n")
	served, bundleID, ver, maxTok := "demo-local-llama", pick(opt.bundleID != "", opt.bundleID, "local-test-v3"), pick(opt.version != "", opt.version, "3.1.0"), pick(opt.maxTokens > 0, opt.maxTokens, int64(64))
	cases := pick(len(opt.cases) > 0, opt.cases, []any{mathCase("math-01", "计算1+1米", 2, "2米")})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opt.onRequest != nil {
			opt.onRequest()
		}
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(M{"data": []any{M{"id": served}}})
		case "/props":
			_ = json.NewEncoder(w).Encode(M{"build_info": "b13171-deadbeef"})
		case "/metrics":
			if opt.onMetrics != nil {
				opt.onMetrics()
			}
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
			var body M
			_ = json.NewDecoder(r.Body).Decode(&body)
			if opt.onChat == nil || !opt.onChat(w, r, body) {
				writeDefaultChat(w, body, "2米", 8, 2)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	parsed, _ := url.Parse(srv.URL)
	portInt, _ := strconv.Atoi(parsed.Port())
	sys, fakePID, fakeTicks := platforms.PlatformName(), 55501, int64(555001)
	runtimeDoc, _, err := config.FreezeInstallation(context.Background(), M{"schema_version": int64(3), "definition": "local-engine-installation.v1", "family": "llama-cpp", "executable": exePath, "working_directory": workDir, "environment": M{}})
	mustNoErr(t, err)
	instPath, bindPath, bundlePath, cfgPath, lockDir := filepath.Join(workDir, "inst.json"), filepath.Join(workDir, "bind.json"), filepath.Join(workDir, "bundle.json"), filepath.Join(workDir, "cfg.json"), filepath.Join(workDir, "locks")
	_ = os.MkdirAll(lockDir, 0o700)
	instSHA, _ := writeJSONFile(t, instPath, runtimeDoc)
	startupArgs := []string{"-m", modelPath, "-c", "4096", "--host", parsed.Hostname(), "--port", parsed.Port()}
	listenerSrc, listenerID := evidence.FormatLocalListenerIdentity(sys, "llama-cpp", parsed.Hostname(), portInt, fakePID, fmt.Sprintf("tcp://%s:%d/pid:%d", parsed.Hostname(), portInt, fakePID))
	dev, ino, _ := platforms.FileDeviceInode(modelPath)
	svcDoc := M{"pid": int64(fakePID), "start_ticks": fakeTicks, "origin": srv.URL, "address": parsed.Hostname(), "port": int64(portInt), "executable_sha256": exeSHA, "argv_sha256": engines.CanonicalArgvSHA256(append([]string{exePath}, startupArgs...)), "cwd_sha256": engines.CanonicalPathSHA256(workDir), "listener_inode": nil, "listener_identity": listenerID, "listener_source": listenerSrc, "model_binding": M{"engine": "llama-cpp", "path": modelPath, "device": int64(dev), "inode": int64(ino), "source": "verified_startup_file_identity"}, "workers": []any{}}
	bindSHA, _ := writeJSONFile(t, bindPath, M{"schema_version": int64(3), "definition": "local-engine-binding.v1", "installation_sha256": instSHA, "service": svcDoc})
	writeJSONFile(t, bundlePath, M{"schema_version": int64(3), "bundle_id": bundleID, "version": ver, "language": "zh-CN", "task_protocol": "quality", "license_note": "synthetic", "answer_policy": testAnswerPolicy, "cases": cases})
	cfgDoc := baseTrialSections(filepath.Join(workDir, "runs"), bundlePath, ver, opt.warmupCount, maxTok, true)
	cfgDoc["definition"], cfgDoc["device"], cfgDoc["safety"] = evidence.LocalConfigDefinition, M{"id": "LOCAL-1", "client_position": "same_host_native"}, M{"interval_seconds": float64(5), "check_environment": false}
	cfgDoc["endpoint"], cfgDoc["model"] = M{"url": srv.URL, "server_pid": int64(fakePID), "process_start_ticks": fakeTicks, "binding_path": bindPath, "binding_sha256": bindSHA}, M{"kind": "gguf", "display_name": served, "repo": "local/demo", "revision": "v1", "packing": "Q4_K_M", "local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA}
	cfgDoc["engine"] = M{"adapter": adapters.LocalOpenAIAdapterID, "family": "llama-cpp", "served_model": served, "backend": "cpu", "installation_path": instPath, "installation_sha256": instSHA, "working_directory": workDir, "environment": M{}, "startup_args": stringSliceToAny(startupArgs)}
	writeJSONFile(t, cfgPath, cfgDoc)
	fakeTicksFn := func(int) (int64, error) { return fakeTicks, nil }
	return localLlamaTestEnv{cfgDoc, func() SingleRunOptions {
		return SingleRunOptions{
			ConfigPath: cfgPath, LockPath: filepath.Join(lockDir, hostlock.LockFileName), StatePath: filepath.Join(lockDir, hostlock.StateFileName),
			PreflightFn: func(ctx context.Context, cfg M, opts PreflightOptions) (PreflightResult, error) {
				opts.PlatformSystem, opts.ProcessStartTicks, opts.VerifyListener = sys, fakeTicksFn, tcpListenerStub
				opts.InspectLiveProcess = func(int) (platforms.LiveProcessSnapshot, error) {
					return platforms.LiveProcessSnapshot{PID: fakePID, StartTicks: fakeTicks, Executable: exePath, Argv: append([]string{exePath}, startupArgs...), CWD: workDir, SameUser: true}, nil
				}
				opts.ObserveWorkers, opts.EnvironmentFn, opts.DiskFreeFn = func(int) ([]M, error) { return []M{}, nil }, func(ctx context.Context, _ M) (M, error) { return mockEnvSnapshot(ctx) }, func(string) (int64, error) { return 20 << 30, nil }
				return StaticPreflight(ctx, cfg, opts)
			},
			AdapterFactory: func(_ M, opts adapters.Options) (adapters.Adapter, error) {
				opts.BindingVerifier, opts.StartTicks = func(context.Context, M) (M, error) { return svcDoc, nil }, fakeTicksFn
				return adapters.NewLocalEngineAdapter(opts.Origin, opts)
			},
			SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot, ProcessStartTicksFn: fakeTicksFn,
		}
	}}
}

func openMinimalTestJournal(t *testing.T, root, runID, adapterID string, cases []any) *evidence.TrialJournal {
	t.Helper()
	root, adapterID, cases = pick(root != "", root, t.TempDir()), pick(adapterID != "", adapterID, adapters.PrismAdapterID), pick(len(cases) > 0, cases, []any{M{"case_id": "c1"}})
	cids, h := make([]string, 0, len(cases)), strings.Repeat("a", 64)
	for _, raw := range cases {
		cids = append(cids, asString(asMap(raw)["case_id"]))
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: root, RunID: runID,
		RunMeta:   M{"schema_version": evidence.SchemaVersion, "run_id": runID, "experiment_id": "exp", "trial_id": "t1", "kind": "run", "execution_mode": "single", "origin": "measured"},
		Plan:      M{"schema_version": evidence.SchemaVersion, "plan_sha256": h, "experiment": M{"experiment_id": "exp"}},
		Selection: M{"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "t1", "case_ids": cids, "scorer_sha256": h},
		Config:    M{"schema_version": evidence.SchemaVersion, "engine": M{"adapter": adapterID, "served_model": "m"}, "model": M{"display_name": "m"}, "generation": M{"max_tokens": int64(16), "temperature": 0.0}, "execution": M{"idle_wait_seconds": 1.0, "request_timeout_seconds": 5.0}},
		Bundle:    M{"schema_version": evidence.SchemaVersion, "cases": cases},
	})
	mustNoErr(t, err)
	t.Cleanup(func() { _ = j.Close() })
	return j
}
func buildRuntimeOSOpsCase(t *testing.T, id string, maxTurns int) M {
	t.Helper()
	raw, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-os-ops.json")
	mustNoErr(t, err)
	var doc struct{ Cases []M }
	_ = json.Unmarshal(raw, &doc)
	idx := slices.IndexFunc(doc.Cases, func(c M) bool { return c["case_id"] == "linux-01" })
	assertT(t, idx >= 0, "linux-01 not found")
	c := doc.Cases[idx]
	c["case_id"], asMap(c["rules"])["max_turns"] = id, maxTurns
	asMap(asMap(asMap(c["rules"])["initial_state"])["files"])["/var/log/evoworker/stale.tmp"] = M{"content": "stale\n", "mode": "0644", "owner": "root"}
	return c
}

func TestRunnerProbeSingleRerunCancelDirty(t *testing.T) {
	ctx := context.Background()
	env := setupPrismTestEnv(t, 0)
	probe := ExecuteProbe(ctx, env.singleOpts())
	assertT(t, probe.ExitCode == 0 && probe.Status == "finished" && probe.EvidenceDir != nil && slices.Contains(probe.Limitations, "check_only_no_formal_cases"), "probe: %+v", probe)
	ev, _ := evidence.LoadTrialEvidence(*probe.EvidenceDir, evidence.LoadOptions{})
	for _, st := range []string{"ordinary", "stream"} {
		obs, err := ev.Observation("effective_parameters", st, "")
		assertT(t, err == nil && obs != nil, "effective_parameters(%s): %v", st, err)
	}
	lp, sp := env.lockPaths()
	lk, _ := hostlock.Acquire(lp, sp)
	tok, _ := lk.MarkDirty("old-run", "http://127.0.0.1:9999", 999991, 111, "old-req", "run")
	_ = lk.Release()
	blk := ExecuteSingleRun(ctx, env.singleOpts())
	assertT(t, blk.ExitCode == 2 && slices.Contains(blk.Limitations, "dirty_service_requires_bound_recovery"), "dirty block: %+v", blk)
	rec := ExecuteSingleRun(ctx, env.singleOpts(func(o *SingleRunOptions) {
		o.RecoveryToken, o.RecoveryNote, o.ProcessStartTicksFn = tok, "restarted", ticksFor(env.pid, env.ticks)
	}))
	dEv, _ := evidence.LoadTrialEvidence(*rec.EvidenceDir, evidence.LoadOptions{})
	rObs, rErr := dEv.Observation("recovery", "post_idle", "")
	assertT(t, rec.ExitCode == 0 && rec.Status == "finished" && rErr == nil && asString(rObs["dirty_token"]) == tok, "recovery: %+v %v", rec, rErr)

	env1 := setupPrismTestEnv(t, 1)
	res := ExecuteSingleRun(ctx, env1.singleOpts())
	assertT(t, res.ExitCode == 0 && res.Completeness == "complete" && asString(res.Details["compute_backend_label"]) == "CPU", "single run: %+v", res)
	samePID, srv2, newPID, newTicks := env1.pid, newFakePrismServer(t, env1.modelPath), env1.pid+1000, env1.ticks+99
	for _, tc := range []struct {
		url, want string
		pid       int
		ticksFn   func(int) (int64, error)
	}{
		{env1.server.srv.URL, "rerun_requires_new_service", samePID, ticksFor(env1.pid, env1.ticks)},
		{srv2.srv.URL, "previous_service_still_alive", newPID, func(pid int) (int64, error) {
			return pick(pid == newPID, newTicks, pick(pid == env1.pid, env1.ticks, int64(0))), pick(pid == newPID || pid == env1.pid, error(nil), os.ErrNotExist)
		}},
	} {
		p := tc.pid
		b := ExecuteSingleRun(ctx, env1.singleOpts(func(o *SingleRunOptions) {
			o.ConfigPath, o.RerunFrom, o.EndpointURL, o.ServerPID, o.ProcessStartTicksFn = "", *res.EvidenceDir, tc.url, &p, tc.ticksFn
		}))
		assertT(t, b.ExitCode == 2 && slices.Contains(b.Limitations, tc.want), "rerun block %s: %+v", tc.want, b)
	}
	rerun := ExecuteSingleRun(ctx, env1.singleOpts(func(o *SingleRunOptions) {
		o.ConfigPath, o.RerunFrom, o.OutputRoot, o.EndpointURL, o.ServerPID, o.ProcessStartTicksFn = "", *res.EvidenceDir, filepath.Join(env1.dir, "rerun-out"), srv2.srv.URL, &newPID, ticksFor(newPID, newTicks)
	}))
	rEv, _ := evidence.LoadTrialEvidence(*rerun.EvidenceDir, evidence.LoadOptions{})
	pObs, pErr := rEv.Observation("parent", "prepare", "")
	assertT(t, rerun.ExitCode == 0 && rerun.Completeness == "complete" && pErr == nil && asString(pObs["run_id"]) == *res.RunID, "rerun: %+v %v", rerun, pErr)
	cCtx, cCancel := context.WithCancel(ctx)
	defer cCancel()
	var once sync.Once
	env1.server.chatCount.Store(0)
	env1.server.onChat = func(w http.ResponseWriter, r *http.Request, _ M) bool {
		if env1.server.chatCount.Load() == 2 {
			writeMidStreamCancel(w, r, func() { once.Do(cCancel) })
			return true
		}
		return false
	}
	rC := ExecuteSingleRun(cCtx, env1.singleOpts())
	reasons, err := evidence.VerifyManifest(*rC.EvidenceDir)
	assertT(t, rC.ExitCode == 130 && rC.Status == "interrupted" && rC.Completeness == "incomplete" && err == nil && len(reasons) == 0, "cancel: %+v err=%v reasons=%v", rC, err, reasons)
}

func TestBatchRunnerParityHandoffResumeAndDBFinalization(t *testing.T) {
	env, ws := setupPrismTestEnv(t, 0), t.TempDir()
	plan1, planBudget := writeTestPlan(t, env, 1, false, false, 200.0), writeTestPlan(t, env, 3, false, false, 200.0)
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	mustNoErr(t, err)
	defer func() { _ = wdb.Close() }()
	nilSampler := func(platforms.TrialSamplerSink, M, M, bool) platforms.LiveSampler { return nil }
	errPF := func(e error) PreflightFunc {
		return func(context.Context, M, PreflightOptions) (PreflightResult, error) { return PreflightResult{}, e }
	}
	for i, mode := range []string{"finished", "blocked", "interrupted", "error_rethrow", "error_internal", "budget_exhausted"} {
		t.Run(mode, func(t *testing.T) {
			batchDir, lockDir := filepath.Join(ws, fmt.Sprintf("b-%d-%s", i, mode)), filepath.Join(ws, fmt.Sprintf("l-%d", i))
			_ = os.MkdirAll(lockDir, 0o700)
			ctx, planDir, preflight, envFn, want := context.Background(), plan1, PreflightFunc(mockPreflightFn), mockEnvSnapshot, mode
			switch mode {
			case "blocked":
				preflight = errPF(preflightErr("service_endpoint_unreachable"))
			case "interrupted":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				preflight = func(context.Context, M, PreflightOptions) (PreflightResult, error) {
					cancel()
					return PreflightResult{}, context.Canceled
				}
			case "error_rethrow":
				want, preflight = "error", errPF(&evidence.UnsupportedFormatError{Artifact: "bundle", SavedVersion: 99, SupportedVersions: []int{3}})
			case "error_internal":
				want, preflight = "error", errPF(errors.New("synthetic"))
			case "budget_exhausted":
				planDir = planBudget
				st, _ := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: planBudget, OutputRoot: batchDir, SourceIdentity: strings.Repeat("d", 64)})
				remainBudget := pick(goruntime.GOOS == "windows", 2.5, 0.75)
				sealBatchRunFixture(t, st, asMapSlice(st.Plan["trials"])[0], fmt.Sprintf("20261220T000000Z-%032x", i+1), 200.0-remainBudget, true)
				var preflightAt atomic.Pointer[time.Time]
				basePF := preflight
				preflight = func(pCtx context.Context, cfg M, pOpts PreflightOptions) (PreflightResult, error) {
					now := time.Now()
					preflightAt.CompareAndSwap(nil, &now)
					return basePF(pCtx, cfg, pOpts)
				}
				var calls atomic.Int32
				envFn = func(context.Context) (M, error) {
					if calls.Add(1) == 1 {
						target := time.Duration((remainBudget + 0.1) * float64(time.Second))
						if t1 := preflightAt.Load(); t1 != nil {
							if rem := target - time.Since(*t1); rem > 0 {
								time.Sleep(rem)
							}
						} else {
							time.Sleep(target)
						}
					}
					return mockEnvSnapshot(context.Background())
				}
			}
			_, _ = runBatch(ctx, env.batchOpts(planDir, batchDir, func(o *BatchRunOptions) {
				o.LockPath, o.StatePath, o.WorkspaceDB, o.SamplerFactory, o.PreflightFn, o.EnvironmentFn, o.SourceIdentity = filepath.Join(lockDir, hostlock.LockFileName), filepath.Join(lockDir, hostlock.StateFileName), wdb, nilSampler, preflight, envFn, strings.Repeat("d", 64)
			}))
			rec, found, gErr := wdb.GetBatch(context.Background(), filepath.Base(batchDir))
			assertT(t, gErr == nil && found && rec.Status == want && strings.TrimSpace(rec.FinishedAt) != "", "mode=%s rec=%+v found=%v err=%v", mode, rec, found, gErr)
		})
	}
	if testing.Short() {
		return
	}
	planDir, batchOut := writeTestPlan(t, env, 2, true, false), filepath.Join(t.TempDir(), "batch-out")
	var sealedEvents atomic.Int32
	em := evidence.NewLiveEventEmitter(func(evType string, _ M) { sealedEvents.Add(pick(evType == "batch_trial_sealed", int32(1), int32(0))) })
	s1 := ExecuteBatchRun(context.Background(), env.batchOpts(planDir, batchOut, func(o *BatchRunOptions) { o.LiveEvents = em }))
	assertT(t, s1.ExitCode == 3 && s1.Status == "awaiting_handoff" && sealedEvents.Load() == 2, "step1: %+v sealed=%d", s1, sealedEvents.Load())
	srvB, pidB, ticksB := newFakePrismServer(t, env.modelPath), env.pid+3000, env.ticks+300
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	var once sync.Once
	srvB.onChat = func(w http.ResponseWriter, r *http.Request, _ M) bool {
		if srvB.chatCount.Load() == 1 {
			writeMidStreamCancel(w, r, func() { once.Do(cancelB) })
			return true
		}
		return false
	}
	step2 := ExecuteBatchRun(ctxB, env.batchOpts(planDir, batchOut, func(o *BatchRunOptions) {
		o.Workload, o.EndpointURL, o.ServerPID, o.HandoffNote, o.LiveEvents, o.ProcessStartTicksFn = "wl-b", srvB.srv.URL, &pidB, "switched", em, ticksFor(pidB, ticksB)
	}))
	runs2, _ := step2.Details["runs"].([]string)
	nr := ExecuteBatchRun(context.Background(), env.batchOpts(planDir, batchOut))
	assertT(t, step2.ExitCode == 130 && step2.Status == "interrupted" && len(runs2) == 3 && nr.ExitCode == 3 && nr.Status == "resume_required", "step2=%+v nr=%+v", step2, nr)
	srvB.onChat = nil
	step3 := ExecuteBatchRun(context.Background(), env.batchOpts("", "", func(o *BatchRunOptions) {
		o.ResumeFrom, o.LiveEvents, o.ProcessStartTicksFn = runs2[2], em, ticksFor(pidB, ticksB)
	}))
	finalRuns, _ := step3.Details["runs"].([]string)
	assertT(t, step3.ExitCode == 0 && step3.Status == "finished" && len(finalRuns) == 4, "step3: %+v", step3)
	for _, rd := range finalRuns {
		verifyRunDir(t, rd, false)
	}
	_, ok, err := analysis.VerifyBatch(context.Background(), batchOut)
	assertT(t, err == nil && ok, "VerifyBatch: ok=%v err=%v", ok, err)
}

func TestColdWireInlineL05CollectBudgetsAndPrismStartupParams(t *testing.T) {
	caseDeltas := [][]int64{
		{0, 500, 1_500_000, 3_000_000, 4_500_000, 6_000_000, 7_500_000, 9_000_000, 10_500_000, 12_000_000, 5_000_000_000},
		{2_000_000, 4_000_000, 6_000_000, 8_000_000, 10_000_000, 12_000_000, 14_000_000, 16_000_000, 18_000_000, 20_000_000, 22_000_000},
	}
	var curClock, caseIdx, liveCnt, liveSeq0 atomic.Int64
	var inFormal atomic.Bool
	curClock.Store(1_000_000_000)
	env, chunkSeen := setupPrismTestEnv(t, 0), make(chan struct{}, 1)
	env.server.onChat = func(w http.ResponseWriter, r *http.Request, body M) bool {
		prompt := firstMsgPrompt(body)
		if prompt != "计算1+1米" && prompt != "计算2+2米" {
			curClock.Add(1_000_000)
			return false
		}
		inFormal.Store(true)
		defer inFormal.Store(false)
		deltas, fl := caseDeltas[int(caseIdx.Add(1)-1)%len(caseDeltas)], http.Flusher(nil)
		fl, _ = w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i <= len(deltas); i++ {
			curClock.Add(pick(i > 0, deltas[max(i-1, 0)], int64(1_000_000)))
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", pick(i == len(deltas)-1, pick(prompt == "计算2+2米", "4", "2"), pick(i == len(deltas), "米", " ")))
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-chunkSeen:
			case <-r.Context().Done():
				return true
			}
		}
		curClock.Add(1_000_000)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"timings\":{\"cache_n\":0,\"prompt_n\":10,\"prompt_ms\":5.0,\"predicted_n\":12,\"predicted_ms\":100.0},\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":12}}\n\ndata: [DONE]\n\n"))
		return true
	}
	em := evidence.NewLiveEventEmitter(func(evType string, payload M) {
		if row := asMap(payload["row"]); evType == "trial_event" && row != nil && row["event_type"] == "content" {
			liveCnt.Add(1)
			liveSeq0.Add(pick(row["seq"] == int64(0), int64(1), int64(0)))
			if inFormal.Load() {
				select {
				case chunkSeen <- struct{}{}:
				default:
				}
			}
		}
	})
	st, _ := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: writeTestPlan(t, env, 1, false, false), OutputRoot: env.outDir})
	trial := asMapSlice(st.Plan["trials"])[0]
	lp, sp := env.lockPaths()
	out, err := runTrial(context.Background(), &trialRun{plan: st.Plan, trialID: asString(trial["trial_id"]), loaded: st.Workloads[asString(trial["workload_id"])], outputRoot: env.outDir, liveEvents: em, preflightFn: mockPreflightFn, samplerFactory: mockMemorySampler, envFn: mockEnvSnapshot, lockPath: lp, statePath: sp, clockNS: curClock.Load})
	assertT(t, err == nil && out.code == 0 && liveCnt.Load() >= 24 && liveSeq0.Load() == liveCnt.Load(), "L05 trial: err=%v code=%d live=%d/%d", err, out.code, liveSeq0.Load(), liveCnt.Load())
	ev, _ := evidence.LoadTrialEvidence(out.path, evidence.LoadOptions{})
	evs, _, _ := ev.Events()
	assertT(t, !slices.ContainsFunc(evs, func(e M) bool {
		return slices.Contains([]any{"native_wire", "lab_wire", "block_arrived", "content", "reasoning"}, e["event_type"])
	}), "cold events leaked")
	td := verifyRunDir(t, out.path, true)
	var all []float64
	for _, d := range slices.Concat(caseDeltas...) {
		all = append(all, float64(d)/1e6)
	}
	slices.Sort(all)
	iv := asMap(reporting.DashboardView(td.Summary, td.Requests, td.Samples)["output_block_intervals"])
	hasBatched := slices.ContainsFunc(td.Summary["metric_observations"].([]M), func(o M) bool {
		return o["metric_id"] == "L05" && o["statistic"] == "pooled_min" && slices.Contains(o["limitations"].([]string), "arrival_timestamps_batched")
	})
	assertT(t, hasBatched && iv["min"] == all[0] && iv["max"] == all[len(all)-1] && iv["p50"] == all[int(math.Ceil(float64(len(all))*0.5))-1] && iv["p95"] == all[int(math.Ceil(float64(len(all))*0.95))-1], "L05 mismatch: %#v", iv)

	instID, hA, hB := strings.Repeat("1", 32), strings.Repeat("a", 64), strings.Repeat("b", 64)
	var idHits, budHits atomic.Int32
	labSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lab/v1/identity":
			idHits.Add(1)
			_ = json.NewEncoder(w).Encode(M{"protocol": evidence.LabProtocolVersion, "server_instance_id": instID, "engine": adapters.KVMemAdapterID, "build_id": "lab-v1.2.3", "model": M{"kind": "gguf", "sha256": hA, "bytes": 1024}, "template_sha256": hB, "capabilities": M{"lifecycle": true, "request_cancel": true, "request_id": true, "token_budget": true, "effective_parameters": true}})
		case "/lab/v1/lifecycle":
			_ = json.NewEncoder(w).Encode(M{"protocol": evidence.LabProtocolVersion, "server_instance_id": instID, "snapshot_seq": 1, "poisoned": false, "active_total": 0, "stages": M{"accepted_waiting": 0, "preparing": 0, "prefilling": 0, "decoding": 0, "output_draining": 0, "releasing": 0}, "requests": []any{}})
		case "/lab/v1/token-budget":
			budHits.Add(1)
			var req M
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(M{"protocol": evidence.LabProtocolVersion, "server_instance_id": instID, "input_tokens": len(firstMsgPrompt(req)) + 5, "context_size": 4096, "template_sha256": hB, "template_prompt_sha256": strings.Repeat("c", 64)})
		}
	}))
	defer labSrv.Close()
	labCfg := baseTrialSections("", "", "", 1, 128, false)
	labCfg["engine"], labCfg["model"] = M{"adapter": adapters.KVMemAdapterID, "release": "lab-v1.2.3", "observation_mode": "auto"}, M{"display_name": "demo-lab", "kind": "gguf", "sha256": hA, "bytes": int64(1024), "template_sha256": hB}
	labAdp, _ := adapters.NewLabAdapter(adapters.KVMemAdapterID, labSrv.URL, adapters.Options{})
	defer labAdp.Close()
	_, _ = labAdp.VerifyProperties(context.Background(), labCfg)
	idHits.Store(0)
	bRes, err := CollectBudgets(context.Background(), labAdp, labCfg, M{"cases": []any{M{"case_id": "c1", "prompt": "alpha"}, M{"case_id": "c2", "prompt": "beta"}, M{"case_id": "c3", "prompt": "alpha"}}}, []string{"c1", "c2", "c3", "c1"}, "run")
	assertT(t, err == nil && budHits.Load() == 3 && idHits.Load() == 2, "CollectBudgets: err=%v bud=%d id=%d", err, budHits.Load(), idHits.Load())
	byC := map[string]M{}
	for _, e := range asMapSlice(bRes["entries"]) {
		byC[asString(e["case_id"])] = asMap(e["budget"])
	}
	byC["c1"]["mut"] = true
	_, leaked := byC["c3"]["mut"]
	assertT(t, !leaked, "dedup budget entries aliased")

	assertT(t, !adapters.ObservesBeforeIdle(adapters.PrismAdapterID), "prism must not be in ObservesBeforeIdle")
	eP := setupPrismTestEnv(t, 0)
	rawP, _ := os.ReadFile(eP.configPath)
	objP, _ := canonicaljson.ParseStrict(rawP)
	asMap(asMap(objP)["engine"])["startup_args"] = append(asMap(asMap(objP)["engine"])["startup_args"].([]any), "-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0")
	writeJSONFile(t, eP.configPath, objP)
	logP := filepath.Join(eP.dir, "engine.log")
	for _, tc := range []struct {
		log  string
		v, m int64
	}{
		{"llm_load_tensors: offloaded 0/32 layers to GPU\nllama_context: n_ctx = 4096\nllama_context: flash_attn = enabled\nllama_kv_cache: type_k = f16, type_v = q8_0", 5, 1},
		{"llm_load_tensors: offloaded 0/32 layers to GPU\nllama_context: n_ctx = 4096\nllama_context: flash_attn = enabled\nllama_kv_cache: size = 512.00 MiB, K (q8_0): 256.00 MiB, V (q8_0): 256.00 MiB", 6, 0},
	} {
		_ = os.WriteFile(logP, []byte(tc.log), 0o600)
		tdP, _ := analysis.ReadTrial(*ExecuteSingleRun(context.Background(), eP.singleOpts(func(o *SingleRunOptions) { o.EngineLogPath = logP })).EvidenceDir, analysis.ReadTrialOptions{})
		obs, _ := tdP.Evidence.Observation("startup_parameters", "pre_idle", "")
		sum := asMap(obs["summary"])
		_, hasFam := asMap(tdP.Config["engine"])["family"]
		gv, _ := strictInt64(sum["verified_count"])
		gu, _ := strictInt64(sum["unverified_count"])
		gm, _ := strictInt64(sum["mismatch_count"])
		assertT(t, !hasFam && gv == tc.v && gu == 0 && gm == tc.m, "prism startup: (%d,%d,%d) fam=%v", gv, gu, gm, hasFam)
	}
	rB := ExecuteBatchRun(context.Background(), eP.batchOpts(writeTestPlan(t, eP, 2, false, false), filepath.Join(eP.dir, "bout"), func(o *BatchRunOptions) { o.EngineLogPath = logP }))
	assertT(t, rB.ExitCode == 0 && len(rB.Details["runs"].([]string)) == 2, "batch log forward: %+v", rB)
}

func TestLocalLlamaWorkspaceDBHostLockAndTeardownInvariants(t *testing.T) {
	ctx := context.Background()
	var prepStarted atomic.Bool
	var preGuards, metricsPolls atomic.Int32
	loc1 := setupLocalLlamaTestEnv(t, localLlamaOpts{onRequest: func() { prepStarted.Store(true) }})
	opts1 := loc1.runOpts()
	opts1.GuardFn = func(context.Context, M, []config.FileIdentity) error {
		preGuards.Add(pick(!prepStarted.Load(), int32(1), int32(0)))
		return nil
	}
	res1 := ExecuteSingleRun(ctx, opts1)
	assertT(t, res1.ExitCode == 0 && preGuards.Load() == 1, "local llama parity: %+v guards=%d", res1, preGuards.Load())
	verifyRunDir(t, *res1.EvidenceDir, true)
	loc2 := setupLocalLlamaTestEnv(t, localLlamaOpts{bundleID: "local-idle-skip", cases: []any{mathCase("m1", "计算1+1米", 2, "2米"), mathCase("m2", "计算2+0米", 2, "2米"), mathCase("m3", "计算0+2米", 2, "2米")}, warmupCount: 2, onMetrics: func() { metricsPolls.Add(1) }})
	ev2, _ := evidence.LoadTrialEvidence(*ExecuteSingleRun(ctx, loc2.runOpts()).EvidenceDir, evidence.LoadOptions{})
	evs2, _, _ := ev2.Events()
	_, err := evidence.VerifyLocalQueueEvents(ev2, loc2.cfgDoc, evs2)
	mustNoErr(t, err)
	var preObs, postObs int
	for _, e := range evs2 {
		if e["event_type"] == "native_observed" {
			preObs += pick(e["request_id"] == nil, 1, 0)
			postObs += pick(e["request_id"] != nil, 1, 0)
		}
	}
	assertT(t, preObs == 3 && postObs == 5, "native_observed pre=%d post=%d metrics=%d", preObs, postObs, metricsPolls.Load())

	env, ws := setupPrismTestEnv(t, 1), filepath.Join(t.TempDir(), "ws")
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	mustNoErr(t, err)
	defer func() { _ = wdb.Close() }()
	r1 := ExecuteSingleRun(ctx, env.singleOpts(func(o *SingleRunOptions) { o.OutputRoot, o.WorkspaceDB = filepath.Join(ws, "results"), wdb }))
	r2 := ExecuteSingleRun(ctx, env.singleOpts(func(o *SingleRunOptions) {
		o.OutputRoot, o.Diagnostic, o.WorkspaceDB = filepath.Join(ws, "results-2"), true, wdb
	}))
	assertT(t, r1.ExitCode == 0 && r2.ExitCode == 3 && slices.Contains(r2.Limitations, "diagnostic_run_not_formal"), "wdb runs: %+v / %+v", r1, r2)
	n, err := wdb.CountBundles(ctx)
	sr, found, _ := wdb.GetRun(ctx, *r1.RunID)
	sr2, _, _ := wdb.GetRun(ctx, *r2.RunID)
	assertT(t, err == nil && n == 1 && found && sr.Sealed && store.IsValidHexSHA256(sr.RunDigest) && sr.PassedCases == 2 && sr.OutputTPS != nil && sr.PeakMemoryBytes != nil && sr2.Diagnostic, "wdb=%d stored=%+v diag=%+v err=%v", n, sr, sr2, err)
	_ = os.Remove(filepath.Join(*r1.EvidenceDir, "events.jsonl.gz"))
	repDoc, _, err := reporting.BuildStudioReportFromStore(ctx, wdb, []string{*r1.RunID})
	assertT(t, err == nil && len(asMapSlice(repDoc["runs"])) == 1, "BuildStudioReportFromStore: %v", err)

	lp, sp := env.lockPaths()
	lk, _ := hostlock.Acquire(lp, sp)
	loaded, _ := config.LoadConfigWithBundle(env.configPath)
	sPlan, _ := config.CompileSinglePlan(loaded.Config, loaded.Bundle, "")
	outLk, err := runTrial(ctx, &trialRun{plan: sPlan, trialID: asString(asMapSlice(sPlan["trials"])[0]["trial_id"]), loaded: loaded, outputRoot: filepath.Join(env.dir, "runs-lk"), preflightFn: mockPreflightFn, samplerFactory: mockMemorySampler, envFn: mockEnvSnapshot, lockPath: lp, statePath: sp, hostLock: lk, single: true, allowedSeconds: 60})
	_ = lk.Release()
	assertT(t, err == nil && outLk.code == 0 && lk.WriteCount() == 2, "trial-scoped lock: err=%v code=%d writes=%d", err, outLk.code, lk.WriteCount())
	cCtx, cCancel := context.WithCancel(ctx)
	cCancel()
	dl := newTrialDeadline(time.Now(), 10, false, nil)
	dl.Expire()
	ufe := fmt.Errorf("wrap: %w", &evidence.UnsupportedFormatError{Artifact: "bundle", SavedVersion: 99, SupportedVersions: []int{3}})
	trC := &trialRun{safetyReason: "thermal_limit", deadline: dl}
	rethrow, outErr := trC.classifyError(cCtx, ufe)
	assertT(t, rethrow && errors.Is(outErr, ufe) && trC.code == 2 && trC.reason == "unsupported_format", "classifyError: %v %v %d %s", rethrow, outErr, trC.code, trC.reason)
	jT := openMinimalTestJournal(t, filepath.Join(ws, "runs"), "20261220T010000Z-"+strings.Repeat("1", 32), "", nil)
	_ = wdb.BeginRun(ctx, store.RunRecord{RunID: jT.RunID(), RunPath: jT.Dir(), Status: "running"})
	buf := &telemetryBuffer{runID: jT.RunID()}
	(&trialRequests{Store: jT, WorkspaceDB: wdb, TelemetryBuffer: buf}).persistCaseToWorkspaceDB(M{"case_id": "c1", "category": "math"}, M{"execution_state": "completed", "t_send_ns": int64(100), "t_terminal_ns": int64(1000), "completion_tokens": int64(20)}, nil, "req-1", 0, false, []M{{"definition": timing.Definition, "final": true, "speculative": false, "missing_reason": nil, "cache_n": int64(0), "prompt_n": int64(16), "predicted_n": int64(20), "prompt_ms": 10.0, "predicted_ms": 100.0}})
	cs, _ := wdb.ListRunCases(ctx, jT.RunID(), store.Budget{})
	(&trialRun{store: jT, workspaceDB: wdb, reason: "user_cancelled", cfg: M{}, bundle: M{"version": "1.0.0"}, selected: []string{"c1"}}).sealWorkspaceRun(nil)
	got, _, _ := wdb.GetRun(ctx, jT.RunID())
	assertT(t, !buf.writeFailed.Load() && cs[0].DecodeTPS == nil && got.Completeness == "incomplete" && got.Status == "cancelled", "db/seal: %+v %+v", cs[0], got)
	closedDB, _ := store.OpenWorkspaceDBAt(filepath.Join(ws, "closed.db"), store.OpenOptions{AllowDeleteFallback: true})
	_ = closedDB.Close()
	bufClosed := &telemetryBuffer{runID: jT.RunID()}
	(&trialRequests{Store: jT, WorkspaceDB: closedDB, TelemetryBuffer: bufClosed}).persistCaseToWorkspaceDB(M{"case_id": "c1", "category": "qa"}, M{"execution_state": "completed"}, nil, "req-1", 0, false, nil)
	startedAt := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	curNow := startedAt
	d := newTrialDeadline(startedAt, 5, true, func() time.Time { return curNow })
	tCtx, stopD := d.Start(ctx)
	defer stopD()
	curNow = startedAt.Add(3 * time.Second)
	okEarly := d.Check() == nil && !d.Expired()
	curNow = startedAt.Add(6 * time.Second)
	assertT(t, bufClosed.writeFailed.Load() && okEarly && errors.Is(d.Check(), context.Canceled) && d.Expired(), "closedDB/deadline")
	<-tCtx.Done()
}

func TestSealWorkspaceRunNilKeepsRunUnsealedForBackfillRepair(t *testing.T) {
	ctx := context.Background()
	wdb, err := store.OpenWorkspaceDB(t.TempDir(), store.OpenOptions{AllowDeleteFallback: true})
	mustNoErr(t, err)
	defer func() { _ = wdb.Close() }()

	runID := "run-failed-read-repair-1"
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		OutputRoot:         t.TempDir(),
		RunID:              runID,
		RunMeta:            M{"schema_version": int64(3), "experiment_id": "exp1", "trial_id": "t1", "kind": "run", "execution_mode": "single"},
		Plan:               M{"schema_version": int64(3)},
		Selection:          M{"schema_version": int64(3)},
		Config:             M{"schema_version": int64(3), "engine": M{"adapter": "local_openai_v1"}, "model": M{"display_name": "m1"}},
		Bundle:             M{"schema_version": int64(3), "bundle_id": "b1", "version": "1"},
		SkipSyncForTesting: true,
	})
	mustNoErr(t, err)
	defer func() { _ = j.Close() }()

	tr := &trialRun{
		workspaceDB: wdb,
		store:       j,
		cfg:         M{"engine": M{"adapter": "local_openai_v1"}, "model": M{"display_name": "m1"}},
		bundle:      M{"bundle_id": "b1", "version": "1"},
		plan:        M{},
		selected:    []string{"c1"},
		reason:      "evidence_reconstruction_failed",
		startedAt:   time.Now(),
		single:      true,
		telBuf:      &telemetryBuffer{runID: runID},
	}
	tr.beginWorkspaceRun(ctx)
	tr.sealWorkspaceRun(nil)

	got, found, err := wdb.GetRun(ctx, runID)
	assertT(t, err == nil && found, "GetRun after sealWorkspaceRun(nil): found=%v err=%v", found, err)
	assertT(t, !got.Sealed && !got.TelemetryIndexed && got.Status == "partial" && got.Completeness == "incomplete" &&
		got.StopReason == "evidence_reconstruction_failed" && got.ModelName == "m1" && got.EngineName == "local_openai_v1",
		"expected unsealed incomplete run preserving begin metadata: %+v", got)

	// Subsequent BackfillTrialToStore must repair and seal the run cleanly.
	completeTD := &analysis.TrialData{
		Root:           j.Dir(),
		ManifestSealed: true,
		Run:            M{"run_id": runID, "trial_id": "t1", "kind": "run"},
		Plan:           M{},
		Selection:      M{"case_ids": []string{"c1"}},
		Config:         tr.cfg,
		Bundle:         tr.bundle,
		Requests: []M{{
			"case_id": "c1", "request_id": "r1", "category": "qa",
			"execution_state": "completed", "quality_state": "pass", "content": "42",
		}},
		Summary: M{
			"completeness": "complete", "stop_reason": "plan_finished",
			"quality": M{"Q01": M{"qa": M{"passed": int64(1), "valid": int64(1)}}},
		},
	}
	repaired, err := analysis.BackfillTrialToStore(ctx, wdb, completeTD, j.Dir(), "")
	assertT(t, err == nil && repaired.Sealed && repaired.TelemetryIndexed && repaired.Status == "complete" &&
		repaired.Completeness == "complete" && repaired.PassedCases == 1 && store.IsValidHexSHA256(repaired.RunDigest),
		"BackfillTrialToStore repair failed: rec=%+v err=%v", repaired, err)
}
