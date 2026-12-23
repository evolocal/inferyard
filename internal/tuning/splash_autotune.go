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
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const (
	splashAutoTuneSourceID   = "splash_auto"
	splashDefaultContextSize = 8192
	splashDefaultBootTimeout = 180 * time.Second
	splashReadyPollInterval  = 250 * time.Millisecond
	splashQuickMaxArms       = 5
	splashSpeedMinGainPct    = 1.5
	splashRoomMinSavedPct    = 3.0
	splashRoomMinSpeedRatio  = 0.95
	splashMemoryHeadroomGiB  = int64(12) * 1024 * 1024 * 1024
	splashMaxConfigJSONBytes = 4 * 1024 * 1024
)

var (
	reGGUFSplitPart = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)
	reTokenSplit    = regexp.MustCompile(`[^a-z0-9]+`)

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

	splashAnswerClassRank = map[string]int{
		"":              0,
		"exact":         1,
		"placement":     2,
		"nonrepeatable": 3,
		"quality":       4,
	}

	splashHostHardwareOnce sync.Once
	splashCachedGen        int
	splashCachedRAM        int64

	// detectSplashHostHardware is a test-injectable hook for reading Apple Silicon generation and total RAM.
	detectSplashHostHardware = defaultDetectSplashHostHardware
)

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
		HasDraftModel:   hasSplashArgFlag(baseArgs, "--draft-model"),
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
		// Fallback to probing individual scalar keys if any custom key happened to be an array.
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
	return nil
}

func inspectSplashMLXDirectory(facts *SplashModelFacts, dirPath string) error {
	facts.Format = "directory"
	facts.ModelName = filepath.Base(dirPath)
	cfgPath := filepath.Join(dirPath, "config.json")
	cfgInfo, err := os.Stat(cfgPath)
	if err != nil {
		return fmt.Errorf("read MLX model config.json: %w", err)
	}
	if cfgInfo.Size() > splashMaxConfigJSONBytes {
		return errors.New("splash_model_config_too_large")
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return fmt.Errorf("read MLX model config.json: %w", err)
	}
	var cfg map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&cfg); err != nil || cfg == nil {
		return fmt.Errorf("parse MLX model config.json: %w", cmp.Or(err, errors.New("invalid json object")))
	}

	textCfg, _ := cfg["text_config"].(map[string]any)
	scopes := []map[string]any{cfg}
	if textCfg != nil {
		scopes = append(scopes, textCfg)
	}

	facts.Arch = firstStr(cfg, "model_type")
	if facts.Arch == "" && textCfg != nil {
		facts.Arch = firstStr(textCfg, "model_type")
	}
	if facts.Arch == "" {
		if archs, ok := cfg["architectures"].([]any); ok && len(archs) > 0 {
			facts.Arch = strings.TrimSpace(strOf(archs[0]))
		}
	}
	if name := firstStr(cfg, "name"); name != "" {
		facts.ModelName = name
	}

	// Vision detection
	if vc, ok := cfg["vision_config"].(map[string]any); ok && len(vc) > 0 {
		facts.HasVision = true
	}
	if vis, ok := cfg["visual"].(map[string]any); ok && len(vis) > 0 {
		facts.HasVision = true
	}
	if firstStr(cfg, "mm_projector_type", "vision_tower") != "" || cfg["image_token_id"] != nil {
		facts.HasVision = true
	}

	// MoE, recurrent state, and PLE table detection across root and text_config.
	for _, sc := range scopes {
		for _, k := range []string{"num_local_experts", "num_experts", "n_routed_experts", "moe_num_experts", "expert_count"} {
			if n, ok := asPositiveInt64(sc[k]); ok && n > 0 {
				facts.IsMoE = true
			}
		}
		for _, k := range []string{"linear_num_key_heads", "linear_num_value_heads", "linear_conv_kernel_dim", "ssm_state_size", "mamba_d_state"} {
			if n, ok := asPositiveInt64(sc[k]); ok && n > 0 {
				facts.HasRecurrentState = true
			}
		}
		if lt, ok := sc["layer_types"].([]any); ok {
			for _, item := range lt {
				s := strings.ToLower(strings.TrimSpace(strOf(item)))
				if strings.Contains(s, "linear") || strings.Contains(s, "mamba") ||
					strings.Contains(s, "recurrent") || strings.Contains(s, "deltanet") ||
					strings.Contains(s, "ssm") || strings.Contains(s, "gla") {
					facts.HasRecurrentState = true
					break
				}
			}
		}
		for _, k := range []string{"hidden_size_per_layer_input", "vocab_size_per_layer_input", "ple_dim", "ple_vocab_size"} {
			if n, ok := asPositiveInt64(sc[k]); ok && n > 0 {
				facts.HasPLETable = true
			}
		}
		for _, k := range []string{"per_layer_embeddings", "per_layer_input"} {
			if v, exists := sc[k]; exists && v != nil {
				switch x := v.(type) {
				case bool:
					if x {
						facts.HasPLETable = true
					}
				case map[string]any:
					if len(x) > 0 {
						facts.HasPLETable = true
					}
				default:
					if n, ok := asPositiveInt64(v); ok && n > 0 {
						facts.HasPLETable = true
					}
				}
			}
		}
	}

	// Sum safetensors weights in directory (following symlinks such as HF Hub snapshots).
	entries, err := os.ReadDir(dirPath)
	if err == nil {
		var sfTotal, fallbackTotal int64
		for _, ent := range entries {
			low := strings.ToLower(ent.Name())
			isSF := strings.HasSuffix(low, ".safetensors")
			isFallback := strings.HasSuffix(low, ".npz") || strings.HasSuffix(low, ".bin")
			if !isSF && !isFallback {
				continue
			}
			info, sErr := os.Stat(filepath.Join(dirPath, ent.Name()))
			if sErr != nil || info.IsDir() {
				continue
			}
			if isSF {
				sfTotal += info.Size()
			} else {
				fallbackTotal += info.Size()
			}
		}
		if sfTotal > 0 {
			facts.ModelSizeBytes = sfTotal
		} else {
			facts.ModelSizeBytes = fallbackTotal
		}
	}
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

	// MoE arch fallback
	if strings.Contains(archLow, "moe") || archLow == "mixtral" || archLow == "qwen3next" || archLow == "qwen3_next" {
		facts.IsMoE = true
	}

	// Qwen4-35B-A3B detection
	if strings.Contains(normSlug, "qwen4-35b-a3b") ||
		(strings.Contains(normSlug, "qwen4") && strings.Contains(normSlug, "a3b")) ||
		(archLow == "qwen4" || archLow == "qwen4moe" || archLow == "qwen4exp") {
		facts.IsQwen4 = true
		facts.HasPLETable = true
		facts.HasRecurrentState = true
		facts.IsMoE = true
	}

	// Qwen3.8-Flash-Next detection (PLE table)
	if strings.Contains(normSlug, "qwen3-8-flash-next") || strings.Contains(normSlug, "qwen38-flash-next") {
		facts.HasPLETable = true
	}

	// Muse Glimmer detection
	if strings.Contains(normSlug, "muse-glimmer") || strings.Contains(normSlug, "museglimmer") ||
		(strings.Contains(normSlug, "muse") && strings.Contains(normSlug, "glimmer")) {
		facts.IsMuseGlimmer = true
	}

	// Default --activations bf16 models (Inkling-2, Qwen4-35B-A3B, Muse Glimmer)
	isInkling2 := strings.Contains(normSlug, "inkling-2") || strings.Contains(normSlug, "inkling2")
	if facts.IsQwen4 || facts.IsMuseGlimmer || isInkling2 {
		facts.DefaultActBF16 = true
	}

	// Recurrent / hybrid / SSM / linear-attention architectures
	for _, pat := range []string{
		"qwen3next", "qwen3-next", "qwen3-5", "qwen35", "qwen3-6", "qwen36",
		"qwen4", "deltanet", "mamba", "gla", "recurrent", "rwkv", "jamba", "lfm2", "nemotron-h",
	} {
		if strings.Contains(normSlug, pat) || strings.Contains(archLow, strings.ReplaceAll(pat, "-", "_")) || strings.Contains(archLow, strings.ReplaceAll(pat, "-", "")) {
			facts.HasRecurrentState = true
			break
		}
	}

	// Vision / multimodal architecture markers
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

