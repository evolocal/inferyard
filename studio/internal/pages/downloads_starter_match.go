package pages

import (
	"net/url"
	"path"
	"strings"

	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
)

func normalizeMatchToken(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func strataAssetPrimaryText(asset core.ModelAsset) string {
	if len(asset.CoveredPaths) > 0 {
		return strings.ToLower(asset.Name + " " + strings.Join(asset.CoveredPaths, " "))
	}
	return strings.ToLower(asset.Name + " " + asset.Path)
}

func strataAssetMatches(hay, fam, size string) bool {
	if fam == "" || size == "" {
		return false
	}
	if strings.Contains(hay, fam) && strings.Contains(hay, size) {
		return true
	}
	normHay, normFam, normSize := normalizeMatchToken(hay), normalizeMatchToken(fam), normalizeMatchToken(size)
	return normFam != "" && normSize != "" && strings.Contains(normHay, normFam) && strings.Contains(normHay, normSize)
}

var polystrataKnownQuantSizes = []string{
	"ud-q4_k_m", "ud-q3_k_m", "ud-q2_k_xl", "ud-q3_k_xl", "ud-q4_k_xl",
	"iq1_m", "q2_0", "iq3_xxs", "iq3_s",
}

func strataAssetConflictsWithSize(asset core.ModelAsset, wantSize string) bool {
	hay := strataAssetPrimaryText(asset)
	normHay, normWant := normalizeMatchToken(hay), normalizeMatchToken(wantSize)
	if strings.Contains(hay, wantSize) || (normWant != "" && strings.Contains(normHay, normWant)) {
		return false
	}
	for _, other := range polystrataKnownQuantSizes {
		normOther := normalizeMatchToken(other)
		if other != wantSize && (strings.Contains(hay, other) || (normOther != "" && strings.Contains(normHay, normOther))) {
			return true
		}
	}
	return false
}

func starterDirectEngineMatch(eng core.EngineAsset, opt starterOption, wantBackend string, matchNamePath bool) bool {
	matched := eng.Family == opt.Engine || (matchNamePath && strings.Contains(strings.ToLower(eng.Name+" "+eng.Path), opt.Engine))
	if !matched || (opt.Engine == "vllm" && wantBackend == "metal" && core.NormalizeComputeBackend(eng.Backend) == "cpu") {
		return false
	}
	if opt.Engine == "mlx-lm" && engines.ModelNeedsMLXVLMByMeta(opt.ModelID, opt.ModelTitle, "") && core.EngineNeedsMLXVLMRepair(eng) {
		return false
	}
	return true
}

func starterEligibleBackendMatch(check core.EngineEligibility, wantBackend string) (bool, bool) {
	if check.State != core.EngineCheckEligible {
		return false, false
	}
	if strings.EqualFold(strings.TrimSpace(check.Mode), wantBackend) || check.Modes[wantBackend] {
		return true, true
	}
	return false, strings.TrimSpace(check.Mode) != "" || len(check.Modes) > 0
}

func (s *viewState) starterLlamaCheckAllows(eng core.EngineAsset, wantBackend string, requiresQwen4 bool) (matched, decided bool) {
	check, checked := s.checks.Engines[eng.Name]
	if checked && check.State == core.EngineCheckIneligible {
		return false, true
	}
	if requiresQwen4 && !core.SupportsQwen4LlamaEngine(pick(checked, core.EngineWithVerifiedVersion(eng, check), eng)) {
		return false, true
	}
	if wantBackend == "" || wantBackend == "cpu" {
		return true, true
	}
	if checked {
		return starterEligibleBackendMatch(check, wantBackend)
	}
	return false, false
}

func (s *viewState) starterLlamaEngineMatch(eng core.EngineAsset, opt starterOption, checkLocal, matchNamePath bool) bool {
	wantBackend, modelHay := strings.ToLower(strings.TrimSpace(opt.Backend)), strings.ToLower(opt.ModelID+" "+opt.ModelTitle)
	nameHay := strings.ToLower(pick(matchNamePath, eng.Name+" "+eng.Path, eng.Name))
	if eng.Family != "llama-cpp" && !(eng.Family == "" && strings.Contains(nameHay, "llama")) {
		return false
	}
	if hasAnySubstring(modelHay, "ptq1_0", "pq2_0", "ptq1", "pq2") && core.IsNonPrismLlamaEngine(eng) {
		return false
	}
	if checkLocal {
		if matched, decided := s.starterLlamaCheckAllows(eng, wantBackend, strings.Contains(modelHay, "qwen4")); decided {
			return matched
		}
	}
	return wantBackend != "cuda" || strings.Contains(strings.ToLower(eng.Name+" "+eng.Path), "cuda")
}

func (s *viewState) matchStarterEngineIn(reg core.Registry, opt starterOption, checkLocal, matchNamePath bool) (core.EngineAsset, bool) {
	wantBackend := strings.ToLower(strings.TrimSpace(opt.Backend))
	direct := opt.Engine == "polystrata" || opt.Engine == "mlx-lm" || opt.Engine == "omlx" || opt.Engine == "vllm" || opt.Engine == "ninfer"
	for _, eng := range orderEnginesWithinTracks(reg.Engines) {
		if (direct && starterDirectEngineMatch(eng, opt, wantBackend, matchNamePath)) || (!direct && s.starterLlamaEngineMatch(eng, opt, checkLocal, matchNamePath)) {
			return eng, true
		}
	}
	return core.EngineAsset{}, false
}

func (s *viewState) matchStarterInstalledEngine(opt starterOption) (core.EngineAsset, bool) {
	return s.matchStarterEngineIn(s.activeRegistry(), opt, !s.remoteView(), true)
}

func (s *viewState) isStarterEngineInstalled(opt starterOption) bool {
	_, ok := s.matchStarterEngineIn(s.registry, opt, true, false)
	return ok
}

func (s *viewState) matchPolystrataStarterModel(reg core.Registry, opt starterOption, checkDownloads bool) (core.ModelAsset, bool) {
	fam, size := strings.ToLower(strings.TrimSpace(emptyText(opt.Family))), strings.ToLower(strings.TrimSpace(emptyText(opt.Size)))
	availableStrata := map[string]core.ModelAsset{}
	for _, m := range reg.Models {
		if !m.Available || m.Format != "strata_pack" {
			continue
		}
		if cleaned := cleanMatchPath(m.Path); cleaned != "" {
			availableStrata[cleaned] = m
		}
		if strataAssetMatches(strataAssetPrimaryText(m), fam, size) {
			return m, true
		}
	}
	if !checkDownloads || len(availableStrata) == 0 {
		return core.ModelAsset{}, false
	}
	return s.matchPolystrataDownloadStarterModel(availableStrata, fam, size)
}

func (s *viewState) matchPolystrataDownloadStarterModel(availableStrata map[string]core.ModelAsset, fam, size string) (core.ModelAsset, bool) {
	seenCfg := map[string]bool{}
	for _, task := range s.downloads {
		if (task.Kind != "polystrata" && task.Kind != "polystrata_model") || task.State != "done" || task.ModelConfigPath == nil {
			continue
		}
		cfgPath := cleanMatchPath(*task.ModelConfigPath)
		if cfgPath == "" || seenCfg[cfgPath] {
			continue
		}
		seenCfg[cfgPath] = true
		if asset, ok := availableStrata[cfgPath]; ok && (size == "" || !strataAssetConflictsWithSize(asset, size)) && strataAssetMatches(strings.ToLower(task.DisplayName), fam, size) {
			return asset, true
		}
	}
	return core.ModelAsset{}, false
}

func starterRepoParts(u *url.URL) (string, string) {
	if u == nil {
		return "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if strings.Contains(strings.ToLower(u.Host), "modelscope") && len(parts) >= 3 && strings.EqualFold(parts[0], "models") {
		parts = parts[1:]
	}
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return strings.ToLower(parts[0] + "/" + parts[1]), normalizeMatchToken(parts[1])
}

func starterSourceRepoID(raw string) string {
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
		repoID, _ := starterRepoParts(u)
		return repoID
	}
	return ""
}

