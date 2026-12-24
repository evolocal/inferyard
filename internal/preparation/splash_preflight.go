package preparation

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/fileio"
	"inferyard/internal/provisioning"
	"inferyard/internal/tuning"
)

const (
	splashPLEEmbeddedMissingReason   = "splash_ple_embedded_missing"
	splashDraftSnapshotMissingReason = "splash_draft_snapshot_missing"
	splashModelBaseNameFallbackLabel = "model"
)

// splashDefaultDraftAvailable is test-injectable while defaulting to the offline HF Hub cache check.
var splashDefaultDraftAvailable = tuning.SplashDefaultDraftAvailable

// preflightSplashModel rejects GGUF models Splash cannot start before any process is launched:
//   - qwen4exp GGUFs must embed per_layer_token_embd.weight (single file or split shard);
//   - qwen4exp GGUFs without an explicit --draft-model need the default DFlash2 draft snapshot
//     in the local Hub cache because Splash launches offline by default.
//
// Standalone PLE companion models (e.g. Fable5) and shard-local PLE GGUFs are handled separately:
// only embedded tensors are accepted for Splash.
func preflightSplashModel(ctx context.Context, modelPath string, extraArgs []string, instEnv map[string]string) error {
	if !fileio.IsRegularFile(modelPath) || !config.IsGGUFPath(modelPath) {
		return nil
	}
	md, err := config.ReadGGUFMetadataContext(ctx, modelPath)
	if err != nil {
		if cerr, ok := unwrapContextErr(ctx, err); ok {
			return cerr
		}
		return provisioning.NewPrepError("invalid_or_unreadable_gguf", 2, nil)
	}
	arch := strings.ToLower(strings.TrimSpace(strVal(md["general.architecture"])))
	if arch != "qwen4exp" {
		return nil
	}
	hasPLE, err := tuning.SplashGGUFHasEmbeddedPLE(ctx, modelPath)
	if err != nil {
		if cerr, ok := unwrapContextErr(ctx, err); ok {
			return cerr
		}
		return provisioning.NewPrepError("invalid_or_unreadable_gguf", 2, map[string]any{
			"detail": fmt.Sprintf("unable to read GGUF tensors from %s: %v", splashModelLabel(modelPath), err),
		})
	}
	if !hasPLE {
		return provisioning.NewPrepError(splashPLEEmbeddedMissingReason, 2, map[string]any{
			"detail": fmt.Sprintf("%s does not embed %s; Splash cannot use a standalone PLE companion GGUF (e.g. Fable5, Qwen4-35B-A3B-Fable-5). Use llama.cpp or Strata instead, or provide an embedded-PLE split GGUF whose last shard carries %s.", splashModelLabel(modelPath), tuning.SplashPLETensorName, tuning.SplashPLETensorName),
		})
	}
	if splashHasExplicitDraftFlag(extraArgs) {
		return nil
	}
	if !splashDefaultDraftAvailable(instEnv) {
		return provisioning.NewPrepError(splashDraftSnapshotMissingReason, 2, map[string]any{
			"detail": fmt.Sprintf("%s requires Splash's default DFlash2 draft %s (or former RadixArk/Qwen4-35B-A3B-Dflash2), but the effective local Hugging Face Hub cache has no complete refs/main-referenced snapshot (non-empty config.json and *.safetensors). Download that snapshot first or pass --draft-model.", splashModelLabel(modelPath), tuning.SplashDefaultDraftRepo),
		})
	}
	return nil
}

func splashModelLabel(modelPath string) string {
	if base := strings.TrimSpace(filepath.Base(modelPath)); base != "" && base != "." && base != string(filepath.Separator) {
		return base
	}
	return splashModelBaseNameFallbackLabel
}

func splashHasExplicitDraftFlag(extraArgs []string) bool {
	for _, tok := range extraArgs {
		t := strings.TrimSpace(tok)
		if t == "--draft-model" || strings.HasPrefix(t, "--draft-model=") {
			return true
		}
	}
	return false
}
