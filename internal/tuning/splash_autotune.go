package tuning

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/engine"
)

const (
	splashAutoTuneSourceID   = "splash_auto"
	splashDefaultContextSize = cliDefaultContextSize
	splashDefaultBootTimeout = cliDefaultBootTimeout
	splashQuickMaxArms       = cliQuickMaxArms
	splashMemoryHeadroomGiB  = cliMemoryHeadroomGiB

	// SplashPLETensorName is the embedded per-layer PLE tensor required by Splash for qwen4exp models.
	SplashPLETensorName = "per_layer_token_embd.weight"
	// SplashDefaultDraftRepo is the Qwen4-35B-A3B DFlash2 draft Splash 1.9.1 resolves by default.
	SplashDefaultDraftRepo = "incoai/Qwen4-35B-A3B-DFlash2"
)

var splashQwen4DraftRepos = []string{
	SplashDefaultDraftRepo,
	"RadixArk/Qwen4-35B-A3B-Dflash2", // Splash 1.9.1 former draft fallback
}

var (
	splashForbiddenOverlayFlags = map[string]bool{
		"--model-dir":            true,
		"--served-model-name":    true,
		"--announce-served-name": true,
		"--host":                 true,
		"--port":                 true,
		"--model":                true,
		"--draft-model":          true,
		"--mmproj":               true,
		"--config":               true,
		"--log":                  true,
		"--log-file":             true,
		"--cache-dir":            true,
		"--persistent-cache":     true,
		"--max-cache-disk":       true,
		"--ssl-cert":             true,
		"--ssl-key":              true,
		"--tls-cert":             true,
		"--tls-key":              true,
		"--uds":                  true,
		"--socket":               true,
		"--base-path":            true,
		"--no-webui":             true,
	}

	splashBoolFlags = map[string]bool{
		"--disable-ane":          true,
		"--language-only":        true,
		"--no-webui":             true,
		"--announce-served-name": true,
		"--persistent-cache":     true,
	}

	splashValidSources = map[string]bool{
		"":                true,
		"splash_auto":     true,
		"inferyard_sweep": true,
		"manual":          true,
	}

	splashHostHardwareOnce sync.Once
	splashCachedGen        int
	splashCachedRAM        int64

	// detectSplashHostHardware is a test-injectable hook for reading Apple Silicon generation and total RAM.
	detectSplashHostHardware = defaultDetectSplashHostHardware
)

func init() {
	registerCLITuneStrategy("splash", &splashTuneStrategy{})
}

// SplashModelFacts captures fast local inspection facts about a Splash model asset and host hardware.
type SplashModelFacts struct {
	ModelPath         string `json:"model_path"`
	Format            string `json:"format"` // "gguf" | "directory"
	ModelName         string `json:"model_name,omitempty"`
	Arch              string `json:"arch,omitempty"`
	ModelSizeBytes    int64  `json:"model_size_bytes,omitempty"`
	IsMoE             bool   `json:"is_moe"`
	HasRecurrentState bool   `json:"has_recurrent_state"`
	HasPLETable       bool   `json:"has_ple_table"`
	HasVision         bool   `json:"has_vision"`
	IsQwen4           bool   `json:"is_qwen4"`
	IsMuseGlimmer     bool   `json:"is_muse_glimmer"`
	DefaultActBF16    bool   `json:"default_act_bf16"`
	HasDraftModel     bool   `json:"has_draft_model"`
	AppleSiliconGen   int    `json:"apple_silicon_gen,omitempty"`
	TotalRAMBytes     int64  `json:"total_ram_bytes,omitempty"`

	// pleTensorChecked/pleTensorPresent record whether a qwen4exp GGUF was verified to
	// actually embed the per-layer PLE tensor, so name-only traits never override it.
	pleTensorChecked bool
	pleTensorPresent bool
}

// SplashProbeResult holds throughput and peak memory readings from one Splash probe invocation.
type SplashProbeResult struct {
	DecodeTokS     float64   `json:"decode_tok_s"`
	PromptTokS     float64   `json:"prompt_tok_s,omitempty"`
	DecodeSamples  []float64 `json:"decode_samples,omitempty"`
	PromptSamples  []float64 `json:"prompt_samples,omitempty"`
	PeakMemoryMiB  float64   `json:"peak_memory_mib,omitempty"`
	BootDurationMs float64   `json:"boot_duration_ms,omitempty"`
}

// SplashProbeFunc measures Splash with the given candidate flag overrides.
type SplashProbeFunc func(ctx context.Context, req SplashTuneRequest, armName string, armArgs map[string]any, pairs int) (SplashProbeResult, error)

// SplashTuneRequest configures planning and execution of Splash auto-tuning.
type SplashTuneRequest struct {
	Executable    string
	WorkingDir    string
	ModelPath     string
	ServedModel   string
	ContextSize   int
	BaseExtraArgs []string
	Options       AutoTuneOptions
	FactsOverride *SplashModelFacts
	ProbeFn       SplashProbeFunc
}

