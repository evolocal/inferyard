package platforms

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"sort"
	"strings"

	"inferyard/internal/evidence"
)

const AssetScanDefinition = "asset-scan.v1"

// ScanAssetsOptions configures ScanAssets (matching `inferyard assets scan` CLI flags).
type ScanAssetsOptions struct {
	ModelsRoots       []string
	EngineRoots       []string
	IncludeEngineMeta bool
	ModelCache        GGUFMetaStore
}

// AssetScanExecution holds the structured command result for `assets scan`.
type AssetScanExecution struct {
	ExitCode             int
	Status               string
	Completeness         string
	Limitations          []string
	Details              map[string]any
	Result               *AssetScan
	ErrReason            string // e.g. "io_error" for exit 4
	DiscoveredGGUFModels []map[string]any
}

type dirScanAcc struct {
	hasConfig           bool
	hasTokenizer        bool
	hasSafetensors      bool
	hasPytorchBin       bool
	hasQuantizeConfig   bool
	configPath          string
	tokenizerConfigPath string
	chatTemplatePath    string
	dirSize             int64
	auxBytes            int64
	ggufFiles           []string
	ninferFiles         []string
}

func classifyDirFile(acc *dirScanAcc, lower, resolved string) {
	switch lower {
	case "config.json":
		acc.hasConfig = true
		acc.configPath = resolved
	case "quantize_config.json", "quantization_config.json":
		acc.hasQuantizeConfig = true
	case "tokenizer.json", "tokenizer.model", "tiktoken.model":
		acc.hasTokenizer = true
	case "tokenizer_config.json":
		acc.hasTokenizer = true
		acc.tokenizerConfigPath = resolved
	case "chat_template.jinja":
		acc.chatTemplatePath = resolved
	default:
		if strings.HasSuffix(lower, ".safetensors") {
			acc.hasSafetensors = true
		} else if strings.HasPrefix(lower, "pytorch_model") && strings.HasSuffix(lower, ".bin") {
			acc.hasPytorchBin = true
		}
	}
}

func handleGGUFCandidate(acc *dirScanAcc, entryPath, resolved string, counted map[string]bool) {
	if !IsPolystrataAuxiliaryGGUF(entryPath) && !IsPolystrataAuxiliaryGGUF(resolved) {
		acc.ggufFiles = append(acc.ggufFiles, entryPath)
		return
	}
	rkey := safeResolveText(resolved)
	if !counted[rkey] {
		st, err := os.Stat(resolved)
		if err != nil {
			return
		}
		acc.auxBytes += st.Size()
		counted[rkey] = true
	}
}

func collectDirEntries(currentDir string, entries []fs.DirEntry, allowedRoots []string, counted map[string]bool) dirScanAcc {
	var acc dirScanAcc
	for _, ent := range entries {
		name := ent.Name()
		entryPath := evidence.JoinRaw(currentDir, name)
		resolved, ok := resolveControlledFile(entryPath, allowedRoots)
		if !ok {
			continue
		}
		lower := strings.ToLower(name)
		switch {
		case strings.HasSuffix(lower, ".gguf"):
			handleGGUFCandidate(&acc, entryPath, resolved, counted)
		case strings.HasSuffix(lower, ".ninfer"):
			acc.ninferFiles = append(acc.ninferFiles, resolved)
		case !strings.HasPrefix(name, "."):
			st, err := os.Stat(resolved)
			if err != nil {
				continue
			}
			acc.dirSize += st.Size()
			classifyDirFile(&acc, lower, resolved)
		}
	}
	return acc
}

