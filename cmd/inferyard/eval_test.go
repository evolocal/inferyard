package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/matrix"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
)

const evalTestRev = "0123456789abcdef0123456789abcdef01234567"

func evalTestVariant(id, fit string, diskOK bool) provisioning.ModelInspectVariant {
	return provisioning.ModelInspectVariant{ID: id, Label: id, Kind: "gguf", Filename: "model.gguf", Path: "model.gguf",
		PinnedURL: "https://huggingface.co/org/repo/blob/" + evalTestRev + "/model.gguf", Bytes: 1024, Fit: fit, DiskOK: diskOK, Recommended: id == "q4", EngineFamily: "llama-cpp"}
}

func evalTestInspect(variants ...provisioning.ModelInspectVariant) provisioning.ModelInspectResult {
	if len(variants) == 0 {
		variants = []provisioning.ModelInspectVariant{evalTestVariant("q4", "optimal", true)}
	}
	rec := ""
	for _, v := range variants {
		if v.Recommended {
			rec = v.ID
		}
	}
	if rec == "" {
		rec = variants[0].ID
	}
	return provisioning.ModelInspectResult{Definition: provisioning.ModelInspectDefinition, Platform: "huggingface", Repository: "org/repo", Revision: evalTestRev,
		Kind: "gguf", SourceURL: "https://huggingface.co/org/repo", PinnedURL: "https://huggingface.co/org/repo/blob/" + evalTestRev + "/model.gguf",
		DownloadURL: "https://huggingface.co/org/repo/resolve/" + evalTestRev + "/model.gguf", Filename: "model.gguf",
		RecommendedVariant: rec, Variants: variants, Security: modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true},
		Engine: provisioning.ModelInspectEngine{Family: "llama-cpp", Version: "b1"},
		Suites: provisioning.ModelInspectSuites{Default: "zh-core", Selected: []string{"zh-core"}, Available: []string{"zh-core"}}}
}

func evalTestAcquireDet(outDir string) map[string]any {
	return map[string]any{"out": outDir, "model": filepath.Join(outDir, "model.gguf"),
		"engine": map[string]any{"status": "installed", "family": "llama-cpp", "version": "b1", "path": "/fake/llama-server", "installation_path": "/fake/installation.json"}}
}

func runEvalTest(t *testing.T, args []string, inspect provisioning.ModelInspectResult, mutate func(*evalDeps)) (int, M, string, string) {
	t.Helper()
	code, stdout, stderr := captureStdio(t, func() int {
		deps := defaultEvalDeps()
		deps.isTTYFn = func() bool { return false }
		deps.homeDirFn = func() (string, error) { return t.TempDir(), nil }
		deps.hostnameFn = func() (string, error) { return "test-node", nil }
		deps.inspectFn = func(context.Context, provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error) {
			return inspect, nil
		}
		deps.inspectLocalFn = func(context.Context, modelguard.LocalInspectRequest, modelguard.Policy) (modelguard.Report, error) {
			return modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}, nil
		}
		deps.acquireFn = func(_ context.Context, o provisioning.ModelAcquireOptions, _ string, _, _ bool) (map[string]any, error) {
			return evalTestAcquireDet(o.OutDir), nil
		}
		deps.acquireModelFn = func(_ context.Context, o provisioning.ModelAcquireOptions) (map[string]any, error) {
			return map[string]any{"out": o.OutDir, "model": filepath.Join(o.OutDir, "model.gguf")}, nil
		}
		deps.probeServiceFn = func(context.Context, evalProbeRequest) (evalProbeResult, error) {
			return evalProbeResult{URL: "http://127.0.0.1:48857", ServedModel: "model.gguf", LogPath: "/fake/engine.log", ServerPID: 4321}, nil
		}
		deps.matrixRunFn = func(_ context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
			dir := o.OutDir
			return exitOK, matrix.CommandEnvelope{Command: "matrix run", Status: "complete", Completeness: "complete", EvidenceDir: &dir,
				Details: map[string]any{"studio_report": filepath.Join(dir, "report", "studio.json")}}, nil
		}
		if mutate != nil {
			mutate(&deps)
		}
		return runEvalWithDeps(context.Background(), args, deps)
	})
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	want(t, len(lines) == 1 && lines[0] != "", "expected one JSON line on stdout, got %q (stderr=%q)", stdout, stderr)
	return code, decodeJSONEnv(t, stdout), stdout, stderr
}

func evalRealPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	noErr(t, err)
	return filepath.Clean(r)
}

func evalDetails(t *testing.T, doc M) M {
	t.Helper()
	det, ok := doc["details"].(M)
	want(t, ok, "missing details: %+v", doc)
	return det
}

func evalLims(doc M) []string {
	out := []string{}
	for _, item := range stringSliceFromAny(doc["limitations"]) {
		out = append(out, item)
	}
	return out
}

func TestEvalDryRunPlanAndArgs(t *testing.T) {
	code, doc, _, stderr := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--dry-run"}, evalTestInspect(), nil)
	det := evalDetails(t, doc)
	want(t, code == exitOK && doc["status"] == "planned" && len(evalLims(doc)) == 0, "dry-run: code=%d doc=%+v", code, doc)
	for _, k := range []string{"human_summary", "next_command", "source", "security", "variants", "selected_variant", "engine", "suites"} {
		want(t, det[k] != nil, "dry-run missing details.%s: %+v", k, det)
	}
	want(t, len(det["variants"].(S)) == 1 && det["selected_variant"].(M)["id"] == "q4", "dry-run variant: %+v", det)
	want(t, strings.Contains(det["next_command"].(string), "--yes") && strings.Contains(det["human_summary"].(string), "planned"), "dry-run next: %+v", det)
	want(t, strings.Contains(stderr, "[1/5] 解析与安全预检") && strings.Contains(stderr, "[5/5] 完成摘要与报告路径"), "dry-run stderr: %q", stderr)

	code, doc, _, stderr = runEvalTest(t, []string{"--url", "https://huggingface.co/org/repo", "--dry-run", "--progress-json"}, evalTestInspect(), nil)
	want(t, code == exitOK && doc["status"] == "planned", "progress-json dry-run: %d %+v", code, doc)
	stages := []int{}
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		var ev M
		want(t, json.Unmarshal([]byte(line), &ev) == nil, "progress-json line not JSON: %q", line)
		want(t, int(ev["total"].(float64)) == 5 && int(ev["stage"].(float64)) >= 1, "progress-json event: %+v", ev)
		stages = append(stages, int(ev["stage"].(float64)))
	}
	want(t, len(stages) >= 2 && stages[0] == 1 && stages[len(stages)-1] == 5, "progress-json stages: %v", stages)

	for _, argv := range [][]string{
		{"https://huggingface.co/org/repo", "--url", "https://huggingface.co/org/repo"},
		{"--dry-run"},
		{"https://huggingface.co/org/repo", "--dry-run", "--suite", "nope"},
		{"https://huggingface.co/org/repo", "--dry-run", "--engine", "nope"},
	} {
		c, d, _, _ := runEvalTest(t, argv, evalTestInspect(), nil)
		want(t, c == exitBlocked && d["status"] == "blocked", "args %v: code=%d doc=%+v", argv, c, d)
	}
}

func TestEvalSecurityGates(t *testing.T) {
	blocked := func(canOverride bool) provisioning.ModelInspectResult {
		ins := evalTestInspect()
		ins.Security = modelguard.Report{Verdict: modelguard.VerdictBlock, CanOverride: canOverride, Findings: []modelguard.Finding{{Code: "unsafe_python", Severity: modelguard.VerdictBlock, Title: "blocked"}}}
		return ins
	}
	c, d, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--dry-run"}, blocked(false), nil)
	det := evalDetails(t, d)
	want(t, c == exitBlocked && evalLims(d)[0] == modelguard.ErrorCodeBlocked && det["next_command"] == "" && det["security"].(M)["verdict"] == "block", "dry-run non-overridable: %d %+v", c, d)
	want(t, strings.Contains(det["human_summary"].(string), "不可覆盖"), "human summary: %+v", det)

	c, d, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--dry-run"}, blocked(true), nil)
	det = evalDetails(t, d)
	want(t, c == exitOK && d["status"] == "planned" && strings.Contains(det["next_command"].(string), "--allow-unsafe-model") && det["security_override"] == false, "dry-run overridable: %d %+v", c, d)
	c, d, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--yes", "--skip-bench"}, blocked(true), nil)
	det = evalDetails(t, d)
	want(t, c == exitBlocked && evalLims(d)[0] == modelguard.ErrorCodeBlocked && strings.Contains(det["next_command"].(string), "--allow-unsafe-model") && det["security_override"] == false, "actual overridable: %d %+v", c, d)
	c, d, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--yes", "--skip-bench", "--allow-unsafe-model"}, blocked(false), nil)
	want(t, c == exitBlocked && evalLims(d)[0] == modelguard.ErrorCodeBlocked, "actual non-overridable: %d %+v", c, d)

	code, doc, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--yes", "--skip-bench", "--allow-unsafe-model", "--out", filepath.Join(t.TempDir(), "out")}, blocked(true), nil)
	det = evalDetails(t, doc)
	want(t, code == exitOK && doc["status"] == "ready" && det["security_override"] == true && det["local_security"] != nil, "override run: %d %+v", code, doc)
}

