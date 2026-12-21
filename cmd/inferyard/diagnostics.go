package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/progress"
	"inferyard/internal/reporting"
	"inferyard/internal/scoring"
)

const deviceGiB = float64(1 << 30)

var (
	verifyMarkerFile = map[string]string{"comparison": "comparison.json", "engine-comparison": "engine-comparison.json"}
	dcReasons        = map[string]string{
		"no_local_model": "未发现本地 GGUF；可用 --model 指定已有模型", "invalid_or_unreadable_gguf": "模型不存在、不可读或 GGUF 元数据无效",
		"invalid_or_unreadable_ninfer": "模型不存在、不可读或 NInfer 容器头部无效", "split_gguf_incomplete": "分片 GGUF 文件不完整",
		"chat_template_unavailable": "模型缺少聊天模板", "host_memory_unavailable": "可用内存未检测到，无法估算模型容量",
		"insufficient_host_memory": "可用系统内存不足", "insufficient_output_disk": "输出位置可用磁盘不足 5 GiB",
		"output_disk_unavailable": "输出位置磁盘容量未检测到", "nvidia_smi_not_found": "未找到 nvidia-smi，未检测到 NVIDIA 显卡",
		"nvidia_driver_query_failed": "NVIDIA 驱动查询失败", "probe_timeout": "系统查询超时",
		"invalid_input": "参数无效；使用 device-check --help 查看用法", "io_error": "本地文件读写失败；检查路径、权限及输出目录是否已存在",
		"cancelled": "检测已取消", "polystrata_hardware_fit": "显卡、内存与磁盘满足 PolyStrata 运行条件",
		"benchmark_hardware_fit": "按硬件实测表现匹配推荐组合", "disk_space_unavailable": "可用磁盘空间未检测到，无法生成默认推荐",
		"insufficient_disk_space": "可用磁盘空间不足", "no_compatible_polystrata_gpu": "当前显卡/系统不满足 PolyStrata 条件，自动回退至 llama.cpp",
		"insufficient_ram_for_polystrata":  "系统内存不足以运行 PolyStrata 模型，自动回退至 llama.cpp",
		"insufficient_disk_for_polystrata": "可用磁盘空间不足以安装 PolyStrata 模型，自动回退至 llama.cpp",
		"insufficient_vram_for_polystrata": "显存不足以运行 PolyStrata 模型，自动回退至 llama.cpp",
	}
	dcStatusZH      = map[string]string{"inspected": "完成", "recommended": "完成", "blocked": "阻断", "error": "错误", "interrupted": "已取消"}
	dcEngines       = map[string]string{"polystrata": "PolyStrata", "vllm": "vLLM", "omlx": "oMLX", "ninfer": "NInfer", "llama-cpp": "llama.cpp"}
	dcInterfReasons = map[string]string{"ai_runtime": "其他 AI/推理服务", "gpu_memory": "占用显存", "high_memory": "高内存占用", "high_cpu": "高 CPU 占用"}
	dcBackends      = [][2]string{{"cuda", "GPU · CUDA"}, {"rocm", "GPU · HIP"}, {"hip", "GPU · HIP"}, {"vulkan", "GPU · Vulkan"}, {"sycl", "GPU · SYCL"}, {"metal", "GPU · Metal"}, {"gpu", "GPU"}, {"cpu", "CPU"}}
)

func init() {
	registerCmds(map[string]func([]string) int{
		"verify": optCmd("verify", "path#% source-root:ss", func(a *parsedOpts) int { return dispatchVerify(a.s("path"), a.ss("source-root")) }),
		"report": runReport,
		"speed-results": optCmd("speed-results", "batch#%", func(a *parsedOpts) int {
			execRes, err := analysis.ExecuteContextSpeed(context.Background(), a.s("batch"))
			if err != nil {
				return emitFailure("speed-results", exitError, "error", "tool_internal_error", fmt.Sprintf("internal tool error: %v", err), map[string]any{"detail": err.Error()})
			}
			return writeRawCanonical("speed-results", execRes.CommandPayload(), execRes.ExitCode, exitError, false)
		}),
		"progress":     runProgress,
		"_internal":    runInternal,
		"device-check": runDeviceCheck,
		"memory-check": optCmd("memory-check", "protect-pid:is out", handleMemoryCheck),
	})
}

