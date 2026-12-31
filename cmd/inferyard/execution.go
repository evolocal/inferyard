package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/matrix"
	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/internal/reporting"
	rt "inferyard/internal/runtime"
)

const execBindSpec = "workload handoff-note service-binding$ endpoint-url server-pid:i api-key-env recovery-confirm recovery-note"

var prepCfg = cmdErrCfg{label: "preparation failed", successStatus: "prepared"}

func init() {
	registerCmds(map[string]func([]string) int{
		"probe":           optCmd("probe", "config!$ recovery-confirm recovery-note", handleProbe),
		"run":             optCmd("run", "config$ rerun-from$ plan$ diagnostic:b+ allow-unsafe-model:b+ allow-memory-override:b+ output-root$ "+execBindSpec, handleExec),
		"resume":          optCmd("resume", "from-run!$ "+execBindSpec, handleResume),
		"plan":            optCmd("plan", "experiment!$ dry-run:b+ out$", handlePlan),
		"compare":         optCmd("compare", "left# right# out# mode", handleCompare),
		"compare-engines": optCmd("compare-engines", "plan# batch# block:ss out# ledger#", handleCompareEngines),
		"compare-plan":    optCmd("compare-plan", "left-config:ss right-config:ss bundle:ss mode=engine schedule experiment-id washout-min-seconds:f=-1 washout-temp-tolerance:f=-1 washout-freq-drop-pct:f=-1 dry-run:b+ out$", handleComparePlan),
		"matrix":          sub("matrix", "run", map[string]func([]string) int{"run": optCmd("matrix run", "plan!$ out!$ reports-root prune-raw:b+ json:b+", handleMatrixRun)}),
		"mcp": optCmd("mcp", "", func(*parsedOpts) int {
			if err := matrix.NewMCPServer(effectiveVersion()).Serve(os.Stdin, os.Stdout); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "mcp server error: %v\n", err)
				return exitError
			}
			return exitOK
		}),
		"init": prepCmd("init", "out!@ bundle:ss", prepCfg, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
			return provisioning.InitWorkspace(ctx, provisioning.InitWorkspaceOptions{OutDir: a.s("out"), Bundles: a.ss("bundle")})
		}),
		"config": sub("config", "assets | create | bind | describe", map[string]func([]string) int{
			"assets": prepCmd("config assets", "model!@ engine!@ out!@", prepCfg, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
				return provisioning.ExportConfigAssets(ctx, provisioning.ConfigAssetsOptions{ModelPath: a.s("model"), EnginePath: a.s("engine"), OutDir: a.s("out")})
			}),
			"create": optCmd("config create", fmt.Sprintf("context-size:i workspace@ preflight@ bundle:ss results@ engine@ runtime-receipt@ installation@ model@ served-model max-tokens:i timeout-seconds:f prompt-cache reasoning-mode service-pid:i out:ss port:i=%d model-repo model-revision model-source@ allow-unsafe-model:b+", preparation.DefaultServePort), handleConfigCreate),
			"bind":   optCmd("config bind", "candidate!@ pid:i! endpoint! out!@", handleConfigBind),
			"describe": optCmd("config describe", "candidate%", func(a *parsedOpts) int {
				absCand, err := evidence.AbsolutePreserveLinks(a.s("candidate"))
				if err != nil {
					return emitIOError("config describe", err)
				}
				desc, err := config.DescribeCandidate(context.Background(), absCand, config.DescribeOptions{})
				return okOrErr("config describe", "prepared", desc, err, cmdErrCfg{label: "preparation failed", rawIOStderr: true})
			}),
		}),
		"serve":   sub("serve", "prepare", map[string]func([]string) int{"prepare": optCmd("serve prepare", fmt.Sprintf("model!@ engine@ runtime-receipt@ installation@ context-size:i! port:i=%d out!@ allow-unsafe-model:b+ json:b+", preparation.DefaultServePort), handleServePrepare)}),
		"service": sub("service", "discover", map[string]func([]string) int{"discover": optCmd("service discover", "", handleServiceDiscover)}),
		"runtime": sub("runtime", "prepare", map[string]func([]string) int{"prepare": prepCmd("runtime prepare", "profile! archive!@ runtime-archive@ out!@", prepCfg, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
			return provisioning.PrepareRuntime(ctx, provisioning.RuntimePrepareOptions{Profile: a.s("profile"), Archive: a.s("archive"), RuntimeArchive: a.s("runtime-archive"), OutDir: a.s("out")})
		})}),
	})
}

