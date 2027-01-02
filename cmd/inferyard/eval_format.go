package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
)

var (
	evalStageLabels = map[int]string{1: "解析与安全预检", 2: "下载与落盘复审", 3: "启动与探活", 4: "运行测评", 5: "完成摘要与报告路径"}
	evalStageNames  = map[int]string{1: "inspect", 2: "materialize", 3: "probe", 4: "bench", 5: "finish"}
)

type evalResult struct {
	Status           string
	Reason           string
	Inspect          provisioning.ModelInspectResult
	RawURL           string
	Selected         *provisioning.ModelInspectVariant
	Suites           []evalSuite
	OutDir           string
	Engine           evalEngine
	ModelPath        string
	SecurityOverride bool
	MemoryOverride   bool
	LocalSecurity    *modelguard.Report
	ReportPaths      map[string]string
	Summary          map[string]any
	Alternatives     []provisioning.ModelInspectVariant
	Extra            map[string]any
	AllowUnsafe      bool
	Yes              bool
	JSONOutput       bool
	TokenEnv         string
	VariantSelector  string
	Message          string
}
type evalProgress struct {
	w    io.Writer
	json bool
}

func (p evalProgress) event(stage int, phase, msg string) {
	if p.w == nil {
		return
	}
	if p.json {
		_ = writeJSONLine(p.w, map[string]any{"stage": stage, "total": 5, "phase": phase, "name": evalStageNames[stage], "label": evalStageLabels[stage], "message": msg})
		return
	}
	detail := msg
	if detail == "" {
		detail = map[string]string{"start": "进行中", "done": "完成", "failed": "失败", "skipped": "跳过"}[phase]
	}
	_, _ = fmt.Fprintf(p.w, "[%d/5] %s：%s\n", stage, evalStageLabels[stage], detail)
}
func (p evalProgress) human(msg string) string {
	if p.json {
		return ""
	}
	return msg
}
func emitEvalResult(code int, prog evalProgress, r *evalResult, stderrMsg string) int {
	return emitEvalResultWithLims(code, prog, r, nil, stderrMsg)
}
func emitEvalResultWithLims(code int, prog evalProgress, r *evalResult, lims []string, stderrMsg string) int {
	status := cmp.Or(r.Status, "error")
	comp := pick(code == exitOK, "complete", "incomplete")
	if lims == nil {
		lims = []string{}
		if r.Reason != "" {
			lims = append(lims, r.Reason)
		}
	}
	var ev *string
	if r.OutDir != "" && r.Status != "planned" {
		d := r.OutDir
		ev = &d
	}
	if msg := prog.human(stderrMsg); msg != "" && prog.w != nil {
		_, _ = fmt.Fprintln(prog.w, msg)
	}
	if !r.JSONOutput && evalStdoutIsTTY() {
		printEvalHuman(os.Stdout, r, lims)
		return code
	}
	return emitStatus(code, "eval", status, comp, ev, lims, evalResultMap(r))
}
func evalSuiteIDs(suites []evalSuite) []string {
	out := make([]string, 0, len(suites))
	for _, s := range suites {
		out = append(out, s.ID)
	}
	return out
}
func evalResultMap(r *evalResult) map[string]any {
	variants := r.Inspect.Variants
	if variants == nil {
		variants = []provisioning.ModelInspectVariant{}
	}
	m := map[string]any{
		"human_summary": evalHumanSummary(r), "next_command": evalNextCommand(r),
		"source": evalSourceMap(r.Inspect, r.RawURL), "selected_variant": r.Selected, "variants": variants,
		"security": r.Inspect.Security.ToMap(), "security_override": r.SecurityOverride, "memory_override": r.MemoryOverride,
		"engine": evalEngineMap(r.Engine, r.Inspect), "model_path": r.ModelPath,
		"suites": evalSuiteIDs(r.Suites), "report_paths": evalStringMap(r.ReportPaths),
		"summary": evalAnyMap(r.Summary), "out": r.OutDir,
	}
	if len(r.Alternatives) > 0 {
		m["alternatives"] = r.Alternatives
	}
	if r.LocalSecurity != nil {
		m["local_security"] = r.LocalSecurity.ToMap()
	}
	if r.Message != "" {
		m["message"] = r.Message
	}
	if r.Reason != "" {
		m["reason"] = r.Reason
	}
	maps.Copy(m, r.Extra)
	return m
}
func evalStringMap(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	return in
}
func evalAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	return in
}
func evalSourceMap(i provisioning.ModelInspectResult, rawURL string) map[string]any {
	return map[string]any{
		"url": rawURL, "platform": i.Platform, "repository": i.Repository, "revision": i.Revision,
		"kind": i.Kind, "pinned_url": i.PinnedURL, "download_url": i.DownloadURL, "filename": i.Filename,
	}
}
func evalEngineMap(e evalEngine, i provisioning.ModelInspectResult) map[string]any {
	m := map[string]any{}
	for k, v := range e.Info {
		m[k] = v
	}
	if family := cmp.Or(e.Family, i.Engine.Family); family != "" {
		m["family"] = family
	}
	if e.Path != "" {
		m["path"] = e.Path
	}
	if e.Name != "" {
		m["name"] = e.Name
	}
	if _, ok := m["version"]; !ok && i.Engine.Version != "" {
		m["version"] = i.Engine.Version
	}
	if i.Engine.ManualOnly {
		m["manual_only"] = true
	}
	if i.Engine.ManualReason != "" {
		m["manual_reason"] = i.Engine.ManualReason
	}
	return m
}
func evalSecurityPhrase(rep modelguard.Report, overridden bool) string {
	phrase := "unknown"
	switch {
	case rep.Blocked() && rep.CanOverride:
		phrase = "block（阻断，可用 --allow-unsafe-model 覆盖）"
	case rep.Blocked():
		phrase = "block（阻断，不可覆盖）"
	case rep.Warned():
		phrase = fmt.Sprintf("warn（警告 %d 项）", len(rep.Findings))
	case rep.Verdict == modelguard.VerdictPass:
		phrase = "pass（通过）"
	}
	if overridden && rep.Blocked() {
		return "已由 --allow-unsafe-model 显式覆盖：" + phrase
	}
	return phrase
}
func evalHumanSummary(r *evalResult) string {
	lines := []string{}
	if repo := strings.TrimSpace(r.Inspect.Repository); repo != "" {
		lines = append(lines, fmt.Sprintf("来源：%s@%s", repo, evalShortRev(r.Inspect.Revision)))
	} else {
		lines = append(lines, "来源："+r.RawURL)
	}
	lines = append(lines, "安全："+evalSecurityPhrase(r.Inspect.Security, r.SecurityOverride))
	if r.LocalSecurity != nil {
		lines = append(lines, "落盘复审："+evalSecurityPhrase(*r.LocalSecurity, r.SecurityOverride))
	}
	if r.Selected != nil {
		size := "未知大小"
		if r.Selected.Bytes > 0 {
			size = evalFormatBytes(r.Selected.Bytes)
		}
		extra := []string{size, "fit=" + cmp.Or(r.Selected.Fit, "unknown")}
		if r.Selected.Quantization != "" {
			extra = append(extra, r.Selected.Quantization)
		}
		lines = append(lines, "变体："+cmp.Or(r.Selected.Filename, r.Selected.ID)+"（"+strings.Join(extra, "，")+"）")
	}
	eng := evalEngineMap(r.Engine, r.Inspect)
	family, _ := eng["family"].(string)
	version, _ := eng["version"].(string)
	engPath, _ := eng["path"].(string)
	if family != "" {
		lines = append(lines, "引擎："+family+pick(version != "", " "+version, ""))
	} else if engPath != "" {
		lines = append(lines, "引擎："+engPath)
	}
	if ids := evalSuiteIDs(r.Suites); len(ids) > 0 {
		lines = append(lines, "题集："+strings.Join(ids, ", "))
	}
	if r.OutDir != "" {
		lines = append(lines, "输出目录："+r.OutDir)
	}
	if r.SecurityOverride {
		lines = append(lines, "安全覆盖：security_override=true（已由 --allow-unsafe-model 显式覆盖启发式阻断）")
	}
	if r.MemoryOverride {
		lines = append(lines, "内存覆盖：memory_override=true（已由 --yes 显式覆盖显存/内存不足阻断）")
	}
	lines = append(lines, "状态："+evalStatusPhrase(r))
	return strings.Join(lines, "\n")
}
func evalStatusPhrase(r *evalResult) string {
	switch r.Status {
	case "planned":
		return "planned（预检完成；--dry-run 不下载模型）"
	case "ready":
		return "ready（模型、引擎与服务探活就绪，临时服务已干净停止）"
	case "completed":
		if p := evalFirstReportPath(r.ReportPaths); p != "" {
			return "completed（测评完成，报告：" + p + "）"
		}
		return "completed（测评完成）"
	case "partial":
		return "partial（测评部分完成" + pick(r.Reason != "", "："+r.Reason, "") + "）"
	case "blocked":
		return "blocked（" + cmp.Or(r.Reason, "blocked") + "）" + pick(r.Message != "", "："+r.Message, "")
	default:
		return cmp.Or(r.Status, "error") + pick(r.Reason != "", "（"+r.Reason+"）", "") + pick(r.Message != "", "："+r.Message, "")
	}
}
func evalFirstReportPath(paths map[string]string) string {
	keys := make([]string, 0, len(paths))
	for k, v := range paths {
		if strings.TrimSpace(v) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return paths[keys[0]]
}
func evalNextCommand(r *evalResult) string {
	if r.Inspect.Security.Blocked() && !r.Inspect.Security.CanOverride {
		return ""
	}
	selectedPinned := ""
	if r.Selected != nil {
		selectedPinned = strings.TrimSpace(r.Selected.PinnedURL)
	}
	url := cmp.Or(selectedPinned, strings.TrimSpace(r.Inspect.PinnedURL), strings.TrimSpace(r.RawURL))
	if url == "" {
		return ""
	}
	parts := []string{"inferyard eval " + evalShellSingle(url)}
	for _, id := range evalSuiteIDs(r.Suites) {
		parts = append(parts, "--suite "+evalShellSingle(id))
	}
	switch {
	case r.VariantSelector != "" && !strings.EqualFold(r.VariantSelector, "auto"):
		parts = append(parts, "--variant "+evalShellSingle(r.VariantSelector))
	case r.Reason == "confirmation_required" && r.Selected != nil:
		parts = append(parts, "--variant "+evalShellSingle(r.Selected.ID))
	case r.Reason == "insufficient_memory" && len(r.Alternatives) > 0:
		parts = append(parts, "--variant "+evalShellSingle(r.Alternatives[0].ID))
	}
	if r.TokenEnv != "" {
		parts = append(parts, "--token-env "+r.TokenEnv)
	}
	if r.Inspect.Security.Blocked() && r.Inspect.Security.CanOverride && !r.AllowUnsafe {
		parts = append(parts, "--allow-unsafe-model")
	}
	switch r.Reason {
	case "confirmation_required", "engine_install_confirmation_required", "engine_install_declined":
		parts = append(parts, "--yes")
	case "insufficient_memory":
		if len(r.Alternatives) == 0 {
			parts = append(parts, "--yes")
		}
	case "insufficient_disk_space":
		if len(r.Alternatives) == 0 {
			return ""
		}
	case "engine_manual_required":
		parts = append(parts, "--engine <local-engine-path>")
	}
	if r.Status == "planned" && !r.Yes {
		parts = append(parts, "--yes")
	}
	if r.Status == "partial" && r.OutDir != "" {
		parts = append(parts, "--out "+evalShellSingle(r.OutDir))
	}
	return strings.Join(parts, " ")
}
func evalShellSingle(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
func evalShortRev(rev string) string {
	rev = strings.TrimSpace(rev)
	if len(rev) > 7 {
		return rev[:7]
	}
	if rev == "" {
		return "unknown"
	}
	return rev
}
func evalFormatBytes(n int64) string {
	units, value, i := []string{"B", "KiB", "MiB", "GiB"}, float64(n), 0
	for value >= 1024 && i < len(units)-1 {
		value, i = value/1024, i+1
	}
	return pick(i == 0, fmt.Sprintf("%d B", n), fmt.Sprintf("%.1f %s", value, units[i]))
}

func evalInferEngineFamily(p string) string {
	probe := p
	if info, err := os.Stat(p); err == nil && info.IsDir() {
		probe = filepath.Join(p, "installation.json")
	}
	var doc struct {
		Family string `json:"family"`
	}
	if raw, err := os.ReadFile(probe); err == nil && json.Unmarshal(raw, &doc) == nil && strings.TrimSpace(doc.Family) != "" {
		return engine.CanonicalID(doc.Family)
	}
	if fam, ok := engine.InferFamilyFromBinary(p); ok {
		return fam
	}
	return ""
}

func evalEnsureReuseEngine(ctx context.Context, deps evalDeps, outDir string, selected provisioning.ModelInspectVariant, spec evalEngineSpec, opts provisioning.ModelAcquireOptions, yes bool) (evalEngine, string, error) {
	if spec.LocalPath != "" {
		return evalEngine{Name: cmp.Or(spec.Family, "engine"), Path: spec.LocalPath, Family: spec.Family, Info: map[string]any{"status": "local_path", "path": spec.LocalPath, "family": spec.Family}}, "", nil
	}
	enginesRoot := filepath.Join(outDir, "engines")
	res := provisioning.ResolveAutoInstallEngine(buildAutoEngineRequest(opts.Source, selected.Kind, modelAcquireDetectHardware(filepath.Join(outDir, "model"))))
	if spec.Family != "" {
		res.Family = spec.Family
	}
	cands, err := detectEnginesForAcquire(ctx, enginesRoot, enginesRoot)
	if err != nil {
		return evalEngine{}, "", err
	}
	if p, vlmVer, ok := findSatisfiedEngine(res, cands); ok && strings.TrimSpace(p) != "" {
		info := map[string]any{"status": "already_installed", "family": res.Family, "path": p}
		if vlmVer != "" {
			info["mlx_vlm_version"] = vlmVer
		}
		return evalEngine{Name: res.Family, Path: p, Family: res.Family, Info: info}, "", nil
	}
	if spec.Family != "" {
		return evalEngine{Name: res.Family, Family: res.Family}, "engine_family_unavailable", nil
	}
	action, targetDir, manualOnly := planAutoEngineAction(res, cands, enginesRoot, enginesRoot)
	if manualOnly {
		return evalEngine{Name: res.Family, Family: res.Family, Info: map[string]any{"status": "manual_required", "family": res.Family, "version": res.Build.Version, "reason": res.Build.ManualReason, "release_url": res.Build.ReleaseURL}}, "engine_manual_required", nil
	}
	if !yes && !deps.isTTYFn() {
		return evalEngine{Name: res.Family, Family: res.Family, Info: map[string]any{"status": "confirmation_required", "family": res.Family, "version": res.Build.Version, "out_dir": targetDir, "mode": string(res.Build.InstallMode)}}, "engine_install_confirmation_required", nil
	}
	engDet, err := executeAutoEngineAction(ctx, action, res, targetDir, opts, nil)
	if err != nil {
		return evalEngine{}, "", err
	}
	return evalEngineFromDet(engDet), "", nil
}

func evalEngineFromDet(det map[string]any) evalEngine {
	fam := stringField(det, "family")
	p := cmp.Or(stringField(det, "path"), stringField(det, "installation_path"), stringField(det, "out_dir"))
	return evalEngine{Name: cmp.Or(fam, filepath.Base(p)), Path: p, Family: fam, Info: det}
}

func evalAlternatives(inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant) []provisioning.ModelInspectVariant {
	out := []provisioning.ModelInspectVariant{}
	for _, v := range inspect.Variants {
		if v.ID != selected.ID && v.DiskOK && v.Fit != "wont_fit" {
			out = append(out, v)
		}
	}
	return out
}

func evalNormalizeModelKind(k string) string {
	switch low := strings.ToLower(strings.TrimSpace(k)); low {
	case "gguf_sharded", "gguf_bundle":
		return "gguf"
	default:
		return low
	}
}

func evalTryReuseModel(ctx context.Context, deps evalDeps, modelDir string, inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant) (string, bool, modelguard.Report) {
	raw, err := os.ReadFile(filepath.Join(modelDir, "source.json"))
	var rec struct{ Platform, Repository, Revision, Path, Kind string }
	if err != nil || json.Unmarshal(raw, &rec) != nil || inspect.Repository == "" || rec.Repository != inspect.Repository ||
		!strings.EqualFold(strings.TrimSpace(rec.Revision), strings.TrimSpace(inspect.Revision)) {
		return "", false, modelguard.Report{}
	}
	if wantPlat := strings.TrimSpace(inspect.Platform); wantPlat != "" && !strings.EqualFold(strings.TrimSpace(rec.Platform), wantPlat) {
		return "", false, modelguard.Report{}
	}
	selKind, recKind := evalNormalizeModelKind(selected.Kind), evalNormalizeModelKind(rec.Kind)
	gotPath := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rec.Path), `\`, "/"), "/")
	wantPath := strings.Trim(strings.ReplaceAll(strings.TrimSpace(selected.Path), `\`, "/"), "/")
	if wantPath == "" && selKind != "directory" {
		wantPath = strings.Trim(strings.ReplaceAll(strings.TrimSpace(selected.Filename), `\`, "/"), "/")
	}
	if selKind == "directory" {
		if (recKind != "" && recKind != "directory") || gotPath != wantPath {
			return "", false, modelguard.Report{}
		}
	} else if recKind == "directory" || (recKind != "" && selKind != "" && recKind != selKind) || gotPath == "" || gotPath != wantPath {
		return "", false, modelguard.Report{}
	}
	modelPath := modelDir
	if selKind != "directory" {
		base := path.Base(wantPath)
		if base == "." || base == "/" || base == "" {
			return "", false, modelguard.Report{}
		}
		modelPath = filepath.Join(modelDir, filepath.FromSlash(base))
	}
	if _, err := os.Stat(modelPath); err != nil {
		return "", false, modelguard.Report{}
	}
	rep, err := deps.inspectLocalFn(ctx, modelguard.LocalInspectRequest{ModelPath: modelPath, ModelName: selected.Filename, Format: selected.Kind,
		SourcePlatform: cmp.Or(inspect.Platform, rec.Platform), SourceRepo: inspect.Repository, SourceRevision: inspect.Revision, SourceURL: inspect.SourceURL}, modelguard.ActivePolicy())
	if err != nil {
		return "", false, modelguard.Report{}
	}
	return modelPath, true, rep
}

func evalExpandHome(raw string) (string, error) {
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(raw, "~"), string(os.PathSeparator))), nil
	}
	return raw, nil
}

func evalDefaultOut(home, repo, revision string) string {
	slug := strings.Trim(evalSlugRE.ReplaceAllString(strings.ToLower(repo), "-"), "-._")
	rev := strings.ToLower(strings.TrimSpace(revision))
	if len(rev) > 7 {
		rev = rev[:7]
	}
	return filepath.Join(home, ".inferyard", "eval", cmp.Or(slug, "model")+"-"+cmp.Or(rev, "unresolved"))
}
