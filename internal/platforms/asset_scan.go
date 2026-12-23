package platforms

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	AssetScanDefinition, managedEngineReceiptName, managedEngineDefinition = "asset-scan.v1", ".inferyard-managed-engine.json", "inferyard-managed-engine.v1"
	ModelScanDepth, EngineScanDepth, maxManagedReceiptBytes                = 4, 4, 1 << 20
)

var (
	SkipDirectories     = stringSet("venv", "env", "node_modules", "site-packages", "__pycache__")
	EngineBinaryNames   = buildDirectEngineBinaryNames()
	errInvalidAssetScan = errors.New("invalid asset scan result")
	errRootNotDirectory = errors.New("not a directory")
	releaseTagRE        = regexp.MustCompile(`(?i)/releases/download/([^/?#]+)/`)
	prismVerRE          = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(prism-b\d{3,6}(?:-[0-9a-f]{6,40})?)(?:$|[^a-z0-9])`)
	buildVerRE          = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(b\d{3,6})(?:$|[^a-z0-9])`)
	semverRE            = regexp.MustCompile(`(?:^|[^a-z0-9])v?(\d+\.\d+\.\d+(?:[.-][0-9A-Za-z]+)*)(?:$|[^a-z0-9])`)
	variantPatterns     = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"cuda", regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(cuda|cu1\d{2}|cudart)(?:$|[^a-z0-9])`)},
		{"metal", regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(metal|macos-arm64|darwin-arm64)(?:$|[^a-z0-9])`)},
		{"vulkan", regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(vulkan)(?:$|[^a-z0-9])`)},
		{"rocm", regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(rocm|hip)(?:$|[^a-z0-9])`)},
		{"sycl", regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(sycl)(?:$|[^a-z0-9])`)},
		{"cpu", regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(cpu)(?:$|[^a-z0-9])`)},
	}
)

func buildDirectEngineBinaryNames() map[string]bool {
	out := stringSet("ninfer-kvmem-server", "ninfer-kvmem-server.exe")
	for _, id := range engine.IDsByStrategy(engine.UpdateStrategyDirectBinary) {
		if det, ok := engine.DetectionOf(id); ok {
			for _, name := range det.ServeBinaryNames {
				out[strings.ToLower(name)] = true
			}
		}
	}
	return out
}

type (
	ScanAssetsOptions struct {
		ModelsRoots, EngineRoots []string
		IncludeEngineMeta        bool
		ModelCache               GGUFMetaStore
	}
	AssetScanExecution struct {
		ExitCode             int
		Status, Completeness string
		Limitations          []string
		Details              map[string]any
		Result               *AssetScan
		ErrReason            string
		DiscoveredGGUFModels []map[string]any
	}
	ScannedModel struct {
		Path               string  `json:"path"`
		DeletePath         string  `json:"delete_path,omitempty"`
		Name               string  `json:"name"`
		Format             string  `json:"format"`
		SizeBytes          *int64  `json:"size_bytes"`
		Architecture       *string `json:"architecture"`
		ContextLength      *int64  `json:"context_length"`
		BlockCount         *int64  `json:"block_count,omitempty"`
		HeadCountKV        *int64  `json:"head_count_kv,omitempty"`
		HeadDim            *int64  `json:"head_dim,omitempty"`
		KVElementsPerToken *int64  `json:"kv_elements_per_token,omitempty"`
		FileType           *int64  `json:"file_type,omitempty"`
		QuantFormat        string  `json:"quant_format,omitempty"`
		Available          bool    `json:"available"`
		Reason             *string `json:"reason"`
		Deletable          *bool   `json:"deletable,omitempty"`
	}
	ScannedEngine struct {
		Path         string            `json:"path"`
		DeletePath   string            `json:"delete_path,omitempty"`
		Receipt      *string           `json:"receipt"`
		ModifiedNs   int64             `json:"modified_ns"`
		Family       string            `json:"family,omitempty"`
		Version      string            `json:"version,omitempty"`
		Distribution string            `json:"distribution,omitempty"`
		Backend      string            `json:"backend,omitempty"`
		InstallMode  string            `json:"install_mode,omitempty"`
		Python       string            `json:"python,omitempty"`
		Packages     map[string]string `json:"packages,omitempty"`
		Managed      *bool             `json:"managed,omitempty"`
		Deletable    *bool             `json:"deletable,omitempty"`
	}
	ScannedRoot struct {
		Path           string `json:"path"`
		Kind           string `json:"kind"`
		DiskUsageBytes int64  `json:"disk_usage_bytes"`
		DiskFreeBytes  *int64 `json:"disk_free_bytes"`
	}
	AssetScan struct {
		Definition        string          `json:"definition"`
		Models            []ScannedModel  `json:"models"`
		Engines           []ScannedEngine `json:"engines"`
		Roots             []ScannedRoot   `json:"roots,omitempty"`
		TotalModelBytes   *int64          `json:"total_model_bytes,omitempty"`
		ModelRequestsSent int             `json:"model_requests_sent"`
	}
	rootSpec  struct{ raw, resolved string }
	walkedDir struct {
		rootReal, currentDir string
		files                []fs.DirEntry
	}
	modelRootScanState struct {
		hubRoots                      []string
		seenPaths, countedGlobalFiles map[string]bool
		models                        []ScannedModel
		ggufModels                    []map[string]any
		modelSizes                    map[string]int64
		totalModelBytes               int64
	}
)