func matchDirectoryStarterByRepo(reg core.Registry, u *url.URL) (core.ModelAsset, bool) {
	wantRepoID, repoToken := starterRepoParts(u)
	if wantRepoID == "" || repoToken == "" {
		return core.ModelAsset{}, false
	}
	for _, m := range reg.Models {
		if !m.Available || m.Format != "directory" {
			continue
		}
		if gotRepoID := starterSourceRepoID(m.SourceURL); gotRepoID != "" {
			if gotRepoID == wantRepoID {
				return m, true
			}
		} else if strings.Contains(normalizeMatchToken(m.Name+" "+m.Path), repoToken) {
			return m, true
		}
	}
	return core.ModelAsset{}, false
}

func matchSingleFileStarterByBase(reg core.Registry, u *url.URL) (core.ModelAsset, bool) {
	base := strings.ToLower(strings.TrimSpace(path.Base(u.Path)))
	if !strings.HasSuffix(base, ".gguf") && !strings.HasSuffix(base, ".ninfer") {
		return core.ModelAsset{}, false
	}
	for _, m := range reg.Models {
		if m.Available && (strings.EqualFold(strings.TrimSpace(m.Name), base) || strings.EqualFold(remotePathBase(strings.TrimSpace(m.Path)), base)) {
			return m, true
		}
	}
	return core.ModelAsset{}, false
}

