package preparation

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

const (
	strataQwen4PLETensor   = "per_layer_token_embd.weight"
	strataQwen4TrunkBlocks = 40
	strataQwen4ExpertCount = 256
)

func canonicalizeExistingPath(p string) string {
	if p == "" {
		return ""
	}
	if res, err := evidence.ResolvePathStrict(p); err == nil && res != "" {
		return res
	}
	return filepath.Clean(p)
}

func isContextErr(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return ctx != nil && ctx.Err() != nil
}

func unwrapContextErr(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func validateStrataQwen4GGUFGeometry(md map[string]any) error {
	blockCount, hasBlockCount := strictInt(md["qwen4exp.block_count"])
	nMTP, _ := strictInt(md["qwen4exp.nextn_predict_layers"])
	if hasBlockCount && blockCount > 0 && blockCount-nMTP != strataQwen4TrunkBlocks {
		return provisioning.NewPrepError("polystrata_gguf_architecture_unsupported", 2, nil)
	}
	if rawExperts, exists := md["qwen4exp.expert_count"]; exists && rawExperts != nil {
		expertCount, ok := strictInt(rawExperts)
		if !ok || expertCount != strataQwen4ExpertCount {
			return provisioning.NewPrepError("polystrata_gguf_architecture_unsupported", 2, nil)
		}
	}
	return nil
}

func resolveStrataQwen4PLEPath(ctx context.Context, modelPath string) (string, error) {
	comp := config.ResolveModelCompanions(modelPath)
	if comp.HasMissingPLE() {
		return "", provisioning.NewPrepError("ple_companion_missing", 2, nil)
	}
	if len(comp.PLEPaths) > 0 {
		return canonicalizeExistingPath(comp.PLEPaths[0]), nil
	}

	if prefix, idx, total, isShard := platforms.ParseGGUFShardFilename(filepath.Base(modelPath)); isShard && idx == 1 {
		parent := filepath.Dir(modelPath)
		if entries, err := os.ReadDir(parent); err == nil {
			siblings := make(map[int]string, total)
			for _, ent := range entries {
				p, i, t, ok := platforms.ParseGGUFShardFilename(ent.Name())
				if ok && p == prefix && t == total && i >= 2 && i <= total {
					siblings[i] = evidence.JoinRaw(parent, ent.Name())
				}
			}
			for i := 2; i <= total; i++ {
				sp, exists := siblings[i]
				if !exists {
					continue
				}
				has, hErr := config.GGUFHasTensor(ctx, sp, strataQwen4PLETensor)
				if isContextErr(ctx, hErr) {
					return "", unwrapContextErr(ctx, hErr)
				}
				if hErr == nil && has {
					return canonicalizeExistingPath(sp), nil
				}
			}
		}
	}

	has, err := config.GGUFHasTensor(ctx, modelPath, strataQwen4PLETensor)
	if isContextErr(ctx, err) {
		return "", unwrapContextErr(ctx, err)
	}
	if err == nil && has {
		return canonicalizeExistingPath(modelPath), nil
	}
	return "", provisioning.NewPrepError("ple_companion_missing", 2, nil)
}

func resolveStrataTerminalDir(root string) string {
	if root == "" {
		return ""
	}
	if term := config.VersionedTerminal(root); term != "" {
		return canonicalizeExistingPath(term)
	}
	if unversioned := filepath.Join(root, "terminal"); isDir(filepath.Join(unversioned, "tools")) {
		return canonicalizeExistingPath(unversioned)
	}
	return canonicalizeExistingPath(root)
}

type strataQwen4Tools struct {
	resolvedBin string
	terminalDir string
	splitTool   string
	packTool    string
	pythonExe   string
}

func verifyStrataQwen4Install(installation map[string]any, system string) (strataQwen4Tools, error) {
	root := strVal(installation["working_directory"])
	resolvedBin := resolveQ4LiteReference(root, "component:strata-q4-lite", system, "")
	if resolvedBin == "" {
		return strataQwen4Tools{}, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
	}
	terminalDir := resolveStrataTerminalDir(root)
	splitTool := filepath.Join(terminalDir, "tools", "qwen4_split_gguf.py")
	packTool := filepath.Join(terminalDir, "tools", "iq_pack.py")
	if terminalDir == "" || !isRegularFile(splitTool) || !isRegularFile(packTool) {
		return strataQwen4Tools{}, provisioning.NewPrepError("local_engine_polystrata_engine_missing", 2, nil)
	}
	pythonExe := strings.TrimSpace(strVal(installation["executable"]))
	if pythonExe == "" {
		return strataQwen4Tools{}, provisioning.NewPrepError("local_engine_executable_invalid", 2, nil)
	}
	if !isUsableBinary(pythonExe, system) {
		if _, err := exec.LookPath(pythonExe); err != nil {
			return strataQwen4Tools{}, provisioning.NewPrepError("local_engine_executable_invalid", 2, nil)
		}
	}
	return strataQwen4Tools{
		resolvedBin: resolvedBin,
		terminalDir: terminalDir,
		splitTool:   splitTool,
		packTool:    packTool,
		pythonExe:   pythonExe,
	}, nil
}

func resolveDirectStrataQwen4GGUF(
	ctx context.Context, opts PolystrataResolveOptions, md map[string]any, system string, port int,
) (PolystrataResolvedModel, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return PolystrataResolvedModel{}, err
		}
	}
	if err := validateStrataQwen4GGUFGeometry(md); err != nil {
		return PolystrataResolvedModel{}, err
	}
	if !platforms.HasCompleteGGUFShards(opts.ModelInput, md) {
		return PolystrataResolvedModel{}, provisioning.NewPrepError("split_gguf_incomplete", 2, nil)
	}
	plePath, err := resolveStrataQwen4PLEPath(ctx, opts.ModelInput)
	if err != nil {
		return PolystrataResolvedModel{}, err
	}
	tools, err := verifyStrataQwen4Install(opts.Installation, system)
	if err != nil {
		return PolystrataResolvedModel{}, err
	}

	sourceDigest, sourceSize, err := strataQwen4SourceDigest(opts.ModelInput)
	if err != nil {
		return PolystrataResolvedModel{}, err
	}
	root := strVal(opts.Installation["working_directory"])
	rawPrepDir, err := strataQwen4PrepDir(opts, root, strataQwen4CacheKey(opts.ModelInput, sourceDigest))
	if err != nil {
		return PolystrataResolvedModel{}, err
	}
	prepDir, err := prepareStrataQwen4Cache(ctx, opts, rawPrepDir, tools, sourceDigest, sourceSize)
	if err != nil {
		return PolystrataResolvedModel{}, err
	}

	trunkPath := filepath.Join(prepDir, "trunk40.gguf")
	packDir := filepath.Join(prepDir, "pack")
	profilePath := filepath.Join(prepDir, "expert-profile-40x256.bin")
	tokenizerDir := filepath.Join(packDir, "tokenizer")

	resolvedContext := raiseContextForTarget(DefaultContextSize, opts.MinContext, trunkPath)
	if opts.ContextSize != nil && *opts.ContextSize > 0 {
		resolvedContext = *opts.ContextSize
	}
	resolvedServed := opts.ServedModel
	if resolvedServed == "" {
		resolvedServed = strVal(md["general.name"])
	}
	if resolvedServed == "" {
		resolvedServed = pathStem(opts.ModelInput)
	}
	exeDir, _ := splitRawParentBase(tools.resolvedBin)
	backend := selectPolystrataBackend(opts.Installation, system, exeDir, "", opts.GPUProbe)
	libDirs := discoverPolystrataLibDirs(opts.Installation, tools.resolvedBin, system, backend)
	args := []string{
		"--pack", packDir,
		"--native", trunkPath,
		"--native-dense-gguf", trunkPath,
		"--ple-gguf", plePath,
		"--expert-profile", profilePath,
		"--expert-cache", "auto",
		"--prefill", "4096",
		"--vram-reserve-mib", "512",
		"--spec", "2",
		"--max-context", strconv.Itoa(resolvedContext),
	}
	derived := map[string]any{
		"exe":        "component:strata-q4-lite",
		"arch":       "qwen4exp_q4_lite",
		"args":       args,
		"cwd":        tools.terminalDir,
		"tokenizer":  tokenizerDir,
		"model_name": resolvedServed,
		"port":       port,
		"backend":    backend,
		"drafting":   "off",
		"effort":     "off",
		"thinking":   "off",
	}
	if opts.ManagedLogPath != "" {
		derived["log"] = opts.ManagedLogPath
	}
	if len(libDirs) > 0 {
		derived["lib_dirs"] = libDirs
	}
	return PolystrataResolvedModel{
		ModelAsset:        trunkPath,
		ConfigPath:        filepath.Join(opts.OutDir, "strata-candidate.json"),
		DerivedConfig:     derived,
		ContextSize:       resolvedContext,
		FallbackTokenizer: tokenizerDir,
		ServedModel:       resolvedServed,
		Backend:           backend,
	}, nil
}