func readMarkerObject(root, name string) (map[string]any, error) {
	p, err := evidence.LocalFile(root, name)
	if err != nil {
		return nil, err
	}
	if val, err := evidence.ReadJSON(p); err != nil {
		return nil, err
	} else if obj, ok := val.(map[string]any); ok {
		return obj, nil
	}
	return nil, evidence.NewEvidenceError("invalid_artifact_marker:" + name)
}

func identifyVerifyArtifact(target string) (map[string]bool, bool, error) {
	info, err := os.Stat(target)
	if err != nil {
		return nil, false, evidence.NewEvidenceError(pick(errors.Is(err, os.ErrNotExist) || strings.Contains(strings.ToLower(err.Error()), "not a directory"), "verify_requires_artifact_directory", "unreadable_verify_artifact"))
	}
	if info.Mode().IsRegular() {
		return map[string]bool{"plan": true}, true, nil
	}
	if !info.IsDir() {
		return nil, false, evidence.NewEvidenceError("verify_requires_artifact_directory")
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return nil, false, evidence.NewEvidenceError("unreadable_verify_artifact")
	}
	names := make(map[string]bool, len(entries))
	for _, ent := range entries {
		names[ent.Name()] = true
	}
	if names["studio.json"] {
		if len(names) != 1 {
			return nil, false, evidence.NewEvidenceError("conflicting_verify_artifacts")
		}
		return map[string]bool{"studio-report": true}, false, nil
	}
	found := map[string]bool{}
	for kind, file := range map[string]string{"comparison": "comparison.json", "engine-comparison": "engine-comparison.json", "run": "inputs.json", "batch": "batch.json"} {
		if names[file] {
			found[kind] = true
		}
	}
	if names["manifest.json"] {
		if m, err := readMarkerObject(target, "manifest.json"); err != nil {
			return nil, false, err
		} else if _, ok := m["evidence_layout_version"]; ok {
			found["run"] = true
		}
	}
	if names["plan.json"] && !found["run"] && !found["batch"] {
		found["plan"] = true
	}
	if len(found) == 0 {
		return nil, false, evidence.NewEvidenceError("unsupported_verify_artifact")
	}
	if len(found) > 1 {
		return nil, false, evidence.NewEvidenceError("conflicting_verify_artifacts:" + strings.Join(slices.Sorted(maps.Keys(found)), ","))
	}
	return found, false, nil
}

func emitVerifyError(err error, hasRoots bool) int {
	var (
		uf  *evidence.UnsupportedFormatError
		auf *analysis.UnsupportedFormatError
		ee  *evidence.EvidenceError
		aee *analysis.EvidenceError
		ce  *evidence.ContractError
	)
	if errors.As(err, &uf) || errors.As(err, &auf) || errors.As(err, &ee) || errors.As(err, &aee) || (errors.As(err, &ce) && hasRoots && ce.Field == "source_root") {
		return emitCmdError("verify", err, rawBlockedCfg)
	}
	return emitCmdError("verify", evidence.NewEvidenceError(pick(isOSError(err), "unreadable_verify_artifact", "invalid_verify_artifact")), rawBlockedCfg)
}