func TestEvalMemoryDiskAndConfirmation(t *testing.T) {
	ins := evalTestInspect()
	ins.NeedsVariantSelect = true
	ins.Variants = []provisioning.ModelInspectVariant{evalTestVariant("q4", "wont_fit", true), evalTestVariant("q8", "fits", true)}
	ins.RecommendedVariant = "q4"
	c, d, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "o1"), "--skip-bench"}, ins, nil)
	det := evalDetails(t, d)
	alts, _ := det["alternatives"].(S)
	want(t, c == exitBlocked && evalLims(d)[0] == "insufficient_memory" && len(alts) == 1 && alts[0].(M)["id"] == "q8" && strings.Contains(det["next_command"].(string), "--variant 'q8'"), "wont_fit: %d %+v", c, d)
	c, d, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "o2"), "--skip-bench", "--yes", "--variant", "q4"}, ins, nil)
	want(t, c == exitOK && d["status"] == "ready", "wont_fit yes: %d %+v", c, d)

	diskIns := evalTestInspect()
	diskIns.Variants = []provisioning.ModelInspectVariant{evalTestVariant("q4", "fits", false)}
	c, d, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "o3"), "--skip-bench", "--yes"}, diskIns, nil)
	want(t, c == exitBlocked && evalLims(d)[0] == "insufficient_disk_space", "disk: %d %+v", c, d)

	confIns := evalTestInspect()
	confIns.NeedsVariantSelect = true
	confIns.Variants = []provisioning.ModelInspectVariant{evalTestVariant("q4", "fits", true), evalTestVariant("q8", "fits", true)}
	confIns.RecommendedVariant = "q4"
	c, d, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "o4"), "--skip-bench"}, confIns, nil)
	det = evalDetails(t, d)
	want(t, c == exitBlocked && evalLims(d)[0] == "confirmation_required" && len(det["variants"].(S)) == 2 && strings.Contains(det["next_command"].(string), "--variant 'q4'") && strings.Contains(det["next_command"].(string), "--yes"), "confirmation: %d %+v", c, d)
	c, d, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "o5"), "--skip-bench", "--variant", "q4"}, confIns, nil)
	want(t, c == exitOK && d["status"] == "ready", "explicit variant: %d %+v", c, d)
}