func splashReqToCLIReq(req SplashTuneRequest) CLITuneRequest {
	cliReq := CLITuneRequest{
		Family:        "splash",
		Executable:    req.Executable,
		WorkingDir:    req.WorkingDir,
		ModelPath:     req.ModelPath,
		ServedModel:   req.ServedModel,
		ContextSize:   req.ContextSize,
		Backend:       "metal",
		System:        "Darwin",
		BaseExtraArgs: req.BaseExtraArgs,
		Options:       req.Options,
	}
	if req.FactsOverride != nil {
		cliReq.FactsOverride = req.FactsOverride
	}
	if req.ProbeFn != nil {
		fn := req.ProbeFn
		cliReq.ProbeFn = func(ctx context.Context, r CLITuneRequest, armName string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
			return fn(ctx, CLITuneRequestToSplash(r), armName, armArgs, pairs)
		}
	}
	return cliReq
}

// CLITuneRequestToSplash converts a generic CLITuneRequest into a SplashTuneRequest.
func CLITuneRequestToSplash(req CLITuneRequest) SplashTuneRequest {
	out := SplashTuneRequest{
		Executable:    req.Executable,
		WorkingDir:    req.WorkingDir,
		ModelPath:     req.ModelPath,
		ServedModel:   req.ServedModel,
		ContextSize:   req.ContextSize,
		BaseExtraArgs: req.BaseExtraArgs,
		Options:       req.Options,
	}
	switch f := req.FactsOverride.(type) {
	case *SplashModelFacts:
		out.FactsOverride = f
	case SplashModelFacts:
		cp := f
		out.FactsOverride = &cp
	}
	return out
}

func defaultDetectSplashHostHardware() (int, int64) {
	splashHostHardwareOnce.Do(func() {
		if runtime.GOOS != "darwin" {
			return
		}
		if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			if gen, ok := engine.ParseAppleSiliconGen(string(out)); ok {
				splashCachedGen = gen
			}
		}
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			if n, parseErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); parseErr == nil && n > 0 {
				splashCachedRAM = n
			}
		}
	})
	return splashCachedGen, splashCachedRAM
}

// InspectSplashModelFacts inspects a local GGUF file or MLX model directory and host hardware
// without launching Splash.
func InspectSplashModelFacts(modelPath string, baseArgs []string) (SplashModelFacts, error) {
	p := strings.TrimSpace(modelPath)
	if p == "" {
		return SplashModelFacts{}, errors.New("splash_model_path_required")
	}
	info, err := os.Stat(p)
	if err != nil {
		return SplashModelFacts{}, fmt.Errorf("inspect splash model: %w", err)
	}
	gen, totalRAM := detectSplashHostHardware()
	facts := SplashModelFacts{
		ModelPath:       p,
		HasDraftModel:   hasAnyArgFlag(baseArgs, "--draft-model"),
		AppleSiliconGen: gen,
		TotalRAMBytes:   totalRAM,
	}

	if info.IsDir() {
		if err := inspectSplashMLXDirectory(&facts, p); err != nil {
			return SplashModelFacts{}, err
		}
	} else {
		if err := inspectSplashGGUF(&facts, p, info.Size()); err != nil {
			return SplashModelFacts{}, err
		}
	}
	applySplashNamedModelTraits(&facts)
	if !facts.HasDraftModel && facts.IsQwen4 && SplashDefaultDraftAvailable(nil) {
		facts.HasDraftModel = true
	}
	return facts, nil
}