func dispatchVerify(target string, rawRoots []string) int {
	kinds, isFile, err := identifyVerifyArtifact(target)
	if err != nil {
		return emitVerifyError(err, false)
	}
	if len(rawRoots) > 0 && !kinds["comparison"] && !kinds["engine-comparison"] {
		return emitBlocked("verify", "verify.source_root", "only comparison/engine-comparison accept source roots")
	}
	var remaps [][2]string
	for _, entry := range rawRoots {
		oldRaw, newRaw, ok := strings.Cut(entry, "=")
		if !ok || oldRaw == "" || newRaw == "" {
			return emitCmdError("verify", &evidence.ContractError{Field: "source_root", Reason: "expected OLD=NEW"}, rawBlockedCfg)
		}
		ro, e1 := evidence.ResolvePath(oldRaw)
		rn, e2 := evidence.ResolvePath(newRaw)
		if err := cmp.Or(e1, e2); err != nil {
			return emitCmdError("verify", err, rawBlockedCfg)
		}
		for _, prev := range remaps {
			if isSubpath(ro, prev[0]) || isSubpath(prev[0], ro) {
				return emitCmdError("verify", &evidence.ContractError{Field: "source_root", Reason: "overlapping source roots"}, rawBlockedCfg)
			}
		}
		remaps = append(remaps, [2]string{ro, rn})
	}
	hasRoots, ctx := len(remaps) > 0, context.Background()
	switch {
	case kinds["plan"]:
		p := target
		if !isFile {
			p, err = evidence.LocalFile(target, "plan.json")
		}
		if err == nil {
			_, err = evidence.ReadJSON(p)
		}
		if err != nil {
			return emitVerifyError(err, false)
		}
		if frozen, err := config.ReadFrozenPlan(p); err != nil {
			return emitVerifyError(err, false)
		} else {
			return emitOK("verify", "validated", map[string]any{"integrity": "frozen_document", "semantic_validation": true, "plan": stringField(frozen.Plan, "plan_sha256"), "artifact_type": "plan"})
		}
	case kinds["batch"]:
		det, complete, err := analysis.VerifyBatch(ctx, target)
		if err != nil {
			return emitVerifyError(err, false)
		}
		det["artifact_type"] = "batch"
		return emitStatus(pick(complete, exitOK, exitIncomplete), "verify", pick(complete, "verified", "partial"), stringField(det, "execution_completeness"), nil, []string{}, det)
	case kinds["run"]:
		if res, vErr := analysis.VerifyRun(target); vErr != nil {
			return emitVerifyError(vErr, hasRoots)
		} else {
			return emitStatus(res.ExitCode, "verify", res.Status, res.Completeness, nil, res.Limitations, res.Details)
		}
	case kinds["studio-report"]:
		return emitVerifyError(evidence.NewEvidenceError("studio_report_not_verifiable"), hasRoots)
	}
	kind := pick(kinds["comparison"], "comparison", pick(kinds["engine-comparison"], "engine-comparison", ""))
	if kind == "" {
		return emitVerifyError(evidence.NewEvidenceError("unsupported_verify_artifact"), hasRoots)
	}
	file := verifyMarkerFile[kind]
	m, mErr := readMarkerObject(target, file)
	if mErr != nil {
		return emitVerifyError(mErr, hasRoots)
	}
	for _, k := range []string{"schema_version", "format_version", "report_format_version"} {
		if v, ok := m[k]; ok {
			_, i1 := v.(int)
			_, i2 := v.(int32)
			_, i3 := v.(int64)
			n, isN := v.(json.Number)
			_, bigOK := new(big.Int).SetString(string(n), 10)
			if !(i1 || i2 || i3 || (isN && !strings.ContainsAny(string(n), ".eE") && bigOK)) {
				return emitVerifyError(evidence.NewEvidenceError("invalid_artifact_version:"+file), hasRoots)
			}
		}
	}
	det, vErr := pick(kind == "comparison", reporting.VerifyComparison, reporting.VerifyEngineComparisonV2)(ctx, target, remaps)
	if vErr != nil {
		return emitVerifyError(vErr, hasRoots)
	}
	if det == nil {
		det = map[string]any{}
	}
	det["artifact_type"] = kind
	return emitOK("verify", "verified", det)
}

