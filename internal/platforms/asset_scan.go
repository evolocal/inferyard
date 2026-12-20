package platforms

import (
	"bufio"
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
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	AssetScanDefinition      = "asset-scan.v1"
	ModelScanDepth           = 4
	EngineScanDepth          = 4
	managedEngineReceiptName = ".inferyard-managed-engine.json"
	managedEngineDefinition  = "inferyard-managed-engine.v1"
	maxManagedReceiptBytes   = 1 << 20
)

var (
	SkipDirectories     = stringSet("venv", "env", "node_modules", "site-packages", "__pycache__")
	EngineBinaryNames   = stringSet("llama-server", "llama-server.exe", "ninfer-kvmem-server", "ninfer-kvmem-server.exe", "ninfer-serve", "ninfer-serve.exe")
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
	venvPackageByFamily = map[string]string{"mlx-lm": "mlx-lm", "vllm": "vllm", "omlx": "omlx"}
)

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

func boolPtr(b bool) *bool { return &b }

// Validate checks AssetScan semantic invariants.
func (a AssetScan) Validate() error {
	if a.Definition != AssetScanDefinition || a.ModelRequestsSent != 0 || a.Models == nil || a.Engines == nil || (a.TotalModelBytes != nil && *a.TotalModelBytes < 0) {
		return errInvalidAssetScan
	}
	for _, r := range a.Roots {
		if strings.TrimSpace(r.Path) == "" || (r.Kind != "models" && r.Kind != "engines") || r.DiskUsageBytes < 0 || (r.DiskFreeBytes != nil && *r.DiskFreeBytes < 0) {
			return errInvalidAssetScan
		}
	}
	for _, m := range a.Models {
		if strings.TrimSpace(m.Path) == "" || (m.Format != "gguf" && m.Format != "ninfer" && m.Format != "directory") ||
			(m.BlockCount != nil && *m.BlockCount <= 0) || (m.HeadCountKV != nil && *m.HeadCountKV <= 0) ||
			(m.HeadDim != nil && *m.HeadDim <= 0) || (m.KVElementsPerToken != nil && *m.KVElementsPerToken <= 0) ||
			(m.Available && m.Reason != nil && *m.Reason != "") || (!m.Available && (m.Reason == nil || strings.TrimSpace(*m.Reason) == "")) {
			return errInvalidAssetScan
		}
	}
	for _, e := range a.Engines {
		if strings.TrimSpace(e.Path) == "" || e.ModifiedNs < 0 || (e.Receipt != nil && strings.TrimSpace(*e.Receipt) == "") {
			return errInvalidAssetScan
		}
	}
	return nil
}

