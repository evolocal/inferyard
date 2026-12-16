package core

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/l10n"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
)

var llamaCppBuildPattern = regexp.MustCompile(`^(?:llama-cpp-|llama-)?(?:upstream-)?(prism-)?(b\d+|v\d+(?:\.\d+)*)(?:-[0-9a-f]{7,40})?(?:-\d+)?$`)

func skipEngineBinaryScanDir(name string) bool {
	return strings.HasPrefix(name, ".") || slices.Contains([]string{"venv", "site-packages", "__pycache__", "node_modules", "cmakefiles", "docs"}, strings.ToLower(name))
}

func scanEngineBinariesWithDirs(roots ...string) ([]registryEntry, []string) {
	entries, seen := []registryEntry{}, map[string]bool{}
	var visitedDirs []string
	for _, root := range roots {
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if rel != "." && skipEngineBinaryScanDir(d.Name()) {
					return filepath.SkipDir
				}
				visitedDirs = append(visitedDirs, path)
				if strings.Count(rel, string(filepath.Separator)) > 4 {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.Count(rel, string(filepath.Separator)) > 4 {
				return nil
			}
			if !isLlamaServerBinary(d.Name()) {
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}
			if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
				// Track non-executable binary candidates so chmod +x invalidates engine caches.
				visitedDirs = append(visitedDirs, path)
				return nil
			}
			identity, err := canonical(path)
			if err != nil || seen[identity] {
				return nil
			}
			seen[identity] = true
			entries = append(entries, registryEntry{
				path: identity, source: root, receipt: engineReceipt(identity),
				displayName: engineReadableName(identity, "", ""), modified: info.ModTime(),
			})
			return nil
		})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].modified.After(entries[j].modified) })
	return entries, visitedDirs
}

func engineReadableName(enginePath, folder, sourceURL string) string {
	dir := filepath.Dir(enginePath)
	var mode, release, prepareOut, prepareURL string
	for _, root := range []string{dir, filepath.Dir(dir)} {
		if raw, err := os.ReadFile(filepath.Join(root, "runtime-receipt.json")); err == nil {
			var doc struct {
				Mode          string `json:"mode"`
				EngineRelease string `json:"engine_release"`
			}
			if json.Unmarshal(raw, &doc) == nil && (doc.Mode != "" || doc.EngineRelease != "") {
				mode, release = doc.Mode, doc.EngineRelease
				folder = cmp.Or(folder, filepath.Base(root))
			}
		}
		if raw, err := os.ReadFile(filepath.Join(root, "engine-prepare.json")); err == nil {
			var doc struct {
				SourceURL string `json:"source_url"`
				Out       string `json:"out"`
			}
			if json.Unmarshal(raw, &doc) == nil && (doc.SourceURL != "" || doc.Out != "") {
				prepareURL, prepareOut = doc.SourceURL, doc.Out
				if folder == "" {
					if prepareOut != "" {
						folder = filepath.Base(prepareOut)
					} else {
						folder = filepath.Base(root)
					}
				}
			}
		}
	}
	sourceURL = cmp.Or(sourceURL, prepareURL)
	if folder == "" && sourceURL == "" {
		return ""
	}
	entry, inCatalog := CatalogEntryByURL(sourceURL)
	prefix := folder
	if prefix == "" || prefix == "engine" {
		switch {
		case release != "":
			prefix = release
		case inCatalog && entry.Revision != "":
			prefix = entry.Revision
		case sourceURL != "":
			prefix = SuggestDownloadSlug("engine", sourceURL)
		}
	}
	if prefix == "" {
		return ""
	}
	bin := filepath.Base(enginePath)
	cuda := strings.EqualFold(mode, "cuda") || (inCatalog && len(entry.AllRuntimeArchives()) > 0)
	if isLlamaServerBinary(bin) {
		if label, ok := llamaCppReadableLabel(prefix); ok {
			prefix, bin = label, ""
		}
	}
	parts := []string{prefix}
	if cuda {
		parts = append(parts, "CUDA")
	}
	if bin != "" {
		parts = append(parts, bin)
	}
	return strings.Join(parts, " · ")
}

func isLlamaServerBinary(bin string) bool {
	return strings.EqualFold(strings.TrimSuffix(strings.ToLower(bin), ".exe"), "llama-server")
}