func sumGGUFSplitSize(modelPath string, fallback int64) int64 {
	dir := filepath.Dir(modelPath)
	base := filepath.Base(modelPath)
	m := reGGUFSplitPart.FindStringSubmatch(base)
	if len(m) != 4 {
		return fallback
	}
	prefix := strings.ToLower(m[1])
	totalTag := m[3]
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fallback
	}
	var sum int64
	for _, ent := range entries {
		sm := reGGUFSplitPart.FindStringSubmatch(ent.Name())
		if len(sm) == 4 && strings.ToLower(sm[1]) == prefix && sm[3] == totalTag {
			if info, iErr := os.Stat(filepath.Join(dir, ent.Name())); iErr == nil && !info.IsDir() {
				sum += info.Size()
			}
		}
	}
	if sum > 0 {
		return sum
	}
	return fallback
}

func stripGGUFBaseName(modelPath string) string {
	base := filepath.Base(modelPath)
	if m := reGGUFSplitPart.FindStringSubmatch(base); len(m) == 4 {
		return m[1]
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func asPositiveInt64(raw any) (int64, bool) {
	f, ok := asFiniteFloat64(raw)
	if !ok || f <= 0 {
		return 0, false
	}
	return int64(f), true
}

func hasSplashArgFlag(args []string, flag string) bool {
	for _, tok := range args {
		t := strings.TrimSpace(tok)
		if t == flag || strings.HasPrefix(t, flag+"=") {
			return true
		}
	}
	return false
}

func normalizeSplashMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "thorough") {
		return "thorough"
	}
	return "quick"
}

func normalizeSplashUse(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "coding") {
		return "coding"
	}
	return "chat"
}

func normalizeSplashGoal(raw string) string {
	g := strings.ToLower(strings.TrimSpace(raw))
	if g == "" {
		return "speed"
	}
	return g
}

func validateSplashGoal(raw string) (string, error) {
	g := normalizeSplashGoal(raw)
	if g != "speed" && g != "room" {
		return "", errors.New("unsupported Splash tune goal: use speed or room")
	}
	return g, nil
}

func isRoomGoal(goal string) bool {
	return normalizeSplashGoal(goal) == "room"
}

type splashArmCandidate struct {
	arm      AutoTunePlanArm
	priority int
}