func matchCatalogStarterModel(reg core.Registry, opt starterOption, allowFuzzyTitle bool) (core.ModelAsset, bool, bool) {
	entry, ok := core.CatalogEntryByID(opt.ModelID)
	if !ok {
		return core.ModelAsset{}, false, false
	}
	isDirOpt := opt.ModelFormat == "directory" || opt.Engine == "mlx-lm" || opt.Engine == "omlx" || opt.Engine == "vllm"
	u, err := url.Parse(strings.TrimSpace(entry.URL))
	if err != nil {
		return core.ModelAsset{}, false, !allowFuzzyTitle && isDirOpt
	}
	if isDirOpt {
		m, matched := matchDirectoryStarterByRepo(reg, u)
		return m, matched, true
	}
	if m, matched := matchSingleFileStarterByBase(reg, u); matched {
		return m, true, true
	}
	return core.ModelAsset{}, false, false
}

func (s *viewState) matchStarterModelIn(reg core.Registry, opt starterOption, checkDownloads, allowFuzzyTitle bool) (core.ModelAsset, bool) {
	if opt.Engine == "polystrata" {
		return s.matchPolystrataStarterModel(reg, opt, checkDownloads)
	}
	if m, matched, stop := matchCatalogStarterModel(reg, opt, allowFuzzyTitle); stop {
		return m, matched
	}
	if !allowFuzzyTitle {
		return core.ModelAsset{}, false
	}
	wantNorm := normalizeMatchToken(strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(starterOptionTitle(opt)), " (gguf)"), ".gguf"))
	for _, m := range reg.Models {
		if !m.Available {
			continue
		}
		mNorm := normalizeMatchToken(strings.TrimSuffix(strings.ToLower(m.Name), ".gguf"))
		if wantNorm != "" && (mNorm == wantNorm || strings.Contains(mNorm, wantNorm)) {
			return m, true
		}
	}
	return core.ModelAsset{}, false
}

func (s *viewState) matchStarterInstalledModel(opt starterOption) (core.ModelAsset, bool) {
	return s.matchStarterModelIn(s.activeRegistry(), opt, !s.remoteView(), true)
}

func (s *viewState) hasStarterModelInstalled(opt starterOption) bool {
	if opt.Engine != "polystrata" {
		if entry, ok := core.CatalogEntryByID(opt.ModelID); ok && s.isModelEntryDownloaded(entry) {
			return true
		}
	}
	_, ok := s.matchStarterModelIn(s.registry, opt, true, false)
	return ok
}

