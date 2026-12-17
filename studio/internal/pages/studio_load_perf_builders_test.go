package pages

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func (w *perfWorkspace) populateLocalReports(tb testing.TB, runPaths []string) {
	tb.Helper()
	reportsRoot := filepath.Join(w.root, "reports")
	mustMkdirPerf(tb, reportsRoot)
	baseTime := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for i := range w.wantLocalReps {
		reportID := fmt.Sprintf("report-20261201T%06dZ", i+1)
		runCount := 1
		if i%3 == 0 {
			runCount = 3
		}
		raw := buildSyntheticStudioReportJSON(tb, fmt.Sprintf("local-%02d", i+1), runCount, 40, i == 0 || i == 3, runPaths[i%len(runPaths)])
		studioPath := filepath.Join(reportsRoot, reportID, "studio.json")
		mustWritePerfFile(tb, studioPath, raw)
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(studioPath, ts, ts)
		w.localReportIDs = append(w.localReportIDs, reportID)
		if runCount == 3 && w.multiReportID == "" {
			w.multiReportID, w.sampleReport = reportID, raw
		}
	}
}

func (w *perfWorkspace) populateRemoteReports(tb testing.TB) {
	tb.Helper()
	baseTime := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i := range w.wantRemoteReps {
		repID := fmt.Sprintf("remote-rep-%02d", i+1)
		dir := filepath.Join(w.root, "remote_reports", w.remoteNodeID, repID)
		raw := buildSyntheticStudioReportJSON(tb, fmt.Sprintf("rem-%02d", i+1), 2, 40, false, "/remote/runs/run-1")
		studioPath := filepath.Join(dir, "studio.json")
		mustWritePerfFile(tb, studioPath, raw)
		ts := baseTime.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(studioPath, ts, ts)
		mustWritePerfJSON(tb, filepath.Join(dir, "import_meta.json"), core.RemoteReportImportMeta{
			NodeID: w.remoteNodeID, NodeName: "Linux RTX 5090", Platform: "linux/amd64", RemoteReportID: repID,
			RemoteRunIDs:   []string{fmt.Sprintf("rem-%02d-r1", i+1), fmt.Sprintf("rem-%02d-r2", i+1)},
			RemoteRunPaths: []string{"/remote/runs/r1", "/remote/runs/r2"}, VerifiedFromRaw: true,
			Exclusivity: "exclusive", ImportedAt: ts,
		})
		if w.remoteReportRef == "" {
			w.remoteReportRef = core.RemoteReportReference(w.remoteNodeID, repID)
		}
	}
}

