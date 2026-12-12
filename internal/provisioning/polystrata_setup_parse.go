package provisioning

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// psSetupLine is one stripped text-mode setup.py line plus the parser state it is read in.
type psSetupLine struct {
	text      string
	stage     string
	step      *int
	baseStep  int
	stepTotal int
	emitter   *ProgressEmitter
}

type psSetupLineParser func(*psSetupLine) (string, *int, bool)

var psSetupLineParsers = []psSetupLineParser{
	psParseStepHeader, psParseSizedDownload, psParseUnsizedDownload, psParseCMakePercent,
	psParseNinjaStep, psParseModelVerify, psParseInstallerLine, psParseGenericSetupLine,
}

// ParsePolystrataSetupLine parses one text-mode setup.py output line into ProgressEmitter events.
func ParsePolystrataSetupLine(line, currentStage string, currentStep *int, emitter *ProgressEmitter) (string, *int) {
	stripped := strings.TrimSpace(line)
	if stripped == "" {
		return currentStage, currentStep
	}
	ln := &psSetupLine{text: stripped, stage: currentStage, step: currentStep, baseStep: 3, stepTotal: 4, emitter: emitter}
	if currentStep != nil && *currentStep >= 4 {
		ln.baseStep = 4
	}
	for _, parse := range psSetupLineParsers {
		if stage, step, ok := parse(ln); ok {
			return stage, step
		}
	}
	return currentStage, currentStep
}

func psParseStepHeader(ln *psSetupLine) (string, *int, bool) {
	m := psStepRE.FindStringSubmatch(ln.text)
	if len(m) != 3 {
		return "", nil, false
	}
	stepNum, _ := strconv.Atoi(m[1])
	title := strings.TrimSpace(m[2])
	low := strings.ToLower(title)
	isModelDL := stepNum == 5 || (strings.Contains(low, "download") && (stepNum >= 5 || strings.Contains(low, "model")))
	nextStage, outer := "setup_engine", 3
	if isModelDL {
		nextStage, outer = "downloading_model", 4
	} else if stepNum >= 6 || ln.stage == "downloading_model" || ln.stage == "verifying" || ln.baseStep >= 4 {
		nextStage, outer = "verifying", 4
	}
	ln.emitter.Emit(nextStage, 0, nil, &outer, &ln.stepTotal, nil, fmt.Sprintf("Step %d: %s", stepNum, title), true)
	return nextStage, &outer, true
}

func psParseSizedDownload(ln *psSetupLine) (string, *int, bool) {
	m := psDownloadLineRE.FindStringSubmatch(ln.text)
	if len(m) != 6 {
		return "", nil, false
	}
	mult := psUnitMultipliers[strings.ToLower(m[4])]
	haveVal, _ := strconv.ParseFloat(m[2], 64)
	totVal, _ := strconv.ParseFloat(m[3], 64)
	pctVal, _ := strconv.ParseFloat(m[5], 64)
	have, rawTot := int64(haveVal*mult), int64(totVal*mult)
	var totPtr *int64
	if rawTot > 0 {
		totPtr = &rawTot
	}
	dlStage, outer := "setup_engine", 3
	if ln.stage == "downloading_model" || ln.baseStep >= 4 {
		dlStage, outer = "downloading_model", 4
	}
	ln.emitter.Emit(dlStage, have, totPtr, &outer, &ln.stepTotal, &pctVal, strings.TrimSpace(m[1]), false)
	return dlStage, &outer, true
}

func psParseUnsizedDownload(ln *psSetupLine) (string, *int, bool) {
	if ln.baseStep < 4 {
		return "", nil, false
	}
	m := psDownloadUnkRE.FindStringSubmatch(ln.text)
	if len(m) != 4 {
		return "", nil, false
	}
	label := strings.TrimSpace(m[1])
	if psNonDownloadLbls[strings.ToLower(label)] {
		return "", nil, false
	}
	haveVal, _ := strconv.ParseFloat(m[2], 64)
	have := int64(haveVal * psUnitMultipliers[strings.ToLower(m[3])])
	s4 := 4
	ln.emitter.Emit("downloading_model", have, nil, &s4, &ln.stepTotal, nil, label, false)
	return "downloading_model", &s4, true
}

// buildStage keeps a build progress line in the current stage once past the engine step.
func (ln *psSetupLine) buildStage() string {
	if ln.baseStep >= 4 {
		return ln.stage
	}
	return "setup_engine"
}

func psParseCMakePercent(ln *psSetupLine) (string, *int, bool) {
	m := psCMakePctRE.FindStringSubmatch(ln.text)
	if len(m) != 3 {
		return "", nil, false
	}
	stage := ln.buildStage()
	pct, _ := strconv.ParseFloat(m[1], 64)
	ln.emitter.Emit(stage, 0, nil, &ln.baseStep, &ln.stepTotal, &pct, firstNonEmpty(strings.TrimSpace(m[2]), ln.text), false)
	return stage, &ln.baseStep, true
}

func psParseNinjaStep(ln *psSetupLine) (string, *int, bool) {
	m := psNinjaStepRE.FindStringSubmatch(ln.text)
	if len(m) != 4 {
		return "", nil, false
	}
	doneN, _ := strconv.Atoi(m[1])
	totN, _ := strconv.Atoi(m[2])
	if totN <= 0 {
		return "", nil, false
	}
	stage := ln.buildStage()
	pct := (100.0 * float64(doneN)) / float64(totN)
	ln.emitter.Emit(stage, 0, nil, &ln.baseStep, &ln.stepTotal, &pct, firstNonEmpty(strings.TrimSpace(m[3]), ln.text), false)
	return stage, &ln.baseStep, true
}

func psParseModelVerify(ln *psSetupLine) (string, *int, bool) {
	if ln.stage != "downloading_model" {
		return "", nil, false
	}
	low := strings.ToLower(ln.text)
	if !strings.HasPrefix(low, "checking ") && !strings.HasPrefix(low, "verifying ") && !strings.Contains(low, "sha-256") && !strings.Contains(low, "sha256") {
		return "", nil, false
	}
	s4 := 4
	ln.emitter.Emit("verifying", 0, nil, &s4, &ln.stepTotal, nil, ln.text, true)
	return "verifying", &s4, true
}

// psParseInstallerLine turns uv / pip milestones during setup_engine into in-phase package progress.
func psParseInstallerLine(ln *psSetupLine) (string, *int, bool) {
	if ln.stage != "setup_engine" {
		return "", nil, false
	}
	u := ln.emitter.feedInstaller(ln.text)
	if u.Kind != InstallerLineProgress {
		return "", nil, false
	}
	ln.emitter.Emit(ln.stage, 0, nil, &ln.baseStep, &ln.stepTotal, u.Percent, u.Detail, false)
	return ln.stage, &ln.baseStep, true
}

func psParseGenericSetupLine(ln *psSetupLine) (string, *int, bool) {
	if ln.stage != "setup_engine" && ln.stage != "verifying" {
		return "", nil, false
	}
	if !strings.ContainsFunc(ln.text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return "", nil, false
	}
	ln.emitter.Emit(ln.stage, 0, nil, &ln.baseStep, &ln.stepTotal, nil, ln.text, false)
	return ln.stage, &ln.baseStep, true
}
