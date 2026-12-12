package catalog

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/evidence"
)

type reportImportMeta struct {
	suite         string
	reasoningMode string
	bundleVersion string
	scorerVersion string
	runID         string
	hwLabel       string
	baseDir       string
	companionRuns map[string]map[string]any
	nowFn         func() time.Time
}

func resolveCompanionPath(raw any, baseDir string) string {
	text := firstTrimmedStr(raw)
	if text == "" {
		return ""
	}
	cand := text
	if !filepath.IsAbs(cand) {
		cand = evidence.JoinRaw(baseDir, cand)
	}
	if _, err := os.Stat(cand); err == nil {
		return cand
	}
	return ""
}

func loadCompanionStudioRuns(report map[string]any, baseDir string) map[string]map[string]any {
	studioPath := resolveCompanionPath(report["studio_report"], baseDir)
	if studioPath != "" {
		if info, err := os.Stat(studioPath); err != nil || !info.Mode().IsRegular() {
			studioPath = ""
		}
	}
	if studioPath == "" {
		fallback := filepath.Join(baseDir, "report", "studio.json")
		if info, err := os.Stat(fallback); err == nil && info.Mode().IsRegular() {
			studioPath = fallback
		}
	}
	if studioPath == "" {
		return map[string]map[string]any{}
	}
	raw, err := os.ReadFile(studioPath)
	if err != nil {
		return map[string]map[string]any{}
	}
	doc, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		return map[string]map[string]any{}
	}
	indexed := map[string]map[string]any{}
	for _, run := range mapSlice(doc["runs"]) {
		srcPath := firstTrimmedStr(asMap(run["source"])["path"])
		if srcPath == "" {
			continue
		}
		indexed[srcPath] = run
		if resolved, rErr := evidence.ResolvePath(srcPath); rErr == nil && resolved != "" {
			indexed[resolved] = run
		}
	}
	return indexed
}

func readRunInputsMeta(runPathRaw any, baseDir string) map[string]any {
	runPath := resolveCompanionPath(runPathRaw, baseDir)
	if runPath == "" {
		return map[string]any{}
	}
	info, err := os.Stat(runPath)
	if err != nil {
		return map[string]any{}
	}
	inputsFile := runPath
	if info.IsDir() {
		inputsFile = filepath.Join(runPath, "inputs.json")
		fInfo, sErr := os.Stat(inputsFile)
		if sErr != nil || !fInfo.Mode().IsRegular() {
			return map[string]any{}
		}
	} else if !info.Mode().IsRegular() {
		return map[string]any{}
	}
	raw, err := os.ReadFile(inputsFile)
	if err != nil {
		return map[string]any{}
	}
	doc, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		return map[string]any{}
	}
	documents := asMap(doc["documents"])
	cfg := asMap(asMap(documents["config"])["payload"])
	if len(cfg) == 0 {
		cfg = asMap(doc["config"])
	}
	bnd := asMap(asMap(documents["bundle"])["payload"])
	if len(bnd) == 0 {
		bnd = asMap(doc["bundle"])
	}
	return map[string]any{"config": cfg, "bundle": bnd}
}

func scorerVersionFromEventLine(line string) (string, error) {
	if !strings.Contains(line, `"request_scored"`) {
		return "", nil
	}
	row, err := decodeJSONObjectUseNumber([]byte(line))
	if err != nil {
		return "", err
	}
	if asString(row["event_type"]) != "request_scored" {
		return "", nil
	}
	return firstTrimmedStr(asMap(row["data"])["scorer_version"]), nil
}

func readRunScorerVersion(runPathRaw any, baseDir string) string {
	runDir := resolveCompanionPath(runPathRaw, baseDir)
	if runDir == "" {
		return ""
	}
	info, err := os.Stat(runDir)
	if err != nil || !info.IsDir() {
		return ""
	}
	eventsFile := filepath.Join(runDir, "events.jsonl")
	eInfo, err := os.Stat(eventsFile)
	if err != nil || !eInfo.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(eventsFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	for {
		line, rErr := reader.ReadString('\n')
		if line != "" {
			ver, pErr := scorerVersionFromEventLine(line)
			if pErr != nil {
				return ""
			}
			if ver != "" {
				return ver
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return ""
		}
	}
	return ""
}

func readPlanReasoningMode(baseDir string) string {
	planFile := filepath.Join(baseDir, "matrix-plan.json")
	info, err := os.Stat(planFile)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	raw, err := os.ReadFile(planFile)
	if err != nil {
		return ""
	}
	doc, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		return ""
	}
	return normalizeReasoningMode(doc["reasoning_mode"])
}

func trialCompanionContext(trial map[string]any, meta reportImportMeta) (map[string]any, map[string]any) {
	runPath := firstTrimmedStr(trial["run_path"])
	runView := meta.companionRuns[runPath]
	if len(runView) == 0 && runPath != "" {
		if resolved := resolveCompanionPath(runPath, meta.baseDir); resolved != "" {
			if abs, err := evidence.ResolvePath(resolved); err == nil {
				runView = meta.companionRuns[abs]
			}
		}
	}
	var inputsDoc map[string]any
	if len(runView) == 0 || meta.reasoningMode == "" {
		inputsDoc = readRunInputsMeta(trial["run_path"], meta.baseDir)
	}
	return runView, inputsDoc
}

func resolveTrialEngineAndBackend(
	trial, runView, inputsDoc map[string]any,
	meta reportImportMeta,
) (engine, backend, suite, bundleVer, scorerVer string) {
	rvEng := asMap(asMap(runView["profile"])["engine"])
	inEng := asMap(asMap(inputsDoc["config"])["engine"])
	engine = normalizeEvidenceEngine(
		trial["engine_family"], rvEng["family"], rvEng["adapter"],
		inEng["family"], inEng["adapter"], trial["engine"],
	)
	if engine == "" {
		return "", "", "", "", ""
	}
	backendRaw := trial["backend"]
	if !isTruthyAny(backendRaw) {
		backendRaw = rvEng["backend"]
	}
	if !isTruthyAny(backendRaw) {
		backendRaw = inEng["backend"]
	}
	backend = resolveEvidenceBackend(backendRaw, engine)

	facets := asMap(runView["facets"])
	labelRaw := facets["bundle_label"]
	inBnd := asMap(inputsDoc["bundle"])
	suiteRaw := labelRaw
	if !isTruthyAny(suiteRaw) {
		suiteRaw = inBnd["bundle_id"]
	}
	if !isTruthyAny(suiteRaw) {
		suiteRaw = trial["suite"]
	}
	if !isTruthyAny(suiteRaw) {
		suiteRaw = meta.suite
	}
	suite, labelVer := EvidenceSuiteVersion(firstTrimmedStr(suiteRaw))
	if suite == "" {
		return engine, backend, "", "", ""
	}
	bundleVer = firstTrimmedStr(
		trial["bundle_version"], inBnd["version"], labelVer,
		meta.bundleVersion, defaultBundleVersion(suite),
	)
	scorerVer = firstTrimmedStr(
		trial["scorer_version"], facets["scorer_version"],
		readRunScorerVersion(trial["run_path"], meta.baseDir),
		meta.scorerVersion, defaultEvidenceScorerVersion,
	)
	return engine, backend, suite, bundleVer, scorerVer
}