func inspectSplashGGUF(facts *SplashModelFacts, modelPath string, fileSize int64) error {
	facts.Format = "gguf"
	facts.ModelSizeBytes = sumGGUFSplitSize(modelPath, fileSize)
	baseMeta, err := config.ReadGGUFMetadata(modelPath)
	if err != nil {
		return fmt.Errorf("read GGUF metadata: %w", err)
	}
	arch := strings.TrimSpace(strOf(baseMeta["general.architecture"]))
	facts.Arch = arch
	facts.ModelName = cmp.Or(strings.TrimSpace(strOf(baseMeta["general.name"])), stripGGUFBaseName(modelPath))

	extraKeys := []string{
		"general.basename",
		"clip.has_vision_encoder",
		"clip.vision.block_count",
		"vision.block_count",
		"ple.embedding_length",
		"ple.vocab_size",
	}
	if arch != "" {
		extraKeys = append(extraKeys,
			arch+".expert_count",
			arch+".expert_used_count",
			arch+".ssm.state_size",
			arch+".ssm.conv_kernel",
			arch+".ssm.inner_size",
			arch+".ssm.time_step_rank",
			arch+".ssm.group_count",
			arch+".ple.embedding_length",
			arch+".per_layer_embedding_length",
			arch+".per_layer_input_dim",
			arch+".vision.block_count",
			arch+".vision.embedding_length",
			arch+".mm_projector_type",
		)
	}
	meta := baseMeta
	if rich, richErr := config.ReadGGUFMetadata(modelPath, extraKeys...); richErr == nil {
		meta = rich
	} else if arch != "" {
		merged := maps.Clone(baseMeta)
		for _, k := range extraKeys {
			if single, sErr := config.ReadGGUFMetadata(modelPath, k); sErr == nil {
				if v, exists := single[k]; exists {
					merged[k] = v
				}
			}
		}
		meta = merged
	}
	if facts.ModelName == "" {
		facts.ModelName = strings.TrimSpace(strOf(meta["general.basename"]))
	}

	if arch != "" {
		if n, ok := asPositiveInt64(meta[arch+".expert_count"]); ok && n > 0 {
			facts.IsMoE = true
		}
		if n, ok := asPositiveInt64(meta[arch+".expert_used_count"]); ok && n > 0 {
			facts.IsMoE = true
		}
		for _, k := range []string{arch + ".ssm.state_size", arch + ".ssm.conv_kernel", arch + ".ssm.inner_size", arch + ".ssm.time_step_rank", arch + ".ssm.group_count"} {
			if n, ok := asPositiveInt64(meta[k]); ok && n > 0 {
				facts.HasRecurrentState = true
			}
		}
		for _, k := range []string{arch + ".ple.embedding_length", arch + ".per_layer_embedding_length", arch + ".per_layer_input_dim"} {
			if n, ok := asPositiveInt64(meta[k]); ok && n > 0 {
				facts.HasPLETable = true
			}
		}
		for _, k := range []string{arch + ".vision.block_count", arch + ".vision.embedding_length"} {
			if n, ok := asPositiveInt64(meta[k]); ok && n > 0 {
				facts.HasVision = true
			}
		}
		if strings.TrimSpace(strOf(meta[arch+".mm_projector_type"])) != "" {
			facts.HasVision = true
		}
	}
	for _, k := range []string{"ple.embedding_length", "ple.vocab_size"} {
		if n, ok := asPositiveInt64(meta[k]); ok && n > 0 {
			facts.HasPLETable = true
		}
	}
	if b, ok := meta["clip.has_vision_encoder"].(bool); ok && b {
		facts.HasVision = true
	}
	if n, ok := asPositiveInt64(meta["clip.has_vision_encoder"]); ok && n > 0 {
		facts.HasVision = true
	}
	for _, k := range []string{"clip.vision.block_count", "vision.block_count"} {
		if n, ok := asPositiveInt64(meta[k]); ok && n > 0 {
			facts.HasVision = true
		}
	}
	if strings.EqualFold(arch, "qwen4exp") {
		hasPLE, pleErr := SplashGGUFHasEmbeddedPLE(context.Background(), modelPath)
		if pleErr != nil {
			return fmt.Errorf("inspect splash GGUF PLE tensor: %w", pleErr)
		}
		facts.pleTensorChecked = true
		facts.pleTensorPresent = hasPLE
		facts.HasPLETable = hasPLE
	}
	return nil
}

func inspectSplashMLXDirectory(facts *SplashModelFacts, dirPath string) error {
	dirFacts, err := inspectModelDirConfig(dirPath)
	if err != nil {
		return err
	}
	facts.Format = "directory"
	facts.ModelName = dirFacts.ModelName
	facts.Arch = dirFacts.Arch
	facts.ModelSizeBytes = dirFacts.ModelSizeBytes
	facts.IsMoE = dirFacts.IsMoE
	facts.HasRecurrentState = dirFacts.HasRecurrentState
	facts.HasPLETable = dirFacts.HasPLETable
	facts.HasVision = dirFacts.HasVision
	return nil
}

func applySplashNamedModelTraits(facts *SplashModelFacts) {
	combined := strings.ToLower(strings.Join([]string{
		facts.Arch,
		facts.ModelName,
		filepath.Base(facts.ModelPath),
	}, " "))
	normSlug := strings.Trim(reTokenSplit.ReplaceAllString(combined, "-"), "-")
	archLow := strings.ToLower(strings.TrimSpace(facts.Arch))

	if strings.Contains(archLow, "moe") || archLow == "mixtral" || archLow == "qwen3next" || archLow == "qwen3_next" {
		facts.IsMoE = true
	}

	allowPLEFromTraits := !facts.pleTensorChecked || facts.pleTensorPresent

	if strings.Contains(normSlug, "qwen4-35b-a3b") ||
		(strings.Contains(normSlug, "qwen4") && strings.Contains(normSlug, "a3b")) ||
		(archLow == "qwen4" || archLow == "qwen4moe" || archLow == "qwen4exp") {
		facts.IsQwen4 = true
		if allowPLEFromTraits {
			facts.HasPLETable = true
		}
		facts.HasRecurrentState = true
		facts.IsMoE = true
	}

	if strings.Contains(normSlug, "qwen3-8-flash-next") || strings.Contains(normSlug, "qwen38-flash-next") {
		if allowPLEFromTraits {
			facts.HasPLETable = true
		}
	}

	if strings.Contains(normSlug, "muse-glimmer") || strings.Contains(normSlug, "museglimmer") ||
		(strings.Contains(normSlug, "muse") && strings.Contains(normSlug, "glimmer")) {
		facts.IsMuseGlimmer = true
	}

	isInkling2 := strings.Contains(normSlug, "inkling-2") || strings.Contains(normSlug, "inkling2")
	if facts.IsQwen4 || facts.IsMuseGlimmer || isInkling2 {
		facts.DefaultActBF16 = true
	}

	if hasRecurrentArchMarker(facts.Arch, facts.ModelName, facts.ModelPath) {
		facts.HasRecurrentState = true
	}

	for _, pat := range []string{"clip", "vision", "multimodal", "llava", "pixtral", "internvl", "minicpmv"} {
		if strings.Contains(archLow, pat) || strings.Contains(normSlug, pat) {
			facts.HasVision = true
			break
		}
	}
	for _, tok := range strings.Split(normSlug, "-") {
		if tok == "vl" || tok == "vlm" || tok == "mmproj" {
			facts.HasVision = true
			break
		}
	}
}

