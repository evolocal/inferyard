package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"unicode"

	"inferyard/internal/platforms"
)

const (
	deviceGiB = float64(1 << 30)
	dcFB      = "，自动回退至 llama.cpp"
)

var (
	dcReasons = map[string]string{
		"no_local_model":                   "未发现本地 GGUF；可用 --model 指定已有模型",
		"invalid_or_unreadable_gguf":       "模型不存在、不可读或 GGUF 元数据无效",
		"invalid_or_unreadable_ninfer":     "模型不存在、不可读或 NInfer 容器头部无效",
		"split_gguf_incomplete":            "分片 GGUF 文件不完整",
		"chat_template_unavailable":        "模型缺少聊天模板",
		"host_memory_unavailable":          "可用内存未检测到，无法估算模型容量",
		"insufficient_host_memory":         "可用系统内存不足",
		"insufficient_output_disk":         "输出位置可用磁盘不足 5 GiB",
		"output_disk_unavailable":          "输出位置磁盘容量未检测到",
		"nvidia_smi_not_found":             "未找到 nvidia-smi，未检测到 NVIDIA 显卡",
		"nvidia_driver_query_failed":       "NVIDIA 驱动查询失败",
		"probe_timeout":                    "系统查询超时",
		"invalid_input":                    "参数无效；使用 device-check --help 查看用法",
		"io_error":                         "本地文件读写失败；检查路径、权限及输出目录是否已存在",
		"cancelled":                        "检测已取消",
		"polystrata_hardware_fit":          "显卡、内存与磁盘满足 PolyStrata 运行条件",
		"benchmark_hardware_fit":           "按硬件实测表现匹配推荐组合",
		"disk_space_unavailable":           "可用磁盘空间未检测到，无法生成默认推荐",
		"insufficient_disk_space":          "可用磁盘空间不足",
		"no_compatible_polystrata_gpu":     "当前显卡/系统不满足 PolyStrata 条件" + dcFB,
		"insufficient_ram_for_polystrata":  "系统内存不足以运行 PolyStrata 模型" + dcFB,
		"insufficient_disk_for_polystrata": "可用磁盘空间不足以安装 PolyStrata 模型" + dcFB,
		"insufficient_vram_for_polystrata": "显存不足以运行 PolyStrata 模型" + dcFB,
	}
	dcStatusZH = map[string]string{"inspected": "完成", "recommended": "完成", "blocked": "阻断", "error": "错误", "interrupted": "已取消"}
	dcEngines  = map[string]string{"polystrata": "PolyStrata", "vllm": "vLLM", "omlx": "oMLX", "ninfer": "NInfer", "llama-cpp": "llama.cpp"}
	dcInterfReasons = map[string]string{
		"ai_runtime":  "其他 AI/推理服务",
		"gpu_memory":  "占用显存",
		"high_memory": "高内存占用",
		"high_cpu":    "高 CPU 占用",
	}
	dcBackends = [][2]string{
		{"cuda", "GPU · CUDA"}, {"rocm", "GPU · HIP"}, {"hip", "GPU · HIP"},
		{"vulkan", "GPU · Vulkan"}, {"sycl", "GPU · SYCL"}, {"metal", "GPU · Metal"},
		{"gpu", "GPU"}, {"cpu", "CPU"},
	}
)

func deviceFormatHint(args []string) string {
	out := "human"
	for i, tok := range args {
		if tok == "--" {
			break
		}
		opt, val, eq := strings.Cut(tok, "=")
		if len(opt) > 2 && strings.HasPrefix(opt, "--") {
			if !eq && strings.HasPrefix("--json", opt) {
				out = "json"
			} else if strings.HasPrefix("--format", opt) {
				if !eq && i+1 < len(args) {
					val = args[i+1]
				}
				if val == "human" || val == "json" {
					out = val
				}
			}
		}
	}
	return out
}