// TypedResult returns the validated AssetScan directly (with JSON fallback from Details for test stubs).
func (e *AssetScanExecution) TypedResult() (AssetScan, error) {
	if e == nil || e.ExitCode != 0 {
		return AssetScan{}, errInvalidAssetScan
	}
	if e.Result != nil {
		return *e.Result, e.Result.Validate()
	}
	if v, ok := e.Details["total_model_bytes"]; e.Details == nil || e.Details["models"] == nil || e.Details["engines"] == nil || (ok && v == nil) {
		return AssetScan{}, errInvalidAssetScan
	}
	raw, err := json.Marshal(e.Details)
	var out AssetScan
	if err != nil || json.Unmarshal(raw, &out) != nil || out.Validate() != nil {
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
	if base := filepath.Base(p); base != "." && base != "/" && base != string(os.PathSeparator) && !(runtime.GOOS == "windows" && strings.HasSuffix(base, `\`)) {
		return base
	}
	return ""
}

func isPathWithinRoots(path string, allowedRoots []string) bool {
	resolved, err := evidence.ResolvePathStrict(path)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(allowedRoots, func(r string) bool {
		rr, err := evidence.ResolvePathStrict(r)
		return err == nil && fileio.IsWithinRoot(resolved, rr)
	})
}

func isDirNoSymlink(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode()&os.ModeSymlink == 0 && st.IsDir()
}

func isExecutableMode(mode fs.FileMode) bool {
	return runtime.GOOS == "windows" || mode.Perm()&0o111 != 0
}

func hfHubCacheRoots() []string {
	var cands, roots []string
	if v := os.Getenv("HF_HUB_CACHE"); v != "" {
		cands = append(cands, v)
	}
	if v := os.Getenv("HF_HOME"); v != "" {
		cands = append(cands, evidence.JoinRaw(v, "hub"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".cache", "huggingface", "hub"))
	}
	for _, c := range cands {
		if r, err := evidence.ResolvePathStrict(c); err == nil && fileio.IsDir(r) {
			roots = append(roots, r)
		}
	}
	return dedupeStrings(roots)
}

func allowedRootsForDir(currentDir, rootReal string, hubRoots []string) []string {
	allowed := append([]string{rootReal, currentDir}, hubRoots...)
	for anc := currentDir; ; {
		if strings.HasPrefix(pathBaseName(anc), "models--") {
			snaps := evidence.JoinRaw(anc, "snapshots")
			if filepath.Clean(currentDir) == filepath.Clean(snaps) || fileio.IsWithinRoot(currentDir, snaps) {
				if blobs, err := evidence.ResolvePathStrict(evidence.JoinRaw(anc, "blobs")); err == nil && fileio.IsDir(blobs) {
					allowed = append(allowed, blobs)
				}
				allowed = append(allowed, anc)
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

// AllowedModelFileRoots returns canonical roots allowed as symlink targets for model files in modelDir.
func AllowedModelFileRoots(modelDir string, roots []string) []string {
	allowed := make([]string, 0, len(roots)+4)
	for _, r := range roots {
		if resolved, err := evidence.ResolvePathStrict(r); err == nil && fileio.IsDir(resolved) {
			allowed = append(allowed, resolved)
		}
	}
	hubRoots := hfHubCacheRoots()
	if dirReal := strings.TrimSpace(modelDir); dirReal != "" {
		if resolved, err := evidence.ResolvePathStrict(dirReal); err == nil {
			dirReal = resolved
		}
		allowed = append(allowed, allowedRootsForDir(dirReal, dirReal, hubRoots)...)
	} else {
		allowed = append(allowed, hubRoots...)
	}
	return dedupeStrings(allowed)
}

func resolveControlledFile(entryPath string, allowedRoots []string) (string, bool) {
	lstat, err := os.Lstat(entryPath)
	if err != nil {
		return "", false
	}
	if lstat.Mode().IsRegular() {
		return entryPath, true
	}
	if lstat.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	target, err := evidence.ResolvePathStrict(entryPath)
	if err != nil || !fileio.IsRegularFile(target) {
		return "", false
	}
	if slices.ContainsFunc(allowedRoots, func(r string) bool { return fileio.IsWithinRoot(target, r) }) {
		return target, true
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Lstat(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	rootReal, err := evidence.ResolvePathStrict(root)
	if err != nil {
		return err
	}
	if st, err := os.Stat(rootReal); err != nil {
		return err
	} else if !st.IsDir() {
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
				if name := ent.Name(); cur.depth < maxDepth && !strings.HasPrefix(name, ".") && !SkipDirectories[name] {
					pending = append(pending, item{evidence.JoinRaw(cur.dir, name), cur.depth + 1})
				}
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
	var sizeVal int64
	if m.SizeBytes != nil {
		sizeVal = *m.SizeBytes
	}
	isNew := !st.seenPaths[m.Path]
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
	err := walkBounded(ctx, root, ModelScanDepth, func(w walkedDir) error {
		allowed := allowedRootsForDir(w.currentDir, w.rootReal, st.hubRoots)
		var hasConfig, hasTok, hasSafe, hasPT, hasQuant bool
		var cfgPath, tokCfgPath, chatTplPath string
		var dirSize int64
		var ninferFiles []string
		for _, ent := range w.files {
			name, entryPath := ent.Name(), evidence.JoinRaw(w.currentDir, ent.Name())
			resolved, ok := resolveControlledFile(entryPath, allowed)
			if !ok {
				continue
			}
			lower := strings.ToLower(name)
			switch {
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
				var reason *string
				if !chatOK {
					reason = strPtr("chat_template_unavailable")
				}
				m := ScannedModel{
					Path: w.currentDir, Name: pathBaseName(w.currentDir), Format: "directory",
					SizeBytes: &dirSize, Architecture: optStrPtr(arch), ContextLength: optPosInt64Ptr(ctxLen),
					QuantFormat: quant, Available: chatOK, Reason: reason,
				}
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

// --- Engine binary & managed venv scanning ---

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
			if spec.lower {
				return strings.ToLower(m[1])
			}
			return m[1]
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
	if version != "" && variant != "" {
		return version + "-" + variant
	}
	return firstNonBlankText(variant, version)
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
	if doc := readJSONDictFile(path, false); doc["definition"] == managedEngineDefinition &&
		strings.TrimSpace(truthyStringField(doc["family"])) != "" && strings.TrimSpace(truthyStringField(doc["install_mode"])) != "" {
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
			if strings.HasPrefix(ent.Name(), "python3.") {
				if ver := parse3(strings.TrimPrefix(ent.Name(), "python")); ver != "" {
					return ver
				}
			}
		}
	}
	return ""
}

func venvSiteDirs(venvDir string) []string {
	var sites []string
	if win := filepath.Join(venvDir, "Lib", "site-packages"); fileio.IsDir(win) {
		sites = append(sites, win)
	}
	for _, lib := range []string{"lib", "lib64"} {
		libDir := filepath.Join(venvDir, lib)
		if entries, err := os.ReadDir(libDir); err == nil {
			for _, ent := range entries {
				if !strings.HasPrefix(ent.Name(), ".") && strings.HasPrefix(strings.ToLower(ent.Name()), "python") {
					if site := filepath.Join(libDir, ent.Name(), "site-packages"); fileio.IsDir(site) {
						sites = append(sites, site)
					}
				}
			}
		}
	}
	sort.Strings(sites)
	return sites
}

func readVenvPackageVersion(venvDir, family string) string {
	pkg := venvPackageByFamily[strings.ToLower(strings.TrimSpace(family))]
	if pkg == "" || !isDirNoSymlink(venvDir) {
		return ""
	}
	pUnder, pDash := strings.ReplaceAll(pkg, "-", "_")+"-", pkg+"-"
	for _, site := range venvSiteDirs(venvDir) {
		entries, _ := os.ReadDir(site)
		for _, ent := range entries {
			name := ent.Name()
			if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".dist-info") {
				continue
			}
			low := strings.ToLower(strings.TrimSuffix(name, ".dist-info"))
			if !strings.HasPrefix(low, pUnder) && !strings.HasPrefix(low, pDash) {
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
	if base := pathBaseName(parent); base == "bin" || base == "Scripts" {
		return filepath.Dir(parent)
	}
	return parent
}

func vllmInstallationBackend(instDir string, instDoc map[string]any, family string) string {
	exe := strings.TrimSpace(asString(instDoc["executable"]))
	if family != "vllm" || PlatformName() != "Darwin" || exe == "" {
		return ""
	}
	if !filepath.IsAbs(exe) {
		exe = evidence.JoinRaw(instDir, exe)
	}
	envDir := envRootForPython(exe)
	sites := venvSiteDirs(envDir)
	if cfg := readPyvenvCfg(filepath.Join(envDir, "pyvenv.cfg"), true); cfg != nil && strings.EqualFold(cfg["include-system-site-packages"], "true") {
		if home := cfg["home"]; home != "" && filepath.IsAbs(home) {
			roots := []string{home}
			if bn := strings.ToLower(pathBaseName(home)); bn == "bin" || bn == "scripts" {
				roots = []string{filepath.Dir(home), home}
			}
			for _, r := range roots {
				sites = append(sites, venvSiteDirs(r)...)
			}
			sites = dedupeStrings(sites)
		}
	}
	for _, site := range sites {
		if fileio.IsDir(filepath.Join(site, "vllm_metal")) {
			return "metal"
		}
		if entries, err := os.ReadDir(site); err == nil {
			for _, ent := range entries {
				if n := ent.Name(); !strings.HasPrefix(n, ".") && strings.HasPrefix(n, "vllm_metal-") && strings.HasSuffix(n, ".dist-info") {
					return "metal"
				}
			}
		}
	}
	for _, site := range sites {
		for _, rel := range []string{"vllm/entrypoints/openai/api_server.py", "vllm/entrypoints/openai/api_server/__init__.py", "vllm/__init__.py"} {
			if fileio.IsRegularFile(filepath.Join(site, filepath.FromSlash(rel))) {
				return "cpu"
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
	inferred := ""
	if binLow := strings.ToLower(pathBaseName(binaryPath)); strings.HasPrefix(binLow, "llama-server") {
		inferred = "llama-cpp"
	} else if strings.HasPrefix(binLow, "ninfer-") {
		inferred = "ninfer"
	}
	family := strings.TrimSpace(firstTruthyStr(receiptDoc["family"], managedDoc["family"], prepareDoc["family"], inferred))
	var common []string
	for _, m := range asMapSlice(receiptDoc["archives"]) {
		if u := strings.TrimSpace(firstTruthyStr(m["source_url"], m["url"])); u != "" {
			common = append(common, u)
		}
	}
	common = append(common,
		firstTruthyStr(receiptDoc["source_url"], receiptDoc["engine_source_url"]),
		firstTruthyStr(prepareDoc["source_url"], prepareDoc["engine_source_url"]),
		firstTruthyStr(managedDoc["source_url"]), pathBaseName(filepath.Dir(entryPath)), pathBaseName(filepath.Dir(filepath.Dir(entryPath))),
	)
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
	eng.InstallMode, eng.Managed, eng.Deletable = "binary", boolPtr(managed), boolPtr(managed && isPathWithinRoots(binaryPath, deletableRoots))
	eng.Family, eng.Version, eng.Distribution = family, version, ComposeDistribution(version, variant)
}

func applyInstallationEngineMeta(eng *ScannedEngine, instPath string, instDoc map[string]any, deletableRoots []string) {
	instDir := filepath.Dir(instPath)
	managedDoc, venvDir := readManagedEngineReceipt(instDir), evidence.JoinRaw(instDir, "venv")
	family, hasVenv, mode := strings.TrimSpace(firstTruthyStr(instDoc["family"], managedDoc["family"])), isDirNoSymlink(venvDir), "binary"
	if hasVenv {
		mode = "managed_venv"
	} else if m := strings.TrimSpace(firstTruthyStr(managedDoc["install_mode"])); m != "" {
		mode = m
	}
	ver := ""
	if hasVenv {
		ver = readVenvPackageVersion(venvDir, family)
	}
	if ver == "" {
		ver = firstNonBlankText(instDoc["version"], managedDoc["version"], extractVersion(firstTruthyStr(managedDoc["source_url"])), extractVersion(pathBaseName(instDir)))
	}
	eng.InstallMode, eng.Managed, eng.Deletable = mode, boolPtr(true), boolPtr(isPathWithinRoots(instPath, deletableRoots))
	eng.Family, eng.Version, eng.Distribution = family, ver, ComposeDistribution(ver, ExtractVariantFromText(pathBaseName(instDir)))
	if hasVenv {
		eng.Python = readVenvPythonMinor(venvDir)
	}
	if b := vllmInstallationBackend(instDir, instDoc, family); b != "" {
		eng.Backend = b
	}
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
				entryPath := evidence.JoinRaw(w.currentDir, ent.Name())
				resolved, ok := resolveControlledFile(entryPath, allowed)
				if !ok {
					continue
				}
				st, err := os.Stat(resolved)
				if err != nil || !st.Mode().IsRegular() || !isExecutableMode(st.Mode()) {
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
							if r, ok := resolveControlledFile(evidence.JoinRaw(parent, fn), allowed); ok {
								rcpt = strPtr(safeResolveText(r))
								break
							}
						}
						if rcpt != nil {
							break
						}
					}
					eng := ScannedEngine{Path: binPath, Receipt: rcpt, ModifiedNs: st.ModTime().UnixNano()}
					if includeMeta {
						rcptStr := ""
						if rcpt != nil {
							rcptStr = *rcpt
						}
						applyBinaryEngineMeta(&eng, resolved, entryPath, rcptStr, deletableRoots)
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
			child, instPath := evidence.JoinRaw(rootReal, ent.Name()), evidence.JoinRaw(evidence.JoinRaw(rootReal, ent.Name()), "installation.json")
			lstat, err := os.Lstat(instPath)
			if !isDirNoSymlink(child) || err != nil || !lstat.Mode().IsRegular() {
				continue
			}
			resolved, err := evidence.ResolvePathStrict(instPath)
			if err != nil || !fileio.IsWithinRoot(resolved, rootReal) {
				continue
			}
			meta := readJSONDictFile(resolved, true)
			exe, okExe := meta["executable"].(string)
			_, okFam := meta["family"].(string)
			if !okFam || !okExe || strings.TrimSpace(exe) == "" || !filepath.IsAbs(exe) ||
				slices.Contains(strings.FieldsFunc(exe, func(r rune) bool { return r == '/' || (runtime.GOOS == "windows" && r == '\\') }), "..") {
				continue
			}
			childReal, err1 := evidence.ResolvePathStrict(child)
			exeParentReal, err2 := evidence.ResolvePathStrict(filepath.Dir(exe))
			exeResolved, err3 := evidence.ResolvePathStrict(exe)
			if err1 != nil || err2 != nil || err3 != nil || !fileio.IsWithinRoot(exeParentReal, childReal) {
				continue
			}
			if st, err := os.Stat(exeResolved); err != nil || !st.Mode().IsRegular() || !isExecutableMode(st.Mode()) {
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
						eng.Version = strongVer
						if dist := ComposeDistribution(strongVer, firstNonBlankText(ExtractVariantFromText(eng.Distribution), ExtractVariantFromText(inst.Distribution))); dist != "" {
							eng.Distribution = dist
						}
					} else {
						eng.Version, eng.Distribution = firstNonBlankText(eng.Version, inst.Version), firstNonBlankText(eng.Distribution, inst.Distribution)
					}
					if inst.Managed != nil && *inst.Managed {
						eng.Managed = boolPtr(true)
					}
					eng.Deletable = boolPtr(eng.Managed != nil && *eng.Managed && isPathWithinRoots(exeResolved, deletableRoots))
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
	sort.Slice(list, func(i, j int) bool {
		return list[i].ModifiedNs > list[j].ModifiedNs || (list[i].ModifiedNs == list[j].ModifiedNs && list[i].Path < list[j].Path)
	})
}

func annotateScannedEnginePackages(list []ScannedEngine) {
	for i := range list {
		if !strings.EqualFold(strings.TrimSpace(list[i].Family), "mlx-lm") {
			continue
		}
		cands := []string{strings.TrimSpace(list[i].Path)}
		if list[i].Receipt != nil {
			cands = append(cands, strings.TrimSpace(*list[i].Receipt))
		}
		var venvDir string
		for _, c := range cands {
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
		for _, pkg := range []string{"mlx-vlm", "tiktoken"} {
			if ver := engines.VenvPackageVersion(venvDir, pkg); ver != "" {
				pkgs[pkg] = ver
			}
		}
		if len(pkgs) > 0 {
			list[i].Packages = pkgs
		}
	}
}

// ScanAssets performs read-only discovery of local model and engine assets.
func ScanAssets(ctx context.Context, opts ScanAssetsOptions) (*AssetScanExecution, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.ModelCache != nil {
		ctx = WithGGUFMetaStore(ctx, opts.ModelCache)
	}
	classifyErr := func(err error) (*AssetScanExecution, error) {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return &AssetScanExecution{ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{"io_error"}, ErrReason: "io_error"}, nil
	}
	st := &modelRootScanState{
		hubRoots: hfHubCacheRoots(), seenPaths: map[string]bool{}, models: []ScannedModel{},
		modelSizes: map[string]int64{}, countedGlobalFiles: map[string]bool{}, ggufModels: []map[string]any{},
	}
	roots := make([]ScannedRoot, 0, len(opts.ModelsRoots)+len(opts.EngineRoots))
	for _, spec := range uniqueRoots(opts.ModelsRoots) {
		usage, err := scanModelsRoot(ctx, spec.raw, st)
		if err != nil {
			return classifyErr(err)
		}
		roots = append(roots, ScannedRoot{spec.resolved, "models", usage, scanRootDiskFreeBytes(spec.raw)})
	}
	sort.Slice(st.models, func(i, j int) bool { return st.models[i].Path < st.models[j].Path })
	sort.Slice(st.ggufModels, func(i, j int) bool { return asString(st.ggufModels[i]["path"]) < asString(st.ggufModels[j]["path"]) })

	var engineRoots, deletableRoots []string
	for _, raw := range opts.EngineRoots {
		if strings.TrimSpace(raw) != "" {
			engineRoots = append(engineRoots, raw)
		}
	}
	if opts.IncludeEngineMeta {
		deletableRoots = engineRoots
	}
	engines, engineRootsOut, err := scanAllEngineRoots(ctx, opts.EngineRoots, opts.IncludeEngineMeta, deletableRoots)
	if err != nil {
		return classifyErr(err)
	}
	roots = append(roots, engineRootsOut...)
	if engines, err = mergeManagedEngineInstallations(ctx, engines, engineRoots, opts.IncludeEngineMeta, deletableRoots); err != nil {
		return classifyErr(err)
	}
	if opts.IncludeEngineMeta {
		annotateScannedEnginePackages(engines)
	}
	tot := st.totalModelBytes
	scan := AssetScan{Definition: AssetScanDefinition, Models: st.models, Engines: engines, Roots: roots, TotalModelBytes: &tot}
	details, err := structToMap(scan)
	if err != nil {
		return classifyErr(err)
	}
	details["model_requests_sent"] = 0
	return &AssetScanExecution{0, "scanned", "complete", []string{}, details, &scan, "", st.ggufModels}, nil
}