func runReport(args []string) int {
	if hasHelpFlag(args) {
		_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard report --runs <path...> --out <dir>")
		return exitOK
	}
	var runs []string
	var outDir string
	for i := 0; i < len(args); i++ {
		opt, val, eq := strings.Cut(args[i], "=")
		switch opt {
		case "--runs":
			if eq {
				if val == "" {
					return emitArgumentError("report", "--runs requires a non-empty path")
				}
				runs = append(runs, val)
			} else {
				start := len(runs)
				for i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
					i++
					runs = append(runs, args[i])
				}
				if len(runs) == start {
					return emitArgumentError("report", "--runs requires at least one path")
				}
			}
		case "--out":
			if !eq {
				if i+1 >= len(args) {
					return emitArgumentError("report", "--out requires a directory path")
				}
				i++
				val = args[i]
			}
			outDir = val
		default:
			return emitArgumentError("report", "unexpected argument: "+args[i])
		}
	}
	outPath := canonicalPath(outDir)
	if c := checkArgs("report", argCheck{len(runs) == 0, "--runs is required"}, argCheck{outPath == "", "--out is required"}); c >= 0 {
		return c
	}
	for i, r := range runs {
		runs[i] = canonicalPath(r)
	}
	res, err := reporting.WriteStudioReport(runs, outPath)
	if err != nil {
		return emitCmdError("report", err, rawBlockedCfg)
	}
	return emitStatus(exitOK, "report", "generated", "complete", &outPath, res.Limitations, res.Details)
}

func writeRawCanonical(cmd string, doc any, okCode, errCode int, emitFailOnMarshal bool) int {
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		if emitFailOnMarshal {
			_ = emitFailure(cmd, errCode, "error", "tool_internal_error", "internal tool error: "+err.Error(), map[string]any{"detail": err.Error()})
		} else {
			_, _ = fmt.Fprintf(os.Stderr, "encode result: %v\n", err)
		}
		return errCode
	}
	if _, err := os.Stdout.Write(raw); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "write result: %v\n", err)
		return errCode
	}
	return okCode
}

func runProgress(args []string) int {
	norm := func(c int) int { return pick(c == exitOK || c == exitInterrupted, c, exitBlocked) }
	a, code := parseOpts("progress", args, "workspace#% results# reports#")
	if code >= 0 {
		return norm(code)
	}
	doc, err := progress.InspectWorkspace(context.Background(), progress.InspectOptions{Workspace: a.s("workspace"), Results: a.s("results"), Reports: a.s("reports")})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return norm(emitCancelled("progress"))
		}
		return norm(emitFailure("progress", exitBlocked, "blocked", "workspace_artifact_unreadable", "progress blocked: workspace_artifact_unreadable", nil))
	}
	return writeRawCanonical("progress", doc, exitOK, exitBlocked, true)
}

// --- Hidden _internal workers ---