func emitRuntimeResult(cmd string, res rt.RunResult) int {
	if res.Stderr != "" {
		_, _ = fmt.Fprint(os.Stderr, res.Stderr)
	}
	return emitResult(res.ExitCode, commandResult{Command: cmd, Status: res.Status, Completeness: res.Completeness, RunID: res.RunID, EvidenceDir: res.EvidenceDir, Limitations: res.Limitations, Details: pick[any](len(res.Details) > 0, res.Details, nil)})
}

func validateEndpointAndRecovery(cmd string, a *parsedOpts, checkEP bool) int {
	if checkEP {
		if err := config.ValidateEndpoint(a.s("endpoint-url")); err != nil {
			return emitCmdError(cmd, err, cmdErrCfg{})
		}
		if a.i("server-pid") <= 0 {
			return emitBlocked(cmd, "endpoint.server_pid", "must be positive")
		}
	}
	return checkArgs(cmd, argCheck{(a.s("recovery-confirm") != "") != (a.s("recovery-note") != ""), "recovery confirmation and note must be provided together"})
}

func makeBatchOpts(a *parsedOpts, planDir, outRoot, resumeFrom string, diagnostic, memoryOverride bool, em *evidence.LiveEventEmitter) rt.BatchRunOptions {
	return rt.BatchRunOptions{
		PlanDir: planDir, OutputRoot: outRoot, ResumeFrom: resumeFrom, Workload: a.s("workload"), EndpointURL: a.s("endpoint-url"),
		ServerPID: a.ip("server-pid"), APIKeyEnv: a.s("api-key-env"), ServiceBinding: a.s("service-binding"), HandoffNote: a.s("handoff-note"),
		Diagnostic: diagnostic, MemoryOverride: memoryOverride, RecoveryToken: a.s("recovery-confirm"), RecoveryNote: a.s("recovery-note"), LiveEvents: em, Stderr: os.Stderr,
	}
}

func handleProbe(a *parsedOpts) int {
	if c := validateEndpointAndRecovery("probe", a, false); c >= 0 {
		return c
	}
	ctx, stop := termCtx()
	defer stop()
	return emitRuntimeResult("probe", rt.ExecuteProbe(ctx, rt.SingleRunOptions{ConfigPath: a.s("config"), RecoveryToken: a.s("recovery-confirm"), RecoveryNote: a.s("recovery-note"), LiveEvents: evidence.NewLiveEventEmitter(nil)}))
}