func llamaCppReadableLabel(folder string) (string, bool) {
	m := llamaCppBuildPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(folder)))
	if m == nil {
		return "", false
	}
	if m[1] != "" {
		return "llama.cpp · PrismML · " + m[2], true
	}
	return "llama.cpp · " + m[2], true
}

func llamaCppVersionDisplay(ver string) string {
	if label, ok := llamaCppReadableLabel(ver); ok {
		return label
	}
	return "llama.cpp · " + ver
}

func llamaCppInstallationDisplayName(instPath, declVersion, executable, workingDir string) string {
	if exe := strings.TrimSpace(executable); exe != "" {
		if label := engineReadableName(exe, "", ""); label != "" {
			return label
		}
	}
	for _, root := range uniqueCleanPaths([]string{filepath.Dir(instPath), strings.TrimSpace(workingDir)}) {
		if receipt, ok := readManagedEngineReceipt(root); ok && strings.TrimSpace(receipt.Version) != "" {
			return llamaCppVersionDisplay(strings.TrimSpace(receipt.Version))
		}
	}
	if ver := strings.TrimSpace(declVersion); ver != "" {
		return llamaCppVersionDisplay(ver)
	}
	dirs := []string{strings.TrimSpace(workingDir)}
	if exe := strings.TrimSpace(executable); exe != "" {
		dirs = append(dirs, filepath.Dir(exe))
	}
	if filepath.Base(instPath) == "installation.json" {
		dirs = append(dirs, filepath.Dir(instPath))
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		clean := filepath.Clean(dir)
		slug := filepath.Base(clean)
		if label, ok := llamaCppReadableLabel(slug); ok {
			return label
		}
		if strings.EqualFold(slug, "bin") {
			if label, ok := llamaCppReadableLabel(filepath.Base(filepath.Dir(clean))); ok {
				return label
			}
			continue
		}
		if slug != "" && slug != "." && slug != string(filepath.Separator) &&
			!strings.EqualFold(slug, "llama-cpp") && !strings.EqualFold(slug, "llama.cpp") &&
			!slices.Contains([]string{"engines", "engine", "engine-installations", "venv"}, strings.ToLower(slug)) {
			return "llama.cpp · " + slug
		}
	}
	return "llama.cpp"
}

func engineReceipt(enginePath string) string {
	dir := filepath.Dir(enginePath)
	for _, root := range []string{dir, filepath.Dir(dir)} {
		receipt := filepath.Join(root, "runtime-receipt.json")
		if info, err := os.Stat(receipt); err == nil && info.Mode().IsRegular() {
			if resolved, err := canonical(receipt); err == nil {
				return resolved
			}
		}
	}
	return ""
}

func engineEntryBaseName(e registryEntry) string {
	if e.displayName != "" {
		return e.displayName
	}
	if e.installation != "" {
		return e.family + " · " + filepath.Base(e.installation)
	}
	dirName, binName := filepath.Base(filepath.Dir(e.path)), filepath.Base(e.path)
	if isLlamaServerBinary(binName) {
		if label, ok := llamaCppReadableLabel(dirName); ok {
			return label
		}
		if strings.EqualFold(dirName, "bin") {
			if label, ok := llamaCppReadableLabel(filepath.Base(filepath.Dir(filepath.Dir(e.path)))); ok {
				return label
			}
		}
	}
	return dirName + " · " + binName
}

func disambiguateCollidingName(base string, e registryEntry, engine bool) string {
	if !engine {
		return base + " · " + e.source
	}
	if slug := EngineDisambiguatorLabel(EngineAsset{Path: e.path}); slug != "" && !strings.EqualFold(slug, base) {
		return base + " · " + slug
	}
	if e.source != "" {
		return base + " · " + e.source
	}
	return base
}

func assignEntryName(e *registryEntry, name string, engine bool) {
	if engine {
		e.engine.Name = name
		return
	}
	e.model.Name = name
}

func assignBaseEntryNames(entries []registryEntry, engine bool) map[string]int {
	counts := map[string]int{}
	for i := range entries {
		e := &entries[i]
		name := cmp.Or(e.displayName, filepath.Base(e.path))
		if engine {
			name = engineEntryBaseName(*e)
			kind, family := "legacy_binary", "llama-cpp"
			if e.installation != "" {
				kind, family = "local_installation", e.family
			}
			e.engine = EngineAsset{Name: name, Source: e.source, Kind: kind, Family: family}
		} else {
			e.model.Name = name
		}
		counts[name]++
	}
	return counts
}