func TestEvalSkipBenchAcquireProbeAndErrors(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	var gotOpts provisioning.ModelAcquireOptions
	var gotEngineOut string
	var gotYes bool
	var gotProbe evalProbeRequest
	code, doc, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out, "--yes", "--skip-bench"}, evalTestInspect(), func(d *evalDeps) {
		d.acquireFn = func(_ context.Context, o provisioning.ModelAcquireOptions, engineOut string, yes, _ bool) (map[string]any, error) {
			gotOpts, gotEngineOut, gotYes = o, engineOut, yes
			return evalTestAcquireDet(o.OutDir), nil
		}
		d.probeServiceFn = func(_ context.Context, req evalProbeRequest) (evalProbeResult, error) {
			gotProbe = req
			return evalProbeResult{URL: "http://127.0.0.1:48857", ServedModel: "model.gguf", LogPath: "/fake/engine.log", ServerPID: 4321}, nil
		}
	})
	det := evalDetails(t, doc)
	realOut := evalRealPath(t, out)
	want(t, code == exitOK && doc["status"] == "ready" && det["model_path"] == filepath.Join(realOut, "model", "model.gguf"), "skip-bench: %d %+v", code, doc)
	want(t, gotOpts.Source == evalTestInspect().Variants[0].PinnedURL && gotOpts.OutDir == filepath.Join(realOut, "model") && gotOpts.Resume && !gotOpts.AllowUnsafeModel && gotEngineOut == filepath.Join(realOut, "engines") && gotYes, "acquire opts: %+v engineOut=%q yes=%v", gotOpts, gotEngineOut, gotYes)
	want(t, gotProbe.ModelPath == filepath.Join(realOut, "model", "model.gguf") && gotProbe.EnginePath == "/fake/llama-server" && gotProbe.ContextSize == 8192 && gotProbe.StateDir == filepath.Join(realOut, "probe"), "probe req: %+v", gotProbe)
	want(t, det["probe"].(M)["url"] == "http://127.0.0.1:48857" && det["engine"].(M)["path"] == "/fake/llama-server", "probe details: %+v", det)

	var agentCtx int
	_, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "agent"), "--suite", "agent-interaction", "--yes", "--skip-bench"}, evalTestInspect(), func(d *evalDeps) {
		d.probeServiceFn = func(_ context.Context, req evalProbeRequest) (evalProbeResult, error) {
			agentCtx = req.ContextSize
			return evalProbeResult{URL: "http://127.0.0.1:1"}, nil
		}
	})
	want(t, agentCtx == 204800 && doc["status"] == "ready", "agent ctx=%d doc=%+v", agentCtx, doc)

	_, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "e1"), "--skip-bench"}, evalTestInspect(), func(d *evalDeps) {
		d.acquireFn = func(context.Context, provisioning.ModelAcquireOptions, string, bool, bool) (map[string]any, error) {
			return nil, provisioning.NewPrepError("engine_install_confirmation_required", exitBlocked, map[string]any{"message": "need confirm", "engine": map[string]any{"family": "llama-cpp", "status": "confirmation_required"}})
		}
	})
	det = evalDetails(t, doc)
	want(t, evalLims(doc)[0] == "engine_install_confirmation_required" && strings.Contains(det["next_command"].(string), "--yes") && det["engine"].(M)["family"] == "llama-cpp", "engine confirm err: %+v", doc)
	_, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "e2"), "--yes", "--skip-bench"}, evalTestInspect(), func(d *evalDeps) {
		d.acquireFn = func(_ context.Context, o provisioning.ModelAcquireOptions, _ string, _, _ bool) (map[string]any, error) {
			return map[string]any{"model": filepath.Join(o.OutDir, "model.gguf"), "engine": map[string]any{"status": "manual_required", "family": "llama-cpp", "reason": "no build"}}, nil
		}
	})
	want(t, evalLims(doc)[0] == "engine_manual_required" && evalDetails(t, doc)["engine"].(M)["status"] == "manual_required", "manual engine: %+v", doc)

	engDir := filepath.Join(t.TempDir(), "eng")
	writeJSONFile(t, filepath.Join(engDir, "installation.json"), M{"family": "llama-cpp", "executable": "/fake/llama-server"})
	acqCalled := false
	code, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", filepath.Join(t.TempDir(), "local"), "--engine", engDir, "--yes", "--skip-bench"}, evalTestInspect(), func(d *evalDeps) {
		d.acquireFn = func(context.Context, provisioning.ModelAcquireOptions, string, bool, bool) (map[string]any, error) {
			t.Fatal("acquire must not run for local engine")
			return nil, nil
		}
		d.acquireModelFn = func(_ context.Context, o provisioning.ModelAcquireOptions) (map[string]any, error) {
			acqCalled = true
			return map[string]any{"model": filepath.Join(o.OutDir, "model.gguf")}, nil
		}
	})
	det = evalDetails(t, doc)
	want(t, code == exitOK && acqCalled && det["engine"].(M)["path"] == engDir && det["engine"].(M)["family"] == "llama-cpp", "local engine: %d %+v", code, doc)
}