func buildSyntheticStudioReportJSON(tb testing.TB, prefix string, runCount, reqCount int, withSVG bool, runPath string) []byte {
	tb.Helper()
	promptText := strings.Repeat("请分析本地大模型推理引擎在长上下文下的延迟、吞吐和内存开销变化规律。", 24)
	respText := strings.Repeat("在 32K 上下文下，prefill 阶段呈平方复杂度增长，decode 阶段主要受内存带宽与 KV Cache 体积限制。", 32)
	refText := strings.Repeat("核心参考答案：prefill 受算力约束，decode 受显存带宽约束。", 8)
	cats := []string{"instruction", "extraction", "qa", "math"}
	catLabels := []string{"指令遵循", "信息抽取", "知识问答", "数学计算"}
	runs := make([]inferyard.StudioRun, runCount)
	for r := range runCount {
		requests := make([]inferyard.StudioRequest, reqCount)
		catPassed, catTotal := make([]int64, len(cats)), make([]int64, len(cats))
		for k := range reqCount {
			ci, q := k%len(cats), "pass"
			if k%7 == 0 {
				q = "fail"
			} else {
				catPassed[ci]++
			}
			catTotal[ci]++
			lat, p, resp, ref := 650.0+float64(k*17), promptText, respText, refText
			requests[k] = inferyard.StudioRequest{
				CaseID: fmt.Sprintf("case-%03d", k+1), CategoryLabel: catLabels[ci], State: "completed",
				Quality: ptr(q), LatencyMS: &lat, Prompt: &p, Response: &resp, ReferenceAnswer: &ref,
			}
		}
		var totalPass, totalValid int64
		catMetrics := make([]inferyard.StudioCategory, len(cats))
		for ci := range cats {
			totalPass += catPassed[ci]
			totalValid += catTotal[ci]
			catMetrics[ci] = inferyard.StudioCategory{
				ID: cats[ci], Label: catLabels[ci],
				Rate: inferyard.StudioCounts{Numerator: ptr(catPassed[ci]), Denominator: ptr(catTotal[ci]), Excluded: ptr(int64(0))},
			}
		}
		var svgs []inferyard.StudioSVGOutput
		if withSVG && r == 0 {
			svgBody := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 800 600">` + strings.Repeat(`<circle cx="100" cy="100" r="40" fill="#3b82f6"/>`, 1100) + `</svg>`
			svgs = []inferyard.StudioSVGOutput{{CaseID: "pelican-001", Prompt: "Draw a pelican riding a bicycle in SVG", Status: "ok", SVG: &svgBody, Bytes: int64(len(svgBody))}}
		}
		runs[r] = inferyard.StudioRun{
			Source: inferyard.StudioSource{RunID: fmt.Sprintf("%s-r%d", prefix, r+1), Path: runPath},
			Model:  fmt.Sprintf("Qwen3-32B-Q4_K_M-%d", r+1), Threads: ptr(int64(8)), ContextSize: ptr(int64(16384)),
			Facets: inferyard.StudioFacets{BundleLabel: "zh-core · 1.0"},
			Profile: inferyard.StudioProfile{
				Title:   ptr(fmt.Sprintf("Qwen3 32B Q4 Run %d", r+1)),
				Engine:  inferyard.StudioEngine{BinaryPath: ptr("/opt/llama/llama-server"), Adapter: "prism_llama_server_v1", Backend: "metal", Family: ptr("llama-cpp")},
				Machine: inferyard.StudioMachine{CPU: ptr("Apple M4 Max"), LogicalCPUs: ptr(int64(16)), MemoryTotalBytes: ptr(int64(64 << 30))},
			},
			Summary: inferyard.StudioSummary{
				CompletionRate: inferyard.StudioCounts{Numerator: ptr(int64(reqCount)), Denominator: ptr(int64(reqCount)), Excluded: ptr(int64(0))},
				StopReason:     "completed",
			},
			Dashboard: inferyard.StudioDashboard{
				Quality:             inferyard.StudioQuality{StudioCounts: inferyard.StudioCounts{Numerator: ptr(totalPass), Denominator: ptr(totalValid), Excluded: ptr(int64(0))}, Complete: true},
				Categories:          catMetrics,
				Latency:             inferyard.StudioLatency{SampleCount: ptr(int64(reqCount)), Excluded: ptr(int64(0)), Min: ptr(650.0), P50: ptr(990.0), P95: ptr(1290.0), Max: ptr(650.0 + float64((reqCount-1)*17))},
				SampledPeakRSSBytes: ptr(float64(21 << 30)), SampledMinimumAvailableBytes: ptr(float64(38 << 30)),
				Throughput:           &inferyard.StudioThroughput{RequestsPerSecond: ptr(1.12), OutputTokensPerSecond: ptr(44.8 + float64(r)), GoodputPerSecond: ptr(39.4), DecodeTokensPerSecond: ptr(51.2 + float64(r))},
				OutputBlockIntervals: &inferyard.StudioOutputBlockIntervals{IntervalCount: 40, RequestCount: int64(reqCount), Min: ptr(12.0), P50: ptr(19.5), P95: ptr(34.0), Max: ptr(48.0)},
			},
			Requests: requests, SVGOutputs: svgs,
		}
	}
	raw, err := json.Marshal(inferyard.StudioReport{SchemaVersion: inferyard.StudioReportSchemaVersion, Kind: inferyard.StudioReportKind, Runs: runs})
	if err != nil {
		tb.Fatalf("marshal synthetic studio report: %v", err)
	}
	return raw
}