func handleExec(a *parsedOpts) int {
	const cmd = "run"
	hasCfg, hasRerun, hasPlan := a.has("config"), a.has("rerun-from"), a.has("plan")
	origins := boolCount(hasCfg, hasRerun, hasPlan)
	hasOut, hasBind, hasEP, hasPID, hasKey := a.has("output-root"), a.has("service-binding"), a.has("endpoint-url"), a.has("server-pid"), a.has("api-key-env")
	if c := checkArgs(cmd,
		argCheck{origins == 0, "one of the arguments --config --rerun-from --plan is required"},
		argCheck{origins > 1, "arguments --config, --rerun-from, and --plan are mutually exclusive"},
		argCheck{hasPlan && !hasOut, "--plan requires --output-root"},
		argCheck{(a.s("workload") != "" || a.s("handoff-note") != "") && !hasPlan, "workload and handoff options require experiment execution"},
		argCheck{hasBind && (!(hasPlan || hasRerun) || !hasEP || !hasPID), "--service-binding requires an explicit rerun or experiment binding"},
		argCheck{(hasEP || hasPID || hasOut || hasKey) && !(hasRerun || hasPlan), "endpoint/PID overrides require rerun or experiment execution"},
		argCheck{hasRerun && !(hasEP && hasPID), "rerun requires --endpoint-url and --server-pid"},
		argCheck{hasPlan && hasEP != hasPID, "service binding requires both endpoint and PID"},
	); c >= 0 {
		return c
	}
	if c := validateEndpointAndRecovery(cmd, a, hasEP); c >= 0 {
		return c
	}
	ctx, stop := termCtx()
	defer stop()
	em := evidence.NewLiveEventEmitter(nil)
	if hasPlan {
		return emitRuntimeResult(cmd, rt.ExecuteBatchRun(ctx, makeBatchOpts(a, a.s("plan"), a.s("output-root"), "", a.b("diagnostic"), a.b("allow-memory-override"), em)))
	}
	secOverridden := false
	if hasCfg {
		var rep modelguard.Report
		var secErr error
		if rep, secOverridden, secErr = enforceRunConfigModelSecurity(ctx, a.s("config"), a.b("allow-unsafe-model")); secErr != nil {
			return emitFailure(cmd, exitBlocked, "blocked", modelguard.ErrorCodeBlocked, secErr.Error(), map[string]any{"security_report": rep.ToMap(), "message": secErr.Error()})
		}
	}
	return emitRuntimeResult(cmd, rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{
		ConfigPath: a.s("config"), RerunFrom: a.s("rerun-from"), OutputRoot: a.s("output-root"), Diagnostic: a.b("diagnostic"),
		EndpointURL: a.s("endpoint-url"), ServerPID: a.ip("server-pid"), APIKeyEnv: a.s("api-key-env"), ServiceBinding: a.s("service-binding"),
		HandoffNote: a.s("handoff-note"), RecoveryToken: a.s("recovery-confirm"), RecoveryNote: a.s("recovery-note"), LiveEvents: em,
		SecurityOverride: secOverridden, MemoryOverride: a.b("allow-memory-override"),
	}))
}

func handleResume(a *parsedOpts) int {
	const cmd = "resume"
	hasBind, hasEP, hasPID := a.has("service-binding"), a.has("endpoint-url"), a.has("server-pid")
	if c := checkArgs(cmd, argCheck{hasBind && (!hasEP || !hasPID), "--service-binding requires an explicit rerun or experiment binding"}, argCheck{hasEP != hasPID, "service binding requires both endpoint and PID"}); c >= 0 {
		return c
	}
	if c := validateEndpointAndRecovery(cmd, a, hasEP); c >= 0 {
		return c
	}
	ctx, stop := termCtx()
	defer stop()
	return emitRuntimeResult(cmd, rt.ExecuteBatchRun(ctx, makeBatchOpts(a, "", "", a.s("from-run"), false, false, evidence.NewLiveEventEmitter(nil))))
}

func checkDryRunOrOut(cmd string, a *parsedOpts) (bool, string, int) {
	if hasDry, hasOut := a.has("dry-run"), a.has("out"); hasDry == hasOut {
		return false, "", emitArgumentError(cmd, pick(hasDry, "arguments --dry-run and --out are mutually exclusive", "one of the arguments --dry-run --out is required"))
	} else {
		return hasDry, pick(hasDry, "", a.s("out")), -1
	}
}

func emitPlanResult(cmd string, dryRun bool, out string, plan map[string]any, err error) int {
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{})
	}
	return emitStatus(exitOK, cmd, pick(dryRun, "previewed", "frozen"), "complete", pick(dryRun, (*string)(nil), &out), stringSliceFromAny(plan["limitations"]), plan)
}

func handlePlan(a *parsedOpts) int {
	const cmd = "plan"
	dryRun, resolvedOut, c := checkDryRunOrOut(cmd, a)
	if c >= 0 {
		return c
	}
	plan, err := config.PlanFromExperiment(a.s("experiment"), resolvedOut)
	return emitPlanResult(cmd, dryRun, resolvedOut, plan, err)
}