func splashHubEnv(instEnv map[string]string, key string) string {
	if instEnv != nil {
		if v := strings.TrimSpace(instEnv[key]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv(key))
}

func splashExpandHome(v string) string {
	if v == "~" || strings.HasPrefix(v, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(v, "~"))
		}
	}
	return v
}

// splashHubCacheRoot returns the single effective Hugging Face Hub cache root,
// matching Splash 1.9.1: installation env > process env > ~/.cache/huggingface/hub.
func splashHubCacheRoot(instEnv map[string]string) string {
	for _, key := range []string{"HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE"} {
		if v := splashExpandHome(splashHubEnv(instEnv, key)); v != "" {
			return filepath.Clean(v)
		}
	}
	if v := splashExpandHome(splashHubEnv(instEnv, "HF_HOME")); v != "" {
		return filepath.Join(filepath.Clean(v), "hub")
	}
	if v := splashExpandHome(splashHubEnv(instEnv, "XDG_CACHE_HOME")); v != "" {
		return filepath.Join(filepath.Clean(v), "huggingface", "hub")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "huggingface", "hub")
	}
	return ""
}

func splashHexDigest40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func splashDraftRepoWhole(root, repo string) bool {
	base := filepath.Join(root, "models--"+strings.ReplaceAll(repo, "/", "--"))
	raw, err := os.ReadFile(filepath.Join(base, "refs", "main"))
	if err != nil {
		return false
	}
	commit := strings.ToLower(strings.TrimSpace(string(raw)))
	if !splashHexDigest40(commit) {
		return false
	}
	dir := filepath.Join(base, "snapshots", commit)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return false
	}
	cfg, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil || !cfg.Mode().IsRegular() || cfg.Size() <= 0 {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if !strings.HasSuffix(strings.ToLower(ent.Name()), ".safetensors") {
			continue
		}
		if st, err := os.Stat(filepath.Join(dir, ent.Name())); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			return true
		}
	}
	return false
}

// SplashDefaultDraftAvailable reports whether Splash 1.9.1 can resolve its Qwen4-35B-A3B DFlash2
// draft from the single effective Hub cache: the family draft first, then its former
// RadixArk draft, both only at the commit referenced by refs/main and only with a whole snapshot
// (non-empty config.json plus *.safetensors). It never touches the network.
func SplashDefaultDraftAvailable(instEnv map[string]string) bool {
	root := splashHubCacheRoot(instEnv)
	if root == "" {
		return false
	}
	for _, repo := range splashQwen4DraftRepos {
		if splashDraftRepoWhole(root, repo) {
			return true
		}
	}
	return false
}

// SplashGGUFHasEmbeddedPLE reports whether modelPath or any sibling shard of the same split GGUF
// contains Splash's required embedded per-layer PLE tensor.
func SplashGGUFHasEmbeddedPLE(ctx context.Context, modelPath string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cands := []string{modelPath}
	if m := reGGUFSplitPart.FindStringSubmatch(filepath.Base(modelPath)); len(m) == 4 {
		dir, prefix, total := filepath.Dir(modelPath), strings.ToLower(m[1]), m[3]
		if entries, err := os.ReadDir(dir); err == nil {
			for _, ent := range entries {
				sm := reGGUFSplitPart.FindStringSubmatch(ent.Name())
				if len(sm) != 4 || strings.ToLower(sm[1]) != prefix || sm[3] != total {
					continue
				}
				p := filepath.Join(dir, ent.Name())
				seen := false
				for _, existing := range cands {
					if existing == p {
						seen = true
						break
					}
				}
				if !seen {
					cands = append(cands, p)
				}
			}
		}
	}
	var firstErr error
	for _, cand := range cands {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		has, err := config.GGUFHasTensor(ctx, cand, SplashPLETensorName)
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if has {
			return true, nil
		}
	}
	return false, firstErr
}

func splashProbePreflight(ctx context.Context, modelPath string, baseExtraArgs []string) error {
	md, err := config.ReadGGUFMetadata(modelPath)
	if err != nil {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(strOf(md["general.architecture"])), "qwen4exp") {
		return nil
	}
	hasPLE, err := SplashGGUFHasEmbeddedPLE(ctx, modelPath)
	if err != nil {
		return fmt.Errorf("splash preflight: inspect embedded PLE tensor in %s: %w", filepath.Base(modelPath), err)
	}
	if !hasPLE {
		return fmt.Errorf("splash preflight: %s lacks embedded %s; Splash cannot load standalone PLE companion GGUFs (e.g. Fable5 / Qwen4-35B-A3B-Fable-5) — use llama.cpp or Strata, or an embedded-PLE split GGUF", filepath.Base(modelPath), SplashPLETensorName)
	}
	if hasAnyArgFlag(baseExtraArgs, "--draft-model") || SplashDefaultDraftAvailable(nil) {
		return nil
	}
	return fmt.Errorf("splash preflight: %s requires Splash's default DFlash2 draft %s (or former %s), but the local Hugging Face Hub cache has no complete refs/main-referenced snapshot (non-empty config.json and *.safetensors); download that snapshot first or pass --draft-model", filepath.Base(modelPath), SplashDefaultDraftRepo, splashQwen4DraftRepos[1])
}