func (a AssetScan) Validate() error {
	if a.Definition != AssetScanDefinition || a.ModelRequestsSent != 0 || a.Models == nil || a.Engines == nil || (a.TotalModelBytes != nil && *a.TotalModelBytes < 0) ||
		slices.ContainsFunc(a.Roots, func(r ScannedRoot) bool {
			return strings.TrimSpace(r.Path) == "" || (r.Kind != "models" && r.Kind != "engines") || r.DiskUsageBytes < 0 || (r.DiskFreeBytes != nil && *r.DiskFreeBytes < 0)
		}) ||
		slices.ContainsFunc(a.Models, func(m ScannedModel) bool {
			return strings.TrimSpace(m.Path) == "" || (m.Format != "gguf" && m.Format != "ninfer" && m.Format != "directory") || (m.BlockCount != nil && *m.BlockCount <= 0) || (m.HeadCountKV != nil && *m.HeadCountKV <= 0) || (m.HeadDim != nil && *m.HeadDim <= 0) || (m.KVElementsPerToken != nil && *m.KVElementsPerToken <= 0) || (m.Available && m.Reason != nil && *m.Reason != "") || (!m.Available && (m.Reason == nil || strings.TrimSpace(*m.Reason) == ""))
		}) ||
		slices.ContainsFunc(a.Engines, func(e ScannedEngine) bool {
			return strings.TrimSpace(e.Path) == "" || e.ModifiedNs < 0 || (e.Receipt != nil && strings.TrimSpace(*e.Receipt) == "")
		}) {
		return errInvalidAssetScan
	}
	return nil
}
func (e *AssetScanExecution) TypedResult() (AssetScan, error) {
	if e == nil || e.ExitCode != 0 {
		return AssetScan{}, errInvalidAssetScan
	}
	if e.Result != nil {
		return *e.Result, e.Result.Validate()
	}
	var out AssetScan
	if v, ok := e.Details["total_model_bytes"]; e.Details == nil || e.Details["models"] == nil || e.Details["engines"] == nil || (ok && v == nil) {
		return AssetScan{}, errInvalidAssetScan
	}
	if raw, err := json.Marshal(e.Details); err != nil || json.Unmarshal(raw, &out) != nil || out.Validate() != nil {
		return AssetScan{}, errInvalidAssetScan
	}
	return out, nil
}
func uniqueRoots(rawRoots []string) []rootSpec {
	items, seen := make([]rootSpec, 0, len(rawRoots)), make(map[string]bool, len(rawRoots))
	for _, raw := range rawRoots {
		if strings.TrimSpace(raw) != "" {
			if key := safeResolveText(raw); !seen[key] {
				seen[key], items = true, append(items, rootSpec{raw, key})
			}
		}
	}
	return items
}
func pathBaseName(p string) string {
	base := filepath.Base(p)
	return pick(base != "." && base != "/" && base != string(os.PathSeparator) && !(runtime.GOOS == "windows" && strings.HasSuffix(base, `\`)), base, "")
}
func isPathWithinRoots(path string, allowedRoots []string) bool {
	resolved, err := evidence.ResolvePathStrict(path)
	return err == nil && slices.ContainsFunc(allowedRoots, func(r string) bool {
		rr, e := evidence.ResolvePathStrict(r)
		return e == nil && fileio.IsWithinRoot(resolved, rr)
	})
}
func isDirNoSymlink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink == 0 && st.IsDir()
}
func isRegExec(path string) (os.FileInfo, bool) {
	st, ok := isRegFile(path)
	return st, ok && (runtime.GOOS == "windows" || st.Mode().Perm()&0o111 != 0)
}
func hfHubCacheRoots() []string {
	var cands, roots []string
	cands = appendIf(cands, os.Getenv("HF_HUB_CACHE") != "", os.Getenv("HF_HUB_CACHE"))
	cands = appendIf(cands, os.Getenv("HF_HOME") != "", evidence.JoinRaw(os.Getenv("HF_HOME"), "hub"))
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".cache", "huggingface", "hub"))
	}
	for _, c := range cands {
		r, err := evidence.ResolvePathStrict(c)
		roots = appendIf(roots, err == nil && fileio.IsDir(r), r)
	}
	return dedupeStrings(roots)
}
func allowedRootsForDir(currentDir, rootReal string, hubRoots []string) []string {
	allowed := append([]string{rootReal, currentDir}, hubRoots...)
	for anc := currentDir; ; {
		if strings.HasPrefix(pathBaseName(anc), "models--") {
			if snaps := evidence.JoinRaw(anc, "snapshots"); filepath.Clean(currentDir) == filepath.Clean(snaps) || fileio.IsWithinRoot(currentDir, snaps) {
				blobs, err := evidence.ResolvePathStrict(evidence.JoinRaw(anc, "blobs"))
				allowed = append(appendIf(allowed, err == nil && fileio.IsDir(blobs), blobs), anc)
				break
			}
		}
		if parent := filepath.Dir(anc); parent == anc {
			break
		} else {
			anc = parent
		}
	}
	return dedupeStrings(allowed)
}
func AllowedModelFileRoots(modelDir string, roots []string) []string {
	allowed := make([]string, 0, len(roots)+4)
	for _, r := range roots {
		resolved, err := evidence.ResolvePathStrict(r)
		allowed = appendIf(allowed, err == nil && fileio.IsDir(resolved), resolved)
	}
	hubRoots := hfHubCacheRoots()
	if dirReal := strings.TrimSpace(modelDir); dirReal != "" {
		if resolved, err := evidence.ResolvePathStrict(dirReal); err == nil {
			dirReal = resolved
		}
		return dedupeStrings(append(allowed, allowedRootsForDir(dirReal, dirReal, hubRoots)...))
	}
	return dedupeStrings(append(allowed, hubRoots...))
}
func resolveControlledFile(entryPath string, allowedRoots []string) (string, bool) {
	lstat, err := os.Lstat(entryPath)
	if err != nil {
		return "", false
	}
	if lstat.Mode().IsRegular() {
		return entryPath, true
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		if target, err := evidence.ResolvePathStrict(entryPath); err == nil && fileio.IsRegularFile(target) && slices.ContainsFunc(allowedRoots, func(r string) bool { return fileio.IsWithinRoot(target, r) }) {
			return target, true
		}
	}
	return "", false
}
func scanRootDiskFreeBytes(root string) *int64 {
	if resolved, err := evidence.ResolvePathStrict(root); err == nil && fileio.IsDir(resolved) {
		if free, err := DiskFreeBytes(resolved); err == nil {
			return &free
		}
	}
	return nil
}
func walkBounded(ctx context.Context, root string, maxDepth int, visit func(walkedDir) error) error {
	err := ctx.Err()
	if _, lErr := os.Lstat(root); err == nil && lErr != nil {
		return pick(errors.Is(lErr, os.ErrNotExist), error(nil), lErr)
	}
	rootReal := tryGet(&err, func() (string, error) { return evidence.ResolvePathStrict(root) })
	st := tryGet(&err, func() (os.FileInfo, error) { return os.Stat(rootReal) })
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errRootNotDirectory
	}
	type item struct {
		dir   string
		depth int
	}
	for pending := []item{{rootReal, 0}}; len(pending) > 0; pending = pending[1:] {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur := pending[0]
		entries, err := os.ReadDir(cur.dir)
		if err != nil {
			if cur.depth == 0 {
				return err
			}
			continue
		}
		files := make([]fs.DirEntry, 0, len(entries))
		for _, ent := range entries {
			if ent.Type()&os.ModeSymlink == 0 && ent.IsDir() {
				name := ent.Name()
				pending = appendIf(pending, cur.depth < maxDepth && !strings.HasPrefix(name, ".") && !SkipDirectories[name], item{evidence.JoinRaw(cur.dir, name), cur.depth + 1})
			} else {
				files = append(files, ent)
			}
		}
		if err := visit(walkedDir{rootReal, cur.dir, files}); err != nil {
			return err
		}
	}
	return nil
}
func (st *modelRootScanState) recordModel(counted map[string]bool, usage *int64, m ScannedModel, files []ggufFileSize) {
	sizeVal, isNew := asInt64Default(ptrVal(m.SizeBytes), 0), !st.seenPaths[m.Path]
	if isNew {
		st.seenPaths[m.Path], st.modelSizes[m.Path], st.models = true, sizeVal, append(st.models, m)
	}
	if len(files) > 0 {
		for _, f := range files {
			if !counted[f.path] {
				counted[f.path], *usage = true, *usage+f.size
			}
			if !st.countedGlobalFiles[f.path] {
				st.countedGlobalFiles[f.path], st.totalModelBytes = true, st.totalModelBytes+f.size
			}
		}
		return
	}
	if !counted[m.Path] {
		counted[m.Path], *usage = true, *usage+st.modelSizes[m.Path]
	}
	if isNew && !st.countedGlobalFiles[m.Path] {
		st.countedGlobalFiles[m.Path], st.totalModelBytes = true, st.totalModelBytes+sizeVal
	}
}
func scanModelsRoot(ctx context.Context, root string, st *modelRootScanState) (int64, error) {
	var usage int64
	counted, allGGUF := map[string]bool{}, []string(nil)
	isOllama := IsOllamaModelsDir(root)
	var ollamaManifestsDir, ollamaBlobsDir string
	if isOllama {
		if rootReal, err := evidence.ResolvePathStrict(root); err == nil {
			ollamaManifestsDir, ollamaBlobsDir = filepath.Join(rootReal, "manifests"), filepath.Join(rootReal, "blobs")
		}
		for _, cand := range DiscoverOllamaModels(ctx, root) {
			res := inspectGGUFFileCtx(ctx, cand.BlobPath, cand.DisplayName)
			info := res.info
			info["name"] = cand.DisplayName
			p := asString(info["path"])
			var files []ggufFileSize
			if sz, ok := strictInt(info["size_bytes"]); ok && sz > 0 {
				files = append(files, ggufFileSize{p, sz})
			}
			if cand.ProjectorPath != "" {
				if fi, ok := isRegFile(cand.ProjectorPath); ok && fi.Size() > 0 {
					pk := safeResolveText(cand.ProjectorPath)
					files = append(files, ggufFileSize{pk, fi.Size()})
					if asString(info["status"]) == "available" {
						info["size_bytes"] = asInt64Default(info["size_bytes"], 0) + fi.Size()
					}
				}
			}
			if !st.seenPaths[p] {
				st.ggufModels = append(st.ggufModels, info)
			}
			st.recordModel(counted, &usage, scannedModelFromInfo(info, cand.DisplayName, "gguf"), files)
		}
	}
	err := walkBounded(ctx, root, ModelScanDepth, func(w walkedDir) error {
		if isOllama && ((ollamaManifestsDir != "" && (w.currentDir == ollamaManifestsDir || fileio.IsWithinRoot(w.currentDir, ollamaManifestsDir))) ||
			(ollamaBlobsDir != "" && (w.currentDir == ollamaBlobsDir || fileio.IsWithinRoot(w.currentDir, ollamaBlobsDir)))) {
			return nil
		}
		allowed := allowedRootsForDir(w.currentDir, w.rootReal, st.hubRoots)
		var (
			hasConfig, hasTok, hasSafe, hasPT, hasQuant bool
			cfgPath, tokCfgPath, chatTplPath            string
			dirSize                                     int64
			ninferFiles                                 []string
		)
		for _, ent := range w.files {
			name, entryPath := ent.Name(), evidence.JoinRaw(w.currentDir, ent.Name())
			resolved, ok := resolveControlledFile(entryPath, allowed)
			if !ok {
				continue
			}
			switch lower := strings.ToLower(name); {
			case strings.HasSuffix(lower, ".gguf"):
				if !IsPolystrataAuxiliaryGGUF(entryPath) && !IsPolystrataAuxiliaryGGUF(resolved) {
					allGGUF = append(allGGUF, entryPath)
				} else if rkey := safeResolveText(resolved); !counted[rkey] {
					if fi, err := os.Stat(resolved); err == nil {
						usage, counted[rkey] = usage+fi.Size(), true
					}
				}
			case strings.HasSuffix(lower, ".ninfer"):
				ninferFiles = append(ninferFiles, resolved)
			case !strings.HasPrefix(name, "."):
				fi, err := os.Stat(resolved)
				if err != nil {
					continue
				}
				dirSize += fi.Size()
				switch lower {
				case "config.json":
					hasConfig, cfgPath = true, resolved
				case "quantize_config.json", "quantization_config.json":
					hasQuant = true
				case "tokenizer.json", "tokenizer.model", "tiktoken.model":
					hasTok = true
				case "tokenizer_config.json":
					hasTok, tokCfgPath = true, resolved
				case "chat_template.jinja":
					chatTplPath = resolved
				default:
					hasSafe = hasSafe || strings.HasSuffix(lower, ".safetensors")
					hasPT = hasPT || (strings.HasPrefix(lower, "pytorch_model") && strings.HasSuffix(lower, ".bin"))
				}
			}
		}
		for _, nf := range ninferFiles {
			stem := pathStem(nf)
			st.recordModel(counted, &usage, scannedModelFromInfo(InspectNinferFile(nf, stem), stem, "ninfer"), nil)
		}
		if hasConfig && hasTok && (hasSafe || hasPT) {
			if st.seenPaths[w.currentDir] {
				sz := st.modelSizes[w.currentDir]
				st.recordModel(counted, &usage, ScannedModel{Path: w.currentDir, SizeBytes: &sz}, nil)
			} else {
				arch, ctxLen, kvArch, quant := readDirectoryConfigDetails(cfgPath, hasSafe, hasPT, hasQuant)
				chatOK := hasDirectoryChatTemplate(w.currentDir, tokCfgPath, chatTplPath)
				dirName := pathBaseName(w.currentDir)
				if hfName, ok := HFSnapshotDisplayName(w.currentDir); ok {
					dirName = hfName
				}
				m := ScannedModel{Path: w.currentDir, Name: dirName, Format: "directory", SizeBytes: &dirSize, Architecture: optStrPtr(arch), ContextLength: optPosInt64Ptr(ctxLen), QuantFormat: quant, Available: chatOK, Reason: pick(chatOK, nil, strPtr("chat_template_unavailable"))}
				applyKVArchToModel(&m, kvArch)
				st.recordModel(counted, &usage, m, nil)
			}
		}
		return nil
	})
	if err != nil {
		return usage, err
	}
	for _, entry := range inspectGGUFEntriesDetailedCtx(ctx, allGGUF, true) {
		p := asString(entry.info["path"])
		if !st.seenPaths[p] {
			st.ggufModels = append(st.ggufModels, entry.info)
		}
		st.recordModel(counted, &usage, scannedModelFromInfo(entry.info, pathStem(p), "gguf"), entry.files)
	}
	return usage, nil
}
func extractVersion(text string) string {
	if m := releaseTagRE.FindStringSubmatch(text); len(m) > 1 {
		if tag := strings.TrimSpace(m[1]); prismVerRE.MatchString(tag) || buildVerRE.MatchString(tag) || semverRE.MatchString(tag) {
			return tag
		}
	}
	for _, spec := range []struct {
		re    *regexp.Regexp
		lower bool
	}{{prismVerRE, true}, {buildVerRE, true}, {semverRE, false}} {
		if m := spec.re.FindStringSubmatch(text); len(m) > 1 {
			return pick(spec.lower, strings.ToLower(m[1]), m[1])
		}
	}
	return ""
}
func ExtractVariantFromText(text string) string {
	for _, vp := range variantPatterns {
		if vp.re.MatchString(text) {
			return vp.name
		}
	}
	return ""
}
func ComposeDistribution(version, variant string) string {
	return pick(version != "" && variant != "", version+"-"+variant, firstNonBlankText(variant, version))
}
func firstTruthyStr(values ...any) string {
	for _, v := range values {
		if s := truthyStringField(v); s != "" {
			return s
		}
	}
	return ""
}
func readJSONDictFile(path string, allowSymlink bool) map[string]any {
	if path == "" || (!allowSymlink && !fileio.IsRegularNonSymlink(path)) || (allowSymlink && !fileio.IsRegularFile(path)) {
		return nil
	}
	if raw, err := os.ReadFile(path); err == nil {
		doc, _ := decodeJSONObjectBytes(raw)
		return doc
	}
	return nil
}
func readManagedEngineReceipt(installDir string) map[string]any {
	path := evidence.JoinRaw(installDir, managedEngineReceiptName)
	if lstat, err := os.Lstat(path); err != nil || lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() || lstat.Size() > maxManagedReceiptBytes {
		return nil
	}
	if doc := readJSONDictFile(path, false); doc["definition"] == managedEngineDefinition && strings.TrimSpace(truthyStringField(doc["family"])) != "" && strings.TrimSpace(truthyStringField(doc["install_mode"])) != "" {
		return doc
	}
	return nil
}
func readPyvenvCfg(cfgPath string, rejectDup bool) map[string]string {
	if !fileio.IsRegularFile(cfgPath) {
		return nil
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil || !utf8.Valid(raw) {
		return nil
	}
	vals := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n"), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			nk := strings.ToLower(strings.TrimSpace(k))
			if _, dup := vals[nk]; dup {
				if rejectDup {
					return nil
				}
				continue
			}
			vals[nk] = strings.TrimSpace(v)
		}
	}
	return vals
}
func readVenvPythonMinor(venvDir string) string {
	if !isDirNoSymlink(venvDir) {
		return ""
	}
	parse3 := func(raw string) string {
		if parts := strings.Split(raw, "."); len(parts) >= 2 && parts[0] == "3" && isAllASCIIDigits(parts[1]) {
			return "3." + parts[1]
		}
		return ""
	}
	if cfgPath := evidence.JoinRaw(venvDir, "pyvenv.cfg"); fileio.IsRegularNonSymlink(cfgPath) {
		if ver := parse3(readPyvenvCfg(cfgPath, false)["version"]); ver != "" {
			return ver
		}
	}
	if entries, err := os.ReadDir(evidence.JoinRaw(venvDir, "lib")); err == nil {
		for _, ent := range entries {
			if after, ok := strings.CutPrefix(ent.Name(), "python"); ok && strings.HasPrefix(after, "3.") {
				if ver := parse3(after); ver != "" {
					return ver
				}
			}
		}
	}
	return ""
}
func venvSiteDirs(venvDir string) []string {
	win := filepath.Join(venvDir, "Lib", "site-packages")
	sites := appendIf([]string(nil), fileio.IsDir(win), win)
	for _, lib := range []string{"lib", "lib64"} {
		libDir := filepath.Join(venvDir, lib)
		if entries, err := os.ReadDir(libDir); err == nil {
			for _, ent := range entries {
				if !strings.HasPrefix(ent.Name(), ".") && strings.HasPrefix(strings.ToLower(ent.Name()), "python") {
					site := filepath.Join(libDir, ent.Name(), "site-packages")
					sites = appendIf(sites, fileio.IsDir(site), site)
				}
			}
		}
	}
	slices.Sort(sites)
	return sites
}
func readVenvPackageVersion(venvDir, family string) string {
	upd, ok := engine.UpdateSpecOf(family)
	if !ok || upd.Strategy != engine.UpdateStrategyManagedVenv || upd.VenvPackage == "" || !isDirNoSymlink(venvDir) {
		return ""
	}
	pkg := upd.VenvPackage
	pUnder, pDash := strings.ReplaceAll(pkg, "-", "_")+"-", pkg+"-"
	for _, site := range venvSiteDirs(venvDir) {
		entries, _ := os.ReadDir(site)
		for _, ent := range entries {
			name := ent.Name()
			if low := strings.ToLower(strings.TrimSuffix(name, ".dist-info")); strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".dist-info") || (!strings.HasPrefix(low, pUnder) && !strings.HasPrefix(low, pDash)) {
				continue
			}
			for _, mf := range []string{"METADATA", "PKG-INFO"} {
				raw, err := os.ReadFile(filepath.Join(site, name, mf))
				if err != nil || len(raw) == 0 {
					continue
				}
				norm := strings.ReplaceAll(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\r", "\n") + "\n\n"
				if hdr, _ := textproto.NewReader(bufio.NewReader(strings.NewReader(norm))).ReadMIMEHeader(); hdr != nil {
					if v := strings.TrimSpace(hdr.Get("Version")); v != "" {
						return v
					}
				}
				break
			}
		}
	}
	return ""
}
func envRootForPython(executable string) string {
	parent := filepath.Dir(executable)
	return pick(pathBaseName(parent) == "bin" || pathBaseName(parent) == "Scripts", filepath.Dir(parent), parent)
}
func vllmInstallationBackend(instDir string, instDoc map[string]any, family string) string {
	exe := strings.TrimSpace(asString(instDoc["executable"]))
	hw, okHW := engine.HardwareOf(family)
	if !okHW || !hw.SupportsAppleMetalVenv || PlatformName() != "Darwin" || exe == "" {
		return ""
	}
	if !filepath.IsAbs(exe) {
		exe = evidence.JoinRaw(instDir, exe)
	}
	envDir := envRootForPython(exe)
	sites := venvSiteDirs(envDir)
	if cfg := readPyvenvCfg(filepath.Join(envDir, "pyvenv.cfg"), true); cfg != nil && strings.EqualFold(cfg["include-system-site-packages"], "true") {
		if home := cfg["home"]; home != "" && filepath.IsAbs(home) {
			bn := strings.ToLower(pathBaseName(home))
			for _, r := range pick(bn == "bin" || bn == "scripts", []string{filepath.Dir(home), home}, []string{home}) {
				sites = append(sites, venvSiteDirs(r)...)
			}
			sites = dedupeStrings(sites)
		}
	}
	for _, site := range sites {
		if fileio.IsDir(filepath.Join(site, "vllm_metal")) {
			return "metal"
		}
		if entries, err := os.ReadDir(site); err == nil && slices.ContainsFunc(entries, func(e os.DirEntry) bool {
			n := e.Name()
			return !strings.HasPrefix(n, ".") && strings.HasPrefix(n, "vllm_metal-") && strings.HasSuffix(n, ".dist-info")
		}) {
			return "metal"
		}
	}
	if det, ok := engine.DetectionOf(family); ok {
		for _, site := range sites {
			for _, marker := range det.PythonSiteMarkers {
				if fileio.IsRegularFile(filepath.Join(site, filepath.FromSlash(marker))) {
					return "cpu"
				}
				if strings.HasSuffix(marker, ".py") {
					stem := strings.TrimSuffix(marker, ".py")
					if fileio.IsRegularFile(filepath.Join(site, filepath.FromSlash(stem), "__init__.py")) {
						return "cpu"
					}
					if top, _, hasSlash := strings.Cut(marker, "/"); hasSlash && fileio.IsRegularFile(filepath.Join(site, top, "__init__.py")) {
						return "cpu"
					}
				}
			}
		}
	}
	return ""
}
func applyBinaryEngineMeta(eng *ScannedEngine, binaryPath, entryPath, receiptPath string, deletableRoots []string) {
	receiptDoc := readJSONDictFile(receiptPath, true)
	var prepareDoc, managedDoc map[string]any
	for _, parent := range []string{filepath.Dir(entryPath), filepath.Dir(filepath.Dir(entryPath))} {
		if len(prepareDoc) == 0 {
			prepareDoc = readJSONDictFile(evidence.JoinRaw(parent, "engine-prepare.json"), false)
		}
		if len(managedDoc) == 0 {
			managedDoc = readManagedEngineReceipt(parent)
		}
	}
	inferred, ok := engine.InferFamilyFromBinary(binaryPath)
	if !ok && strings.HasPrefix(strings.ToLower(pathBaseName(binaryPath)), "ninfer-") {
		inferred = "ninfer"
	}
	family := strings.TrimSpace(firstTruthyStr(receiptDoc["family"], managedDoc["family"], prepareDoc["family"], inferred))
	var common []string
	for _, m := range asMapSlice(receiptDoc["archives"]) {
		u := strings.TrimSpace(firstTruthyStr(m["source_url"], m["url"]))
		common = appendIf(common, u != "", u)
	}
	common = append(common, firstTruthyStr(receiptDoc["source_url"], receiptDoc["engine_source_url"]), firstTruthyStr(prepareDoc["source_url"], prepareDoc["engine_source_url"]), firstTruthyStr(managedDoc["source_url"]), pathBaseName(filepath.Dir(entryPath)), pathBaseName(filepath.Dir(filepath.Dir(entryPath))))
	version := strings.TrimSpace(firstTruthyStr(receiptDoc["engine_release"], prepareDoc["engine_release"], managedDoc["version"]))
	if version == "" {
		for _, src := range append([]string{firstTruthyStr(receiptDoc["version"]), firstTruthyStr(prepareDoc["version"]), firstTruthyStr(managedDoc["version"])}, common...) {
			if version = extractVersion(src); version != "" {
				break
			}
		}
	}
	variant, vSrc := "", []string(nil)
	for _, key := range []string{"mode", "profile", "runtime_profile"} {
		vSrc = append(vSrc, firstTruthyStr(receiptDoc[key]), firstTruthyStr(prepareDoc[key]))
	}
	for _, src := range append(vSrc, common...) {
		if variant = ExtractVariantFromText(src); variant != "" {
			break
		}
	}
	managed := receiptPath != "" || len(prepareDoc) > 0 || len(managedDoc) > 0
	eng.InstallMode, eng.Managed, eng.Deletable = "binary", ptrOf(managed), ptrOf(managed && isPathWithinRoots(binaryPath, deletableRoots))
	eng.Family, eng.Version, eng.Distribution = family, version, ComposeDistribution(version, variant)
}
func applyInstallationEngineMeta(eng *ScannedEngine, instPath string, instDoc map[string]any, deletableRoots []string) {
	instDir := filepath.Dir(instPath)
	managedDoc, venvDir := readManagedEngineReceipt(instDir), evidence.JoinRaw(instDir, "venv")
	family, hasVenv, ver := strings.TrimSpace(firstTruthyStr(instDoc["family"], managedDoc["family"])), isDirNoSymlink(venvDir), ""
	if hasVenv {
		ver, eng.Python = readVenvPackageVersion(venvDir, family), readVenvPythonMinor(venvDir)
	}
	if ver == "" {
		ver = firstNonBlankText(instDoc["version"], managedDoc["version"], extractVersion(firstTruthyStr(managedDoc["source_url"])), extractVersion(pathBaseName(instDir)))
	}
	eng.InstallMode, eng.Managed, eng.Deletable = pick(hasVenv, "managed_venv", cmp.Or(strings.TrimSpace(firstTruthyStr(managedDoc["install_mode"])), "binary")), ptrOf(true), ptrOf(isPathWithinRoots(instPath, deletableRoots))
	eng.Family, eng.Version, eng.Distribution, eng.Backend = family, ver, ComposeDistribution(ver, ExtractVariantFromText(pathBaseName(instDir))), cmp.Or(vllmInstallationBackend(instDir, instDoc, family), eng.Backend)
}
func scanAllEngineRoots(ctx context.Context, rawRoots []string, includeMeta bool, deletableRoots []string) ([]ScannedEngine, []ScannedRoot, error) {
	out, seen, sizes, roots := []ScannedEngine{}, map[string]bool{}, map[string]int64{}, make([]ScannedRoot, 0, len(rawRoots))
	for _, spec := range uniqueRoots(rawRoots) {
		var usage int64
		counted := map[string]bool{}
		err := walkBounded(ctx, spec.raw, EngineScanDepth, func(w walkedDir) error {
			allowed := []string{w.rootReal}
			for _, ent := range w.files {
				if !EngineBinaryNames[strings.ToLower(ent.Name())] {
					continue
				}
				if strings.EqualFold(filepath.Base(w.currentDir), "engine") &&
					fileio.IsRegularFile(filepath.Join(filepath.Dir(w.currentDir), "install", "launcher.py")) {
					continue
				}
				entryPath := evidence.JoinRaw(w.currentDir, ent.Name())
				resolved, okR := resolveControlledFile(entryPath, allowed)
				st, okX := isRegExec(resolved)
				if !okR || !okX {
					continue
				}
				binPath := safeResolveText(resolved)
				if !seen[binPath] {
					seen[binPath], sizes[binPath] = true, st.Size()
					cands := []string{filepath.Dir(entryPath), filepath.Dir(filepath.Dir(entryPath))}
					if resolved != entryPath {
						cands = append(cands, filepath.Dir(resolved), filepath.Dir(filepath.Dir(resolved)))
					}
					var rcpt *string
					for _, fn := range []string{"runtime-receipt.json", "engine-prepare.json"} {
						for _, parent := range dedupeStrings(cands) {
							if r, ok := resolveControlledFile(evidence.JoinRaw(parent, fn), allowed); ok && rcpt == nil {
								rcpt = strPtr(safeResolveText(r))
							}
						}
					}
					eng := ScannedEngine{Path: binPath, Receipt: rcpt, ModifiedNs: st.ModTime().UnixNano()}
					if includeMeta {
						applyBinaryEngineMeta(&eng, resolved, entryPath, asString(ptrVal(rcpt)), deletableRoots)
					}
					out = append(out, eng)
				}
				if !counted[binPath] {
					counted[binPath], usage = true, usage+sizes[binPath]
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		roots = append(roots, ScannedRoot{spec.resolved, "engines", usage, scanRootDiskFreeBytes(spec.raw)})
	}
	sortScannedEngines(out)
	return out, roots, nil
}
func mergeManagedEngineInstallations(ctx context.Context, list []ScannedEngine, engineRoots []string, includeMeta bool, deletableRoots []string) ([]ScannedEngine, error) {
	byPath := make(map[string]int, len(list))
	for i := range list {
		byPath[list[i].Path] = i
	}
	for _, root := range engineRoots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rootReal, err := evidence.ResolvePathStrict(root)
		if err != nil || !fileio.IsDir(rootReal) {
			continue
		}
		entries, _ := os.ReadDir(rootReal)
		for _, ent := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			child := evidence.JoinRaw(rootReal, ent.Name())
			instPath := evidence.JoinRaw(child, "installation.json")
			lstat, e1 := os.Lstat(instPath)
			resolved, e2 := evidence.ResolvePathStrict(instPath)
			if !isDirNoSymlink(child) || cmp.Or(e1, e2) != nil || !lstat.Mode().IsRegular() || !fileio.IsWithinRoot(resolved, rootReal) {
				continue
			}
			meta := readJSONDictFile(resolved, true)
			exe, okExe := meta["executable"].(string)
			_, okFam := meta["family"].(string)
			if !okFam || !okExe || strings.TrimSpace(exe) == "" || !filepath.IsAbs(exe) || slices.Contains(strings.FieldsFunc(exe, func(r rune) bool { return r == '/' || (runtime.GOOS == "windows" && r == '\\') }), "..") {
				continue
			}
			childReal, e1 := evidence.ResolvePathStrict(child)
			exeParentReal, e2 := evidence.ResolvePathStrict(filepath.Dir(exe))
			exeResolved, e3 := evidence.ResolvePathStrict(exe)
			if _, ok := isRegExec(exeResolved); cmp.Or(e1, e2, e3) != nil || !fileio.IsWithinRoot(exeParentReal, childReal) || !ok {
				continue
			}
			if idx, exists := byPath[exeResolved]; exists {
				if includeMeta {
					eng := &list[idx]
					var inst ScannedEngine
					applyInstallationEngineMeta(&inst, resolved, meta, deletableRoots)
					if eng.Receipt == nil {
						eng.Receipt = strPtr(resolved)
					}
					eng.Family = firstNonBlankText(meta["family"], eng.Family, inst.Family)
					if strongVer := firstNonBlankText(readVenvPackageVersion(evidence.JoinRaw(childReal, "venv"), eng.Family), meta["version"]); strongVer != "" {
						eng.Version, eng.Distribution = strongVer, cmp.Or(ComposeDistribution(strongVer, firstNonBlankText(ExtractVariantFromText(eng.Distribution), ExtractVariantFromText(inst.Distribution))), eng.Distribution)
					} else {
						eng.Version, eng.Distribution = firstNonBlankText(eng.Version, inst.Version), firstNonBlankText(eng.Distribution, inst.Distribution)
					}
					if inst.Managed != nil && *inst.Managed {
						eng.Managed = ptrOf(true)
					}
					eng.Deletable = ptrOf(eng.Managed != nil && *eng.Managed && isPathWithinRoots(exeResolved, deletableRoots))
				}
				continue
			}
			if _, seen := byPath[resolved]; !seen {
				entry := ScannedEngine{Path: resolved, Receipt: strPtr(resolved), ModifiedNs: lstat.ModTime().UnixNano()}
				if includeMeta {
					applyInstallationEngineMeta(&entry, resolved, meta, deletableRoots)
				}
				byPath[resolved], list = len(list), append(list, entry)
			}
		}
	}
	sortScannedEngines(list)
	return list, nil
}
func sortScannedEngines(list []ScannedEngine) {
	slices.SortFunc(list, func(a, b ScannedEngine) int {
		return cmp.Or(cmp.Compare(b.ModifiedNs, a.ModifiedNs), cmp.Compare(a.Path, b.Path))
	})
}
func annotateScannedEnginePackages(list []ScannedEngine) {
	for i := range list {
		upd, ok := engine.UpdateSpecOf(list[i].Family)
		if !ok || len(upd.CompanionPackages) == 0 {
			continue
		}
		var venvDir string
		for _, c := range []string{strings.TrimSpace(list[i].Path), strings.TrimSpace(asString(ptrVal(list[i].Receipt)))} {
			if c == "" {
				continue
			}
			if strings.EqualFold(filepath.Base(c), "installation.json") {
				dir := filepath.Dir(c)
				if nested := evidence.JoinRaw(dir, "venv"); isDirNoSymlink(nested) {
					venvDir = nested
					break
				}
				if exe := strings.TrimSpace(asString(readJSONDictFile(c, true)["executable"])); exe != "" {
					if !filepath.IsAbs(exe) {
						exe = evidence.JoinRaw(dir, exe)
					}
					if venvDir = engines.VenvRootFromExecutable(exe); venvDir != "" {
						break
					}
					if r := envRootForPython(exe); fileio.IsDir(r) {
						venvDir = r
						break
					}
				}
			}
			if venvDir = engines.VenvRootFromExecutable(c); venvDir != "" {
				break
			}
		}
		if venvDir == "" {
			continue
		}
		pkgs := map[string]string{}
		for _, pkg := range upd.CompanionPackages {
			if ver := engines.VenvPackageVersion(venvDir, pkg); ver != "" {
				pkgs[pkg] = ver
			}
		}
		if len(pkgs) > 0 {
			list[i].Packages = pkgs
		}
	}
}
func ScanAssets(ctx context.Context, opts ScanAssetsOptions) (*AssetScanExecution, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = WithGGUFMetaStore(ctx, opts.ModelCache)
	classifyErr := func(err error) (*AssetScanExecution, error) {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return &AssetScanExecution{ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{"io_error"}, ErrReason: "io_error"}, nil
	}
	st := &modelRootScanState{hubRoots: hfHubCacheRoots(), seenPaths: map[string]bool{}, models: []ScannedModel{}, modelSizes: map[string]int64{}, countedGlobalFiles: map[string]bool{}, ggufModels: []map[string]any{}}
	roots := make([]ScannedRoot, 0, len(opts.ModelsRoots)+len(opts.EngineRoots))
	for _, spec := range uniqueRoots(opts.ModelsRoots) {
		usage, err := scanModelsRoot(ctx, spec.raw, st)
		if err != nil {
			return classifyErr(err)
		}
		roots = append(roots, ScannedRoot{spec.resolved, "models", usage, scanRootDiskFreeBytes(spec.raw)})
	}
	slices.SortFunc(st.models, func(a, b ScannedModel) int { return cmp.Compare(a.Path, b.Path) })
	slices.SortFunc(st.ggufModels, func(a, b map[string]any) int { return cmp.Compare(asString(a["path"]), asString(b["path"])) })
	var engineRoots []string
	for _, raw := range opts.EngineRoots {
		engineRoots = appendIf(engineRoots, strings.TrimSpace(raw) != "", raw)
	}
	deletableRoots := pick(opts.IncludeEngineMeta, engineRoots, nil)
	enginesOut, engineRootsOut, err := scanAllEngineRoots(ctx, opts.EngineRoots, opts.IncludeEngineMeta, deletableRoots)
	if err == nil {
		roots = append(roots, engineRootsOut...)
		enginesOut, err = mergeManagedEngineInstallations(ctx, enginesOut, engineRoots, opts.IncludeEngineMeta, deletableRoots)
	}
	if err != nil {
		return classifyErr(err)
	}
	if opts.IncludeEngineMeta {
		annotateScannedEnginePackages(enginesOut)
	}
	tot := st.totalModelBytes
	scan := AssetScan{Definition: AssetScanDefinition, Models: st.models, Engines: enginesOut, Roots: roots, TotalModelBytes: &tot}
	if details, err := structToMap(scan); err != nil {
		return classifyErr(err)
	} else {
		details["model_requests_sent"] = 0
		return &AssetScanExecution{0, "scanned", "complete", []string{}, details, &scan, "", st.ggufModels}, nil
	}
}