func (s *viewState) isStarterOptionInstalled(opt starterOption) bool {
	return s.isStarterEngineInstalled(opt) && s.hasStarterModelInstalled(opt)
}

func (s *viewState) isStarterModelInstalled(opt starterOption) bool {
	if opt.Engine == "polystrata" {
		return s.isStarterOptionInstalled(opt)
	}
	return s.hasStarterModelInstalled(opt)
}

func (s *viewState) starterManagedVenvTarget(familyID string) (core.EngineFamilyCatalog, core.EngineRelease, core.EnginePlatformBuild, bool) {
	fam, ok := s.engineCatalogRegistry().FamilyByID(familyID)
	if !ok {
		return core.EngineFamilyCatalog{}, core.EngineRelease{}, core.EnginePlatformBuild{}, false
	}
	hostPlatform := s.downloadsHostPlatform()
	releases := fam.ReleasesForPlatform(hostPlatform, false)
	if len(releases) == 0 {
		return core.EngineFamilyCatalog{}, core.EngineRelease{}, core.EnginePlatformBuild{}, false
	}
	st := s.ensureDownloadsUI()
	rel := resolveEngineReleaseForInstall(st.selectedRelease[fam.ID], releases, hostPlatform)
	build := pickEngineBuildForPlatform(st, fam.ID, rel, hostPlatform)
	if !build.CanManagedVenvInstallOn(hostPlatform) {
		return core.EngineFamilyCatalog{}, core.EngineRelease{}, core.EnginePlatformBuild{}, false
	}
	return fam, rel, build, true
}

func (s *viewState) startStarterManagedVenvOption(opt starterOption, navigateToDownloads bool) {
	s.startStarterManagedVenvBundle(opt, navigateToDownloads)
}

func starterOptionRequiresQwen4(opt starterOption) bool {
	return strings.Contains(strings.ToLower(opt.ModelID+" "+opt.ModelTitle), "qwen4")
}

func starterLlamaCppEngineURL(hostPlatform, backend string, requiresQwen4 bool) string {
	var id string
	if requiresQwen4 {
		switch hostPlatform {
		case "linux/amd64":
			id = pick(backend == "cuda", "engine-upstream-b12973-linux-cuda-x64", "engine-upstream-b12973-linux-x64")
		case "darwin/arm64":
			id = "engine-upstream-b12973-macos-arm64"
		}
	} else {
		switch hostPlatform {
		case "windows/amd64":
			id = pick(backend == "cuda", "engine-windows-cuda-x64", "engine-windows-x64")
		case "linux/amd64":
			id = pick(backend == "cuda", "engine-linux-cuda-x64", "engine-linux-x64")
		case "darwin/arm64":
			id = "engine-macos-arm64"
		case "darwin/amd64":
			id = "engine-macos-x64"
		}
	}
	if entry, ok := core.CatalogEntryByID(id); ok && entry.Downloadable() {
		return entry.URL
	}
	return ""
}

func starterNinferEngineIDForGPU(gpu *core.StarterRecommendationGPU) string {
	if gpu == nil {
		return ""
	}
	cc, name := strings.TrimSpace(gpu.ComputeCap), strings.ToLower(strings.TrimSpace(gpu.Name))
	switch {
	case strings.HasPrefix(cc, "12.") || strings.Contains(name, "rtx 50"):
		return "engine-ninfer-win-cuda-rtx50-x64"
	case cc == "8.9" || hasAnySubstring(name, "rtx 40", "l40", " l4"):
		return "engine-ninfer-win-cuda-rtx40-x64"
	case cc == "8.6" || cc == "8.0" || hasAnySubstring(name, "rtx 30", "a10"):
		return "engine-ninfer-win-cuda-rtx30-x64"
	case cc == "7.5" || hasAnySubstring(name, "rtx 20", "gtx 16", "t4"):
		return "engine-ninfer-win-cuda-rtx20-x64"
	default:
		return ""
	}
}