// PlanSplashTune builds a model-aware and goal-aware Splash auto-tune plan without launching Splash.
func PlanSplashTune(ctx context.Context, req SplashTuneRequest) (AutoTunePlan, error) {
	return PlanCLITune(ctx, splashReqToCLIReq(req))
}

// RunSplashTune executes Splash auto-tuning against the local Splash server (or ProbeFn in tests),
// streaming AutoTuneProgress updates and returning a sanitized AutoTuneResult.
func RunSplashTune(ctx context.Context, req SplashTuneRequest, onProgress func(AutoTuneProgress)) (AutoTuneResult, error) {
	return RunCLITune(ctx, splashReqToCLIReq(req), onProgress)
}

// SanitizeSplashTuneOverlay validates a Splash auto-tune overlay, rejecting secrets,
// identity/network/model flags, and filesystem paths.
func SanitizeSplashTuneOverlay(in AutoTuneOverlay) (AutoTuneOverlay, error) {
	sanitized, err := SanitizeStrataTuneOverlay(in)
	if err != nil {
		return AutoTuneOverlay{}, err
	}
	if !splashValidSources[sanitized.Source] {
		return AutoTuneOverlay{}, fmt.Errorf("invalid splash tune source %q", sanitized.Source)
	}
	for k, v := range sanitized.Args {
		lowFlag := strings.ToLower(strings.TrimSpace(k))
		if splashForbiddenOverlayFlags[lowFlag] {
			return AutoTuneOverlay{}, fmt.Errorf("forbidden splash overlay flag %q", k)
		}
		if s, ok := v.(string); ok && isPathLikeOverlayValue(s) {
			return AutoTuneOverlay{}, fmt.Errorf("path-like value not allowed for splash overlay flag %q", k)
		}
	}
	return sanitized, nil
}

type splashTuneStrategy struct{}

func (*splashTuneStrategy) SourceID() string { return splashAutoTuneSourceID }

func (*splashTuneStrategy) SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error) {
	return SanitizeSplashTuneOverlay(ov)
}