func writeSyntheticRunDir(tb testing.TB, dir, runID, trialID string, sealed bool, idx int) {
	tb.Helper()
	const numCases = 40
	cases, caseIDs := make([]map[string]any, numCases), make([]string, numCases)
	promptChunk := strings.Repeat("测试题目内容：请根据给定系统日志诊断根因并输出标准 JSON 结论。", 30)
	refChunk := strings.Repeat("参考解答：需要优先核对内存带宽和 KV 缓存容量。", 10)
	cats := []string{"instruction", "extraction", "qa", "math"}
	for k := range numCases {
		cid := fmt.Sprintf("case-%03d", k+1)
		caseIDs[k] = cid
		cases[k] = map[string]any{"case_id": cid, "category": cats[k%len(cats)], "prompt": promptChunk, "reference_answer": refChunk}
	}
	mustWritePerfJSON(tb, filepath.Join(dir, "inputs.json"), map[string]any{
		"schema_version": 3, "evidence_layout_version": 2, "run_id": runID,
		"documents": map[string]any{
			"run": map[string]any{"payload": map[string]any{"trial_id": trialID}},
			"config": map[string]any{"payload": map[string]any{
				"model":      map[string]any{"display_name": fmt.Sprintf("Qwen3-32B-Q4-%02d", idx+1), "local_path": "/models/qwen3-32b.gguf"},
				"engine":     map[string]any{"adapter": "prism_llama_server_v1", "family": "llama-cpp", "backend": "metal", "served_model": "qwen3-32b"},
				"conditions": map[string]any{"context_size": 16384}, "generation": map[string]any{"reasoning_mode": "on"},
			}},
			"bundle":    map[string]any{"payload": map[string]any{"bundle_id": "zh-core", "cases": cases}},
			"selection": map[string]any{"payload": map[string]any{"case_ids": caseIDs}},
			"plan":      map[string]any{"payload": map[string]any{"trials": []map[string]any{{"trial_id": "trial-1"}, {"trial_id": "trial-2"}}}},
		},
	})
	if sealed {
		mustWritePerfJSON(tb, filepath.Join(dir, "manifest.json"), map[string]any{"schema_version": 3, "evidence_layout_version": 2, "run_id": runID, "sealed": true})
	}
	var buf bytes.Buffer
	seq, startTS := int64(1), time.Date(2026, 12, 1, 7, idx, 0, 0, time.UTC)
	for k := range numCases {
		reqID, cid, ts := fmt.Sprintf("req-%03d", k+1), caseIDs[k], startTS.Add(time.Duration(k)*time.Second).Format(time.RFC3339Nano)
		fmt.Fprintf(&buf, `{"data":{"case_id":%q,"plan_index":%d},"event_type":"request_started","phase":"run","request_id":%q,"seq":%d,"utc":%q}`+"\n", cid, k, reqID, seq, ts)
		seq++
		for tok := range 50 {
			fmt.Fprintf(&buf, `{"data":{"text":"推理输出片段-%02d-中文内容测试 "},"event_type":"content","phase":"run","request_id":%q,"seq":%d,"utc":%q}`+"\n", tok, reqID, seq, ts)
			seq++
		}
		fmt.Fprintf(&buf, `{"data":{"execution_state":"completed","t_send_ns":1000000000,"t_terminal_ns":1850000000},"event_type":"request_finished","phase":"run","request_id":%q,"seq":%d,"utc":%q}`+"\n", reqID, seq, ts)
		seq++
		q := "pass"
		if k%7 == 0 {
			q = "fail"
		}
		fmt.Fprintf(&buf, `{"data":{"category":%q,"quality_state":%q},"event_type":"score","phase":"score","request_id":%q,"seq":%d,"utc":%q}`+"\n", cats[k%len(cats)], q, reqID, seq, ts)
		seq++
	}
	fmt.Fprintf(&buf, `{"data":{"reason":"completed"},"event_type":"run_stopped","phase":"run","seq":%d,"utc":%q}`+"\n", seq, startTS.Add(5*time.Minute).Format(time.RFC3339Nano))
	if sealed {
		var gzBuf bytes.Buffer
		zw := gzip.NewWriter(&gzBuf)
		if _, err := zw.Write(buf.Bytes()); err != nil {
			tb.Fatalf("gzip write: %v", err)
		}
		if err := zw.Close(); err != nil {
			tb.Fatalf("gzip close: %v", err)
		}
		mustWritePerfFile(tb, filepath.Join(dir, "events.jsonl.gz"), gzBuf.Bytes())
	} else {
		mustWritePerfFile(tb, filepath.Join(dir, "events.jsonl"), buf.Bytes())
	}
}

func mustMkdirPerf(tb testing.TB, dir string) {
	tb.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		tb.Fatalf("mkdir %s: %v", dir, err)
	}
}

func mustWritePerfFile(tb testing.TB, path string, data []byte) {
	tb.Helper()
	mustMkdirPerf(tb, filepath.Dir(path))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		tb.Fatalf("write %s: %v", path, err)
	}
}

func mustWritePerfJSON(tb testing.TB, path string, v any) {
	tb.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("marshal %s: %v", path, err)
	}
	mustWritePerfFile(tb, path, raw)
}