func runInternal(args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(os.Stderr, "_internal: expected subcommand (score-jsonl, sample-memory)")
		return exitBlocked
	}
	parseInt := func(fs *flag.FlagSet, name string, a []string) bool {
		fs.SetOutput(io.Discard)
		if err := fs.Parse(a); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
			return false
		}
		if fs.NArg() > 0 {
			_, _ = fmt.Fprintf(os.Stderr, "%s: unexpected arguments: %s\n", name, strings.Join(fs.Args(), " "))
			return false
		}
		return true
	}
	switch args[0] {
	case "sample-memory":
		fs := flag.NewFlagSet("_internal sample-memory", flag.ContinueOnError)
		maxProcs := fs.Int("max-processes", 4096, "")
		if !parseInt(fs, "_internal sample-memory", args[1:]) {
			return exitBlocked
		}
		if *maxProcs <= 0 {
			_, _ = fmt.Fprintln(os.Stderr, "_internal sample-memory: --max-processes must be positive")
			return exitBlocked
		}
		return platforms.RunSampleMemoryWorker(os.Stdout, *maxProcs)
	case "score-jsonl":
		const name = "_internal score-jsonl"
		fail := func(code int, f string, a ...any) int {
			_, _ = fmt.Fprintf(os.Stderr, name+": "+f+"\n", a...)
			return code
		}
		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		bundleSpec := fs.String("bundle", "", "")
		if !parseInt(fs, name, args[1:]) {
			return exitBlocked
		}
		spec := strings.TrimSpace(*bundleSpec)
		if spec == "" {
			return fail(exitBlocked, "--bundle is required")
		}
		loadBundle := func(s string) ([]byte, error) {
			if strings.HasSuffix(s, ".json") {
				if info, err := os.Stat(s); err == nil && !info.IsDir() {
					return os.ReadFile(s)
				}
			}
			if entry := bundles.CatalogEntry(s); entry != nil && stringField(entry, "name") != "" {
				return bundles.BundleBytes(stringField(entry, "name"))
			}
			if info, err := os.Stat(s); err == nil && !info.IsDir() {
				return os.ReadFile(s)
			}
			return nil, fmt.Errorf("bundle %q not found", s)
		}
		raw, err := loadBundle(spec)
		if err != nil {
			return fail(exitError, "load bundle %q: %v", spec, err)
		}
		ctx := scoring.NewContext()
		doc, err := ctx.PrepareBundleBytes(raw)
		if err != nil {
			return fail(exitError, "prepare bundle %q: %v", spec, err)
		}
		policy, _ := doc["answer_policy"].(map[string]any)
		for reader, lineNo := bufio.NewReader(os.Stdin), 1; ; lineNo++ {
			line, readErr := reader.ReadString('\n')
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return fail(exitError, "read stdin: %v", readErr)
			}
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				var req struct {
					CaseID       string `json:"case_id"`
					Answer       string `json:"answer"`
					FinishReason string `json:"finish_reason"`
				}
				if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
					return fail(exitBlocked, "line %d: invalid JSON: %v", lineNo, err)
				}
				caseID := strings.TrimSpace(req.CaseID)
				if caseID == "" {
					return fail(exitBlocked, "line %d: missing case_id", lineNo)
				}
				res, err := ctx.Score(caseID, req.Answer, policy, scoring.ScorerVersion, req.FinishReason)
				if err != nil {
					return fail(exitError, "line %d (%s): %v", lineNo, caseID, err)
				}
				if err := writeJSONLine(os.Stdout, map[string]any{
					"case_id": caseID, "quality_state": stringField(res, "quality_state"),
					"rule_results": pick[any](res["rule_results"] != nil, res["rule_results"], []any{}),
				}); err != nil {
					return fail(exitError, "write output: %v", err)
				}
			}
			if errors.Is(readErr, io.EOF) {
				return exitOK
			}
		}
	default:
		_, _ = fmt.Fprintf(os.Stderr, "_internal: unknown subcommand %q\n", args[0])
		return exitBlocked
	}
}

// --- device-check & memory-check ---