func (*splashTuneStrategy) Plan(ctx context.Context, req CLITuneRequest) (AutoTunePlan, []cliPlannedArm, error) {
	if ctx != nil && ctx.Err() != nil {
		return AutoTunePlan{}, nil, ctx.Err()
	}

	mode := normalizeCLITuneMode(req.Options.Mode)
	goal, err := validateCLITuneGoal("Splash", req.Options.Goal)
	if err != nil {
		return AutoTunePlan{}, nil, err
	}
	use := normalizeCLITuneUse(req.Options.Use)
	roomGoal := goal == "room"

	var facts SplashModelFacts
	var hasOverride bool
	switch f := req.FactsOverride.(type) {
	case *SplashModelFacts:
		if f != nil {
			facts = *f
			hasOverride = true
		}
	case SplashModelFacts:
		facts = f
		hasOverride = true
	}

	if hasOverride {
		if facts.ModelPath == "" {
			facts.ModelPath = req.ModelPath
		}
		if !facts.HasDraftModel && hasAnyArgFlag(req.BaseExtraArgs, "--draft-model") {
			facts.HasDraftModel = true
		}
	} else {
		if _, _, err := config.CheckFamilyPlatform("splash"); err != nil {
			code, reason := platformErrorReason("Splash", err)
			return AutoTunePlan{
				Supported:         false,
				UnsupportedReason: reason,
				ErrorCode:         code,
				Mode:              mode,
				Goal:              goal,
				Use:               use,
			}, nil, nil
		}
		facts, err = InspectSplashModelFacts(req.ModelPath, req.BaseExtraArgs)
		if err != nil {
			return AutoTunePlan{}, nil, err
		}
	}

	if facts.pleTensorChecked && !facts.pleTensorPresent {
		return AutoTunePlan{}, nil, fmt.Errorf("splash preflight: %s lacks embedded %s; Splash cannot load standalone PLE companion GGUFs (e.g. Fable5 / Qwen4-35B-A3B-Fable-5) — use llama.cpp or Strata, or an embedded-PLE split GGUF", cmp.Or(filepath.Base(facts.ModelPath), "model"), SplashPLETensorName)
	}

	hasMMProj := hasAnyArgFlag(req.BaseExtraArgs, "--mmproj")
	insufficientPinRAM := facts.TotalRAMBytes > 0 && facts.ModelSizeBytes > 0 && facts.TotalRAMBytes < facts.ModelSizeBytes+splashMemoryHeadroomGiB

	var eligible []cliArmCandidate
	var skipped []AutoTunePlanSkipped

	addTry := func(name, desc, knob string, val any, class string) {
		eligible = append(eligible, cliArmCandidate{
			planned: cliPlannedArm{
				Arm: AutoTunePlanArm{
					Name:        name,
					Description: desc,
					Knob:        knob,
					Value:       val,
					AnswerClass: class,
				},
				Args: map[string]any{knob: val},
			},
			priority: splashArmPriority(name, roomGoal),
		})
	}
	addSkip := func(name, reason string) {
		skipped = append(skipped, AutoTunePlanSkipped{Name: name, Reason: reason})
	}

	// 1. kv_bf16 (--kv-format bf16, exact)
	if roomGoal {
		addSkip("kv_bf16", "increases KV memory (goal is save RAM)")
	} else {
		addTry("kv_bf16", "Keep KV cache in lossless BF16 to avoid INT8 quant/dequant overhead", "--kv-format", "bf16", "exact")
	}

	// 2. ple_memory_off (--ple-memory off, exact)
	switch {
	case !facts.HasPLETable:
		addSkip("ple_memory_off", "model has no PLE table")
	case roomGoal:
		addSkip("ple_memory_off", "loads full PLE table into RAM (goal is save RAM)")
	case insufficientPinRAM:
		addSkip("ple_memory_off", "insufficient unified memory for full PLE table")
	default:
		addTry("ple_memory_off", "Keep full PLE table resident in unified memory", "--ple-memory", "off", "exact")
	}

	// 3. ple_file_cache_on (--ple-file-cache on, exact)
	if !facts.HasPLETable {
		addSkip("ple_file_cache_on", "model has no PLE table")
	} else {
		addTry("ple_file_cache_on", "Enable OS page cache for PLE table reads", "--ple-file-cache", "on", "exact")
	}

	// 4. expert_memory_off (--expert-memory off, exact)
	switch {
	case !facts.IsMoE:
		addSkip("expert_memory_off", "dense model (no routed experts)")
	case roomGoal:
		addSkip("expert_memory_off", "pins all experts in RAM (goal is save RAM)")
	case insufficientPinRAM:
		addSkip("expert_memory_off", "insufficient unified memory to pin all experts")
	default:
		addTry("expert_memory_off", "Pin all routed MoE experts in unified memory", "--expert-memory", "off", "exact")
	}

	// 5. expert_file_cache_on (--expert-file-cache on, exact)
	if !facts.IsMoE {
		addSkip("expert_file_cache_on", "dense model (no routed experts)")
	} else {
		addTry("expert_file_cache_on", "Enable OS page cache for routed MoE expert weights", "--expert-file-cache", "on", "exact")
	}

	// 6. language_only (--language-only, exact)
	switch {
	case hasMMProj:
		addSkip("language_only", "conflicts with --mmproj")
	case !facts.HasVision:
		addSkip("language_only", "text-only model (no vision tower)")
	default:
		addTry("language_only", "Skip loading vision tower to save memory and speed up startup", "--language-only", true, "exact")
	}

	// 7. verify_rows_all (--verify-rows all, exact)
	if !facts.HasDraftModel {
		reason := "no draft model configured"
		if facts.IsQwen4 {
			reason = "no draft model configured (default " + SplashDefaultDraftRepo + " snapshot not found in local Hugging Face Hub cache)"
		}
		addSkip("verify_rows_all", reason)
	} else {
		addTry("verify_rows_all", "Verify all speculative draft rows in a single pass", "--verify-rows", "all", "exact")
	}

	// 8. activations_bf16 (--activations bf16, exact)
	switch {
	case facts.DefaultActBF16:
		addSkip("activations_bf16", "already model default (bf16)")
	case facts.AppleSiliconGen < 5:
		addSkip("activations_bf16", "requires Apple Silicon M5+")
	default:
		addTry("activations_bf16", "Use BF16 activations on Apple M5+ hardware", "--activations", "bf16", "exact")
	}

	// 9. activations_auto (--activations auto, placement)
	switch {
	case !facts.DefaultActBF16:
		addSkip("activations_auto", "already model default (auto)")
	case facts.AppleSiliconGen < 5:
		addSkip("activations_auto", "requires Apple Silicon M5+")
	case !req.Options.AllowSmallDifferences:
		addSkip("activations_auto", "requires Allow small differences")
	default:
		addTry("activations_auto", "Allow Splash auto activation precision on Apple M5+", "--activations", "auto", "placement")
	}

	// 10. disable_ane (--disable-ane, placement)
	switch {
	case facts.IsMoE:
		addSkip("disable_ane", "MoE model (ANE prefill only applies to dense FFN)")
	case !req.Options.AllowSmallDifferences:
		addSkip("disable_ane", "requires Allow small differences")
	default:
		addTry("disable_ane", "Run dense FFN prefill on Metal GPU instead of Apple Neural Engine", "--disable-ane", true, "placement")
	}

	// 11. state_format_bf16 (--state-format bf16, placement)
	switch {
	case !facts.HasRecurrentState:
		addSkip("state_format_bf16", "pure attention model (no recurrent state)")
	case !req.Options.AllowSmallDifferences:
		addSkip("state_format_bf16", "requires Allow small differences")
	default:
		addTry("state_format_bf16", "Use BF16 recurrent/SSM state precision", "--state-format", "bf16", "placement")
	}

	// 12. weights_auto (--weights auto, quality)
	if !req.Options.AllowLossy {
		addSkip("weights_auto", "requires Allow quantized tuning")
	} else {
		addTry("weights_auto", "Quantize BF16/F16 projections and LM head to Q8_0 for faster decode and lower RAM", "--weights", "auto", "quality")
	}

	// 13. kv_nvfp4 (--kv-format nvfp4, quality)
	switch {
	case !facts.IsQwen4:
		addSkip("kv_nvfp4", "Qwen4-35B-A3B only")
	case !req.Options.AllowLossy:
		addSkip("kv_nvfp4", "requires Allow quantized tuning")
	default:
		addTry("kv_nvfp4", "Use NVFP4 KV cache format on Qwen4-35B-A3B for lower memory and higher bandwidth", "--kv-format", "nvfp4", "quality")
	}

	// 14. kv_q4_muse (--kv-format q4_gs32_zpf16, quality)
	switch {
	case !facts.IsMuseGlimmer:
		addSkip("kv_q4_muse", "Muse Glimmer only")
	case !req.Options.AllowLossy:
		addSkip("kv_q4_muse", "requires Allow quantized tuning")
	default:
		addTry("kv_q4_muse", "Use Q4 KV cache format on Muse Glimmer", "--kv-format", "q4_gs32_zpf16", "quality")
	}

	planned := applyQuickModeArmBudget(mode, eligible, &skipped)
	tryArms := extractPlanArms(planned)
	estMin := estimateCLITuneMinutes(mode, len(tryArms))
	modelLabel := cmp.Or(strings.TrimSpace(req.ServedModel), facts.ModelName, stripGGUFBaseName(facts.ModelPath))

	return AutoTunePlan{
		Supported:        true,
		Model:            modelLabel,
		Mode:             mode,
		Goal:             goal,
		Use:              use,
		EstimatedMinutes: &estMin,
		Try:              tryArms,
		Skipped:          skipped,
		RawPlan: map[string]any{
			"engine_source":       splashAutoTuneSourceID,
			"format":              facts.Format,
			"arch":                facts.Arch,
			"model_size_bytes":    facts.ModelSizeBytes,
			"is_moe":              facts.IsMoE,
			"has_recurrent_state": facts.HasRecurrentState,
			"has_ple_table":       facts.HasPLETable,
			"has_vision":          facts.HasVision,
			"is_qwen4":            facts.IsQwen4,
			"is_muse_glimmer":     facts.IsMuseGlimmer,
			"default_act_bf16":    facts.DefaultActBF16,
			"has_draft_model":     facts.HasDraftModel,
			"apple_silicon_gen":   facts.AppleSiliconGen,
			"total_ram_bytes":     facts.TotalRAMBytes,
		},
	}, planned, nil
}