func handleCompare(a *parsedOpts) int {
	left, right, out := a.s("left"), a.s("right"), a.s("out")
	if c := checkArgs("compare",
		argCheck{left == "" || right == "" || out == "", "--left, --right, and --out are required"},
		argCheck{a.has("mode") && !slices.Contains([]string{"model", "config", "side-by-side", "engine"}, a.s("mode")), fmt.Sprintf("invalid --mode %q: expected model, config, side-by-side, or engine", a.s("mode"))},
	); c >= 0 {
		return c
	}
	if res, err := reporting.WriteComparison(context.Background(), left, right, out, reporting.BuildComparisonOptions{Mode: a.s("mode")}); err != nil {
		return emitCmdError("compare", err, rawBlockedCfg)
	} else {
		return emitStatus(exitOK, "compare", "compared", "complete", &out, stringSliceFromAny(res["limitations"]), res)
	}
}

func handleCompareEngines(a *parsedOpts) int {
	const cmd = "compare-engines"
	plan, batch, out, ledger, blocks := a.s("plan"), a.s("batch"), a.s("out"), a.s("ledger"), a.ss("block")
	producer := map[string]any{"tool_source_sha256": reporting.ToolSourceSHA256(effectiveVersion())}
	var (
		res map[string]any
		err error
	)
	if config.IsTuningComparisonPlanFile(plan) {
		if c := checkArgs(cmd,
			argCheck{plan == "" || out == "" || (batch == "" && len(blocks) == 0), "tuning comparison requires --plan, --out, and either --batch or --block"},
			argCheck{batch != "" && len(blocks) > 0, "arguments --batch and --block are mutually exclusive"},
		); c >= 0 {
			return c
		}
		blockDirs := make([]string, len(blocks))
		for i, raw := range blocks {
			blockDirs[i] = canonicalPath(raw)
		}
		res, err = reporting.WriteTuningComparison(context.Background(), reporting.TuningComparisonReportOptions{PlanPath: plan, BatchRoot: batch, BlockDirs: blockDirs, OutDir: out, LedgerPath: ledger, Producer: producer})
	} else {
		if c := checkArgs(cmd,
			argCheck{len(blocks) > 0, "--block is only supported for tuning-comparison-plan.v1"},
			argCheck{a.has("ledger"), "--ledger is only supported for tuning-comparison-plan.v1"},
			argCheck{plan == "" || batch == "" || out == "", "--plan, --batch, and --out are required"},
		); c >= 0 {
			return c
		}
		res, err = reporting.WriteEngineComparisonV2WithProducer(context.Background(), plan, batch, out, producer)
	}
	if err != nil {
		return emitCmdError(cmd, err, rawBlockedCfg)
	}
	return emitStatus(exitOK, cmd, "derived", "complete", &out, stringSliceFromAny(res["limitations"]), res)
}

