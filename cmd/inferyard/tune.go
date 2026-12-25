package main

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/tuning"
)

var (
	tuneGoalRoomRe = regexp.MustCompile(`^room:[1-9][0-9]{0,7}$`)
	tuneSlugRe     = regexp.MustCompile(`[^a-z0-9]+`)
)

func init() {
	registerCmds(map[string]func([]string) int{
		"tune": handleTune,
	})
}

func handleTune(args []string) int {
	builtins := map[string]func([]string) int{
		"strata":    handleTuneStrata,
		"splash":    handleTuneSplash,
		"llama-cpp": handleTuneCLIFamily("llama-cpp"),
		"mlx-lm":    handleTuneCLIFamily("mlx-lm"),
		"vllm":      handleTuneCLIFamily("vllm"),
	}
	supportedList := "strata|splash|llama-cpp|mlx-lm|vllm"
	if ext := tuning.ExternalTuneStrategyFamilies(); len(ext) > 0 {
		supportedList += "|" + strings.Join(ext, "|")
	}
	if len(args) == 0 {
		return emitArgumentError("tune", "expected subcommand: "+supportedList)
	}
	if isHelpArg(args[0]) {
		_, _ = fmt.Fprintf(os.Stdout, "usage: inferyard tune <%s> [options]\n", supportedList)
		return exitOK
	}
	if fn, ok := builtins[args[0]]; ok {
		return fn(args[1:])
	}
	fam := engine.CanonicalID(args[0])
	if spec, ok := tuning.AutoTuneSpecFor(fam); ok && spec.Supported && !spec.UsesOverlayConfig {
		return handleTuneCLIFamily(fam)(args[1:])
	}
	return emitArgumentError("tune", "unknown subcommand: "+args[0])
}

func detectedEngineToInstMap(c engines.DetectedEngine) map[string]any {
	inst := map[string]any{
		"family":            c.Family,
		"executable":        c.Executable,
		"working_directory": c.WorkingDirectory,
		"runtime_roots":     c.RuntimeRoots,
		"environment":       map[string]any{},
	}
	if c.DataDir != nil && *c.DataDir != "" {
		inst["data_dir"] = *c.DataDir
	}
	return inst
}

func tuneConfigSlug(raw string) string {
	base := filepath.Base(strings.TrimSpace(raw))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	slug := strings.Trim(tuneSlugRe.ReplaceAllString(strings.ToLower(base), "-"), "-")
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "-")
	}
	return cmp.Or(slug, "model")
}

func formatElapsedBracket(sec float64) string {
	if sec < 60 {
		return fmt.Sprintf("[%2ds]", int(math.Round(sec)))
	}
	return fmt.Sprintf("[%2dm]", int(math.Round(sec/60.0)))
}

func printAutoTuneProgress(w io.Writer, p tuning.AutoTuneProgress) {
	parts := []string{formatElapsedBracket(p.ElapsedSeconds)}
	if p.Step > 0 && p.TotalSteps > 0 {
		parts = append(parts, fmt.Sprintf("(%d/%d)", p.Step, p.TotalSteps))
	}
	if p.Phase != "" {
		parts = append(parts, p.Phase)
	}
	if p.CurrentArm != "" {
		parts = append(parts, "arm="+p.CurrentArm)
	}
	if p.BestGainPct != nil {
		parts = append(parts, fmt.Sprintf("best=%+.1f%%", *p.BestGainPct))
	}
	if p.Message != "" {
		parts = append(parts, "-", p.Message)
	}
	_, _ = fmt.Fprintln(w, strings.Join(parts, " "))
}