func splashArmPriority(name string, roomGoal bool) int {
	if roomGoal {
		order := map[string]int{
			"language_only":        1,
			"kv_nvfp4":             2,
			"kv_q4_muse":           3,
			"weights_auto":         4,
			"ple_file_cache_on":    5,
			"expert_file_cache_on": 6,
			"state_format_bf16":    7,
			"activations_auto":     8,
			"activations_bf16":     9,
			"disable_ane":          10,
			"verify_rows_all":      11,
			"kv_bf16":              12,
			"expert_memory_off":    13,
			"ple_memory_off":       14,
		}
		if p, ok := order[name]; ok {
			return p
		}
		return 99
	}
	order := map[string]int{
		"kv_bf16":              1,
		"expert_memory_off":    2,
		"ple_memory_off":       3,
		"weights_auto":         4,
		"kv_nvfp4":             5,
		"kv_q4_muse":           6,
		"activations_auto":     7,
		"activations_bf16":     8,
		"disable_ane":          9,
		"verify_rows_all":      10,
		"state_format_bf16":    11,
		"language_only":        12,
		"expert_file_cache_on": 13,
		"ple_file_cache_on":    14,
	}
	if p, ok := order[name]; ok {
		return p
	}
	return 99
}

func (*splashTuneStrategy) DefaultProbe(ctx context.Context, req CLITuneRequest, _ string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return CLITuneProbeResult{}, ctx.Err()
	}
	exe := strings.TrimSpace(req.Executable)
	if exe == "" || !isUsableExecutable(exe) {
		return CLITuneProbeResult{}, errors.New("splash_executable_not_found")
	}
	modelPath := strings.TrimSpace(req.ModelPath)
	if modelPath == "" {
		return CLITuneProbeResult{}, errors.New("splash_model_path_required")
	}
	if err := splashProbePreflight(ctx, modelPath, req.BaseExtraArgs); err != nil {
		return CLITuneProbeResult{}, err
	}

	port, err := allocateLoopbackPort()
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("allocate splash probe port: %w", err)
	}
	ctxSize := req.ContextSize
	if ctxSize <= 0 {
		ctxSize = splashDefaultContextSize
	}
	served := cmp.Or(strings.TrimSpace(req.ServedModel), stripGGUFBaseName(modelPath))

	drv, ok := engine.Lookup("splash")
	if !ok {
		return CLITuneProbeResult{}, errors.New("splash_driver_not_registered")
	}
	builder, ok := engine.As[engine.LaunchArgBuilder](drv)
	if !ok {
		return CLITuneProbeResult{}, errors.New("splash_launch_builder_unavailable")
	}

	baseLaunchArgs, err := builder.BuildLaunchArgs(engine.LaunchArgRequest{
		Executable:       exe,
		WorkingDirectory: req.WorkingDir,
		ModelPath:        modelPath,
		ServedModel:      served,
		ContextSize:      ctxSize,
		NetworkArgs:      []string{"--host", "127.0.0.1", "--port", strconv.Itoa(port)},
		System:           "Darwin",
		Backend:          "metal",
		Standalone:       false,
	})
	if err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("build splash launch args: %w", err)
	}
	launchArgs := mergeSplashCLIArgs(baseLaunchArgs, req.BaseExtraArgs, armArgs)

	bootTimeout := splashDefaultBootTimeout
	if req.Options.BootTimeoutSeconds > 0 {
		bootTimeout = time.Duration(req.Options.BootTimeoutSeconds) * time.Second
	}

	return runStandardServerProbe(ctx, cliServerProbeSpec{
		EngineLabel:   "splash",
		Executable:    exe,
		WorkingDir:    req.WorkingDir,
		LaunchArgs:    launchArgs,
		Env:           buildStandardProbeEnv(drv, map[string]string{"SPLASH_NO_TELEMETRY": "1"}),
		Port:          port,
		ReadyPaths:    []string{"/ready"},
		BootTimeout:   bootTimeout,
		ServedModel:   served,
		Use:           req.Options.Use,
		ContextSize:   ctxSize,
		Pairs:         pairs,
		Stream:        false,
		MemorySampler: sampleSplashMemoryMiB,
	})
}

