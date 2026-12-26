package tuning

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/fileio"
	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
)

type ModelSecurityBlockedError struct {
	Report  modelguard.Report
	Message string
}

func (e *ModelSecurityBlockedError) Error() string {
	if e == nil {
		return modelguard.ErrorCodeBlocked
	}
	return fmt.Sprintf("%s: %s", modelguard.ErrorCodeBlocked, cmp.Or(strings.TrimSpace(e.Message), "model blocked by security check"))
}

func (e *ModelSecurityBlockedError) PreparationReason() string { return modelguard.ErrorCodeBlocked }
func (e *ModelSecurityBlockedError) PreparationCode() int      { return 2 }
func (e *ModelSecurityBlockedError) PreparationDetails() map[string]any {
	if e == nil {
		return nil
	}
	return map[string]any{
		"security_report": e.Report.ToMap(),
		"message":         cmp.Or(strings.TrimSpace(e.Message), "model blocked by security check"),
	}
}

func tuningSecurityBlockedResult(err error) (AutoTuneResult, error) {
	return AutoTuneResult{
		Outcome:   "failed",
		ErrorCode: modelguard.ErrorCodeBlocked,
		Message:   err.Error(),
	}, err
}

func enforceTuningModelSecurity(ctx context.Context, modelPath, modelName string, allowUnsafe bool) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	trimmed := strings.TrimSpace(modelPath)
	if trimmed == "" {
		return nil
	}
	rep, err := modelguard.InspectLocalModel(ctx, modelguard.LocalInspectRequest{
		ModelPath: trimmed,
		ModelName: modelName,
	}, modelguard.ActivePolicy())
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		logging.Component("tuning").Warn("inspect_tuning_model_failed", slog.String("path", trimmed), slog.String("error", err.Error()))
		return nil
	}
	if !rep.Blocked() {
		return nil
	}
	if rep.HasAdvisoryBlock() || !allowUnsafe {
		msg := "model blocked by security check"
		if f, ok := rep.PrimaryFinding(); ok && f.Title != "" {
			msg = f.Title
		}
		return &ModelSecurityBlockedError{Report: rep, Message: msg}
	}
	logging.Component("tuning").Warn("tuning_model_security_override",
		slog.String("path", trimmed),
		slog.String("model", rep.ModelName),
		slog.String("verdict", string(rep.Verdict)),
	)
	return nil
}

func extractModelPathsFromLaunchArgs(args []string) []string {
	var paths []string
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p != "" && !strings.HasPrefix(p, "-") && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	valueFlags := []string{"-m", "--model", "--model-dir", "--draft-model", "-md", "--pack"}
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "serve" && i+1 < len(args) {
			add(args[i+1])
			continue
		}
		if slices.Contains(valueFlags, tok) {
			if i+1 < len(args) {
				add(args[i+1])
				i++
			}
			continue
		}
		for _, fl := range valueFlags {
			if rest, ok := strings.CutPrefix(tok, fl+"="); ok {
				add(rest)
				break
			}
		}
	}
	return paths
}

func enforceTuningArgsModelSecurity(ctx context.Context, args []string, allowUnsafe bool) error {
	for _, mp := range extractModelPathsFromLaunchArgs(args) {
		if err := enforceTuningModelSecurity(ctx, mp, "", allowUnsafe); err != nil {
			return err
		}
	}
	return nil
}

func checkCLITuneEntry(ctx context.Context, req CLITuneRequest) (context.Context, *AutoTuneResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		res := AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}
		return ctx, &res, nil
	}
	if err := enforceTuningModelSecurity(ctx, req.ModelPath, req.ServedModel, req.Options.AllowUnsafeModel); err != nil {
		res, rErr := tuningSecurityBlockedResult(err)
		return ctx, &res, rErr
	}
	return ctx, nil, nil
}

func checkProbeEntry(ctx context.Context, spec cliServerProbeSpec) (context.Context, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return ctx, ctx.Err()
	}
	if err := enforceTuningArgsModelSecurity(ctx, spec.LaunchArgs, spec.AllowUnsafeModel); err != nil {
		return ctx, err
	}
	return ctx, nil
}

func enforceStrataConfigModelSecurity(ctx context.Context, configPath string, allowUnsafe bool) error {
	clean := strings.TrimSpace(configPath)
	if clean == "" || !fileio.IsRegularFile(clean) {
		return nil
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		logging.Component("tuning").Warn("read_strata_config_failed", slog.String("path", clean), slog.String("error", err.Error()))
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	baseDir := filepath.Dir(clean)
	var candidates []string
	addCand := func(rawVal string) {
		v := strings.TrimSpace(rawVal)
		if v == "" {
			return
		}
		if !filepath.IsAbs(v) {
			joined := filepath.Join(baseDir, v)
			if _, sErr := os.Stat(joined); sErr == nil {
				v = joined
			}
		}
		if !slices.Contains(candidates, v) {
			candidates = append(candidates, v)
		}
	}
	for _, key := range []string{"pack", "model", "model_path", "model_dir", "gguf", "weights", "tokenizer"} {
		if s, ok := doc[key].(string); ok {
			addCand(s)
		}
	}
	if rawArgs, ok := doc["args"].([]any); ok {
		strArgs := make([]string, 0, len(rawArgs))
		for _, a := range rawArgs {
			if s, ok := a.(string); ok {
				strArgs = append(strArgs, s)
			}
		}
		for _, p := range extractModelPathsFromLaunchArgs(strArgs) {
			addCand(p)
		}
	}
	for _, cand := range candidates {
		if err := enforceTuningModelSecurity(ctx, cand, "", allowUnsafe); err != nil {
			return err
		}
	}
	return nil
}