func handleComparePlan(a *parsedOpts) int {
	const cmd = "compare-plan"
	mode := strings.ToLower(strings.TrimSpace(a.s("mode")))
	washMin, washTemp, washFreq := a.fp("washout-min-seconds"), a.fp("washout-temp-tolerance"), a.fp("washout-freq-drop-pct")
	hasWash := washMin != nil || washTemp != nil || washFreq != nil
	if c := checkArgs(cmd,
		argCheck{mode != "engine" && mode != "tuning", fmt.Sprintf("invalid --mode %q: expected engine or tuning", a.s("mode"))},
		argCheck{a.has("schedule") && mode != "tuning", "--schedule is only supported with --mode tuning"},
		argCheck{hasWash && mode != "tuning", "--washout-* options are only supported with --mode tuning"},
		argCheck{washMin != nil && (math.IsNaN(*washMin) || math.IsInf(*washMin, 0) || *washMin < 0), "--washout-min-seconds must be a non-negative finite number"},
		argCheck{washTemp != nil && (math.IsNaN(*washTemp) || math.IsInf(*washTemp, 0) || *washTemp <= 0), "--washout-temp-tolerance must be a positive finite number"},
		argCheck{washFreq != nil && (math.IsNaN(*washFreq) || math.IsInf(*washFreq, 0) || *washFreq <= 0 || *washFreq >= 100), "--washout-freq-drop-pct must be a finite percentage in (0, 100)"},
		argCheck{len(a.ss("left-config")) == 0, "--left-config is required"},
		argCheck{len(a.ss("right-config")) == 0, "--right-config is required"},
	); c >= 0 {
		return c
	}
	dryRun, resolvedOut, c := checkDryRunOrOut(cmd, a)
	if c >= 0 {
		return c
	}
	hasExpID := a.has("experiment-id")
	if hasExpID && strings.TrimSpace(a.s("experiment-id")) == "" {
		return emitArgumentError(cmd, "--experiment-id must be nonempty")
	}
	if mode == "tuning" {
		plan, err := config.FreezeTuningComparisonPlan(config.TuningComparisonPlanOptions{
			LeftConfigs: a.ss("left-config"), RightConfigs: a.ss("right-config"), Bundles: a.ss("bundle"),
			Schedule: a.s("schedule"), ExperimentID: a.s("experiment-id"), HasExperimentID: hasExpID, Destination: resolvedOut,
			WashoutMinSeconds: washMin, WashoutMaxTempDeltaC: washTemp, WashoutMaxFreqDropPct: washFreq,
		})
		return emitPlanResult(cmd, dryRun, resolvedOut, plan, err)
	}
	plan, err := config.FreezeComparisonPlan(config.ComparisonPlanOptions{
		LeftConfigs: a.ss("left-config"), RightConfigs: a.ss("right-config"), Bundles: a.ss("bundle"),
		ExperimentID: a.s("experiment-id"), HasExperimentID: hasExpID, Destination: resolvedOut,
	})
	return emitPlanResult(cmd, dryRun, resolvedOut, plan, err)
}

func handleMatrixRun(a *parsedOpts) int {
	publishRoot := ""
	if a.has("reports-root") {
		if t := strings.TrimSpace(a.s("reports-root")); t != "" {
			var err error
			if publishRoot, err = evidence.ResolvePath(t); err != nil {
				return emitIOFailure("matrix run", "")
			}
		}
	} else {
		res := func(s string) string {
			r, err := filepath.EvalSymlinks(filepath.Clean(s))
			return filepath.Clean(pick(err == nil, r, s))
		}
		if !isSubpath(res(a.s("out")), res(os.TempDir())) {
			publishRoot = defaultStudioReportsRoot()
		}
	}
	ctx, stop := termCtx()
	defer stop()
	code, env, err := matrix.ExecuteMatrixRun(ctx, matrix.ExecuteOptions{
		PlanPath: a.s("plan"), OutDir: a.s("out"), Version: effectiveVersion(),
		Stderr: os.Stderr, PublishReportsRoot: publishRoot, PruneRaw: a.b("prune-raw"),
	})
	if err != nil {
		return emitCmdError("matrix run", err, cmdErrCfg{})
	}
	return emitStatus(code, env.Command, env.Status, env.Completeness, env.EvidenceDir, env.Limitations, pick[any](len(env.Details) > 0, env.Details, nil))
}

func defaultStudioReportsRoot() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		var s struct {
			WorkspaceRoot string `json:"workspace_root"`
			ReportsRoot   string `json:"reports_root"`
		}
		if raw, err := os.ReadFile(filepath.Join(cfgDir, "InferYard Studio", "settings.json")); err == nil && json.Unmarshal(raw, &s) == nil {
			if r := strings.TrimSpace(s.ReportsRoot); r != "" {
				return canonicalPath(r)
			}
			if ws := strings.TrimSpace(s.WorkspaceRoot); ws != "" {
				return filepath.Join(canonicalPath(ws), "reports")
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".inferyard", "workspace", "reports")
	}
	return ""
}