func TestEvalReuseModelAndLocalAudit(t *testing.T) {
	tmp := t.TempDir()
	out := filepath.Join(tmp, "out")
	writeJSONFile(t, filepath.Join(out, "model", "source.json"), M{"platform": "huggingface", "repository": "org/repo", "revision": evalTestRev, "path": "model.gguf", "kind": "gguf"})
	writeTestFile(t, filepath.Join(out, "model", "model.gguf"), []byte("w"), 0o644)
	engDir := filepath.Join(tmp, "eng")
	writeJSONFile(t, filepath.Join(engDir, "installation.json"), M{"family": "llama-cpp", "executable": "/fake/llama-server"})
	var auditedPath string
	code, doc, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out, "--engine", engDir, "--yes", "--skip-bench"}, evalTestInspect(), func(d *evalDeps) {
		d.acquireFn = func(context.Context, provisioning.ModelAcquireOptions, string, bool, bool) (map[string]any, error) {
			t.Fatal("acquire must not run when model is reused")
			return nil, nil
		}
		d.acquireModelFn = func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
			t.Fatal("acquireModel must not run when model is reused")
			return nil, nil
		}
		d.inspectLocalFn = func(_ context.Context, req modelguard.LocalInspectRequest, _ modelguard.Policy) (modelguard.Report, error) {
			auditedPath = req.ModelPath
			return modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}, nil
		}
	})
	det := evalDetails(t, doc)
	realOut := evalRealPath(t, out)
	want(t, code == exitOK && doc["status"] == "ready" && det["model_path"] == filepath.Join(realOut, "model", "model.gguf") && auditedPath == filepath.Join(realOut, "model", "model.gguf"), "reuse: %d %+v path=%q", code, doc, auditedPath)

	stale := filepath.Join(tmp, "stale")
	writeJSONFile(t, filepath.Join(stale, "model", "source.json"), M{"repository": "org/repo", "revision": strings.Repeat("f", 40), "path": "model.gguf", "kind": "gguf"})
	writeTestFile(t, filepath.Join(stale, "model", "model.gguf"), []byte("w"), 0o644)
	downloaded := false
	code, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", stale, "--engine", engDir, "--yes", "--skip-bench"}, evalTestInspect(), func(d *evalDeps) {
		d.acquireModelFn = func(_ context.Context, o provisioning.ModelAcquireOptions) (map[string]any, error) {
			downloaded = true
			return map[string]any{"model": filepath.Join(o.OutDir, "model.gguf")}, nil
		}
	})
	want(t, code == exitOK && downloaded, "stale revision must download: %d %+v", code, doc)

	blockedAudit := func(canOverride bool) func(*evalDeps) {
		return func(d *evalDeps) {
			d.acquireFn = func(context.Context, provisioning.ModelAcquireOptions, string, bool, bool) (map[string]any, error) {
				t.Fatal("acquire must not run")
				return nil, nil
			}
			d.acquireModelFn = func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
				t.Fatal("acquireModel must not run")
				return nil, nil
			}
			d.inspectLocalFn = func(context.Context, modelguard.LocalInspectRequest, modelguard.Policy) (modelguard.Report, error) {
				return modelguard.Report{Verdict: modelguard.VerdictBlock, CanOverride: canOverride, Findings: []modelguard.Finding{{Code: "unsafe_template", Severity: modelguard.VerdictBlock}}}, nil
			}
		}
	}
	code, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out, "--engine", engDir, "--yes", "--skip-bench"}, evalTestInspect(), blockedAudit(false))
	det = evalDetails(t, doc)
	want(t, code == exitBlocked && evalLims(doc)[0] == modelguard.ErrorCodeBlocked && det["local_security"].(M)["verdict"] == "block", "blocked reuse: %d %+v", code, doc)
	code, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out, "--engine", engDir, "--yes", "--skip-bench", "--allow-unsafe-model"}, evalTestInspect(), blockedAudit(true))
	want(t, code == exitOK && doc["status"] == "ready" && evalDetails(t, doc)["security_override"] == true, "override reuse: %d %+v", code, doc)
}