// mergeSplashCLIArgs merges baseLaunchArgs with optional user BaseExtraArgs and candidate armArgs,
// deduplicating overridden flags so each flag appears at most once.
func mergeSplashCLIArgs(baseLaunchArgs, extraArgs []string, armArgs map[string]any) []string {
	return mergeCLIFlags(baseLaunchArgs, extraArgs, armArgs, splashBoolFlags, nil)
}

func sampleSplashMemoryMiB(ctx context.Context, client *http.Client, baseURL string, pid int) float64 {
	var peakMiB float64
	if body := fetchSplashEndpoint(ctx, client, baseURL+"/status"); len(body) > 0 {
		if mem := parseSplashStatusMemoryMiB(body); mem > peakMiB {
			peakMiB = mem
		}
	}
	if body := fetchSplashEndpoint(ctx, client, baseURL+"/metrics"); len(body) > 0 {
		if mem := parseSplashMetricsMemoryMiB(string(body)); mem > peakMiB {
			peakMiB = mem
		}
	}
	if peakMiB <= 0 && pid > 0 {
		if mem := sampleProcessTreeMemoryMiB(ctx, pid, false); mem > peakMiB {
			peakMiB = mem
		}
	}
	return peakMiB
}

func fetchSplashEndpoint(ctx context.Context, client *http.Client, url string) []byte {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil
	}
	return raw
}

func parseSplashStatusMemoryMiB(raw []byte) float64 {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return 0
	}
	if memActual, ok := doc["memory_actual"].(map[string]any); ok {
		if f, ok := firstFloat(memActual, "peak_bytes", "current_bytes"); ok && f > 0 {
			return f / (1024 * 1024)
		}
	}
	var maxMiB float64
	var walk func(m map[string]any, depth int)
	walk = func(m map[string]any, depth int) {
		if depth > 4 {
			return
		}
		for k, v := range m {
			low := strings.ToLower(strings.TrimSpace(k))
			if low == "disk" {
				continue
			}
			switch x := v.(type) {
			case map[string]any:
				walk(x, depth+1)
			default:
				f, ok := asFiniteFloat64(v)
				if !ok || f <= 0 {
					continue
				}
				switch low {
				case "peak_memory_bytes", "memory_bytes", "resident_bytes", "rss_bytes", "allocated_bytes":
					if mib := f / (1024 * 1024); mib > maxMiB {
						maxMiB = mib
					}
				case "peak_memory_mib", "memory_mib", "resident_mib", "rss_mib", "memory_mb":
					if f > maxMiB {
						maxMiB = f
					}
				}
			}
		}
	}
	walk(doc, 0)
	return maxMiB
}

func parseSplashMetricsMemoryMiB(raw string) float64 {
	var peakActualMiB, curActualMiB, fallbackMiB float64
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 2 {
			continue
		}
		metricName := fields[0]
		if idx := strings.IndexByte(metricName, '{'); idx >= 0 {
			metricName = metricName[:idx]
		}
		low := strings.ToLower(metricName)
		v, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		if err != nil || !isFinite(v) || v <= 0 {
			continue
		}
		mib := v / (1024 * 1024)
		switch low {
		case "splash_memory_peak_bytes":
			if mib > peakActualMiB {
				peakActualMiB = mib
			}
		case "splash_memory_current_bytes":
			if mib > curActualMiB {
				curActualMiB = mib
			}
		default:
			if strings.Contains(low, "memory_bytes") || strings.Contains(low, "resident_bytes") ||
				strings.Contains(low, "rss_bytes") || strings.Contains(low, "metal_allocated_bytes") ||
				strings.Contains(low, "metal_active_bytes") {
				if mib > fallbackMiB {
					fallbackMiB = mib
				}
			}
		}
	}
	if peakActualMiB > 0 {
		return peakActualMiB
	}
	if curActualMiB > 0 {
		return curActualMiB
	}
	return fallbackMiB
}