func runDeviceCheck(args []string) int {
	outFmt := "human"
	for i, tok := range args {
		if tok == "--" {
			break
		}
		if opt, val, eq := strings.Cut(tok, "="); len(opt) > 2 && strings.HasPrefix(opt, "--") {
			if !eq && strings.HasPrefix("--json", opt) {
				outFmt = "json"
			} else if strings.HasPrefix("--format", opt) {
				if !eq && i+1 < len(args) {
					val = args[i+1]
				}
				if val == "human" || val == "json" {
					outFmt = val
				}
			}
		}
	}
	emitDC := func(code int, status, comp string, ev *string, lim []string, det any) int {
		res := commandResult{Command: "device-check", Status: status, Completeness: comp, EvidenceDir: ev, Limitations: lim, Details: det}
		if outFmt == "json" {
			return emitResult(code, res)
		}
		if _, err := fmt.Fprintln(os.Stdout, formatDeviceHuman(res)); err != nil {
			return exitError
		}
		return code
	}
	argErr := func(r string) int {
		c := cmp.Or(strings.TrimSpace(r), "invalid arguments")
		_, _ = fmt.Fprintf(os.Stderr, "invalid arguments: %s\n", c)
		return emitDC(exitBlocked, "blocked", "incomplete", nil, []string{"invalid_input"}, map[string]any{"reason": c})
	}
	a, code := parseOptsCore("device-check", args, "models-root:ss no-models-roots:b disk-path model out format=human json:b+", 0, "", argErr)
	if code >= 0 {
		return code
	}
	switch {
	case a.has("json") && a.has("format"):
		return argErr("--json and --format are mutually exclusive")
	case a.has("format") && a.s("format") != "human" && a.s("format") != "json":
		return argErr("invalid --format: " + a.s("format"))
	}
	outFmt = pick(a.has("json"), "json", a.s("format"))
	opts := platforms.InspectDeviceOptions{
		NoModelsRoots: a.b("no-models-roots"),
		DiskPath:      pick(a.has("disk-path"), resolveExplicitPath(a.s("disk-path")), ""),
		ModelPath:     pick(a.has("model"), resolveExplicitPath(a.s("model")), ""),
		OutDir:        pick(a.has("out"), resolveExplicitPath(a.s("out")), ""),
	}
	for _, raw := range a.ss("models-root") {
		opts.ModelsRoots = append(opts.ModelsRoots, resolveExplicitPath(raw))
	}
	ctx, stop := signalCtx()
	defer stop()
	exec, err := platforms.InspectDevice(ctx, opts)
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		_, _ = fmt.Fprintln(os.Stderr, "cancelled")
		return emitDC(exitInterrupted, "interrupted", "incomplete", nil, []string{"cancelled"}, nil)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "local input/output error; check file accessibility")
		if exec == nil {
			return emitDC(exitError, "error", "incomplete", nil, []string{"io_error"}, nil)
		}
	}
	return emitDC(exec.ExitCode, exec.Status, exec.Completeness, strPtrIf(exec.EvidenceDir), exec.Limitations, exec.Details)
}

