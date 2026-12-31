package main

import (
	"cmp"
	"fmt"
	"strings"

	"inferyard/internal/engine"
)

var dcFrontierRoleZH = map[string]string{
	"best_quality":  "最高通过率",
	"fastest":       "最快速度",
	"lowest_memory": "最低内存",
	"balanced":      "综合均衡",
}

func formatStarterFrontierLines(st map[string]any, add func(string, ...any)) {
	status, reason := stringField(st, "status"), stringField(st, "reason")
	if status == "blocked" {
		add("推荐前沿：阻断 — %s", dcReason(reason))
		return
	}
	if status != "recommended" {
		return
	}
	items, ok := st["frontier"].([]map[string]any)
	if !ok {
		raw, _ := st["frontier"].([]any)
		for _, x := range raw {
			if m, ok := x.(map[string]any); ok {
				items = append(items, m)
			}
		}
	}
	qf, _ := dcNum(st["quality_floor"])
	add("推荐帕累托前沿（通过率 ≥ %.0f%%，共 %d 项；%s）：", pick(qf > 0, qf*100, 70.0), len(items), dcReason(reason))
	for _, it := range items {
		eng, back := stringField(it, "engine"), stringField(it, "backend")
		name := cmp.Or(engine.BackendDisplayName(eng, back), "未知引擎")
		var roleLabels []string
		for _, r := range stringSliceFromAny(it["roles"]) {
			roleLabels = append(roleLabels, cmp.Or(dcFrontierRoleZH[r], r))
		}
		var bench []string
		if b := dcMap(it["benchmark"]); b != nil {
			if p, ok := dcNum(b["passed"]); ok {
				if tot, ok := dcNum(b["total"]); ok && tot > 0 {
					r, rOK := dcNum(b["pass_rate"])
					bench = append(bench, fmt.Sprintf("zh-core %.0f/%.0f%s", p, tot, pick(rOK, fmt.Sprintf("（%.1f%%）", r*100), "")))
				}
			}
			if spd, ok := dcNum(b["speed_tps"]); ok && spd > 0 {
				label := "输出"
				switch stringField(b, "speed_metric") {
				case "decode_tps":
					label = "解码"
				case "estimated_tps":
					label = "估算"
				}
				bench = append(bench, fmt.Sprintf("%s %.1f tok/s", label, spd))
			}
		}
		ra := stringSliceFromAny(it["recommended_args"])
		prefix := pick(len(roleLabels) > 0, "["+strings.Join(roleLabels, "/")+"] ", "")
		add("  - %s%s（%s）· %s；内存 %s；下载 %s%s%s",
			prefix, name, cmp.Or(dcBackend(back), "未知后端"), cmp.Or(stringField(it, "model_title"), "未知模型"), dcCap(it["estimated_ram_bytes"]), dcCap(it["estimated_download_bytes"]),
			pick(len(bench) > 0, "；"+strings.Join(bench, "，"), ""), pick(len(ra) > 0, "；启动参数 "+strings.Join(ra, " "), ""))
	}
}