func buildDirectoryAsset(currentDir string, acc *dirScanAcc, seenPaths map[string]bool, modelSizes map[string]int64) map[string]any {
	dirKey := currentDir
	if seenPaths[dirKey] {
		return map[string]any{
			"path":       dirKey,
			"size_bytes": modelSizes[dirKey],
		}
	}
	arch, ctxLen, kvArch, quantFormat := readDirectoryConfigDetails(
		acc.configPath,
		acc.hasSafetensors,
		acc.hasPytorchBin,
		acc.hasQuantizeConfig,
	)
	chatOK := hasDirectoryChatTemplate(currentDir, acc.tokenizerConfigPath, acc.chatTemplatePath)
	var reason any = "chat_template_unavailable"
	if chatOK {
		reason = nil
	}
	asset := map[string]any{
		"path":           dirKey,
		"name":           pathBaseName(currentDir),
		"format":         "directory",
		"size_bytes":     acc.dirSize,
		"architecture":   arch,
		"context_length": ctxLen,
		"available":      chatOK,
		"reason":         reason,
	}
	applyKVArchFields(asset, kvArch)
	if quantFormat != "" {
		asset["quant_format"] = quantFormat
	}
	return asset
}

type modelRootScanState struct {
	hubRoots           []string
	seenPaths          map[string]bool
	models             []map[string]any
	ggufModels         []map[string]any
	modelSizes         map[string]int64
	countedGlobalFiles map[string]bool
	totalModelBytes    int64
}

func (st *modelRootScanState) recordAsset(counted map[string]bool, usage *int64, asset map[string]any, files []ggufFileSize) {
	key := asString(asset["path"])
	var sizeVal int64
	if sz, ok := strictInt(asset["size_bytes"]); ok {
		sizeVal = sz
	}
	isNewModel := !st.seenPaths[key]
	if isNewModel {
		st.seenPaths[key] = true
		st.models = append(st.models, asset)
		st.modelSizes[key] = sizeVal
	}
	if len(files) > 0 {
		for _, f := range files {
			if !counted[f.path] {
				counted[f.path] = true
				*usage += f.size
			}
			if !st.countedGlobalFiles[f.path] {
				st.countedGlobalFiles[f.path] = true
				st.totalModelBytes += f.size
			}
		}
		return
	}
	if !counted[key] {
		counted[key] = true
		*usage += st.modelSizes[key]
	}
	if isNewModel && !st.countedGlobalFiles[key] {
		st.countedGlobalFiles[key] = true
		st.totalModelBytes += sizeVal
	}
}

func scanModelsRoot(ctx context.Context, root string, st *modelRootScanState) (int64, error) {
	var usage int64
	counted := map[string]bool{}
	var allGGUFFiles []string

	err := walkBounded(ctx, root, ModelScanDepth, func(w walkedDir) error {
		allowedRoots := allowedRootsForDir(w.currentDir, w.rootReal, st.hubRoots)
		acc := collectDirEntries(w.currentDir, w.files, allowedRoots, counted)
		usage += acc.auxBytes
		allGGUFFiles = append(allGGUFFiles, acc.ggufFiles...)
		for _, nfPath := range acc.ninferFiles {
			stem := pathStem(nfPath)
			st.recordAsset(counted, &usage, NinferAssetFromInfo(InspectNinferFile(nfPath, stem), stem), nil)
		}
		if acc.hasConfig && acc.hasTokenizer && (acc.hasSafetensors || acc.hasPytorchBin) {
			st.recordAsset(counted, &usage, buildDirectoryAsset(w.currentDir, &acc, st.seenPaths, st.modelSizes), nil)
		}
		return nil
	})
	if err != nil {
		return usage, err
	}
	for _, entry := range inspectGGUFEntriesDetailedCtx(ctx, allGGUFFiles, true) {
		if !st.seenPaths[asString(entry.info["path"])] {
			st.ggufModels = append(st.ggufModels, entry.info)
		}
		st.recordAsset(counted, &usage, modelAssetFromInfo(entry.info, pathStem(asString(entry.info["path"])), "gguf"), entry.files)
	}
	return usage, nil
}

func assetScanIOError() *AssetScanExecution {
	return &AssetScanExecution{
		ExitCode:     4,
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{"io_error"},
		ErrReason:    "io_error",
	}
}

func classifyAssetScanErr(err error) (*AssetScanExecution, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}
	return assetScanIOError(), nil
}

