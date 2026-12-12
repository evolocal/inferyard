package provisioning

import (
	"encoding/json"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/config"
)

var (
	psANSIRE = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	psLogRedactions = []struct {
		re   *regexp.Regexp
		repl string
	}{
		{regexp.MustCompile(`(?i)(https?://)([^/\s@]+@)`), "${1}[REDACTED]@"},
		{regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{6,}`), "${1} [REDACTED]"},
		{regexp.MustCompile(`\b(?:hf_|gh[pousr]_|github_pat_|sk-)[A-Za-z0-9_-]{8,}`), "[REDACTED]"},
		{regexp.MustCompile(`(?i)(--api-key(?:\s+|=))([^\s"']+)`), "${1}[REDACTED]"},
		{regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|hf[_-]?token|token)\s*[:=]\s*([^\s,;"']{6,})`), "${1}=[REDACTED]"},
	}
	psStepRE          = regexp.MustCompile(`(?i)^===\s*Step\s+(\d+)\s*:\s*(.+?)\s*===$`)
	psDownloadLineRE  = regexp.MustCompile(`(?i)^\s*(.+?):\s*([0-9]+(?:\.[0-9]+)?)\s*/\s*([0-9]+(?:\.[0-9]+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*\(([0-9]+(?:\.[0-9]+)?)%\)`)
	psDownloadUnkRE   = regexp.MustCompile(`(?i)^\s*(.+?):\s*([0-9]+(?:\.[0-9]+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*$`)
	psCMakePctRE      = regexp.MustCompile(`^\[\s*(\d{1,3})%\]\s*(.*)$`)
	psNinjaStepRE     = regexp.MustCompile(`^\[(\d+)/(\d+)\]\s*(.*)$`)
	psNonDownloadLbls = map[string]bool{"memory": true, "ram": true, "vram": true, "disk": true, "free": true, "available": true, "total": true, "size": true}
	psUnitMultipliers = map[string]float64{"kb": 1e3, "kib": 1024, "mb": 1e6, "mib": 1024 * 1024, "gb": 1e9, "gib": 1024 * 1024 * 1024}
)

// SanitizePolystrataLogLine strips ANSI escapes, control chars, and credentials.
func SanitizePolystrataLogLine(line string) string {
	cleaned := psANSIRE.ReplaceAllString(line, "")
	for _, r := range psLogRedactions {
		cleaned = r.re.ReplaceAllString(cleaned, r.repl)
	}
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if r == '\t' || (r >= 32 && r != 127) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// PolystrataJSONLParseResult holds the parsed result of one `setup.py --output jsonl` line.
type PolystrataJSONLParseResult struct {
	Stage       string
	Step        *int
	Matched     bool
	ErrorDetail string
	ErrorMeta   map[string]any
	RunConfig   string
}

func psAsNonNegInt(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && x >= 0 {
			return int64(x), true
		}
	case int64:
		return x, x >= 0
	case int:
		return int64(x), x >= 0
	}
	return 0, false
}

func psFirstJSONInt(m map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		if n, ok := psAsNonNegInt(m[k]); ok {
			return n, true
		}
	}
	return 0, false
}

func psFirstJSONText(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// ParsePolystrataSetupJSONLLine parses one `setup.py --output jsonl` line.
func ParsePolystrataSetupJSONLLine(line, currentStage string, currentStep *int, emitter *ProgressEmitter, stepTotal int) PolystrataJSONLParseResult {
	if stepTotal <= 0 {
		stepTotal = 3
	}
	stripped := strings.TrimSpace(line)
	if !strings.HasPrefix(stripped, "{") {
		return PolystrataJSONLParseResult{Stage: currentStage, Step: currentStep}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(stripped), &payload); err != nil || payload == nil {
		return PolystrataJSONLParseResult{Stage: currentStage, Step: currentStep}
	}
	evRaw, ok := payload["event"].(string)
	if !ok {
		return PolystrataJSONLParseResult{Stage: currentStage, Step: currentStep}
	}
	switch strings.ToLower(strings.TrimSpace(evRaw)) {
	case "progress":
		done, _ := psFirstJSONInt(payload, "done_bytes", "done")
		var totPtr *int64
		var pctPtr *float64
		if rawTot, ok := psFirstJSONInt(payload, "total_bytes", "total"); ok && rawTot > 0 {
			totPtr = &rawTot
			p := math.Min(100.0, (100.0*float64(done))/float64(rawTot))
			pctPtr = &p
		}
		cur := 2
		if currentStep != nil && *currentStep > 2 {
			cur = *currentStep
		}
		dlStep := min(stepTotal, cur)
		emitter.Emit("downloading_model", done, totPtr, &dlStep, &stepTotal, pctPtr, psFirstJSONText(payload, "label", "detail", "file"), false)
		return PolystrataJSONLParseResult{Stage: "downloading_model", Step: &dlStep, Matched: true}
	case "step":
		title := psFirstJSONText(payload, "title", "detail", "message", "name")
		low := strings.ToLower(title)
		nextStage, nextStep := "setup_engine", min(stepTotal, 2)
		if strings.Contains(low, "download") || strings.Contains(low, "model") || strings.Contains(low, "pack") {
			nextStage, nextStep = "downloading_model", min(stepTotal, 2)
		} else if strings.Contains(low, "verify") || strings.Contains(low, "config") || strings.Contains(low, "ready") {
			nextStage, nextStep = "verifying", stepTotal
		}
		emitter.Emit(nextStage, 0, nil, &nextStep, &stepTotal, nil, title, true)
		return PolystrataJSONLParseResult{Stage: nextStage, Step: &nextStep, Matched: true}
	case "error":
		msg, hint := psFirstJSONText(payload, "message", "detail", "error", "reason"), psFirstJSONText(payload, "hint", "next")
		combined := firstNonEmpty(msg, firstNonEmpty(hint, "polystrata_setup_failed"))
		if msg != "" && hint != "" {
			combined = msg + " (" + hint + ")"
		}
		meta := map[string]any{}
		if k := psFirstJSONText(payload, "kind"); k != "" {
			meta["error_kind"] = k
		}
		if p := psFirstJSONText(payload, "path"); p != "" {
			meta["path"] = p
		}
		if fb, ok := psAsNonNegInt(payload["free_bytes"]); ok {
			meta["free_bytes"] = fb
		}
		if nb, ok := psAsNonNegInt(payload["needed_bytes"]); ok {
			meta["needed_bytes"], meta["required_bytes"] = nb, nb
		}
		if len(meta) == 0 {
			meta = nil
		}
		return PolystrataJSONLParseResult{Stage: currentStage, Step: currentStep, Matched: true, ErrorDetail: combined, ErrorMeta: meta}
	case "done":
		detail := firstNonEmpty(psFirstJSONText(payload, "message", "detail", "title"), "PolyStrata setup finished")
		st := stepTotal
		emitter.Emit("verifying", 0, nil, &st, &stepTotal, nil, detail, true)
		return PolystrataJSONLParseResult{Stage: "verifying", Step: &st, Matched: true, RunConfig: psFirstJSONText(payload, "run_config")}
	case "ok", "warning":
		if d := psFirstJSONText(payload, "message", "detail", "title"); d != "" {
			emitter.Emit(currentStage, 0, nil, currentStep, &stepTotal, nil, d, false)
		}
		return PolystrataJSONLParseResult{Stage: currentStage, Step: currentStep, Matched: true}
	default:
		return PolystrataJSONLParseResult{Stage: currentStage, Step: currentStep, Matched: true}
	}
}

// MergeNoProxy merges NO_PROXY / no_proxy entries with additions, respecting `*` and deduplicating case-insensitively.
func MergeNoProxy(existingUpper, existingLower string, additions ...string) string {
	active := existingUpper
	hasLower := existingLower != ""
	if hasLower {
		active = existingLower
	}
	if strings.TrimSpace(active) == "*" {
		return "*"
	}
	var merged []string
	seen := map[string]bool{}
	addTok := func(tok string) {
		if t := strings.TrimSpace(tok); t != "" {
			if k := strings.ToLower(t); !seen[k] {
				seen[k] = true
				merged = append(merged, t)
			}
		}
	}
	for _, part := range strings.Split(existingUpper, ",") {
		if t := strings.TrimSpace(part); t != "" && !(hasLower && t == "*") {
			addTok(t)
		}
	}
	for _, part := range strings.Split(existingLower, ",") {
		addTok(part)
	}
	for _, item := range additions {
		addTok(item)
	}
	return strings.Join(merged, ",")
}

// BuildPolystrataSetupCommand constructs the PolyStrata setup.py CLI invocation.
func BuildPolystrataSetupCommand(root, venvPy, dataDir, system, family, model string, ctxSize *int, backend, modelSource, ggufPath string) []string {
	script := firstNonEmpty(config.ResolvePolystrataSetupScript(root), filepath.Join(root, "setup.py"))
	cmd := []string{venvPy, "-u", script, "--yes", "--no-start", "--data-dir", dataDir}
	for _, pair := range [][2]string{{"--family", family}, {"--model", model}, {"--source", modelSource}} {
		if pair[1] != "" {
			cmd = append(cmd, pair[0], pair[1])
		}
	}
	if ctxSize != nil {
		cmd = append(cmd, "--context", strconv.Itoa(*ctxSize))
	}
	if (backend == "cuda" || backend == "hip") && system != "Darwin" {
		cmd = append(cmd, "--backend", backend)
	}
	if ggufPath != "" {
		if system == "Darwin" {
			dir := ggufPath
			if !psIsDirPath(ggufPath) {
				dir = filepath.Dir(ggufPath)
			}
			cmd = append(cmd, "--gguf-dir", dir, "--no-download-models")
		} else {
			cmd = append(cmd, "--custom-gguf", ggufPath)
		}
	}
	return cmd
}