func starterDirectEngineURL(rec core.StarterRecommendation, hostPlatform string, opt starterOption) string {
	if opt.Engine == "ninfer" {
		if hostPlatform == "windows/amd64" {
			if entry, ok := core.CatalogEntryByID(starterNinferEngineIDForGPU(rec.GPU)); ok && entry.Downloadable() {
				return entry.URL
			}
		}
		return ""
	}
	return starterLlamaCppEngineURL(hostPlatform, opt.Backend, starterOptionRequiresQwen4(opt))
}

func starterDirectDrawerTarget(reg *core.EngineCatalogRegistry, hostPlatform string, opt starterOption) (string, string, string) {
	famID := pick(opt.Engine == "ninfer", "ninfer", "llama-cpp")
	if reg == nil {
		return famID, "", ""
	}
	fam, ok := reg.FamilyByID(famID)
	if !ok {
		return famID, "", ""
	}
	releases := fam.ReleasesForPlatform(hostPlatform, false)
	if len(releases) == 0 {
		return famID, "", ""
	}
	wantBackend := strings.ToLower(strings.TrimSpace(opt.Backend))
	pickBuild := func(rel core.EngineRelease) string {
		builds := rel.BuildsForPlatform(hostPlatform)
		if wantBackend != "" {
			for _, b := range builds {
				if strings.Contains(strings.ToLower(b.Variant), wantBackend) {
					return b.ID
				}
			}
		}
		if len(builds) > 0 {
			return builds[0].ID
		}
		return ""
	}
	if famID == "llama-cpp" && starterOptionRequiresQwen4(opt) {
		for _, rel := range releases {
			if rel.ID == "llama-cpp-upstream-b12973" {
				return famID, rel.ID, pickBuild(rel)
			}
		}
	}
	if wantBackend != "" {
		for _, rel := range releases {
			for _, b := range rel.BuildsForPlatform(hostPlatform) {
				if strings.Contains(strings.ToLower(b.Variant), wantBackend) {
					return famID, rel.ID, b.ID
				}
			}
		}
	}
	return famID, releases[0].ID, pickBuild(releases[0])
}

func starterModelURLForOption(opt starterOption, modelSource string) string {
	if entry, ok := core.CatalogEntryByID(opt.ModelID); ok {
		if modelSource == "modelscope" && entry.MirrorURL != "" {
			return entry.MirrorURL
		}
		if entry.URL != "" {
			return entry.URL
		}
	}
	modelURL := core.DefaultModelURL()
	if modelSource == "modelscope" {
		if entry, ok := core.CatalogEntryByURL(modelURL); ok && entry.MirrorURL != "" {
			return entry.MirrorURL
		}
	}
	return modelURL
}

func starterOptionHasModelScopeMirror(opt starterOption) bool {
	entry, ok := core.CatalogEntryByID(opt.ModelID)
	return ok && entry.MirrorURL != ""
}

func (s *viewState) findRunningStarterService(opt starterOption) (core.EngineState, bool) {
	model, ok := s.matchStarterInstalledModel(opt)
	if !ok {
		return core.EngineState{}, false
	}
	engineName := ""
	if eng, hasEng := s.matchStarterInstalledEngine(opt); hasEng {
		engineName = eng.Name
	}
	if svc, running := s.findRunningServiceByModelEngine(model.Name, engineName); running {
		return svc, true
	}
	return s.findRunningServiceByModelEngine(model.Name, "")
}

func (s *viewState) launchStarterOption(opt starterOption, configure bool) {
	model, hasModel := s.matchStarterInstalledModel(opt)
	eng, hasEng := s.matchStarterInstalledEngine(opt)
	if !hasModel || !hasEng {
		s.openServiceParamsDrawerForNew()
		return
	}
	s.launchStarterPair(opt, model, eng, configure)
}