func scanAllModelRoots(ctx context.Context, modelRoots []string) ([]map[string]any, []map[string]any, int64, []map[string]any, error) {
	st := &modelRootScanState{
		hubRoots:           hfHubCacheRoots(),
		seenPaths:          map[string]bool{},
		models:             []map[string]any{},
		modelSizes:         map[string]int64{},
		countedGlobalFiles: map[string]bool{},
		ggufModels:         []map[string]any{},
	}
	roots := []map[string]any{}

	for _, spec := range uniqueRoots(modelRoots) {
		usage, err := scanModelsRoot(ctx, spec.raw, st)
		if err != nil {
			return nil, nil, 0, nil, err
		}
		roots = append(roots, map[string]any{
			"path":             spec.resolved,
			"kind":             "models",
			"disk_usage_bytes": usage,
			"disk_free_bytes":  scanRootDiskFreeBytes(spec.raw),
		})
	}
	sort.Slice(st.models, func(i, j int) bool {
		return asString(st.models[i]["path"]) < asString(st.models[j]["path"])
	})
	sort.Slice(st.ggufModels, func(i, j int) bool {
		return asString(st.ggufModels[i]["path"]) < asString(st.ggufModels[j]["path"])
	})
	return st.models, roots, st.totalModelBytes, st.ggufModels, nil
}

func scanAllEngineRoots(
	ctx context.Context, rawRoots []string, includeMeta bool, deletableRoots []string,
) ([]map[string]any, []map[string]any, error) {
	engines := []map[string]any{}
	seenEngines := map[string]bool{}
	engineSizes := map[string]int64{}
	roots := []map[string]any{}

	for _, spec := range uniqueRoots(rawRoots) {
		usage, err := scanEngineRoot(
			ctx, spec.raw, seenEngines, &engines, engineSizes,
			includeMeta, deletableRoots,
		)
		if err != nil {
			return nil, nil, err
		}
		roots = append(roots, map[string]any{
			"path":             spec.resolved,
			"kind":             "engines",
			"disk_usage_bytes": usage,
			"disk_free_bytes":  scanRootDiskFreeBytes(spec.raw),
		})
	}
	sortEngines(engines)
	return engines, roots, nil
}

// ScanAssets performs read-only discovery of local model and engine assets,
// matching application/asset_scan.py:execute + asset_scan.py:scan_assets +
// engine_scan_meta.py:merge_managed_engine_installations.
func ScanAssets(ctx context.Context, opts ScanAssetsOptions) (*AssetScanExecution, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.ModelCache != nil {
		ctx = WithGGUFMetaStore(ctx, opts.ModelCache)
	}
	engineRoots := nonBlankRoots(opts.EngineRoots)
	var deletableRoots []string
	if opts.IncludeEngineMeta {
		deletableRoots = engineRoots
	}

	models, modelRootSummaries, totalModelBytes, ggufModels, err := scanAllModelRoots(ctx, opts.ModelsRoots)
	if err != nil {
		return classifyAssetScanErr(err)
	}
	engines, engineRootSummaries, err := scanAllEngineRoots(ctx, opts.EngineRoots, opts.IncludeEngineMeta, deletableRoots)
	if err != nil {
		return classifyAssetScanErr(err)
	}
	roots := append(modelRootSummaries, engineRootSummaries...)

	details := map[string]any{
		"definition":          AssetScanDefinition,
		"models":              models,
		"engines":             engines,
		"roots":               roots,
		"total_model_bytes":   totalModelBytes,
		"model_requests_sent": 0,
	}

	if err := mergeManagedEngineInstallations(ctx, details, engineRoots, opts.IncludeEngineMeta, deletableRoots); err != nil {
		return classifyAssetScanErr(err)
	}
	if opts.IncludeEngineMeta {
		annotateScannedEnginePackages(details)
	}

	execRes := &AssetScanExecution{
		ExitCode:             0,
		Status:               "scanned",
		Completeness:         "complete",
		Limitations:          []string{},
		Details:              details,
		DiscoveredGGUFModels: ggufModels,
	}
	if typed, tErr := AssetScanFromMap(details); tErr == nil {
		execRes.Result = &typed
	}
	return execRes, nil
}