func handleConfigBind(a *parsedOpts) int {
	const cmd = "config bind"
	if err := config.ValidateEndpoint(a.s("endpoint")); err != nil {
		return emitCmdError(cmd, err, prepCfg)
	}
	if a.i("pid") <= 0 {
		return emitArgumentError(cmd, "PID must be positive")
	}
	return runProvisioned(cmd, prepCfg, func(ctx context.Context) (map[string]any, error) {
		return preparation.BindService(ctx, preparation.BindServiceOptions{CandidatePath: a.s("candidate"), PID: a.i("pid"), Endpoint: a.s("endpoint"), OutDir: a.s("out")})
	})
}

func handleConfigCreate(a *parsedOpts) int {
	const cmd = "config create"
	bundles, outs := a.ss("bundle"), a.ss("out")
	if c := checkArgs(cmd, argCheck{len(bundles) == 0, "--bundle is required"}, argCheck{len(outs) == 0, "--out is required"}); c >= 0 {
		return c
	}
	if c := checkEngineSourceFlags(a, cmd); c >= 0 {
		return c
	}
	ctxSz, maxTok, toSec, svcPID, port := a.ip("context-size"), a.ip("max-tokens"), a.fp("timeout-seconds"), a.ip("service-pid"), a.i("port")
	isLocal := a.has("installation") || (!(a.has("preflight") || a.has("workspace")) && a.has("model"))
	if c := checkArgs(cmd,
		argCheck{a.has("prompt-cache") && a.s("prompt-cache") != "disabled", "invalid --prompt-cache: " + a.s("prompt-cache")},
		argCheck{a.has("reasoning-mode") && a.s("reasoning-mode") != "off" && a.s("reasoning-mode") != "on", "invalid --reasoning-mode: " + a.s("reasoning-mode")},
		argCheck{len(bundles) != len(outs), "each --bundle requires a matching --out"},
		argCheck{isLocal && (!a.has("model") || !a.has("results")), "--installation requires --model and --results"},
		argCheck{isLocal && (a.has("preflight") || a.has("model-source")), "local installations do not accept --preflight or --model-source"},
		argCheck{isLocal && ctxSz != nil && (*ctxSz < 1 || *ctxSz > 524288), "--context-size must be in 1..524288"},
		argCheck{isLocal && maxTok != nil && (*maxTok < 1 || *maxTok > 32768), "--max-tokens must be in 1..32768"},
		argCheck{isLocal && toSec != nil && (math.IsNaN(*toSec) || math.IsInf(*toSec, 0) || *toSec <= 0), "--timeout-seconds must be positive and finite"},
		argCheck{isLocal && svcPID != nil && *svcPID <= 0, "--service-pid must be positive"},
		argCheck{!isLocal && len(bundles) != 1, "multiple --bundle targets require --model and --results"},
		argCheck{!isLocal && (a.has("served-model") || ctxSz != nil || maxTok != nil || toSec != nil || svcPID != nil || a.has("model")), "local model options require --installation"},
		argCheck{!isLocal && !a.has("workspace") && (!a.has("preflight") || !a.has("results")), "--preflight and --results are required without --workspace"},
		argCheck{port < 1 || port > 65535, "invalid port"},
		argCheck{(a.has("model-repo") && strings.TrimSpace(a.s("model-repo")) == "") || (a.has("model-revision") && strings.TrimSpace(a.s("model-revision")) == ""), "model declaration must be nonempty"},
	); c >= 0 {
		return c
	}
	absOuts, err := preserveLinkPaths(outs)
	if err != nil {
		return emitIOFailure(cmd, "")
	}
	normBundles := make([]string, len(bundles))
	for i, raw := range bundles {
		if normBundles[i], err = normalizeBundleArg(a.s("workspace"), raw); err != nil {
			return emitIOFailure(cmd, "")
		}
	}
	opts := preparation.CreateCandidateOptions{
		Engine: a.s("engine"), RuntimeReceipt: a.s("runtime-receipt"), Installation: a.s("installation"), Port: &port,
		Workspace: a.s("workspace"), Preflight: a.s("preflight"), Results: a.s("results"), Model: a.s("model"),
		ModelSourceRecord: a.s("model-source"), ContextSize: ctxSz, MaxTokens: maxTok, TimeoutSeconds: toSec, ServicePID: svcPID,
		ServedModel: a.s("served-model"), PromptCache: a.s("prompt-cache"), ReasoningMode: a.s("reasoning-mode"),
		ModelRepo: a.s("model-repo"), ModelRevision: a.s("model-revision"), AllowUnsafeModel: a.b("allow-unsafe-model"), Bundles: normBundles, Outs: absOuts, Bundle: normBundles[0], Out: absOuts[0],
	}
	return runProvisioned(cmd, prepCfg, func(ctx context.Context) (map[string]any, error) { return preparation.CreateCandidate(ctx, opts) })
}

