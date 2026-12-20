package core

import (
	"cmp"
	"encoding/json"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const maxBuildJSONBytes = 64 << 10

var (
	polystrataLegacyModelFileKeys = []string{"gguf", "gguf_path", "model_path", "weights_path"}
	polystrataLegacyModelDirKeys  = []string{"model_dir", "pack_dir", "weights_dir"}
	splitGGUFPattern              = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})(\.gguf)$`)
)

func isSecondaryGGUFShard(name string) bool {
	m := splitGGUFPattern.FindStringSubmatch(name)
	if len(m) != 5 {
		return false
	}
	idx, err1 := strconv.Atoi(m[2])
	tot, err2 := strconv.Atoi(m[3])
	return err1 == nil && err2 == nil && tot >= 2 && idx > 1 && idx <= tot
}

type assetFileSize struct {
	path string
	size int64
}

type polystrataDedupeScope struct {
	dataDirs     []string
	coveredFiles map[string]bool
	coveredDirs  []string
}

func isPolystrataMTPDir(name string) bool {
	lower := strings.ToLower(name)
	return lower == "mtp" || strings.HasPrefix(lower, "mtp-")
}

func isPolystrataDataDirAuxiliaryRel(dir, canonPath string) bool {
	rel, err := filepath.Rel(dir, canonPath)
	if err != nil {
		return false
	}
	segs := strings.Split(filepath.ToSlash(rel), "/")
	if strings.EqualFold(segs[0], "packs") {
		return true
	}
	for _, seg := range segs[:len(segs)-1] {
		if isPolystrataMTPDir(seg) {
			return true
		}
	}
	return false
}

func (s polystrataDedupeScope) coversFile(canonPath string) bool {
	if s.coveredFiles[canonPath] {
		return true
	}
	for cf := range s.coveredFiles {
		if sameFileOrPath(canonPath, cf) {
			return true
		}
	}
	return slices.ContainsFunc(s.coveredDirs, func(dir string) bool { return pathWithinDirSameFS(dir, canonPath) })
}

func (s polystrataDedupeScope) covers(canonPath string) bool {
	if canonPath == "" || len(s.dataDirs) == 0 {
		return false
	}
	if (strings.EqualFold(filepath.Base(filepath.Dir(canonPath)), "mtp") && strings.HasPrefix(strings.ToLower(filepath.Base(canonPath)), "mtp-")) ||
		platforms.IsPolystrataAuxiliaryGGUF(canonPath) {
		return true
	}
	for _, dir := range s.dataDirs {
		if pathStrictlyInsideDirSameFS(canonPath, dir) {
			return isPolystrataDataDirAuxiliaryRel(dir, canonPath) || s.coversFile(canonPath)
		}
	}
	return false
}

func deduplicatePolystrataModels(entries []registryEntry, scope polystrataDedupeScope) []registryEntry {
	if len(scope.dataDirs) == 0 {
		return entries
	}
	filtered := make([]registryEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.model.Format != "gguf" || !scope.covers(entry.path) {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func polystrataInstallationDisplayName(instPath, workingDir string) string {
	roots := uniqueCleanPaths([]string{strings.TrimSpace(workingDir), filepath.Dir(instPath)})
	for _, root := range roots {
		if ver := readPolystrataReceiptVersion(root); ver != "" {
			return "PolyStrata · " + ver
		}
	}
	for _, root := range roots {
		for _, sub := range polystrataBuildJSONSubpaths() {
			if ver := readBuildJSONVersion(filepath.Join(root, sub)); ver != "" {
				return "PolyStrata · " + ver
			}
		}
	}
	slug := filepath.Base(filepath.Clean(cmp.Or(strings.TrimSpace(workingDir), filepath.Dir(instPath))))
	if slug != "" && slug != "." && slug != string(filepath.Separator) && !strings.EqualFold(slug, "polystrata") {
		return "PolyStrata · " + slug
	}
	return "PolyStrata"
}

func readBuildJSONVersion(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBuildJSONBytes {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	for _, key := range []string{"version", "release", "tag", "commit"} {
		val, ok := doc[key].(string)
		if !ok {
			continue
		}
		if trimmed := strings.Join(strings.Fields(val), " "); trimmed != "" {
			if key == "commit" && len(trimmed) > 12 {
				return trimmed[:8]
			}
			return trimmed
		}
	}
	return ""
}

func uniqueCleanPaths(raw []string) []string {
	out, seen := make([]string, 0, len(raw)), map[string]bool{}
	for _, item := range raw {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			if cleaned := filepath.Clean(trimmed); !seen[cleaned] {
				seen[cleaned] = true
				out = append(out, cleaned)
			}
		}
	}
	return out
}

type polystrataConfigDoc struct {
	Exe         string   `json:"exe"`
	Args        []string `json:"args"`
	Cwd         string   `json:"cwd"`
	ModelName   string   `json:"model_name"`
	DisplayName string   `json:"display_name"`
	Context     *int64   `json:"context"`
}

type polystrataDirScanSpec struct {
	dir, declFamily, declWorkDir, declDataDir string
}

func readPolystrataConfigEntry(full string) (polystrataConfigDoc, map[string]any, string, bool) {
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxStrataConfigBytes {
		return polystrataConfigDoc{}, nil, "", false
	}
	cfgRaw, err := os.ReadFile(full)
	if err != nil {
		return polystrataConfigDoc{}, nil, "", false
	}
	var cfg polystrataConfigDoc
	if json.Unmarshal(cfgRaw, &cfg) != nil || strings.TrimSpace(cfg.Exe) == "" || cfg.Args == nil {
		return polystrataConfigDoc{}, nil, "", false
	}
	var rawMap map[string]any
	_ = json.Unmarshal(cfgRaw, &rawMap)
	resolved, err := canonical(full)
	if err != nil {
		return polystrataConfigDoc{}, nil, "", false
	}
	return cfg, rawMap, resolved, true
}

func buildPolystrataConfigEntry(full, resolved string, cfg polystrataConfigDoc, rawMap map[string]any, spec polystrataDirScanSpec, scope *polystrataDedupeScope) registryEntry {
	bases := polystrataConfigBases(cfg.Cwd, spec.declWorkDir, filepath.Dir(full), spec.declDataDir)
	assetFiles, resolvedDirs, assetOK := validatePolystrataAssets(extractPolystrataAssetRefs(cfg.Args, rawMap), filepath.Dir(full), bases)
	available, reason := false, "polystrata_config_model_missing"
	var sizeBytes, residentBytes *int64
	var coveredPaths []string
	if assetOK {
		available, reason = true, ""
		var totalSize int64
		for _, f := range assetFiles {
			totalSize += f.size
			scope.coveredFiles[f.path] = true
			coveredPaths = append(coveredPaths, f.path)
		}
		scope.coveredDirs = append(scope.coveredDirs, resolvedDirs...)
		if totalSize > 0 {
			sizeBytes = ptr(totalSize)
			if res := estimatePolystrataResidentBytes(cfg.Args, bases, assetFiles, totalSize); res > 0 && res < totalSize {
				residentBytes = ptr(res)
			}
		}
	} else {
		assetFiles = nil
	}
	displayName := polystrataConfigDisplayName(cfg.DisplayName, cfg.ModelName, resolved)
	return registryEntry{
		path: resolved, rawPath: full, source: l10n.TR("core.registry.source.polystrata_config"),
		displayName: displayName, assetFiles: assetFiles,
		model: ModelAsset{
			Name: displayName, Format: "strata_pack", PackFamily: inferStrataPackFamily(spec.declFamily, resolved, rawMap),
			SizeBytes: sizeBytes, ResidentBytes: residentBytes, ContextLength: parsePolystrataContextLength(cfg.Args, cfg.Context),
			Available: available, Reason: reason, CoveredPaths: coveredPaths,
		},
	}
}

func scanPolystrataConfigDir(spec polystrataDirScanSpec, seen *[]string, scope *polystrataDedupeScope, entries *[]registryEntry) {
	dirEntries, err := os.ReadDir(spec.dir)
	if err != nil {
		return
	}
	for _, item := range dirEntries {
		name := item.Name()
		if item.IsDir() || !strings.HasPrefix(name, "strata-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		full := filepath.Join(spec.dir, name)
		cfg, rawMap, resolved, ok := readPolystrataConfigEntry(full)
		if !ok || containsSameDirEntry(*seen, resolved) {
			continue
		}
		*seen = append(*seen, resolved)
		*entries = append(*entries, buildPolystrataConfigEntry(full, resolved, cfg, rawMap, spec, scope))
	}
}

func addPolystrataScopeDataDir(scope *polystrataDedupeScope, dd string) string {
	canonDD, ok := canonicalNonSymlinkDir(dd)
	if !ok {
		return ""
	}
	for _, prev := range scope.dataDirs {
		if sameFileOrPath(prev, canonDD) {
			return prev
		}
	}
	scope.dataDirs = append(scope.dataDirs, canonDD)
	return canonDD
}

func scanPolystrataModelConfigs(installPaths, extraDataDirs []string) ([]registryEntry, polystrataDedupeScope) {
	entries, scope := []registryEntry{}, polystrataDedupeScope{coveredFiles: map[string]bool{}}
	var seen []string
	for _, instPath := range installPaths {
		decl, ok := readInstallationDecl(instPath)
		if !ok || !inferyard.SupportsRuntimeConfig(decl.Family) {
			continue
		}
		addPolystrataScopeDataDir(&scope, decl.DataDir)
		for _, dir := range polystrataConfigSearchDirs(decl.WorkingDirectory, decl.DataDir) {
			scanPolystrataConfigDir(polystrataDirScanSpec{dir, decl.Family, decl.WorkingDirectory, decl.DataDir}, &seen, &scope, &entries)
		}
	}
	for _, dd := range extraDataDirs {
		if canonDD := addPolystrataScopeDataDir(&scope, dd); canonDD != "" {
			dirFamily := strataFamilyFromPath(canonDD)
			for _, dir := range polystrataConfigSearchDirs("", canonDD) {
				scanPolystrataConfigDir(polystrataDirScanSpec{dir, dirFamily, "", canonDD}, &seen, &scope, &entries)
			}
		}
	}
	return entries, scope
}

func strataFamilyFromPath(raw string) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	parts := strings.Split(strings.ToLower(filepath.ToSlash(cleaned)), "/")
	for _, seg := range parts {
		if seg == "polystrata" || seg == "polystrata-data" || strings.HasPrefix(seg, "polystrata-") || seg == "engine-poly" {
			return inferyard.PolystrataFamily
		}
		if seg == "strata-data" || strings.HasPrefix(seg, "strata-v") {
			return inferyard.StrataFamily
		}
	}
	if slices.Contains(parts, "components") && slices.Contains(parts, "q4_lite") {
		return inferyard.StrataFamily
	}
	return ""
}

func strataPackPathCandidates(resolvedPath string, rawMap map[string]any) []string {
	exe, _ := rawMap["exe"].(string)
	cwd, _ := rawMap["cwd"].(string)
	candidates := []string{strings.TrimSpace(exe), strings.TrimSpace(cwd), resolvedPath}
	rawArgs, ok := rawMap["args"].([]any)
	if !ok {
		return candidates
	}
	args := make([]string, 0, len(rawArgs))
	for _, item := range rawArgs {
		if s, ok := item.(string); ok {
			args = append(args, s)
		}
	}
	for _, flag := range []string{"--pack", "--native", "--model"} {
		if v, found := extractStrataArgValue(args, flag); found {
			candidates = append(candidates, v)
		}
	}
	return candidates
}

func inferStrataPackFamily(declFamily, resolvedPath string, rawMap map[string]any) string {
	arch, _ := rawMap["arch"].(string)
	modelName, _ := rawMap["model_name"].(string)
	exe, _ := rawMap["exe"].(string)
	engine, _ := rawMap["engine"].(string)
	if strings.TrimSpace(arch) == "qwen4exp_q4_lite" ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(modelName)), "qwen4-35b-a3b-") ||
		strings.HasPrefix(strings.TrimSpace(exe), "component:strata-q4-lite") {
		return inferyard.StrataFamily
	}
	exeStem := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(exe)), filepath.Ext(strings.TrimSpace(exe))))
	if strings.TrimSpace(engine) == "strata-poly" || exeStem == "strata-poly" || exeStem == "strata-glm" {
		return inferyard.PolystrataFamily
	}
	for _, cand := range strataPackPathCandidates(resolvedPath, rawMap) {
		if fam := strataFamilyFromPath(cand); fam != "" {
			return fam
		}
	}
	return pickStrataFamily(declFamily)
}

func pickStrataFamily(family string) string {
	if inferyard.SupportsRuntimeConfig(family) {
		return family
	}
	return ""
}

func polystrataConfigSearchDirs(workingDir, dataDir string) []string {
	var dirs []string
	if workingDir != "" {
		dirs = append(dirs, workingDir, filepath.Join(workingDir, "install"))
		if termDir := filepath.Join(workingDir, "terminal"); isNonSymlinkDir(termDir) {
			dirs = append(dirs, termDir)
		}
	}
	if dataDir != "" {
		modelsDir := filepath.Join(dataDir, "models")
		dirs = append(dirs, dataDir, modelsDir)
		if subEntries, err := os.ReadDir(modelsDir); err == nil {
			for _, sub := range subEntries {
				if sub.Type()&os.ModeSymlink == 0 && sub.IsDir() {
					dirs = append(dirs, filepath.Join(modelsDir, sub.Name()))
				}
			}
		}
	}
	return dirs
}

func parsePolystrataContextLength(args []string, cfgContext *int64) *int64 {
	for _, flag := range []string{"--max-context", "--max-ctx"} {
		if rawCtx, ok := extractStrataArgValue(args, flag); ok {
			if parsed, err := strconv.ParseInt(rawCtx, 10, 64); err == nil && parsed > 0 {
				return ptr(parsed)
			}
		}
	}
	if cfgContext != nil && *cfgContext > 0 {
		return ptr(*cfgContext)
	}
	return nil
}

func polystrataConfigDisplayName(displayName, modelName, resolvedPath string) string {
	for _, raw := range []string{displayName, modelName} {
		if cleaned := strings.Join(strings.Fields(raw), " "); cleaned != "" {
			return cleaned
		}
	}
	base := filepath.Base(resolvedPath)
	return cmp.Or(strings.TrimSuffix(base, filepath.Ext(base)), base)
}