func TestEvalMatrixPlansPublishAndCustomSuite(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	reports := filepath.Join(t.TempDir(), "reports")
	noErr(t, os.MkdirAll(reports, 0o755))
	plans := []map[string]any{}
	code, doc, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out, "--reports-root", reports, "--yes"}, evalTestInspect(), func(d *evalDeps) {
		d.matrixRunFn = func(_ context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
			want(t, !isSubpath(o.PlanPath, o.OutDir), "plan path %q must not live inside matrix outDir %q", o.PlanPath, o.OutDir)
			checked, err := matrix.LoadPlan(o.PlanPath)
			noErr(t, err)
			plans = append(plans, checked)
			runID := checked["run_id"].(string)
			dir := o.OutDir
			return exitOK, matrix.CommandEnvelope{Command: "matrix run", Status: "complete", Completeness: "complete", EvidenceDir: &dir,
				Details: map[string]any{"studio_report": filepath.Join(dir, "report", "studio.json"), "published_studio_report": filepath.Join(reports, runID, "studio.json")}}, nil
		}
	})
	det := evalDetails(t, doc)
	want(t, code == exitOK && doc["status"] == "completed" && len(plans) == 1 && plans[0]["suite"] == "zh-core", "matrix single: %d %+v plans=%+v", code, doc, plans)
	g := plans[0]["groups"].([]any)[0].(M)
	realOut := evalRealPath(t, out)
	want(t, fmt.Sprint(g["context_sizes"].([]any)[0]) == "8192" && g["models"].([]any)[0].(M)["path"] == filepath.Join(realOut, "model", "model.gguf"), "plan group: %+v", g)
	eng := g["engines"].([]any)[0].(M)
	want(t, eng["path"] == "/fake/llama-server" && eng["family"] == "llama-cpp" && strings.HasPrefix(plans[0]["run_id"].(string), "eval-"), "plan engine: %+v", eng)
	pub := filepath.Join(reports, plans[0]["run_id"].(string), "studio.json")
	want(t, det["report_paths"].(M)["zh-core"] == pub && det["summary"].(M)["status"] == "completed", "publish: %+v", det)
	_, err := os.Stat(filepath.Join(realOut, "eval-plan-zh-core.json"))
	noErr(t, err)

	out2 := filepath.Join(t.TempDir(), "out2")
	seenDirs := []string{}
	call := 0
	code, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out2, "--yes", "--suite", "zh-core", "--suite", "zh-smoke"}, evalTestInspect(), func(d *evalDeps) {
		d.matrixRunFn = func(_ context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
			seenDirs = append(seenDirs, o.OutDir)
			call++
			if call == 2 {
				return exitIncomplete, matrix.CommandEnvelope{Command: "matrix run", Status: "partial", Completeness: "incomplete", Limitations: []string{"report_export_failed"}}, nil
			}
			dir := o.OutDir
			return exitOK, matrix.CommandEnvelope{Command: "matrix run", Status: "complete", Completeness: "complete", EvidenceDir: &dir,
				Details: map[string]any{"studio_report": filepath.Join(dir, "report", "studio.json")}}, nil
		}
	})
	det = evalDetails(t, doc)
	realOut2 := evalRealPath(t, out2)
	want(t, code == exitIncomplete && doc["status"] == "partial", "matrix partial: %d %+v", code, doc)
	want(t, len(seenDirs) == 2 && seenDirs[0] == filepath.Join(realOut2, "matrix-zh-core") && seenDirs[1] == filepath.Join(realOut2, "matrix-zh-smoke"), "multi dirs: %v", seenDirs)
	summary := det["summary"].(M)
	want(t, int(summary["suites_total"].(float64)) == 2 && int(summary["suites_completed"].(float64)) == 1 && strings.Contains(det["next_command"].(string), "--out"), "multi summary: %+v", summary)

	custom := filepath.Join(repoRoot(t), "benchmarks", "bundles", "zh-smoke.json")
	out3 := filepath.Join(t.TempDir(), "out3")
	wdBefore, _ := os.Getwd()
	code, doc, _, _ = runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out3, "--yes", "--suite", custom}, evalTestInspect(), func(d *evalDeps) {
		d.matrixRunFn = func(_ context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
			wd, _ := os.Getwd()
			want(t, filepath.Base(wd) == "bundles" && o.OutDir == filepath.Join(evalRealPath(t, out3), "matrix"), "custom suite cwd=%q out=%q", wd, o.OutDir)
			plan, err := matrix.LoadPlan(o.PlanPath)
			noErr(t, err)
			want(t, plan["suite"] == "zh-smoke.json", "custom suite plan: %+v", plan)
			dir := o.OutDir
			return exitOK, matrix.CommandEnvelope{Command: "matrix run", Status: "complete", Completeness: "complete", EvidenceDir: &dir}, nil
		}
	})
	wdAfter, _ := os.Getwd()
	want(t, code == exitOK && wdAfter == wdBefore, "custom suite: %d cwd=%q", code, wdAfter)
	bad := filepath.Join(t.TempDir(), "bad.json")
	writeTestFile(t, bad, []byte(`{"schema_version":3}`), 0o644)
	c, dDoc, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--dry-run", "--suite", bad}, evalTestInspect(), nil)
	want(t, c == exitBlocked && dDoc["status"] == "blocked", "bad bundle: %d %+v", c, dDoc)
}