func runDeviceCheck(args []string) int {
	outFmt := deviceFormatHint(args)
	argErr := func(r string) int {
		c := dcStr(strings.TrimSpace(r), "invalid arguments")
		_, _ = fmt.Fprintf(os.Stderr, "invalid arguments: %s\n", c)
		return emitDC(outFmt, exitBlocked, "blocked", "incomplete", nil, []string{"invalid_input"}, map[string]any{"reason": c})
	}
	fs := flag.NewFlagSet("device-check", flag.ContinueOnError)
	var roots stringSliceFlag
	var opts platforms.InspectDeviceOptions
	fs.Var(&roots, "models-root", "models root")
	fs.BoolVar(&opts.NoModelsRoots, "no-models-roots", false, "skip default roots")
	fs.StringVar(&opts.DiskPath, "disk-path", "", "disk path")
	fs.StringVar(&opts.ModelPath, "model", "", "local GGUF")
	fs.StringVar(&opts.OutDir, "out", "", "output dir")
	fmtFlag := fs.String("format", "human", "human|json")
	jsonFlag := fs.Bool("json", false, "JSON output")

	fs.SetOutput(io.Discard)
	pArgs := args
	if hasHelpFlag(args) {
		pArgs = []string{"-h"}
	}
	if err := fs.Parse(pArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			_, _ = fmt.Fprintln(os.Stdout, "usage: inferyard device-check [options]")
			fs.PrintDefaults()
			return exitOK
		}
		return argErr(err.Error())
	}
	if fs.NArg() > 0 {
		return argErr("unexpected positional arguments")
	}
	jSet, fSet := flagWasSet(fs, "json"), flagWasSet(fs, "format")
	if jSet && fSet {
		return argErr("--json and --format are mutually exclusive")
	}
	if jSet && !*jsonFlag {
		return argErr("--json does not accept false")
	}
	if fSet && *fmtFlag != "human" && *fmtFlag != "json" {
		return argErr("invalid --format: " + *fmtFlag)
	}
	outFmt = *fmtFlag
	if jSet {
		outFmt = "json"
	}

	for _, raw := range roots {
		opts.ModelsRoots = append(opts.ModelsRoots, resolveExplicitPath(raw))
	}
	if flagWasSet(fs, "disk-path") {
		opts.DiskPath = resolveExplicitPath(opts.DiskPath)
	}
	if flagWasSet(fs, "model") {
		opts.ModelPath = resolveExplicitPath(opts.ModelPath)
	}
	if flagWasSet(fs, "out") {
		opts.OutDir = resolveExplicitPath(opts.OutDir)
	}
	return execDeviceCheck(outFmt, opts)
}

func execDeviceCheck(outFmt string, opts platforms.InspectDeviceOptions) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	exec, err := platforms.InspectDevice(ctx, opts)
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		_, _ = fmt.Fprintln(os.Stderr, "cancelled")
		return emitDC(outFmt, exitInterrupted, "interrupted", "incomplete", nil, []string{"cancelled"}, nil)
	}
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "local input/output error; check file accessibility")
		if exec == nil {
			return emitDC(outFmt, exitError, "error", "incomplete", nil, []string{"io_error"}, nil)
		}
	}
	ev := &exec.EvidenceDir
	if exec.EvidenceDir == "" {
		ev = nil
	}
	return emitDC(outFmt, exec.ExitCode, exec.Status, exec.Completeness, ev, exec.Limitations, exec.Details)
}

func emitDC(outFmt string, code int, status, comp string, ev *string, lim []string, det any) int {
	res := commandResult{Command: "device-check", Status: status, Completeness: comp, EvidenceDir: ev, Limitations: lim, Details: det}
	if outFmt == "json" {
		return emitResult(code, res)
	}
	if _, err := fmt.Fprintln(os.Stdout, formatDeviceHuman(res)); err != nil {
		return exitError
	}
	return code
}

type dcLines []string