func normalizeBundleArg(absWS, raw string) (string, error) {
	bare := func(in string) (string, bool) {
		if in == "" || filepath.IsAbs(in) {
			return "", false
		}
		for strings.HasPrefix(in, "./") || (runtime.GOOS == "windows" && strings.HasPrefix(in, `.\`)) {
			in = in[2:]
		}
		ok := in != "" && in != "." && in != ".." && !strings.ContainsRune(in, '/') && !(runtime.GOOS == "windows" && strings.ContainsRune(in, '\\')) && filepath.VolumeName(in) == ""
		return pick(ok, in, ""), ok
	}
	if absWS != "" {
		if name, ok := bare(raw); ok {
			cand := evidence.JoinRaw(evidence.JoinRaw(absWS, "bundles"), name+".json")
			if idx := strings.LastIndexByte(name, '.'); !(idx > 0 && strings.Trim(name[:idx], ".") != "") {
				raw = cand
			} else if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() {
				raw = cand
			}
		}
	}
	if name, ok := bare(raw); ok {
		if _, err := os.Stat(raw); err != nil {
			return name, nil
		}
	}
	return evidence.AbsolutePreserveLinks(raw)
}

func checkEngineSourceFlags(a *parsedOpts, cmd string) int {
	n := boolCount(a.has("engine"), a.has("runtime-receipt"), a.has("installation"))
	return checkArgs(cmd, argCheck{n == 0, "one of the arguments --engine --runtime-receipt --installation is required"}, argCheck{n > 1, "arguments --engine, --runtime-receipt, and --installation are mutually exclusive"})
}

func handleServePrepare(a *parsedOpts) int {
	const cmd = "serve prepare"
	if c := checkEngineSourceFlags(a, cmd); c >= 0 {
		return c
	}
	port := a.i("port")
	if c := checkArgs(cmd, argCheck{a.i("context-size") <= 0, "--context-size must be positive"}, argCheck{port < 1 || port > 65535, "invalid port"}); c >= 0 {
		return c
	}
	return runProvisioned(cmd, prepCfg, func(ctx context.Context) (map[string]any, error) {
		return preparation.PrepareServePlan(ctx, preparation.ServePrepareOptions{ModelPath: a.s("model"), ContextSize: a.i("context-size"), Port: &port, OutDir: a.s("out"), InstallationPath: a.s("installation"), EnginePath: a.s("engine"), RuntimeReceiptPath: a.s("runtime-receipt"), AllowUnsafeModel: a.b("allow-unsafe-model")})
	})
}

func handleServiceDiscover(*parsedOpts) int {
	ctx, stop := signalCtx()
	defer stop()
	exec, err := platforms.DiscoverServices(ctx)
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || (exec != nil && exec.ExitCode == exitInterrupted) {
		return emitCancelled("service discover")
	}
	if err != nil || exec == nil {
		return emitFailure("service discover", exitError, "error", "service_discovery_error", "", map[string]any{"services": []any{}, "model_requests_sent": 0})
	}
	return emitStatus(exec.ExitCode, "service discover", exec.Status, exec.Completeness, nil, exec.Limitations, exec.Details)
}