func TestEvalReuseRejectsSameBasenameDifferentVariantPath(t *testing.T) {
	tmp := t.TempDir()
	out := filepath.Join(tmp, "out")
	writeJSONFile(t, filepath.Join(out, "model", "source.json"), M{"platform": "huggingface", "repository": "org/repo", "revision": evalTestRev, "path": "q4/model.gguf", "kind": "gguf"})
	writeTestFile(t, filepath.Join(out, "model", "model.gguf"), []byte("old-q4"), 0o644)
	engDir := filepath.Join(tmp, "eng")
	writeJSONFile(t, filepath.Join(engDir, "installation.json"), M{"family": "llama-cpp", "executable": "/fake/llama-server"})
	ins := evalTestInspect()
	ins.Variants[0].Path, ins.Variants[0].Filename = "q8/model.gguf", "model.gguf"
	ins.Variants[0].PinnedURL = "https://huggingface.co/org/repo/blob/" + evalTestRev + "/q8/model.gguf"
	downloaded := false
	code, _, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out, "--engine", engDir, "--yes", "--skip-bench"}, ins, func(d *evalDeps) {
		d.acquireModelFn = func(_ context.Context, o provisioning.ModelAcquireOptions) (map[string]any, error) {
			downloaded = true
			p := filepath.Join(o.OutDir, "model.gguf")
			writeTestFile(t, p, []byte("new-q8"), 0o644)
			return M{"model": p, "bytes": int64(6), "sha256": strings.Repeat("b", 64)}, nil
		}
	})
	want(t, code == exitOK && downloaded, "must re-download when variant relative path differs: code=%d downloaded=%v", code, downloaded)

	for _, savedKind := range []string{"gguf_sharded", "gguf_bundle"} {
		shOut := filepath.Join(tmp, "reuse-"+savedKind)
		writeJSONFile(t, filepath.Join(shOut, "model", "source.json"), M{"platform": "huggingface", "repository": "org/repo", "revision": evalTestRev, "path": "model-00001-of-00002.gguf", "kind": savedKind})
		writeTestFile(t, filepath.Join(shOut, "model", "model-00001-of-00002.gguf"), []byte("shard1"), 0o644)
		shIns := evalTestInspect()
		shIns.Variants[0].Path, shIns.Variants[0].Filename = "model-00001-of-00002.gguf", "model-00001-of-00002.gguf"
		shCode, _, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", shOut, "--engine", engDir, "--yes", "--skip-bench"}, shIns, func(d *evalDeps) {
			d.acquireModelFn = func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
				t.Fatalf("saved kind %q must reuse without re-downloading", savedKind)
				return nil, nil
			}
		})
		want(t, shCode == exitOK, "saved kind %q reuse failed: code=%d", savedKind, shCode)
	}
}

func TestEvalContextForEmbeddedSuitesHasPromptHeadroom(t *testing.T) {
	names, err := bundles.BundleNames()
	if err != nil || len(names) == 0 {
		t.Fatalf("BundleNames: %v %v", names, err)
	}
	hintInt := func(m map[string]any, key string) int {
		switch v := m[key].(type) {
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return int(n)
			}
		case int64:
			return int(v)
		case int:
			return v
		case float64:
			return int(v)
		}
		return 0
	}
	for _, name := range names {
		ctx := evalContextFor(name, 0)
		hints := bundles.EffectiveExecutionHints(nil, name)
		maxTok := max(512, hintInt(hints, "default_max_tokens"), hintInt(hints, "reasoning_max_tokens"))
		switch name {
		case "zh-os-ops":
			if ctx < 32768 || ctx-maxTok < 16384 {
				t.Errorf("suite %s default context %d leaves insufficient headroom for max_tokens=%d", name, ctx, maxTok)
			}
		case "zh-vision":
			if ctx < 16384 || ctx-maxTok < 4096 {
				t.Errorf("suite %s default context %d leaves insufficient vision prompt headroom for max_tokens=%d", name, ctx, maxTok)
			}
		case "zh-core", "zh-smoke":
			if ctx != 8192 {
				t.Errorf("suite %s default context = %d, want 8192", name, ctx)
			}
		default:
			if ctx < maxTok {
				t.Errorf("suite %s default context %d < max_tokens %d", name, ctx, maxTok)
			}
		}
	}
}