func (l *dcLines) add(f string, a ...any) {
	var b strings.Builder
	for _, r := range fmt.Sprintf(f, a...) {
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			q := strconv.QuoteRuneToASCII(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
	}
	*l = append(*l, b.String())
}

func formatDeviceHuman(res commandResult) string {
	var out dcLines
	out.add("设备检测：%s", dcStr(dcStatusZH[res.Status], res.Status))
	report := dcMap(res.Details)
	hw := dcMap(report["hardware"])
	if hw == nil {
		for _, r := range res.Limitations {
			out.add("%s", dcReason(r))
		}
		return strings.Join(out, "\n")
	}
	sys := dcS(hw, "platform", "未知")
	if sys == "Darwin" {
		sys = "macOS"
	}
	appendHWLines(&out, hw, sys)
	appendRecLines(&out, report)
	if line := starterLine(dcMap(report["starter_recommendation"])); line != "" {
		out.add("%s", line)
	}
	appendInterferenceLines(&out, dcMap(report["process_interference"]))
	caps := dcMap(report["platform_capabilities"])
	if !dcBool(caps["live_single_run"]) {
		out.add("平台限制：%s 实时测评未支持；可使用离线报告流程", sys)
	} else if !dcBool(caps["live_experiments"]) {
		out.add("平台限制：批量实时测试仅支持指定引擎（KVMem、NInfer、llama.cpp（PrismML 分支））；以实际配置检查为准")
	}
	if res.EvidenceDir != nil && *res.EvidenceDir != "" {
		out.add("保存：%s/device-preflight.json", *res.EvidenceDir)
	}
	out.add("本次未发送模型请求；检测结果不表示服务已就绪。")
	return strings.Join(out, "\n")
}

func appendHWLines(out *dcLines, hw map[string]any, sys string) {
	cpus := "缺测"
	if n, ok := dcNum(hw["logical_cpus"]); ok && n > 0 {
		cpus = fmt.Sprint(int64(n))
	}
	est := ""
	if dcBool(hw["memory_available_is_estimate"]) {
		est = "（可用量为估算）"
	}
	out.add("系统：%s / %s", sys, dcS(hw, "architecture", "未知"))
	out.add("CPU：%s；逻辑核 %s", dcS(hw, "cpu_model", "缺测"), cpus)
	out.add("内存：总量 %s，可用 %s%s", dcCap(hw["memory_total_bytes"]), dcCap(hw["memory_available_bytes"]), est)
	if hw["memory_available_bytes"] == nil {
		out.add("  原因：%s", dcReason(dcS(dcMap(hw["missing"]), "memory_available_bytes", "")))
	}
	out.add("磁盘：可用 %s；%s", dcCap(hw["disk_free_bytes"]), dcS(hw, "disk_path", "当前目录"))
	gpu := dcMap(hw["gpu"])
	devs, _ := gpu["devices"].([]map[string]any)
	for _, d := range devs {
		mem := fmt.Sprintf("显存 %s，可用 %s", dcCap(d["memory_total_bytes"]), dcCap(d["memory_free_bytes"]))
		if d["memory_kind"] == "shared_host" {
			mem = "共享系统内存"
			if hw["platform"] == "Darwin" && hw["architecture"] == "arm64" {
				mem = "统一内存"
			}
		}
		if dcBool(d["metal_supported"]) {
			mem += "；支持 Metal（运行时尚未验证）"
		}
		out.add("GPU：%s；%s", dcS(d, "name", "未知"), mem)
	}
	if len(devs) == 0 {
		out.add("GPU：%s", dcReason(dcS(gpu, "reason", "")))
	}
}

func appendRecLines(out *dcLines, report map[string]any) {
	models, _ := report["models"].([]map[string]any)
	out.add("本地模型：发现 %d 个", len(models))
	rec := dcMap(report["recommendation"])
	sel := dcMap(rec["selected"])
	if sel == nil {
		out.add("模型建议：%s", dcReason(dcS(rec, "reason", "")))
		return
	}
	out.add("容量建议：%s；%s；上下文长度 %v；线程数 %v", dcStr(dcBackend(dcS(sel, "mode", "")), "CPU"), dcS(sel, "model_name", ""), sel["context_size"], sel["threads"])
	out.add("模型：%s", dcS(sel, "model_path", ""))
	if dcBool(dcMap(report["platform_capabilities"])["live_single_run"]) {
		out.add("下一步：创建测评配置并连接模型服务后开始运行（容量建议以实际加载为准）")
	}
}

func starterLine(st map[string]any) string {
	status, reason := dcS(st, "status", ""), dcS(st, "reason", "")
	if status == "blocked" {
		return "默认推荐：阻断 — " + dcReason(reason)
	}
	if status != "recommended" {
		return ""
	}
	eng, back := dcS(st, "engine", ""), dcS(st, "backend", "")
	name := dcStr(dcEngines[eng], dcStr(eng, "未知引擎"))
	if eng == "vllm" && back == "metal" {
		name = "vllm-metal"
	}
	args := ""
	if ra := stringSliceFromAny(st["recommended_args"]); len(ra) > 0 {
		args = "；推荐启动参数 " + strings.Join(ra, " ")
	}
	return fmt.Sprintf("默认推荐：%s（%s）· %s；预计下载 %s%s%s；%s",
		name, dcStr(dcBackend(back), "未知后端"), dcS(st, "model_title", "未知模型"),
		dcCap(st["estimated_download_bytes"]), starterBench(dcMap(st["benchmark"])), args, dcReason(reason))
}

func starterBench(b map[string]any) string {
	var parts []string
	if p, ok := dcNum(b["passed"]); ok {
		if tot, ok := dcNum(b["total"]); ok && tot > 0 {
			pct := ""
			if r, ok := dcNum(b["pass_rate"]); ok {
				pct = fmt.Sprintf("（%.1f%%）", r*100)
			}
			parts = append(parts, fmt.Sprintf("zh-core 得分 %.0f/%.0f%s", p, tot, pct))
		}
	}
	if spd, ok := dcNum(b["speed_tps"]); ok && spd > 0 {
		lbl := "输出吞吐"
		if b["speed_metric"] == "decode_tps" {
			lbl = "解码速度"
		}
		parts = append(parts, fmt.Sprintf("%s %.1f tok/s", lbl, spd))
	}
	if len(parts) == 0 {
		return ""
	}
	return "；" + strings.Join(parts, "，")
}

func dcReason(code string) string {
	return dcStr(dcReasons[strings.TrimPrefix(code, "fallback_llama_cpp_")], dcStr(code, "缺测"))
}

func dcBackend(raw string) string {
	s := strings.TrimSpace(raw)
	low, sub := strings.ToLower(s), ""
	for _, b := range dcBackends {
		if low == b[0] {
			return b[1]
		}
		if sub == "" && strings.Contains(low, b[0]) {
			sub = b[1]
		}
	}
	return dcStr(sub, s)
}

func dcCap(v any) string {
	if f, ok := dcNum(v); ok {
		return fmt.Sprintf("%.2f GiB", f/deviceGiB)
	}
	return "缺测"
}

func appendInterferenceLines(out *dcLines, pi map[string]any) {
	if pi == nil {
		return
	}
	procs := dcMapSlice(pi["processes"])
	if len(procs) == 0 {
		return
	}
	total := len(procs)
	if n, ok := dcNum(pi["total_matched"]); ok && int(n) > total {
		total = int(n)
	}
	if dcBool(pi["truncated"]) {
		out.add("干扰提示：发现 %d 个可能影响测评的本地进程（以下显示前 %d 项），建议测评前先关闭", total, len(procs))
	} else {
		out.add("干扰提示：发现 %d 个可能影响测评的本地进程，建议测评前先关闭", total)
	}
	for _, p := range procs {
		name := dcS(p, "name", "未知进程")
		reasons := stringSliceFromAny(p["reasons"])
		hasHighCPU := false
		var details []string
		for _, r := range reasons {
			if r == "high_cpu" {
				hasHighCPU = true
			}
			details = append(details, dcStr(dcInterfReasons[r], r))
		}
		if g, ok := dcNum(p["gpu_memory_bytes"]); ok && g > 0 {
			details = append(details, "显存 "+dcMemCompact(g))
		}
		if m, ok := dcNum(p["rss_bytes"]); ok && m > 0 {
			details = append(details, "进程内存 "+dcMemCompact(m))
		}
		if cpu, ok := dcNum(p["cpu_percent"]); ok && (hasHighCPU || cpu >= 5) {
			details = append(details, fmt.Sprintf("CPU %.0f%%", cpu))
		}
		if len(details) > 0 {
			out.add("  - %s（%s）", name, strings.Join(details, "，"))
		} else {
			out.add("  - %s", name)
		}
	}
}

func dcMemCompact(bytes float64) string {
	if bytes >= deviceGiB {
		return fmt.Sprintf("%.2f GiB", bytes/deviceGiB)
	}
	return fmt.Sprintf("%.0f MiB", bytes/(1<<20))
}

func dcMapSlice(v any) []map[string]any {
	switch xs := v.(type) {
	case []map[string]any:
		return xs
	case []any:
		out := make([]map[string]any, 0, len(xs))
		for _, item := range xs {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func dcMap(v any) map[string]any                { m, _ := v.(map[string]any); return m }
func dcBool(v any) bool                         { b, _ := v.(bool); return b }
func dcS(m map[string]any, k, fb string) string { return dcStr(m[k], fb) }
func dcStr(v any, fb string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return fb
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