func appendPathDisambiguatorHash(name, path string, engine bool) string {
	identity := sha256.Sum256([]byte(path))
	suffixLen := 6
	if engine {
		suffixLen = 3
	}
	return name + fmt.Sprintf(" · %x", identity[:suffixLen])
}

func nameEntries(entries []registryEntry, engine bool) {
	counts := assignBaseEntryNames(entries, engine)
	labels, duplicates := make([]string, len(entries)), map[string]int{}
	for i, e := range entries {
		name := pickStr(engine, e.engine.Name, e.model.Name)
		if counts[name] > 1 {
			name = disambiguateCollidingName(name, e, engine)
		}
		labels[i] = name
		duplicates[name]++
	}
	finalDups := map[string]int{}
	for i := range entries {
		name := labels[i]
		if duplicates[name] > 1 && engine && entries[i].source != "" && !strings.HasSuffix(name, " · "+entries[i].source) {
			name += " · " + entries[i].source
		}
		labels[i] = name
		finalDups[name]++
	}
	for i := range entries {
		name := labels[i]
		if finalDups[name] > 1 {
			name = appendPathDisambiguatorHash(name, entries[i].path, engine)
		}
		assignEntryName(&entries[i], name, engine)
	}
}

func (s *Service) RegistryAndEvidence(summaries []ReportSummary, history RunHistoryResponse) (Registry, map[string]ModelEvidenceSummary) {
	reg, data := s.registryAndDataCached()
	return reg, s.modelBenchmarkEvidenceFromData(summaries, history, data)
}

func appendDownloadedModelEntries(outDir string, modelsRoot *string, models map[string]int, dest *[]registryEntry) {
	if modelsRoot == nil {
		return
	}
	if _, err := Resolve(*modelsRoot, outDir); err != nil {
		return
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return
	}
	for _, file := range entries {
		ext := strings.ToLower(filepath.Ext(file.Name()))
		if (ext != ".gguf" && ext != ".ninfer") || (ext == ".gguf" && isSecondaryGGUFShard(file.Name())) {
			continue
		}
		path, err := Resolve(outDir, filepath.Join(outDir, file.Name()))
		if err != nil {
			continue
		}
		if _, found := models[path]; found {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		size := info.Size()
		if ext == ".gguf" {
			if shards := expandSplitGGUFShardsLenient(path); len(shards) > 1 {
				size = 0
				for _, shard := range shards {
					size += shard.size
				}
			}
		}
		models[path] = len(*dest)
		*dest = append(*dest, registryEntry{
			path: path, source: l10n.TR("core.registry.source.model_download"),
			model: ModelAsset{Name: filepath.Base(path), Format: strings.TrimPrefix(ext, "."), SizeBytes: ptr(size), Available: true},
		})
	}
}

func (s *Service) applyVerifiedEngineChecks(entries []registryEntry) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	for i := range entries {
		if entry, ok := s.checks[entries[i].path]; ok && entry.verified && entry.result.State == EngineCheckEligible {
			entries[i].engine = EngineWithVerifiedVersion(entries[i].engine, entry.result)
		}
	}
}

func installationExecutables(paths []string) []string {
	var out []string
	for _, raw := range paths {
		decl, ok := readInstallationDecl(raw)
		if !ok || strings.TrimSpace(decl.Executable) == "" {
			continue
		}
		exe := strings.TrimSpace(decl.Executable)
		if !filepath.IsAbs(exe) {
			exe = filepath.Join(filepath.Dir(raw), exe)
		}
		if resolved, err := canonical(exe); err == nil && !containsSameDirEntry(out, resolved) {
			out = append(out, resolved)
		}
	}
	return out
}

func dropInstalledBareBinaries(entries []registryEntry, installations []string) []registryEntry {
	if len(installations) == 0 {
		return entries
	}
	executables := installationExecutables(installations)
	if len(executables) == 0 {
		return entries
	}
	out := make([]registryEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.installation == "" && entry.receipt == "" && containsSameDirEntry(executables, entry.path) {
			continue
		}
		out = append(out, entry)
	}
	return out
}