// PlanSplashTune builds a model-aware and goal-aware Splash auto-tune plan without launching Splash.
func PlanSplashTune(ctx context.Context, req SplashTuneRequest) (AutoTunePlan, error) {
	if ctx != nil && ctx.Err() != nil {
		return AutoTunePlan{}, ctx.Err()
	}

	mode := normalizeSplashMode(req.Options.Mode)
	goal, err := validateSplashGoal(req.Options.Goal)
	if err != nil {
		return AutoTunePlan{}, err
	}
	use := normalizeSplashUse(req.Options.Use)
	roomGoal := isRoomGoal(goal)

	var facts SplashModelFacts
	if req.FactsOverride != nil {
		facts = *req.FactsOverride
		if facts.ModelPath == "" {
			facts.ModelPath = req.ModelPath
		}
		if !facts.HasDraftModel && hasSplashArgFlag(req.BaseExtraArgs, "--draft-model") {
			facts.HasDraftModel = true
		}
	} else {
		if _, _, err := config.CheckFamilyPlatform("splash"); err != nil {
			code, reason := splashPlatformErrorReason(err)
			return AutoTunePlan{
				Supported:         false,
				UnsupportedReason: reason,
				ErrorCode:         code,
				Mode:              mode,
				Goal:              goal,
				Use:               use,
			}, nil
		}
		var err error
		facts, err = InspectSplashModelFacts(req.ModelPath, req.BaseExtraArgs)
		if err != nil {
			return AutoTunePlan{}, err
		}
	}

	hasMMProj := hasSplashArgFlag(req.BaseExtraArgs, "--mmproj")
	insufficientPinRAM := facts.TotalRAMBytes > 0 && facts.ModelSizeBytes > 0 && facts.TotalRAMBytes < facts.ModelSizeBytes+splashMemoryHeadroomGiB

	var eligible []splashArmCandidate
	var skipped []AutoTunePlanSkipped

	addTry := func(name, desc, knob string, val any, class string) {
		eligible = append(eligible, splashArmCandidate{
			arm: AutoTunePlanArm{
				Name:        name,
				Description: desc,
				Knob:        knob,
				Value:       val,
				AnswerClass: class,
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
		addSkip("verify_rows_all", "no draft model configured")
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

	// Quick mode: prioritize top 5 goal-aligned arms and explain remaining arms.
	if mode == "quick" && len(eligible) > splashQuickMaxArms {
		slices.SortStableFunc(eligible, func(a, b splashArmCandidate) int {
			return cmp.Compare(a.priority, b.priority)
		})
		for _, extra := range eligible[splashQuickMaxArms:] {
			addSkip(extra.arm.Name, "quick mode budget (select Thorough to test)")
		}
		eligible = eligible[:splashQuickMaxArms]
	}

	tryArms := make([]AutoTunePlanArm, 0, len(eligible))
	for _, c := range eligible {
		tryArms = append(tryArms, c.arm)
	}

	estMin := estimateSplashTuneMinutes(mode, len(tryArms))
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
	}, nil
}

func splashPlatformErrorReason(err error) (string, string) {
	var pe *config.PreparationError
	if errors.As(err, &pe) && pe != nil {
		code := strings.TrimSpace(pe.Reason)
		switch code {
		case "local_engine_requires_darwin_arm64":
			return code, "Splash requires Apple Silicon macOS (darwin/arm64)"
		case "local_engine_apple_silicon_gen_unsupported":
			return code, "Splash requires Apple Silicon M3 or newer"
		case "local_engine_macos_version_unsupported":
			return code, "Splash requires macOS 26.4 or newer"
		default:
			if code != "" {
				return code, "Splash is unsupported on this host (" + code + ")"
			}
		}
	}
	return "platform_unsupported", redaction.RedactSensitiveText(err.Error())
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

func estimateSplashTuneMinutes(mode string, armCount int) float64 {
	var raw float64
	if mode == "thorough" {
		raw = 1.1 * float64(armCount+1)
		if armCount >= 2 {
			raw += 1.5
		} else if armCount == 1 {
			raw += 0.8
		}
	} else {
		raw = 0.6 * float64(armCount+1)
	}
	rounded := math.Round(raw*10) / 10
	if rounded < 1.0 {
		return 1.0
	}
	return rounded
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
		if s, ok := v.(string); ok && isSplashPathLikeValue(s) {
			return AutoTuneOverlay{}, fmt.Errorf("path-like value not allowed for splash overlay flag %q", k)
		}
	}
	return sanitized, nil
}

func isSplashPathLikeValue(s string) bool {
	trimmed := strings.TrimSpace(s)
	return strings.ContainsAny(trimmed, `/\`) || strings.HasPrefix(trimmed, "~") || strings.Contains(trimmed, "..")
}

type splashEvaluatedArm struct {
	name          string
	args          map[string]any
	answerClass   string
	res           SplashProbeResult
	scoreGainPct  float64
	memSavedPct   float64
	isRoomSaver   bool
	improvedSpeed bool
}

// RunSplashTune executes Splash auto-tuning against the local Splash server (or ProbeFn in tests),
// streaming AutoTuneProgress updates and returning a sanitized AutoTuneResult.
func RunSplashTune(ctx context.Context, req SplashTuneRequest, onProgress func(AutoTuneProgress)) (AutoTuneResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
	}

	plan, err := PlanSplashTune(ctx, req)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
		return AutoTuneResult{Outcome: "failed", Message: err.Error()}, err
	}
	if !plan.Supported {
		return AutoTuneResult{
			Outcome:   "unsupported",
			Supported: false,
			ErrorCode: plan.ErrorCode,
			Message:   plan.UnsupportedReason,
		}, nil
	}

	mode := normalizeSplashMode(req.Options.Mode)
	goal := normalizeSplashGoal(req.Options.Goal)
	use := normalizeSplashUse(req.Options.Use)
	roomGoal := isRoomGoal(goal)
	pairsPerProbe := pickSplashPairs(mode)

	probe := req.ProbeFn
	if probe == nil {
		probe = defaultSplashProbe
	}

	startTime := time.Now()
	var budgetDeadline time.Time
	if isFinite(req.Options.Minutes) && req.Options.Minutes > 0 {
		budgetDeadline = startTime.Add(time.Duration(req.Options.Minutes * float64(time.Minute)))
	}

	totalSteps := 1 + len(plan.Try)
	if mode == "thorough" && len(plan.Try) > 0 {
		totalSteps++ // ABBA confirmation
	}
	completedSteps := 0
	var baseTokSVal *float64
	var bestTokSVal *float64
	var bestGainVal *float64

	emit := func(phase, currentArm, msg string) {
		if onProgress == nil {
			return
		}
		elapsed := time.Since(startTime).Seconds()
		eta := 0.0
		if completedSteps > 0 && totalSteps > completedSteps {
			eta = (elapsed / float64(completedSteps)) * float64(totalSteps-completedSteps)
		}
		prog := AutoTuneProgress{
			Phase:          phase,
			Step:           completedSteps,
			TotalSteps:     totalSteps,
			ElapsedSeconds: elapsed,
			ETASeconds:     eta,
			CurrentArm:     currentArm,
			Message:        msg,
		}
		if baseTokSVal != nil {
			v := *baseTokSVal
			prog.BaseTokS = &v
		}
		if bestTokSVal != nil {
			v := *bestTokSVal
			prog.BestTokS = &v
		}
		if bestGainVal != nil {
			v := *bestGainVal
			prog.BestGainPct = &v
		}
		onProgress(prog)
	}

	// Step 1: Baseline measurement.
	emit("baseline", "baseline", "measuring baseline performance")
	baseRes, baseErr := probe(ctx, req, "baseline", nil, pairsPerProbe)
	if ctx.Err() != nil {
		return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
	}
	if baseErr != nil {
		msg := redaction.RedactSensitiveText(baseErr.Error())
		return AutoTuneResult{Outcome: "failed", Supported: true, ErrorCode: "baseline_failed", Message: msg}, baseErr
	}
	baseRes = normalizeSplashProbeResult(baseRes, pairsPerProbe)
	if !isFinite(baseRes.DecodeTokS) || baseRes.DecodeTokS <= 0 {
		err := errors.New("splash baseline probe returned non-positive decode throughput")
		return AutoTuneResult{Outcome: "failed", Supported: true, ErrorCode: "baseline_invalid", Message: err.Error()}, err
	}
	completedSteps = 1
	bTok := baseRes.DecodeTokS
	baseTokSVal = &bTok
	bestTok := baseRes.DecodeTokS
	bestTokSVal = &bestTok
	zeroGain := 0.0
	bestGainVal = &zeroGain
	emit("baseline", "baseline", fmt.Sprintf("baseline %.2f tok/s", baseRes.DecodeTokS))

	// Step 2: Evaluate each candidate arm.
	var evaluated []splashEvaluatedArm
	armErrors := map[string]string{}
	armsAttempted := 0
	armsFailed := 0
	budgetExhausted := false

	for _, arm := range plan.Try {
		if ctx.Err() != nil {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
		if !budgetDeadline.IsZero() && time.Now().After(budgetDeadline) {
			budgetExhausted = true
			break
		}
		armsAttempted++
		emit("evaluating", arm.Name, "testing "+arm.Name)
		armFlags := map[string]any{arm.Knob: arm.Value}
		candRes, candErr := probe(ctx, req, arm.Name, armFlags, pairsPerProbe)
		if ctx.Err() != nil || errors.Is(candErr, context.Canceled) {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
		completedSteps++
		if candErr != nil {
			armsFailed++
			armErrors[arm.Name] = redaction.RedactSensitiveText(candErr.Error())
			emit("evaluating", arm.Name, "arm skipped (probe failed)")
			continue
		}
		candRes = normalizeSplashProbeResult(candRes, pairsPerProbe)
		if !isFinite(candRes.DecodeTokS) || candRes.DecodeTokS <= 0 {
			armsFailed++
			armErrors[arm.Name] = "non-positive decode throughput"
			emit("evaluating", arm.Name, "arm skipped (invalid throughput)")
			continue
		}
		ev := evaluateSplashArm(arm.Name, armFlags, arm.AnswerClass, baseRes, candRes, use, roomGoal)
		evaluated = append(evaluated, ev)
		if ev.scoreGainPct > *bestGainVal {
			g := ev.scoreGainPct
			bestGainVal = &g
		}
		if candRes.DecodeTokS > *bestTokSVal {
			t := candRes.DecodeTokS
			bestTokSVal = &t
		}
		emit("evaluating", arm.Name, fmt.Sprintf("%s: %.2f tok/s (%+.1f%%)", arm.Name, candRes.DecodeTokS, ev.scoreGainPct))
	}

	if len(plan.Try) > 0 && armsAttempted > 0 && len(evaluated) == 0 && armsFailed > 0 {
		allErr := fmt.Errorf("all %d candidate Splash tune arms failed", armsFailed)
		rawSummary := map[string]any{
			"mode":             mode,
			"goal":             goal,
			"use":              use,
			"arms_attempted":   armsAttempted,
			"arms_evaluated":   0,
			"arms_failed":      armsFailed,
			"budget_exhausted": budgetExhausted,
			"arm_errors":       armErrors,
		}
		if baseRes.PeakMemoryMiB > 0 {
			rawSummary["base_peak_memory_mib"] = baseRes.PeakMemoryMiB
		}
		emit("done", "", allErr.Error())
		return AutoTuneResult{
			Outcome:   "failed",
			Supported: true,
			ErrorCode: "splash_tune_all_arms_failed",
			Message:   allErr.Error(),
			RawResult: rawSummary,
		}, allErr
	}

	winner, hasWinner := selectBestSplashArm(evaluated, roomGoal)

	// Thorough mode: test combination of >=2 non-conflicting winning arms.
	var comboTested bool
	if mode == "thorough" && hasWinner && !budgetExhausted && (budgetDeadline.IsZero() || time.Now().Before(budgetDeadline)) {
		comboArgs, comboClass, comboCount := buildSplashCombination(evaluated, roomGoal)
		if comboCount >= 2 {
			comboTested = true
			totalSteps++
			emit("combining", "combination", fmt.Sprintf("testing combination of %d winning flags", comboCount))
			comboRes, comboErr := probe(ctx, req, "combination", comboArgs, pairsPerProbe)
			if ctx.Err() != nil || errors.Is(comboErr, context.Canceled) {
				return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
			}
			completedSteps++
			if comboErr != nil {
				armErrors["combination"] = redaction.RedactSensitiveText(comboErr.Error())
				emit("combining", "combination", "combination failed; keeping best single arm")
			} else {
				comboRes = normalizeSplashProbeResult(comboRes, pairsPerProbe)
				if isFinite(comboRes.DecodeTokS) && comboRes.DecodeTokS > 0 {
					comboEv := evaluateSplashArm("combination", comboArgs, comboClass, baseRes, comboRes, use, roomGoal)
					if splashArmBetter(comboEv, winner, roomGoal) {
						winner = comboEv
						if comboEv.scoreGainPct > *bestGainVal {
							g := comboEv.scoreGainPct
							bestGainVal = &g
						}
						if comboRes.DecodeTokS > *bestTokSVal {
							t := comboRes.DecodeTokS
							bestTokSVal = &t
						}
					}
					emit("combining", "combination", fmt.Sprintf("combination: %.2f tok/s (%+.1f%%)", comboRes.DecodeTokS, comboEv.scoreGainPct))
				}
			}
		}
	}

	rawSummary := map[string]any{
		"mode":             mode,
		"goal":             goal,
		"use":              use,
		"arms_evaluated":   len(evaluated),
		"combo_tested":     comboTested,
		"budget_exhausted": budgetExhausted,
	}
	if len(armErrors) > 0 {
		rawSummary["arm_errors"] = armErrors
	}
	if baseRes.PeakMemoryMiB > 0 {
		rawSummary["base_peak_memory_mib"] = baseRes.PeakMemoryMiB
	}

	// No candidate beat baseline threshold -> return no_gain.
	if !hasWinner {
		baseDecode := baseRes.DecodeTokS
		zero := 0.0
		ov := AutoTuneOverlay{
			Source:           splashAutoTuneSourceID,
			AnswerClass:      "exact",
			Mode:             mode,
			Use:              use,
			Goal:             goal,
			GainPct:          &zero,
			BaseDecodeTokS:   &baseDecode,
			ChosenDecodeTokS: &baseDecode,
		}
		emit("done", "", "default settings already performed best")
		return AutoTuneResult{
			Outcome:          "no_gain",
			Supported:        true,
			Message:          "default Splash settings already performed best",
			Overlay:          ov,
			GainPct:          &zero,
			BaseDecodeTokS:   &baseDecode,
			ChosenDecodeTokS: &baseDecode,
			AnswerClass:      "exact",
			RawResult:        rawSummary,
		}, nil
	}

	// Final metrics (initially from single-pass winner; refined by ABBA in thorough mode).
	finalBaseDecode := baseRes.DecodeTokS
	finalChosenDecode := winner.res.DecodeTokS
	finalGainPct := winner.scoreGainPct
	finalMemSavedPct := winner.memSavedPct
	finalChosenMem := winner.res.PeakMemoryMiB
	pairsCount, fasterPairs := countSplashSamplePairs(
		splashPrimarySamples(baseRes, baseRes, use),
		splashPrimarySamples(baseRes, winner.res, use),
	)

	// Thorough mode: paired ABBA confirmation (base, winner, winner, base) using EvaluateABBA.
	if mode == "thorough" && !budgetExhausted && (budgetDeadline.IsZero() || time.Now().Before(budgetDeadline)) {
		emit("confirming", winner.name, "running paired ABBA confirmation")
		abbaOK, abbaBaseDecode, abbaCandDecode, abbaGainPct, abbaMemSaved, abbaCandMem, abbaPairs, abbaFaster, abbaRes, abbaErr := runSplashABBA(
			ctx, req, probe, winner, baseRes, use, roomGoal, pairsPerProbe,
		)
		if ctx.Err() != nil || errors.Is(abbaErr, context.Canceled) {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
		completedSteps++
		if abbaErr != nil {
			msg := redaction.RedactSensitiveText(abbaErr.Error())
			armErrors["abba"] = msg
			rawSummary["arm_errors"] = armErrors
			emit("done", winner.name, "ABBA confirmation failed")
			return AutoTuneResult{
				Outcome:   "failed",
				Supported: true,
				ErrorCode: "splash_tune_confirmation_failed",
				Message:   msg,
				RawResult: rawSummary,
			}, abbaErr
		}
		rawSummary["abba"] = abbaRes
		finalBaseDecode = abbaBaseDecode
		finalChosenDecode = abbaCandDecode
		finalGainPct = abbaGainPct
		finalMemSavedPct = abbaMemSaved
		finalChosenMem = abbaCandMem
		pairsCount = abbaPairs
		fasterPairs = abbaFaster
		if !abbaOK {
			emit("done", "", "ABBA confirmation did not confirm improvement")
			ov := AutoTuneOverlay{
				Source:           splashAutoTuneSourceID,
				AnswerClass:      "exact",
				Mode:             mode,
				Use:              use,
				Goal:             goal,
				GainPct:          &finalGainPct,
				BaseDecodeTokS:   &finalBaseDecode,
				ChosenDecodeTokS: &finalBaseDecode,
				Pairs:            pairsCount,
				FasterPairs:      fasterPairs,
			}
			return AutoTuneResult{
				Outcome:          "no_gain",
				Supported:        true,
				Message:          "ABBA confirmation did not confirm a gain over default settings",
				Overlay:          ov,
				GainPct:          &finalGainPct,
				BaseDecodeTokS:   &finalBaseDecode,
				ChosenDecodeTokS: &finalBaseDecode,
				Pairs:            pairsCount,
				FasterPairs:      fasterPairs,
				AnswerClass:      "exact",
				RawResult:        rawSummary,
			}, nil
		}
	}

	if finalChosenMem > 0 {
		rawSummary["chosen_peak_memory_mib"] = finalChosenMem
	}
	if finalMemSavedPct != 0 {
		rawSummary["memory_saved_pct"] = finalMemSavedPct
	}
	rawSummary["winner_arm"] = winner.name

	answerClass := cmp.Or(winner.answerClass, "exact")
	answerNotice := splashAnswerNotice(answerClass)

	ov, err := SanitizeSplashTuneOverlay(AutoTuneOverlay{
		Source:           splashAutoTuneSourceID,
		AnswerClass:      answerClass,
		AnswerNotice:     answerNotice,
		Mode:             mode,
		Use:              use,
		Goal:             goal,
		GainPct:          &finalGainPct,
		BaseDecodeTokS:   &finalBaseDecode,
		ChosenDecodeTokS: &finalChosenDecode,
		Pairs:            pairsCount,
		FasterPairs:      fasterPairs,
		Args:             maps.Clone(winner.args),
	})
	if err != nil {
		return AutoTuneResult{Outcome: "failed", Supported: true, Message: err.Error()}, err
	}

	emit("done", winner.name, fmt.Sprintf("tuned %+.1f%% (%.2f -> %.2f tok/s)", finalGainPct, finalBaseDecode, finalChosenDecode))
	return AutoTuneResult{
		Outcome:          "tuned",
		Supported:        true,
		Overlay:          ov,
		GainPct:          ov.GainPct,
		BaseDecodeTokS:   ov.BaseDecodeTokS,
		ChosenDecodeTokS: ov.ChosenDecodeTokS,
		Pairs:            ov.Pairs,
		FasterPairs:      ov.FasterPairs,
		AnswerClass:      ov.AnswerClass,
		AnswerNotice:     ov.AnswerNotice,
		RawResult:        rawSummary,
	}, nil
}

func pickSplashPairs(mode string) int {
	if mode == "thorough" {
		return 3
	}
	return 2
}

func normalizeSplashProbeResult(r SplashProbeResult, expectedSamples int) SplashProbeResult {
	if len(r.DecodeSamples) > 0 {
		valid := filterFinite(r.DecodeSamples)
		if len(valid) > 0 {
			r.DecodeSamples = valid
			if r.DecodeTokS <= 0 {
				r.DecodeTokS = Percentile(valid, 0.50)
			}
		}
	} else if isFinite(r.DecodeTokS) && r.DecodeTokS > 0 {
		n := max(expectedSamples, 1)
		r.DecodeSamples = make([]float64, n)
		for i := range n {
			r.DecodeSamples[i] = r.DecodeTokS
		}
	}
	if len(r.PromptSamples) > 0 {
		valid := filterFinite(r.PromptSamples)
		if len(valid) > 0 {
			r.PromptSamples = valid
			if r.PromptTokS <= 0 {
				r.PromptTokS = Percentile(valid, 0.50)
			}
		}
	} else if isFinite(r.PromptTokS) && r.PromptTokS > 0 {
		n := max(expectedSamples, 1)
		r.PromptSamples = make([]float64, n)
		for i := range n {
			r.PromptSamples[i] = r.PromptTokS
		}
	}
	return r
}

func computeSplashScoreGainPct(base, cand SplashProbeResult, use string) float64 {
	if base.DecodeTokS <= 0 || cand.DecodeTokS <= 0 {
		return 0
	}
	decodeRatio := cand.DecodeTokS / base.DecodeTokS
	if use == "coding" && base.PromptTokS > 0 && cand.PromptTokS > 0 {
		promptRatio := cand.PromptTokS / base.PromptTokS
		return (0.75*decodeRatio + 0.25*promptRatio - 1.0) * 100.0
	}
	return (decodeRatio - 1.0) * 100.0
}

func splashPrimarySamples(base, cand SplashProbeResult, use string) []float64 {
	if use == "coding" && base.DecodeTokS > 0 && base.PromptTokS > 0 && len(cand.DecodeSamples) > 0 && len(cand.PromptSamples) > 0 {
		n := min(len(cand.DecodeSamples), len(cand.PromptSamples))
		out := make([]float64, n)
		for i := range n {
			// Express normalized composite in baseline decode tok/s units so HigherIsBetter ABBA math is scale-consistent.
			out[i] = base.DecodeTokS * (0.75*(cand.DecodeSamples[i]/base.DecodeTokS) + 0.25*(cand.PromptSamples[i]/base.PromptTokS))
		}
		return out
	}
	return slices.Clone(cand.DecodeSamples)
}

func evaluateSplashArm(name string, args map[string]any, answerClass string, base, cand SplashProbeResult, use string, roomGoal bool) splashEvaluatedArm {
	scoreGain := computeSplashScoreGainPct(base, cand, use)
	memSaved := 0.0
	if base.PeakMemoryMiB > 0 && cand.PeakMemoryMiB > 0 {
		memSaved = (base.PeakMemoryMiB - cand.PeakMemoryMiB) / base.PeakMemoryMiB * 100.0
	}
	speedRatio := 0.0
	if base.DecodeTokS > 0 {
		speedRatio = cand.DecodeTokS / base.DecodeTokS
	}
	isSaver := roomGoal && memSaved >= splashRoomMinSavedPct && speedRatio >= splashRoomMinSpeedRatio
	return splashEvaluatedArm{
		name:          name,
		args:          maps.Clone(args),
		answerClass:   answerClass,
		res:           cand,
		scoreGainPct:  scoreGain,
		memSavedPct:   memSaved,
		isRoomSaver:   isSaver,
		improvedSpeed: scoreGain >= splashSpeedMinGainPct,
	}
}

func splashArmQualifies(ev splashEvaluatedArm, roomGoal bool) bool {
	if roomGoal {
		return ev.isRoomSaver || ev.improvedSpeed
	}
	return ev.improvedSpeed
}

func splashArmBetter(a, b splashEvaluatedArm, roomGoal bool) bool {
	if roomGoal {
		if a.isRoomSaver != b.isRoomSaver {
			return a.isRoomSaver
		}
		if a.isRoomSaver && b.isRoomSaver && math.Abs(a.memSavedPct-b.memSavedPct) > 0.25 {
			return a.memSavedPct > b.memSavedPct
		}
	}
	if math.Abs(a.scoreGainPct-b.scoreGainPct) > 0.1 {
		return a.scoreGainPct > b.scoreGainPct
	}
	return splashAnswerClassRank[a.answerClass] < splashAnswerClassRank[b.answerClass]
}

func selectBestSplashArm(evaluated []splashEvaluatedArm, roomGoal bool) (splashEvaluatedArm, bool) {
	var best splashEvaluatedArm
	found := false
	for _, ev := range evaluated {
		if !splashArmQualifies(ev, roomGoal) {
			continue
		}
		if !found || splashArmBetter(ev, best, roomGoal) {
			best = ev
			found = true
		}
	}
	return best, found
}

func buildSplashCombination(evaluated []splashEvaluatedArm, roomGoal bool) (map[string]any, string, int) {
	var winners []splashEvaluatedArm
	for _, ev := range evaluated {
		if splashArmQualifies(ev, roomGoal) {
			winners = append(winners, ev)
		}
	}
	if len(winners) < 2 {
		return nil, "", 0
	}
	slices.SortStableFunc(winners, func(a, b splashEvaluatedArm) int {
		if splashArmBetter(a, b, roomGoal) {
			return -1
		}
		if splashArmBetter(b, a, roomGoal) {
			return 1
		}
		return 0
	})
	combined := map[string]any{}
	highestClass := "exact"
	count := 0
	for _, w := range winners {
		conflict := false
		for flag := range w.args {
			if _, exists := combined[flag]; exists {
				conflict = true
				break
			}
		}
		if conflict {
			continue
		}
		for flag, val := range w.args {
			combined[flag] = val
		}
		highestClass = maxSplashAnswerClass(highestClass, w.answerClass)
		count++
	}
	return combined, highestClass, count
}

func maxSplashAnswerClass(a, b string) string {
	if splashAnswerClassRank[b] > splashAnswerClassRank[a] {
		return b
	}
	return cmp.Or(a, "exact")
}

func splashAnswerNotice(class string) string {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "placement":
		return "Same weights and KV precision; small floating-point differences possible from execution placement or state precision."
	case "quality":
		return "Uses quantized weights or KV cache for higher speed or lower memory; minor output differences possible."
	case "nonrepeatable":
		return "Execution order may vary slightly between runs."
	default:
		return ""
	}
}

func countSplashSamplePairs(baseSamples, candSamples []float64) (pairs, faster int) {
	n := min(len(baseSamples), len(candSamples))
	for i := range n {
		if !isFinite(baseSamples[i]) || !isFinite(candSamples[i]) {
			continue
		}
		pairs++
		if candSamples[i] > baseSamples[i] {
			faster++
		}
	}
	return pairs, faster
}

func runSplashABBA(
	ctx context.Context,
	req SplashTuneRequest,
	probe SplashProbeFunc,
	winner splashEvaluatedArm,
	refBase SplashProbeResult,
	use string,
	roomGoal bool,
	pairsPerProbe int,
) (
	confirmed bool,
	baseDecode float64,
	candDecode float64,
	gainPct float64,
	memSavedPct float64,
	candMemMiB float64,
	totalPairs int,
	fasterPairs int,
	abbaRes ABBAResult,
	err error,
) {
	// Sequence: A (base1) -> B (cand1) -> B (cand2) -> A (base2)
	b1, err := probe(ctx, req, "abba_base_1", nil, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}
	c1, err := probe(ctx, req, "abba_cand_1", winner.args, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}
	c2, err := probe(ctx, req, "abba_cand_2", winner.args, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}
	b2, err := probe(ctx, req, "abba_base_2", nil, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}

	b1 = normalizeSplashProbeResult(b1, pairsPerProbe)
	c1 = normalizeSplashProbeResult(c1, pairsPerProbe)
	c2 = normalizeSplashProbeResult(c2, pairsPerProbe)
	b2 = normalizeSplashProbeResult(b2, pairsPerProbe)

	base1Primary := splashPrimarySamples(refBase, b1, use)
	cand1Primary := splashPrimarySamples(refBase, c1, use)
	cand2Primary := splashPrimarySamples(refBase, c2, use)
	base2Primary := splashPrimarySamples(refBase, b2, use)
	allCandPrimary := append(slices.Clone(cand1Primary), cand2Primary...)

	var pairedDeltas []float64
	pairAndRecord := func(bSamples, cSamples []float64) {
		n := min(len(bSamples), len(cSamples))
		for i := range n {
			if bSamples[i] <= 0 || !isFinite(bSamples[i]) || !isFinite(cSamples[i]) {
				continue
			}
			totalPairs++
			if cSamples[i] > bSamples[i] {
				fasterPairs++
			}
			pairedDeltas = append(pairedDeltas, (cSamples[i]-bSamples[i])/bSamples[i])
		}
	}
	pairAndRecord(base1Primary, cand1Primary)
	pairAndRecord(base2Primary, cand2Primary)

	abbaNoiseBand := splashSpeedMinGainPct
	if roomGoal && winner.isRoomSaver {
		abbaNoiseBand = (1.0 - splashRoomMinSpeedRatio) * 100.0
	}
	abbaRes = EvaluateABBA(ABBASeries{
		Base1:          base1Primary,
		Cand:           allCandPrimary,
		Base2:          base2Primary,
		HigherIsBetter: true,
		PairedDeltas:   pairedDeltas,
		NoiseBandPct:   abbaNoiseBand,
	})

	allBaseDecode := append(slices.Clone(b1.DecodeSamples), b2.DecodeSamples...)
	allCandDecode := append(slices.Clone(c1.DecodeSamples), c2.DecodeSamples...)
	baseDecode = Percentile(allBaseDecode, 0.50)
	candDecode = Percentile(allCandDecode, 0.50)

	if abbaRes.DeltaPct != nil {
		gainPct = *abbaRes.DeltaPct
	} else if baseDecode > 0 {
		gainPct = (candDecode - baseDecode) / baseDecode * 100.0
	}

	baseMem := maxPositiveFloat(b1.PeakMemoryMiB, b2.PeakMemoryMiB)
	candMemMiB = maxPositiveFloat(c1.PeakMemoryMiB, c2.PeakMemoryMiB)
	if baseMem > 0 && candMemMiB > 0 {
		memSavedPct = (baseMem - candMemMiB) / baseMem * 100.0
	}

	if roomGoal && memSavedPct >= splashRoomMinSavedPct && baseDecode > 0 && candDecode/baseDecode >= splashRoomMinSpeedRatio && abbaRes.Verdict != VerdictFailed {
		confirmed = true
	} else if abbaRes.Verdict != VerdictFailed && abbaRes.Verdict != VerdictBlocked && gainPct >= splashSpeedMinGainPct {
		confirmed = true
	}
	return confirmed, baseDecode, candDecode, gainPct, memSavedPct, candMemMiB, totalPairs, fasterPairs, abbaRes, nil
}

func maxPositiveFloat(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// defaultSplashProbe launches a real Splash server on a free loopback port,
// warms up and measures deterministic chat completions, collects peak memory,
// and cleanly terminates the server process group.
func defaultSplashProbe(ctx context.Context, req SplashTuneRequest, _ string, armArgs map[string]any, pairs int) (SplashProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return SplashProbeResult{}, ctx.Err()
	}
	exe := strings.TrimSpace(req.Executable)
	if exe == "" || !isUsableExecutable(exe) {
		return SplashProbeResult{}, errors.New("splash_executable_not_found")
	}
	modelPath := strings.TrimSpace(req.ModelPath)
	if modelPath == "" {
		return SplashProbeResult{}, errors.New("splash_model_path_required")
	}

	port, err := allocateLoopbackPort()
	if err != nil {
		return SplashProbeResult{}, fmt.Errorf("allocate splash probe port: %w", err)
	}
	portStr := strconv.Itoa(port)

	ctxSize := req.ContextSize
	if ctxSize <= 0 {
		ctxSize = splashDefaultContextSize
	}
	served := strings.TrimSpace(req.ServedModel)
	if served == "" {
		served = stripGGUFBaseName(modelPath)
	}

	drv, ok := engine.Lookup("splash")
	if !ok {
		return SplashProbeResult{}, errors.New("splash_driver_not_registered")
	}
	builder, ok := engine.As[engine.LaunchArgBuilder](drv)
	if !ok {
		return SplashProbeResult{}, errors.New("splash_launch_builder_unavailable")
	}

	baseLaunchArgs, err := builder.BuildLaunchArgs(engine.LaunchArgRequest{
		Executable:       exe,
		WorkingDirectory: req.WorkingDir,
		ModelPath:        modelPath,
		ServedModel:      served,
		ContextSize:      ctxSize,
		NetworkArgs:      []string{"--host", "127.0.0.1", "--port", portStr},
		System:           "Darwin",
		Backend:          "metal",
		Standalone:       false,
	})
	if err != nil {
		return SplashProbeResult{}, fmt.Errorf("build splash launch args: %w", err)
	}
	launchArgs := mergeSplashCLIArgs(baseLaunchArgs, req.BaseExtraArgs, armArgs)

	cmd := exec.Command(exe, launchArgs...)
	if strings.TrimSpace(req.WorkingDir) != "" {
		cmd.Dir = req.WorkingDir
	}
	cmd.Env = buildSplashProbeEnv(drv)
	proctree.ConfigureGroup(cmd)
	proctree.ApplyNoWindow(cmd)
	var stdoutBuf, stderrBuf proctree.BoundedOutput
	cmd.Stdout, cmd.Stderr = &stdoutBuf, &stderrBuf

	bootStart := time.Now()
	if err := cmd.Start(); err != nil {
		return SplashProbeResult{}, fmt.Errorf("start splash server: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	exited := false
	defer func() {
		if !exited {
			proctree.TerminateGroup(cmd, 0)
			<-waitCh
		}
	}()

	bootTimeout := splashDefaultBootTimeout
	if req.Options.BootTimeoutSeconds > 0 {
		bootTimeout = time.Duration(req.Options.BootTimeoutSeconds) * time.Second
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	httpClient := &http.Client{Timeout: 60 * time.Second}

	if err := waitForSplashReady(ctx, httpClient, baseURL, bootTimeout, waitCh, &exited, &stderrBuf); err != nil {
		return SplashProbeResult{}, err
	}
	bootDurationMs := float64(time.Since(bootStart).Milliseconds())

	chatModel := cmp.Or(served, "local/model")
	use := normalizeSplashUse(req.Options.Use)

	// Warmup request (max_tokens: 16).
	if _, _, err := sendSplashChatRequest(ctx, httpClient, baseURL, chatModel, "Reply with one word: ready.", 16); err != nil {
		return SplashProbeResult{}, fmt.Errorf("splash warmup failed: %w", err)
	}
	peakMemMiB := sampleSplashMemoryMiB(ctx, httpClient, baseURL, cmd.Process.Pid)

	maxTokens := 64
	if use == "coding" {
		maxTokens = 96
	}
	nSamples := max(pairs, 1)
	decodeSamples := make([]float64, 0, nSamples)
	promptSamples := make([]float64, 0, nSamples)
	for i := range nSamples {
		if ctx.Err() != nil {
			return SplashProbeResult{}, ctx.Err()
		}
		prompt := buildSplashProbePrompt(use, ctxSize, i+1)
		decTokS, pmtTokS, err := sendSplashChatRequest(ctx, httpClient, baseURL, chatModel, prompt, maxTokens)
		if err != nil {
			return SplashProbeResult{}, fmt.Errorf("splash measure sample %d failed: %w", i+1, err)
		}
		decodeSamples = append(decodeSamples, decTokS)
		if pmtTokS > 0 {
			promptSamples = append(promptSamples, pmtTokS)
		}
		if mem := sampleSplashMemoryMiB(ctx, httpClient, baseURL, cmd.Process.Pid); mem > peakMemMiB {
			peakMemMiB = mem
		}
	}

	res := SplashProbeResult{
		DecodeTokS:     Percentile(decodeSamples, 0.50),
		DecodeSamples:  decodeSamples,
		PromptSamples:  promptSamples,
		PeakMemoryMiB:  peakMemMiB,
		BootDurationMs: bootDurationMs,
	}
	if len(promptSamples) > 0 {
		res.PromptTokS = Percentile(promptSamples, 0.50)
	}
	return res, nil
}

func allocateLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 {
		return 0, errors.New("failed to determine allocated tcp port")
	}
	return addr.Port, nil
}

func buildSplashProbeEnv(drv engine.Driver) []string {
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && !proctree.IsBlockedEnv(k, v) {
			envMap[k] = v
		}
	}
	if hook, ok := engine.As[engine.EnvHookProvider](drv); ok {
		for k, v := range hook.DefaultLaunchEnv() {
			if strings.TrimSpace(envMap[k]) == "" {
				envMap[k] = v
			}
		}
	}
	for k, v := range map[string]string{
		"HF_HUB_OFFLINE":       "1",
		"TRANSFORMERS_OFFLINE": "1",
		"SPLASH_NO_TELEMETRY":  "1",
	} {
		envMap[k] = v
	}
	out := make([]string, 0, len(envMap))
	for _, k := range slices.Sorted(maps.Keys(envMap)) {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

// mergeSplashCLIArgs merges baseLaunchArgs with optional user BaseExtraArgs and candidate armArgs,
// deduplicating overridden flags so each flag appears at most once.
func mergeSplashCLIArgs(baseLaunchArgs, extraArgs []string, armArgs map[string]any) []string {
	out := slices.Clone(baseLaunchArgs)
	applyPair := func(flag, val string, hasVal bool) {
		out = stripSplashFlag(out, flag, !hasVal || splashBoolFlags[flag])
		if hasVal {
			out = append(out, flag, val)
		} else {
			out = append(out, flag)
		}
	}
	for i := 0; i < len(extraArgs); i++ {
		tok := strings.TrimSpace(extraArgs[i])
		if tok == "" {
			continue
		}
		if flag, inline, hasEq := strings.Cut(tok, "="); hasEq && strings.HasPrefix(flag, "-") {
			applyPair(flag, inline, true)
			continue
		}
		if strings.HasPrefix(tok, "-") {
			if splashBoolFlags[tok] {
				applyPair(tok, "", false)
				continue
			}
			if i+1 < len(extraArgs) && !strings.HasPrefix(strings.TrimSpace(extraArgs[i+1]), "--") {
				applyPair(tok, extraArgs[i+1], true)
				i++
				continue
			}
			applyPair(tok, "", false)
			continue
		}
		out = append(out, tok)
	}
	if len(armArgs) > 0 {
		for _, flag := range slices.Sorted(maps.Keys(armArgs)) {
			val := armArgs[flag]
			switch v := val.(type) {
			case nil:
				out = stripSplashFlag(out, flag, splashBoolFlags[flag])
			case bool:
				out = stripSplashFlag(out, flag, true)
				if v {
					out = append(out, flag)
				}
			default:
				cli := OverlayArgsToCLI(map[string]any{flag: val})
				if len(cli) == 2 {
					applyPair(cli[0], cli[1], true)
				} else if len(cli) == 1 {
					applyPair(cli[0], "", false)
				}
			}
		}
	}
	return out
}

func stripSplashFlag(args []string, flag string, isBool bool) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		if tok != flag && !(hasEq && key == flag) {
			out = append(out, tok)
			continue
		}
		if hasEq || isBool {
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(strings.TrimSpace(args[i+1]), "--") {
			i++
		}
	}
	return out
}

func waitForSplashReady(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	timeout time.Duration,
	waitCh <-chan error,
	exited *bool,
	stderrBuf *proctree.BoundedOutput,
) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(splashReadyPollInterval)
	defer ticker.Stop()

	checkOnce := func() bool {
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/ready", nil)
		if err != nil {
			return false
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			return false
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}

	if checkOnce() {
		return nil
	}
	for {
		select {
		case runErr := <-waitCh:
			*exited = true
			excerpt := redaction.RedactSensitiveText(strings.TrimSpace(stderrBuf.String()))
			if len(excerpt) > 400 {
				excerpt = excerpt[len(excerpt)-400:]
			}
			if excerpt != "" {
				return fmt.Errorf("splash exited before ready (%v): %s", runErr, excerpt)
			}
			return fmt.Errorf("splash exited before ready: %v", runErr)
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("splash server did not become ready within %s", timeout)
		case <-ticker.C:
			if checkOnce() {
				return nil
			}
		}
	}
}

func buildSplashProbePrompt(use string, ctxSize, sampleIdx int) string {
	if use == "coding" {
		targetTokens := min(1024, max(160, ctxSize/3))
		// ~14 tokens per snippet line; build deterministic code context up to targetTokens.
		var b strings.Builder
		fmt.Fprintf(&b, "[Coding bench sample %d]\nReview the following Go ring-buffer and scheduler helper code, then summarize three concrete concurrency invariants and write a concise bug-free DrainBatch method.\n\n```go\n", sampleIdx)
		approxTokens := 36
		for i := 1; approxTokens < targetTokens-24; i++ {
			fmt.Fprintf(&b, "func workerSlot%03d(buf []uint64, head, tail int) (uint64, bool) { if head == tail { return 0, false }; idx := head %% len(buf); return buf[idx], true }\n", i)
			approxTokens += 28
		}
		b.WriteString("```\nProvide a concise technical answer.")
		return b.String()
	}
	return fmt.Sprintf(
		"[Chat bench sample %d] Explain how unified memory bandwidth, KV-cache precision (INT8 vs BF16), and speculative verification affect autoregressive token generation latency on Apple Silicon Metal GPUs. "+
			"Compare memory-bound decode against compute-bound prefill, describe how context length scales KV-cache traffic per generated token, "+
			"and outline three practical rules for deciding when lossless BF16 KV cache outperforms quantized KV cache in single-stream local inference. "+
			"Keep the explanation structured, clear, and concise in four short bullet points.",
		sampleIdx,
	)
}

func sendSplashChatRequest(ctx context.Context, client *http.Client, baseURL, model, prompt string, maxTokens int) (decodeTokS, promptTokS float64, err error) {
	payload := map[string]any{
		"model":       model,
		"messages":    []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens":  maxTokens,
		"temperature": 0,
		"seed":        42,
		"stream":      false,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, 0, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	reqStart := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, 0, err
	}
	elapsedSec := time.Since(reqStart).Seconds()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("chat completions HTTP %d: %s", resp.StatusCode, redaction.RedactSensitiveText(strings.TrimSpace(string(raw))))
	}

	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return 0, 0, fmt.Errorf("decode chat completions response: %w", err)
	}

	if timings, ok := doc["timings"].(map[string]any); ok {
		if v, ok := firstFloat(timings, "predicted_per_second"); ok && v > 0 {
			decodeTokS = v
		} else {
			predN, okN := firstFloat(timings, "predicted_n")
			predMS, okMS := firstFloat(timings, "predicted_ms")
			if okN && okMS && predN > 0 && predMS > 0 {
				decodeTokS = predN / (predMS / 1000.0)
			}
		}
		if v, ok := firstFloat(timings, "prompt_per_second"); ok && v > 0 {
			promptTokS = v
		} else {
			promptN, okN := firstFloat(timings, "prompt_n")
			promptMS, okMS := firstFloat(timings, "prompt_ms")
			if okN && okMS && promptN > 0 && promptMS > 0 {
				promptTokS = promptN / (promptMS / 1000.0)
			}
		}
	}
	if decodeTokS <= 0 && elapsedSec > 0 {
		if usage, ok := doc["usage"].(map[string]any); ok {
			if compTokens, ok := firstFloat(usage, "completion_tokens"); ok && compTokens > 0 {
				decodeTokS = compTokens / elapsedSec
			}
			if promptTokS <= 0 {
				if pTokens, ok := firstFloat(usage, "prompt_tokens"); ok && pTokens > 0 {
					promptTokS = pTokens / elapsedSec
				}
			}
		}
	}
	if decodeTokS <= 0 {
		return 0, 0, errors.New("missing decode throughput in chat completions response")
	}
	return decodeTokS, promptTokS, nil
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
		if mem := readProcessRSSMiB(pid); mem > peakMiB {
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
	// Prefer Splash's authoritative memory_actual.peak_bytes / current_bytes over generic fields
	// (avoiding disk.used_bytes or kv-only counters).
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

func readProcessRSSMiB(pid int) float64 {
	if runtime.GOOS == "windows" || pid <= 0 {
		return 0
	}
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	kb, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || !isFinite(kb) || kb <= 0 {
		return 0
	}
	return kb / 1024.0
}
