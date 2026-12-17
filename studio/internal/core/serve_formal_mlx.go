package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/inferyard"
	"os"
	"strconv"
	"strings"
)

func standalonePlanFilename(formal bool) string {
	if formal {
		return "serve-plan-formal.json"
	}
	return "serve-plan.json"
}

func parsePreparedServePlanDoc(doc map[string]any) (inferyard.ServePlan, bool, error) {
	if len(doc) == 0 {
		return inferyard.ServePlan{}, false, nil
	}
	clean := make(map[string]any, len(doc))
	for k, v := range doc {
		if k == "plan_path" {
			continue
		}
		clean[k] = v
	}
	if len(clean) == 0 {
		return inferyard.ServePlan{}, false, nil
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return inferyard.ServePlan{}, true, err
	}
	plan, err := inferyard.ParseServePlan(raw)
	if err != nil {
		return inferyard.ServePlan{}, true, err
	}
	return plan, true, nil
}

func isFormalMLXArgs(args []string) bool {
	return preparation.IsFormalMLXStartupArgs(args)
}

func formalMLXScriptPath(args []string) string {
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if tok == "-m" {
				return ""
			}
			continue
		}
		norm := strings.ReplaceAll(tok, "\\", "/")
		if norm == "mlx_server.py" || strings.HasSuffix(norm, "/mlx_server.py") {
			return tok
		}
		return ""
	}
	return ""
}

func prepareStandaloneFormalMLXArgs(family string, formal bool, args []string) ([]string, *ApiError) {
	if !formal || strings.TrimSpace(family) != "mlx-lm" {
		return args, nil
	}
	cleaned, err := preparation.PrepareFormalMLXExtraArgs(args)
	if err != nil {
		return nil, servePrepareErrorToAPI(context.Background(), err)
	}
	return cleaned, nil
}

func cachedMLXPlanValid(plan inferyard.ServePlan, formal bool) bool {
	if len(plan.Argv) < 2 {
		return false
	}
	args := plan.Argv[1:]
	if formal {
		if !isFormalMLXArgs(args) {
			return false
		}
		scriptPath := formalMLXScriptPath(args)
		if scriptPath == "" {
			return false
		}
		if info, err := os.Stat(scriptPath); err != nil || !info.Mode().IsRegular() {
			return false
		}
		if plan.ContextSize <= 0 || plan.ContextSize > preparation.MaxGenerationTokens {
			return false
		}
		obsCtx, found, err := engines.OptionalStartupArgValue(args, []string{"--max-model-len"})
		if err != nil || !found || obsCtx != strconv.FormatInt(plan.ContextSize, 10) {
			return false
		}
		if engines.ModelNeedsTiktoken(plan.ModelPath) {
			if venvDir := engines.ResolveVenvDir(plan.Argv[0], plan.WorkingDirectory); venvDir != "" && !engines.HasVenvPackage(venvDir, "tiktoken") {
				return false
			}
		}
		return evidence.ValidateFormalMLXStartupFlags(args) == nil
	}
	if isFormalMLXArgs(args) {
		return false
	}
	expected := engines.ResolveMLXStandaloneServer(plan.ModelPath, plan.Argv[0], plan.WorkingDirectory)
	if (expected.NeedsVLM && !expected.HasVLM) || (expected.NeedsTiktoken && expected.HasVenv && !expected.HasTiktoken) {
		return false
	}
	return engines.MLXArgsUseVLMServer(args) == (expected.Module == "mlx_vlm.server")
}