func formatDeviceHuman(res commandResult) string {
	var out []string
	add := func(f string, a ...any) {
		var b strings.Builder
		for _, r := range fmt.Sprintf(f, a...) {
			if unicode.In(r, unicode.Cc, unicode.Cf) {
				q := strconv.QuoteRuneToASCII(r)
				b.WriteString(q[1 : len(q)-1])
			} else {
				b.WriteRune(r)
			}
		}
		out = append(out, b.String())
	}
	add("设备检测：%s", cmp.Or(dcStatusZH[res.Status], res.Status))
	report := dcMap(res.Details)
	hw := dcMap(report["hardware"])
	if hw == nil {
		for _, r := range res.Limitations {
			add("%s", dcReason(r))
		}
		return strings.Join(out, "\n")
	}
	rawSys := cmp.Or(stringField(hw, "platform"), "未知")
	sys := pick(rawSys == "Darwin", "macOS", rawSys)
	cpus := "缺测"
	if n, ok := dcNum(hw["logical_cpus"]); ok && n > 0 {
		cpus = fmt.Sprint(int64(n))
	}
	est, _ := hw["memory_available_is_estimate"].(bool)
	add("系统：%s / %s", sys, cmp.Or(stringField(hw, "architecture"), "未知"))
	add("CPU：%s；逻辑核 %s", cmp.Or(stringField(hw, "cpu_model"), "缺测"), cpus)
	add("内存：总量 %s，可用 %s%s", dcCap(hw["memory_total_bytes"]), dcCap(hw["memory_available_bytes"]), pick(est, "（可用量为估算）", ""))
	if hw["memory_available_bytes"] == nil {
		add("  原因：%s", dcReason(stringField(dcMap(hw["missing"]), "memory_available_bytes")))
	}
	add("磁盘：可用 %s；%s", dcCap(hw["disk_free_bytes"]), cmp.Or(stringField(hw, "disk_path"), "当前目录"))
	gpu := dcMap(hw["gpu"])
	devs, _ := gpu["devices"].([]map[string]any)
	for _, d := range devs {
		mem := pick(d["memory_kind"] == "shared_host",
			pick(hw["platform"] == "Darwin" && hw["architecture"] == "arm64", "统一内存", "共享系统内存"),
			fmt.Sprintf("显存 %s，可用 %s", dcCap(d["memory_total_bytes"]), dcCap(d["memory_free_bytes"])))
		metal, _ := d["metal_supported"].(bool)
		add("GPU：%s；%s%s", cmp.Or(stringField(d, "name"), "未知"), mem, pick(metal, "；支持 Metal（运行时尚未验证）", ""))
	}
	if len(devs) == 0 {
		add("GPU：%s", dcReason(stringField(gpu, "reason")))
	}
	models, _ := report["models"].([]map[string]any)
	add("本地模型：发现 %d 个", len(models))
	rec, caps := dcMap(report["recommendation"]), dcMap(report["platform_capabilities"])
	liveSingle, _ := caps["live_single_run"].(bool)
	liveExp, _ := caps["live_experiments"].(bool)
	if sel := dcMap(rec["selected"]); sel == nil {
		add("模型建议：%s", dcReason(stringField(rec, "reason")))
	} else {
		add("容量建议：%s；%s；上下文长度 %v；线程数 %v", cmp.Or(dcBackend(stringField(sel, "mode")), "CPU"), stringField(sel, "model_name"), sel["context_size"], sel["threads"])
		add("模型：%s", stringField(sel, "model_path"))
		if liveSingle {
			add("下一步：创建测评配置并连接模型服务后开始运行（容量建议以实际加载为准）")
		}
	}
	if st := dcMap(report["starter_recommendation"]); st != nil {
		status, reason := stringField(st, "status"), stringField(st, "reason")
		if status == "blocked" {
			add("默认推荐：阻断 — %s", dcReason(reason))
		} else if status == "recommended" {
			eng, back := stringField(st, "engine"), stringField(st, "backend")
			name := pick(eng == "vllm" && back == "metal", "vllm-metal", cmp.Or(dcEngines[eng], eng, "未知引擎"))
			var bench []string
			if b := dcMap(st["benchmark"]); b != nil {
				if p, ok := dcNum(b["passed"]); ok {
					if tot, ok := dcNum(b["total"]); ok && tot > 0 {
						r, rOK := dcNum(b["pass_rate"])
						bench = append(bench, fmt.Sprintf("zh-core 得分 %.0f/%.0f%s", p, tot, pick(rOK, fmt.Sprintf("（%.1f%%）", r*100), "")))
					}
				}
				if spd, ok := dcNum(b["speed_tps"]); ok && spd > 0 {
					bench = append(bench, fmt.Sprintf("%s %.1f tok/s", pick(b["speed_metric"] == "decode_tps", "解码速度", "输出吞吐"), spd))
				}
			}
			ra := stringSliceFromAny(st["recommended_args"])
			add("默认推荐：%s（%s）· %s；预计下载 %s%s%s；%s",
				name, cmp.Or(dcBackend(back), "未知后端"), cmp.Or(stringField(st, "model_title"), "未知模型"), dcCap(st["estimated_download_bytes"]),
				pick(len(bench) > 0, "；"+strings.Join(bench, "，"), ""), pick(len(ra) > 0, "；推荐启动参数 "+strings.Join(ra, " "), ""), dcReason(reason))
		}
	}
	if pi := dcMap(report["process_interference"]); pi != nil {
		procs, ok := pi["processes"].([]map[string]any)
		if !ok {
			raw, _ := pi["processes"].([]any)
			for _, item := range raw {
				if m, ok := item.(map[string]any); ok {
					procs = append(procs, m)
				}
			}
		}
		if len(procs) > 0 {
			total := len(procs)
			if n, ok := dcNum(pi["total_matched"]); ok && int(n) > total {
				total = int(n)
			}
			trunc, _ := pi["truncated"].(bool)
			add("干扰提示：发现 %d 个可能影响测评的本地进程%s，建议测评前先关闭", total, pick(trunc, fmt.Sprintf("（以下显示前 %d 项）", len(procs)), ""))
			memCompact := func(b float64) string {
				return pick(b >= deviceGiB, fmt.Sprintf("%.2f GiB", b/deviceGiB), fmt.Sprintf("%.0f MiB", b/(1<<20)))
			}
			for _, p := range procs {
				var det []string
				hasHighCPU := false
				for _, r := range stringSliceFromAny(p["reasons"]) {
					hasHighCPU = hasHighCPU || r == "high_cpu"
					det = append(det, cmp.Or(dcInterfReasons[r], r))
				}
				if g, ok := dcNum(p["gpu_memory_bytes"]); ok && g > 0 {
					det = append(det, "显存 "+memCompact(g))
				}
				if m, ok := dcNum(p["rss_bytes"]); ok && m > 0 {
					det = append(det, "进程内存 "+memCompact(m))
				}
				if cpu, ok := dcNum(p["cpu_percent"]); ok && (hasHighCPU || cpu >= 5) {
					det = append(det, fmt.Sprintf("CPU %.0f%%", cpu))
				}
				add("  - %s%s", cmp.Or(stringField(p, "name"), "未知进程"), pick(len(det) > 0, "（"+strings.Join(det, "，")+"）", ""))
			}
		}
	}
	if !liveSingle {
		add("平台限制：%s 实时测评未支持；可使用离线报告流程", sys)
	} else if !liveExp {
		add("平台限制：批量实时测试仅支持指定引擎（KVMem、NInfer、llama.cpp（PrismML 分支））；以实际配置检查为准")
	}
	if res.EvidenceDir != nil && *res.EvidenceDir != "" {
		add("保存：%s/device-preflight.json", *res.EvidenceDir)
	}
	add("本次未发送模型请求；检测结果不表示服务已就绪。")
	return strings.Join(out, "\n")
}

