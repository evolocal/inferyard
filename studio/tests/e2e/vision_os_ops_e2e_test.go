package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
	"inferyard/studio/internal/inferyard"
)

func runFullCLISuitePipeline(t *testing.T, suiteName, fakeMode string, ctxSize int, answersMap map[string]string) (runDir, reportDir, fakeLog string, baseEnv []string) {
	t.Helper()
	cli := ResolveCLI(t)
	env := NewEnv(t, cli)
	home := filepath.Join(t.TempDir(), "home")
	mustOK(t, os.MkdirAll(home, 0o700), "mkdir home")
	baseEnv = []string{"HOME", home, "USERPROFILE", home, "XDG_CONFIG_HOME", filepath.Join(home, ".config")}

	code, _, doc, stderr := runCLICmd(t, env, baseEnv, "init", "--out", env.Workspace, "--bundle", suiteName)
	require(t, code == 0 && doc["status"] == "prepared", "init failed: code=%d doc=%+v stderr=%s", code, doc, stderr)

	modelPath := filepath.Join(env.Models, "e2e-suite-model.gguf")
	writeGGUFWithTemplate(t, modelPath, "E2E Suite Model", uint32(ctxSize), "{{ messages }}")

	preflightDir := filepath.Join(env.Workspace, "preflight-out")
	code, _, doc, stderr = runCLICmd(t, env, baseEnv, "device-check", "--model", modelPath, "--out", preflightDir, "--json")
	require(t, code == 0 && (doc["status"] == "inspected" || doc["status"] == "recommended"), "device-check failed: code=%d doc=%+v stderr=%s", code, doc, stderr)

	engBin := buildCustomFakeLlamaServer(t, filepath.Join(env.Workspace, "engines", "fake-mm", exeName("llama-server")))
	instFile := filepath.Join(env.Workspace, "engines", "fake-mm.installation.json")
	code, _, doc, stderr = runCLICmd(t, env, baseEnv, "engine", "init-installation", "--family", "llama-cpp", "--executable", engBin, "--out", instFile)
	require(t, code == 0 && doc["status"] == "prepared", "init-installation failed: code=%d doc=%+v stderr=%s", code, doc, stderr)

	port := freePortInt(t)
	candDir := filepath.Join(env.Workspace, "candidates", suiteName)
	bundlePath := filepath.Join(env.Workspace, "bundles", suiteName+".json")
	code, _, doc, stderr = runCLICmd(t, env, baseEnv,
		"config", "create",
		"--installation", instFile,
		"--model", modelPath,
		"--results", env.Results,
		"--bundle", bundlePath,
		"--out", candDir,
		"--context-size", strconv.Itoa(ctxSize),
		"--port", strconv.Itoa(port),
		"--reasoning-mode", "off",
	)
	require(t, code == 0 && doc["status"] == "prepared", "config create failed: code=%d doc=%+v stderr=%s", code, doc, stderr)

	startupArgs, workDir := candidateStartupSpec(t, candDir)
	fakeLog = filepath.Join(env.Workspace, "fake-requests.jsonl")
	engineEnv := []string{"INFERYARD_FAKE_MODE", fakeMode, "INFERYARD_FAKE_LOG", fakeLog}
	if len(answersMap) > 0 {
		ansFile := filepath.Join(env.Workspace, "fake-answers.json")
		writeJSONFile(t, ansFile, answersMap)
		engineEnv = append(engineEnv, "INFERYARD_FAKE_ANSWERS", ansFile)
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	proc := startFakeEngineSubprocess(t, engBin, workDir, startupArgs, engineEnv, endpoint)

	boundDir := filepath.Join(env.Workspace, "bound", suiteName)
	code, _, doc, stderr = runCLICmd(t, env, baseEnv,
		"config", "bind",
		"--candidate", filepath.Join(candDir, "candidate.toml"),
		"--pid", strconv.Itoa(proc.Process.Pid),
		"--endpoint", endpoint,
		"--out", boundDir,
	)
	require(t, code == 0 && doc["status"] == "prepared", "config bind failed: code=%d doc=%+v stderr=%s", code, doc, stderr)

	code, _, doc, stderr = runCLICmd(t, env, baseEnv, "run", "--config", filepath.Join(boundDir, "config.toml"))
	require(t, code == 0 && doc["completeness"] == "complete", "run %s failed: code=%d doc=%+v stderr=%s", suiteName, code, doc, stderr)
	runDir = extractRunDirFromResult(t, doc)
	require(t, runDir != "", "run %s missing evidence_dir: %+v", suiteName, doc)

	reportDir = filepath.Join(env.Workspace, "reports", suiteName+"-report")
	code, _, doc, stderr = runCLICmd(t, env, baseEnv, "report", "--runs", runDir, "--out", reportDir)
	require(t, code == 0 && doc["status"] == "generated", "report %s failed: code=%d doc=%+v stderr=%s", suiteName, code, doc, stderr)

	beforeHashes, htmlCount := walkTreeStats(t, runDir)
	require(t, htmlCount == 0, "unexpected HTML file in runDir %s", runDir)
	code, _, doc, stderr = runCLICmd(t, env, baseEnv, "verify", "--path", runDir)
	require(t, code == 0 && doc["status"] == "verified", "verify %s failed: code=%d doc=%+v stderr=%s", suiteName, code, doc, stderr)
	afterHashes, _ := walkTreeStats(t, runDir)
	require(t, maps.Equal(beforeHashes, afterHashes), "verify mutated sealed run directory %s", runDir)

	var manifest struct {
		Sealed bool `json:"sealed"`
	}
	rawManifest, err := os.ReadFile(filepath.Join(runDir, "manifest.json"))
	mustOK(t, err, "read manifest.json")
	mustOK(t, json.Unmarshal(rawManifest, &manifest), "parse manifest.json")
	require(t, manifest.Sealed, "expected sealed manifest.json in %s", runDir)
	return runDir, reportDir, fakeLog, baseEnv
}

func TestVisionSuiteRealCLIE2E(t *testing.T) {
	allowParallel(t)
	_, _, bundleDoc, err := bundles.ResolveSpec("zh-vision")
	mustOK(t, err, "ResolveSpec(zh-vision)")
	rawCases, _ := bundleDoc["cases"].([]any)
	require(t, len(rawCases) > 0, "zh-vision has no cases")

	answers := make(map[string]string, len(rawCases))
	for _, rc := range rawCases {
		cm, _ := rc.(map[string]any)
		prompt, _ := cm["prompt"].(string)
		ref, _ := cm["reference_answer"].(string)
		answers[strings.TrimSpace(prompt)] = ref
	}

	runDir, reportDir, fakeLog, _ := runFullCLISuitePipeline(t, "zh-vision", "vision", 16384, answers)

	reqs := readCapturedFakeRequests(t, fakeLog)
	multimodalReqs := 0
	maxImagesSeen := 0
	for _, req := range reqs {
		if req.ImageCount == 0 {
			continue
		}
		multimodalReqs++
		if req.ImageCount > maxImagesSeen {
			maxImagesSeen = req.ImageCount
		}
		require(t, req.TextParts >= 1 && req.Prompt != "", "vision request missing text part: %+v", req)
		require(t, len(req.ImagePrefixes) == req.ImageCount && len(req.ImageLengths) == req.ImageCount, "vision image metadata mismatch: %+v", req)
		for i := range req.ImageCount {
			require(t, strings.HasPrefix(req.ImagePrefixes[i], "data:image/png;base64,"), "vision image[%d] missing base64 PNG prefix: %q", i, req.ImagePrefixes[i])
			require(t, req.ImageLengths[i] > 1000, "vision image[%d] base64 unexpectedly short: %d", i, req.ImageLengths[i])
		}
	}
	require(t, multimodalReqs == len(rawCases), "expected %d multimodal vision requests, got %d (total=%d)", len(rawCases), multimodalReqs, len(reqs))
	require(t, maxImagesSeen >= 3, "expected multi-image case with >=3 image_url parts, got max=%d", maxImagesSeen)

	reqRC, _, err := evidence.OpenLog(runDir, "request-bodies.jsonl")
	mustOK(t, err, "OpenLog request-bodies.jsonl")
	reqBodiesRaw, err := io.ReadAll(reqRC)
	_ = reqRC.Close()
	mustOK(t, err, "read request-bodies.jsonl")
	_, samplePNG, err := bundles.LoadBundleAsset(bundleDoc, "", "vision-ocr-01")
	mustOK(t, err, "LoadBundleAsset(vision-ocr-01)")
	require(t, !bytes.Contains(reqBodiesRaw, []byte(base64.StdEncoding.EncodeToString(samplePNG))), "request-bodies.jsonl must sanitize raw PNG base64")
	require(t, bytes.Contains(reqBodiesRaw, []byte("data:image/png;sha256=")), "request-bodies.jsonl missing sanitized image digest ref")

	studioRaw, err := os.ReadFile(filepath.Join(reportDir, "studio.json"))
	mustOK(t, err, "read vision studio.json")
	reportIdx, err := inferyard.ParseStudioReport(studioRaw)
	mustOK(t, err, "ParseStudioReport(vision)")
	require(t, len(reportIdx.Runs) == 1 && len(reportIdx.Runs[0].Requests) == len(rawCases), "vision report run/request count mismatch: runs=%d", len(reportIdx.Runs))
	q := reportIdx.Runs[0].Dashboard.Quality
	require(t, q.Complete && q.Numerator != nil && q.Denominator != nil && *q.Numerator == int64(len(rawCases)) && *q.Denominator == int64(len(rawCases)),
		"vision report quality mismatch: %+v", q)
}

func TestOSOpsSuiteRealCLIE2E(t *testing.T) {
	allowParallel(t)
	_, _, bundleDoc, err := bundles.ResolveSpec("zh-os-ops")
	mustOK(t, err, "ResolveSpec(zh-os-ops)")
	rawCases, _ := bundleDoc["cases"].([]any)
	require(t, len(rawCases) > 0, "zh-os-ops has no cases")

	_, reportDir, fakeLog, _ := runFullCLISuitePipeline(t, "zh-os-ops", "os-ops", 32768, nil)

	reqs := readCapturedFakeRequests(t, fakeLog)
	sawTools, sawMultiTurnHistory, sawWin01LogOutput, sawWin01Turn3 := false, false, false, false
	toolTurnReqs := 0
	for _, req := range reqs {
		if req.ToolCount == 0 {
			continue
		}
		toolTurnReqs++
		if slices.Contains(req.ToolNames, "run_command") && slices.Contains(req.ToolNames, "write_file") {
			sawTools = true
		}
		if slices.Contains(req.MessageRoles, "assistant") && slices.Contains(req.MessageRoles, "tool") && len(req.ToolCallNames) > 0 {
			sawMultiTurnHistory = true
		}
		if strings.Contains(req.Prompt, "EvoReportSvc") {
			for _, tr := range req.ToolResults {
				if strings.Contains(tr, "ERROR config validation failed") && strings.Contains(tr, "address already in use") {
					sawWin01LogOutput = true
				}
			}
			if len(req.ToolResults) >= 4 {
				sawWin01Turn3 = true
			}
		}
	}
	require(t, sawTools, "expected os-ops requests to include run_command and write_file tool definitions")
	require(t, sawMultiTurnHistory, "expected multi-turn tool-calling history with assistant tool_calls and tool results")
	require(t, sawWin01LogOutput, "expected win-01 turn 2 to receive real virtual sandbox log output")
	require(t, sawWin01Turn3, "expected win-01 turn 3 to receive all sandbox tool execution results")
	require(t, toolTurnReqs >= len(rawCases)*2, "expected >= %d multi-turn tool requests, got %d", len(rawCases)*2, toolTurnReqs)

	studioRaw, err := os.ReadFile(filepath.Join(reportDir, "studio.json"))
	mustOK(t, err, "read os-ops studio.json")
	reportIdx, err := inferyard.ParseStudioReport(studioRaw)
	mustOK(t, err, "ParseStudioReport(os-ops)")
	require(t, len(reportIdx.Runs) == 1 && len(reportIdx.Runs[0].Requests) == len(rawCases), "os-ops report count mismatch: runs=%d", len(reportIdx.Runs))
	win01Passed := false
	for _, r := range reportIdx.Runs[0].Requests {
		require(t, r.State == "completed", "os-ops case %s not completed: %+v", r.CaseID, r)
		if r.CaseID == "win-01" && r.Quality != nil && *r.Quality == "pass" {
			win01Passed = true
		}
	}
	require(t, win01Passed, "expected win-01 to pass all virtual OS sandbox assertions")
}