func dcReason(code string) string {
	return cmp.Or(dcReasons[strings.TrimPrefix(code, "fallback_llama_cpp_")], code, "缺测")
}
func dcMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func dcCap(v any) string {
	if f, ok := dcNum(v); ok {
		return fmt.Sprintf("%.2f GiB", f/deviceGiB)
	}
	return "缺测"
}
func dcBackend(raw string) string {
	s, sub := strings.TrimSpace(raw), ""
	low := strings.ToLower(s)
	for _, b := range dcBackends {
		if low == b[0] {
			return b[1]
		}
		if sub == "" && strings.Contains(low, b[0]) {
			sub = b[1]
		}
	}
	return cmp.Or(sub, s)
}
func dcNum(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	}
	return 0, false
}

func handleMemoryCheck(a *parsedOpts) int {
	const cmd = "memory-check"
	pids := a.is("protect-pid")
	for _, pid := range pids {
		if pid <= 0 {
			return emitArgumentError(cmd, "protected PID must be positive")
		}
	}
	ctx, stop := signalCtx()
	defer stop()
	exec, err := platforms.RunMemoryCheck(ctx, platforms.MemoryCheckOptions{ProtectPIDs: pids, OutDir: pick(a.has("out"), resolveExplicitPath(a.s("out")), "")})
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		return emitCancelled(cmd)
	case err != nil:
		return emitCmdError(cmd, err, rawBlockedCfg)
	case exec == nil:
		return emitIOError(cmd, errors.New("empty memory-check result"))
	}
	if exec.ExitCode == exitError {
		_, _ = fmt.Fprintln(os.Stderr, "local input/output error; check file accessibility")
	}
	return emitStatus(exec.ExitCode, cmd, exec.Status, exec.Completeness, strPtrIf(exec.EvidenceDir), exec.Limitations, exec.Details)
}
