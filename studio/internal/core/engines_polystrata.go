package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/catalog"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	polystrataPinnedCommit         = "d62dfacbe185dfbb447e79c5fb1091ae189afc64"
	polystrataDefaultSourceURL     = "https://github.com/simplexai-labs/PolyStrata/archive/" + polystrataPinnedCommit + ".tar.gz"
	polystrataDefaultSourceBytes   = int64(50443059)
	polystrataDefaultSourceSHA256  = "7618eb62d56daec9b3d4d41155d5e5c1f90f0b3278616e3cc18a38d87c753dbf"
	polystrataPinnedTag            = "v0.2.20-poly.5"
	polystrataRuntimeDefinition    = "polystrata-runtime.v1"
	strataRuntimeReceiptDefinition = "strata-runtime.v1"
	strataRuntimeFeedURL           = strataCatalogDownload
	ManagedStrataInstallMode       = "strata"
	strataGitHubRepo               = "Niko1221/Strata"
	maxBuildJSONBytes              = 64 << 10
	maxStrataConfigBytes           = 16 << 20
)

var (
	polystrataArchiveTagPattern   = regexp.MustCompile(`(?i)/archive/(?:refs/tags/)?([^/]+?)(?:\.tar\.gz|\.tgz|\.zip)$`)
	strataReleaseDir              = regexp.MustCompile(`^strata-v(\d+(?:\.\d+)+)$`)
	splitGGUFPattern              = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})(\.gguf)$`)
	polystrataVenvPythonName      = regexp.MustCompile(`(?i)^python(3(\.\d+)?)?(\.exe)?$`)
	polystrataPythonTargetName    = regexp.MustCompile(`(?i)^python(\d+(\.\d+)*)?(\.exe)?$`)
	polystrataBenchSamplePrefixes = []string{"docs/bench-results/", "bench/results/", "terminal/bench/results/"}
	polystrataAllowUVDownload     = func() bool { return !preparePolystrataMocked }
)

type PolystrataSetupRequest struct {
	EngineOnly     bool   `json:"engine_only,omitempty"`
	DisplayVersion string `json:"display_version,omitempty"`
	Family         string `json:"family,omitempty"`
	Model          string `json:"model,omitempty"`
	Context        int    `json:"context,omitempty"`
	Backend        string `json:"backend,omitempty"`
	ModelSource    string `json:"model_source,omitempty"`
	GGUFPath       string `json:"gguf_path,omitempty"`
	Source         string `json:"source,omitempty"`
	PrebuiltSource string `json:"prebuilt_source,omitempty"`
	PrebuiltSHA256 string `json:"prebuilt_sha256,omitempty"`
	OutName        string `json:"out_name,omitempty"`
	DataDir        string `json:"data_dir,omitempty"`
}

type PolystrataModelRequest struct {
	CatalogID    string `json:"catalog_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Family       string `json:"family"`
	Model        string `json:"model"`
	Context      int    `json:"context,omitempty"`
	Backend      string `json:"backend,omitempty"`
	ModelSource  string `json:"model_source,omitempty"`
	Installation string `json:"installation,omitempty"`
	DataDir      string `json:"data_dir,omitempty"`
	TotalBytes   int64  `json:"total_bytes,omitempty"`
}

type StrataSetupRequest struct {
	DisplayVersion string `json:"display_version,omitempty"`
	TerminalURL    string `json:"terminal_url,omitempty"`
	TerminalSHA256 string `json:"terminal_sha256,omitempty"`
	FeedURL        string `json:"feed_url,omitempty"`
	OutName        string `json:"out_name,omitempty"`
	DataDir        string `json:"data_dir,omitempty"`
}

type strataRuntimeReceipt struct {
	Definition      string `json:"definition"`
	Source          string `json:"source"`
	ArchiveSHA256   string `json:"archive_sha256"`
	Feed            string `json:"feed"`
	ReleaseVersion  string `json:"release_version"`
	TerminalVersion string `json:"terminal_version"`
}

type polystrataPrebuiltSpec struct {
	Platform, Backend, Filename, URL, SHA256 string
	Bytes                                    int64
}

var polystrataPinnedPrebuilts = map[string]polystrataPrebuiltSpec{
	"darwin/arm64":  {"darwin/arm64", "metal", "strata-poly-macos-arm64-f05645dc3b8f77a0.tar.gz", "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-macos-arm64-f05645dc3b8f77a0.tar.gz", "8d71039a152699770d402d32f94925a0b9e00d50479c92689f3ed8d9ff5505b5", 1221526},
	"linux/amd64":   {"linux/amd64", "cuda", "strata-poly-linux-x64-cuda13-f05645dc3b8f77a0.tar.gz", "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-linux-x64-cuda13-f05645dc3b8f77a0.tar.gz", "780bf3d2314dae06e9f42d459e7dfe2a2e476a0459a766fc8ac2410932df98bc", 81212258},
	"windows/amd64": {"windows/amd64", "cuda", "strata-poly-windows-x64-adf95bbb55348db7.zip", "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.20-poly.5/strata-poly-windows-x64-adf95bbb55348db7.zip", "e019563d6945737b75228b6e04d5cde5a33730c7ebfbd791a0d8f368688f5724", 81166456},
}

// --- Prebuilt & Release Matching ---

func defaultPolystrataPrebuilt(platform string) (polystrataPrebuiltSpec, bool) {
	spec, ok := polystrataPinnedPrebuilts[strings.TrimSpace(platform)]
	return spec, ok
}

func isHex64(value string) bool {
	s := strings.TrimSpace(strings.ToLower(value))
	return len(s) == 64 && !strings.ContainsFunc(s, func(r rune) bool { return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) })
}

func matchPolystrataPrebuiltAsset(assets []remoteReleaseAsset, platform, backend string) (remoteReleaseAsset, bool) {
	plat, b := strings.TrimSpace(platform), strings.ToLower(strings.TrimSpace(backend))
	if b == "hip" || b == "rocm" {
		return remoteReleaseAsset{}, false
	}
	for _, a := range assets {
		name := strings.ToLower(cmp.Or(strings.TrimSpace(a.Name), path.Base(strings.TrimSpace(a.URL))))
		isTar := strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tgz")
		if strings.TrimSpace(a.URL) != "" &&
			((plat == "darwin/arm64" && strings.HasPrefix(name, "strata-poly-macos-arm64-") && isTar) ||
				(plat == "linux/amd64" && strings.HasPrefix(name, "strata-poly-linux-x64-cuda") && !containsAnySub(name, "-hip-", "-rocm-") && isTar) ||
				(plat == "windows/amd64" && strings.HasPrefix(name, "strata-poly-windows-x64-") && !containsAnySub(name, "-hip-", "-rocm-") && strings.HasSuffix(name, ".zip"))) {
			return a, true
		}
	}
	return remoteReleaseAsset{}, false
}

func strataTerminalArtifact(platform string) (EngineArtifact, bool) {
	if a, ok := strataPinnedTerminals[strings.TrimSpace(platform)]; ok {
		a.Label, a.URL = l10n.TR("core.engine_catalog.artifact.strata_terminal"), strataCatalogDownload+a.Filename
		return a, true
	}
	return EngineArtifact{}, false
}

func matchStrataTerminalAsset(assets []remoteReleaseAsset, platform string) (remoteReleaseAsset, bool) {
	marker := map[string]string{"darwin/arm64": "macos-arm64", "linux/amd64": "linux-x86_64", "windows/amd64": "windows-x86_64"}[strings.TrimSpace(platform)]
	if marker == "" {
		return remoteReleaseAsset{}, false
	}
	parseVer := func(name string) []int {
		var out []int
		for p := range strings.SplitSeq(strings.SplitN(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "strata-control-"), "-", 2)[0], ".") {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil
			}
			out = append(out, n)
		}
		return out
	}
	var best *remoteReleaseAsset
	for _, a := range assets {
		name := strings.ToLower(cmp.Or(strings.TrimSpace(a.Name), path.Base(strings.TrimSpace(a.URL))))
		if strings.HasPrefix(name, "strata-control-") && (strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".zip")) && strings.Contains(name, marker) &&
			(best == nil || slices.Compare(parseVer(a.Name), parseVer(best.Name)) > 0) {
			cp := a
			best = &cp
		}
	}
	if best == nil {
		return remoteReleaseAsset{}, false
	}
	return *best, true
}

func detectPolystrataBackendFromSnapshot(snapshot json.RawMessage) string {
	mapB := func(b string) string {
		return map[string]string{"metal": "metal", "apple": "metal", "cuda": "cuda", "nvidia": "cuda", "hip": "hip", "rocm": "hip", "amd": "hip"}[strings.ToLower(strings.TrimSpace(b))]
	}
	if rec, ok := ParseStarterRecommendation(snapshot); ok {
		for _, cand := range append([]StarterAlternative{{Engine: rec.Engine, Backend: rec.Backend}}, rec.Alternatives...) {
			if cand.Engine == "polystrata" {
				if b := mapB(cand.Backend); b != "" {
					return b
				}
			}
		}
		if rec.GPU != nil {
			if b := mapB(rec.GPU.Vendor); b != "" {
				return b
			}
		}
	}
	return mapB(catalog.ExtractHardwareProfile(snapshot).Backend)
}

func (s *Service) resolvePolystrataBackend(backend string) string {
	b := strings.ToLower(strings.TrimSpace(backend))
	if b == "" || b == "auto" {
		if det := detectPolystrataBackendFromSnapshot(s.Device().Snapshot); det != "" {
			return det
		}
	}
	return b
}

// --- PolyStrata & Strata Setup / Model Acquire ---

func validatePolystrataCommon(ctxTokens int, backend, modelSource string, texts, absPaths []string) *ApiError {
	if (ctxTokens != 0 && (ctxTokens < 1 || ctxTokens > 524288)) ||
		(backend != "" && !slices.Contains([]string{"auto", "cuda", "hip", "metal"}, backend)) ||
		(modelSource != "" && !slices.Contains([]string{"auto", "huggingface", "modelscope"}, modelSource)) ||
		slices.ContainsFunc(texts, func(v string) bool { return strings.ContainsAny(v, "\x00\r\n") }) ||
		slices.ContainsFunc(absPaths, func(p string) bool { return p != "" && (!filepath.IsAbs(p) || strings.ContainsAny(p, "\x00\r\n")) }) {
		return Err("invalid_request")
	}
	return nil
}

func (s *Service) activeDownloadKindLocked(kinds ...string) (*downloadEntry, bool) {
	for _, d := range s.downloads {
		if d.Task.State == "downloading" && slices.Contains(kinds, d.Task.Kind) {
			return d, true
		}
	}
	return nil, false
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}

func (s *Service) CreatePolystrataSetup(req PolystrataSetupRequest) (DownloadTask, *ApiError) {
	base := ""
	if req.EngineOnly {
		if strings.TrimSpace(req.DisplayVersion) == "" && (strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Source) == polystrataDefaultSourceURL) {
			req.DisplayVersion = polystrataPinnedTag
		}
		if v := strings.TrimSpace(req.DisplayVersion); v != "" {
			base = sanitizeEngineUpdateOutName("polystrata", v)
		}
	}
	return s.createPolystrataSetupWithRetry(req, base, nil, nil, nil)
}

func (s *Service) createPolystrataSetupWithRetry(req PolystrataSetupRequest, preferredBase string, replaced *replacedEngineTarget, followUp *PolystrataModelRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if req.EngineOnly {
		b := s.resolvePolystrataBackend(req.Backend)
		req.Backend = cmp.Or(b, req.Backend)
		if strings.TrimSpace(req.PrebuiltSource) == "" && (strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Source) == polystrataDefaultSourceURL) {
			if spec, ok := defaultPolystrataPrebuilt(CurrentPlatform()); ok && (b == "" || b == "auto" || b == spec.Backend) {
				req.PrebuiltSource, req.PrebuiltSHA256, req.Backend = spec.URL, spec.SHA256, cmp.Or(req.Backend, spec.Backend)
			}
		}
		if strings.TrimSpace(req.PrebuiltSource) == "" || !isHex64(req.PrebuiltSHA256) {
			return DownloadTask{}, engineUpdateManualRequiredErr()
		}
	}
	validURL := func(raw string) bool { return raw == "" || !strings.Contains(raw, "://") || validEngineSource(raw) }
	if (req.OutName != "" && !ValidDownloadName(req.OutName)) || !validURL(req.Source) || !validURL(req.PrebuiltSource) || (req.PrebuiltSHA256 != "" && !isHex64(req.PrebuiltSHA256)) {
		return DownloadTask{}, Err("invalid_request")
	}
	if err := validatePolystrataCommon(req.Context, req.Backend, req.ModelSource,
		[]string{req.Family, req.Model, req.Source, req.PrebuiltSource, req.DisplayVersion}, []string{req.GGUFPath, req.DataDir}); err != nil {
		return DownloadTask{}, err
	}
	u, root, apiErr := s.prepareDownloadEnv("engine")
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	if !req.EngineOnly && strings.TrimSpace(req.ModelSource) == "" {
		req.ModelSource = NormalizeDownloadSource(u.DownloadSource)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	if active, found := s.activeDownloadKindLocked("polystrata", "polystrata_model"); found {
		same := active.polystrata != nil && *active.polystrata == req
		if active.Task.Kind != "polystrata" || (!(retry != nil && active.retryOf == retry.retryOf) && !same) || !filepath.IsAbs(active.Task.OutDir) {
			return DownloadTask{}, Conflict("polystrata_setup_active")
		}
		if _, err := Resolve(root, active.Task.OutDir); err != nil {
			return DownloadTask{}, Conflict("polystrata_setup_active")
		}
		if followUp != nil {
			if active.followUpModel != nil && (!strings.EqualFold(strings.TrimSpace(active.followUpModel.Family), strings.TrimSpace(followUp.Family)) || !strings.EqualFold(strings.TrimSpace(active.followUpModel.Model), strings.TrimSpace(followUp.Model))) {
				return DownloadTask{}, Conflict("polystrata_setup_active")
			}
			if active.followUpModel == nil {
				fc := *followUp
				active.followUpModel, active.Task.RequestedSourceUrl = &fc, "polystrata://"+strings.TrimSpace(fc.Family)+"/"+strings.TrimSpace(fc.Model)
			}
		}
		return clone(active.Task), nil
	}
	sourceURL := cmp.Or(strings.TrimSpace(req.Source), polystrataDefaultSourceURL)
	var outName, outDir string
	var resume bool
	if retry == nil && !req.EngineOnly && strings.TrimSpace(req.OutName) == "" && strings.TrimSpace(preferredBase) == "" && replaced == nil {
		for _, rawInst := range u.EngineInstallations {
			if dir := filepath.Dir(rawInst); isManagedPolystrataDir(root, u, dir, sourceURL) {
				cDir := cleanOrCanonical(dir)
				outName, outDir, resume = filepath.Base(cDir), cDir, true
				break
			}
		}
	}
	if outDir == "" {
		base := pickStr(strings.TrimSpace(preferredBase) != "" && ValidDownloadName(preferredBase), preferredBase, "polystrata")
		var outErr *ApiError
		if outName, outDir, resume, _, outErr = s.resolveOutputWithRetryLocked(root, "polystrata", u, sourceURL, req.OutName, base, retry); outErr != nil {
			return DownloadTask{}, outErr
		}
	}
	dataDir := strings.TrimSpace(req.DataDir)
	if dataDir == "" && retry != nil {
		dataDir = strings.TrimSpace(retry.dataDir)
	}
	if dataDir == "" && resume {
		dataDir = existingPolystrataDataDir(outDir)
	}
	dataDir = s.resolveManagedDataDir(u, dataDir, outDir, "polystrata-data", "PolyStrata-data")
	parts := []string{"PolyStrata"}
	for _, v := range pick(req.EngineOnly, []string{req.DisplayVersion}, []string{req.Family, req.Model}) {
		if t := strings.TrimSpace(v); t != "" {
			parts = append(parts, t)
		}
	}
	displayName, modelSource, retryOf := strings.Join(parts, " · "), strings.TrimSpace(req.ModelSource), retryTaskID(retry)
	if retry != nil {
		displayName, modelSource = cmp.Or(retry.displayName, displayName), cmp.Or(retry.modelSource, modelSource)
	}
	reqCopy, reqURI := req, ""
	var followUpCopy *PolystrataModelRequest
	if followUp != nil {
		fc := *followUp
		followUpCopy, reqURI = &fc, "polystrata://"+strings.TrimSpace(fc.Family)+"/"+strings.TrimSpace(fc.Model)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{
		Task: DownloadTask{
			Kind: "polystrata", DisplayName: displayName, TaskId: uuid(), State: "downloading", Stage: "preflight",
			ModelSource: modelSource, SourceUrl: sourceURL, RequestedSourceUrl: reqURI,
			OutName: outName, OutDir: outDir, LogPath: ptr(filepath.Join(outDir, ".inferyard-setup.log")), StartedAt: now(),
		},
		cancel: cancel, resume: resume, retryOf: retryOf, polystrata: &reqCopy, followUpModel: followUpCopy, dataDir: dataDir, replacedEngine: replaced,
	}
	snap := s.registerDownloadLocked(d)
	go s.runPolystrataSetup(ctx, d)
	return snap, nil
}

func (s *Service) toolsDir() string {
	if strings.TrimSpace(s.settingsPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.settingsPath), "tools")
}

func (s *Service) polystrataUVDir(ctx context.Context, allowDownload bool) string {
	ctx = cmp.Or[context.Context](ctx, context.Background())
	if ctx.Err() != nil {
		return ""
	}
	toolsDir := s.toolsDir()
	var uvPath string
	var sawIncompat bool
	if s.beginExec() {
		uvPath, sawIncompat = managedEngineFindUV(ctx, toolsDir)
		s.execWG.Done()
	}
	if uvPath == "" && allowDownload && toolsDir != "" && ctx.Err() == nil {
		if dlUV, failure := managedEngineDownloadUV(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), toolsDir); failure == nil {
			uvPath = dlUV
		}
	}
	if uvPath == "" && sawIncompat && ctx.Err() == nil && s.beginExec() {
		uvPath, sawIncompat = findUV(ctx, toolsDir, false)
		s.execWG.Done()
	}
	if uvPath == "" {
		return ""
	}
	uvDir := filepath.Clean(filepath.Dir(uvPath))
	if !sawIncompat {
		for _, e := range filepath.SplitList(os.Getenv("PATH")) {
			if c := filepath.Clean(strings.TrimSpace(e)); c != "" && (c == uvDir || (runtime.GOOS == "windows" && strings.EqualFold(c, uvDir))) {
				return ""
			}
		}
	}
	return uvDir
}

func (s *Service) runPolystrataSetup(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	emitter := provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil))
	uvDir := s.polystrataUVDir(ctx, polystrataAllowUVDownload())
	if ctx.Err() != nil {
		s.finishProvisioningSetupFailure(ctx, d, ctx.Err(), ".inferyard-setup.log")
		return
	}
	opts := provisioning.PolystrataPrepareOptions{OutDir: d.Task.OutDir, DataDir: d.dataDir, Resume: d.resume, ProxyOrigin: s.downloadProxy(), Emitter: emitter, Env: s.polystrataProvisionEnv(uvDir)}
	if req := d.polystrata; req != nil {
		opts.Backend = strings.TrimSpace(req.Backend)
		if req.EngineOnly {
			opts.EngineOnly, opts.PrebuiltSource, opts.PrebuiltExpectedSHA256 = true, strings.TrimSpace(req.PrebuiltSource), strings.TrimSpace(req.PrebuiltSHA256)
		} else {
			opts.Family, opts.ModelSize, opts.ModelSource, opts.GGUFPath = strings.TrimSpace(req.Family), strings.TrimSpace(req.Model), strings.TrimSpace(req.ModelSource), strings.TrimSpace(req.GGUFPath)
			if req.Context > 0 {
				opts.ContextSize = ptr(req.Context)
			}
		}
		if src := strings.TrimSpace(req.Source); src != "" && src != polystrataDefaultSourceURL {
			opts.Source = src
		}
	}
	if opts.Source == "" {
		opts.Source, opts.ExpectedSHA256 = polystrataDefaultSourceURL, polystrataDefaultSourceSHA256
	}
	run := func(o provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		return runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) {
			return preparePolystrata(provisioning.WithInstallerEmitter(c, emitter), o)
		})
	}
	details, prepErr := run(opts)
	if prepErr != nil && s.polystrataMirrorRetryEligible(ctx, prepErr, opts.ModelSource, opts.EngineOnly) {
		cause := mirrorFallbackCauseOf(prepErr)
		opts.Resume, opts.Env = true, s.polystrataOfficialRetryEnv(uvDir)
		if details, prepErr = run(opts); prepErr == nil {
			s.recordMirrorFallback(d, HFMirrorEndpoint, cause)
		}
	}
	if prepErr == nil {
		if instPath := strings.TrimSpace(mapString(details, "installation_path")); instPath != "" {
			s.finishInstalledEngineSetup(ctx, d, instPath, mapString(details, "model_config_path"), mapString(details, "log_path"),
				func(regPath string) {
					s.cleanupReplacedManagedInstallEngine(d.replacedEngine, regPath, func(t *replacedEngineTarget) {
						_, _ = s.deleteManagedPolystrataInstall(t.name, t.entry.path, entryRawOrPath(t.entry), "", "", t)
					})
					s.VerifyEngines()
				},
				func(asyncCtx context.Context, regPath string, followUp *PolystrataModelRequest) {
					if asyncCtx.Err() != nil {
						return
					}
					_ = s.RefreshAssets()
					s.publishEngineUpdatesEvent(false)
					if followUp != nil && asyncCtx.Err() == nil {
						nextReq := *followUp
						nextReq.Installation = regPath
						if _, err := s.CreatePolystrataModelAcquire(nextReq); err != nil {
							s.mu.Lock()
							s.registerDownloadLocked(newPolystrataModelEntry(nextReq, "failed", nextReq.Installation, nextReq.DataDir, nil, err))
							s.mu.Unlock()
						}
					}
				},
			)
			return
		}
	}
	s.finishProvisioningSetupFailure(ctx, d, prepErr, ".inferyard-setup.log")
}

func (s *Service) finishInstalledEngineSetup(ctx context.Context, d *downloadEntry, rawInstPath, rawModelCfgPath, logPath string, onRegistered func(string), onDoneAsync func(context.Context, string, *PolystrataModelRequest)) {
	instPath, committed := cleanOrCanonical(rawInstPath), false
	var regErr *ApiError
	if ctx.Err() == nil {
		s.applyTransferProgress(d, transferProgressLine{Stage: "verifying_installation", Step: ptr(4), StepTotal: ptr(4), Detail: ptr(l10n.TR("core.polystrata.setup.verifying_installation"))})
		_, regErr = s.registerEngineInstallationForDownload(ctx, rawInstPath, d)
		committed = regErr == nil
	}
	if !committed && ctx.Err() != nil && filepath.Base(rawInstPath) == "installation.json" && isRegularNonSymlink(rawInstPath) {
		if canonInst, err := canonical(rawInstPath); err == nil && (d.Task.OutDir == "" || touchesSameOrWithin(cleanOrCanonical(d.Task.OutDir), filepath.Dir(canonInst))) {
			s.settingsMu.Lock()
			reg := slices.Contains(s.userSettings().EngineInstallations, canonInst)
			s.settingsMu.Unlock()
			if !reg {
				_ = os.Remove(rawInstPath)
			}
		}
	}
	s.mu.Lock()
	d.Task.FinishedAt = ptr(now())
	if committed || ctx.Err() == nil {
		d.Task.InstallationPath = ptr(instPath)
	}
	if logPath != "" {
		d.Task.LogPath = ptr(logPath)
	}
	if rawModelCfgPath != "" {
		d.Task.ModelConfigPath = ptr(cleanOrCanonical(rawModelCfgPath))
	}
	switch {
	case committed:
		d.Task.State, d.Task.Stage, d.Task.Percent, d.Task.EnginePath = "done", "", ptr(100.0), ptr(instPath)
		advanceDownloadProgress(&d.Task, d.Task)
	case ctx.Err() != nil:
		d.Task.State = "cancelled"
	default:
		d.Task.State, d.Task.Error = "failed", regErr
	}
	doneOK, snap, followUp := d.Task.State == "done", clone(d.Task), clone(d.followUpModel)
	s.mu.Unlock()
	if doneOK && onRegistered != nil {
		onRegistered(instPath)
	}
	s.Bus.Publish("download.state", map[string]any{"task": snap})
	if doneOK && onDoneAsync != nil {
		s.goPostSetup(func(asyncCtx context.Context) { onDoneAsync(asyncCtx, instPath, followUp) })
	}
}

func (s *Service) finishProvisioningSetupFailure(ctx context.Context, d *downloadEntry, prepErr error, fallbackLogName string) {
	apiErr, errLogPath := provisioningErrorToAPI(ctx, prepErr)
	s.mu.Lock()
	if errLogPath != "" {
		d.Task.LogPath = ptr(errLogPath)
	} else if fallbackLogName != "" && d.Task.LogPath == nil && d.Task.OutDir != "" {
		d.Task.LogPath = ptr(filepath.Join(d.Task.OutDir, fallbackLogName))
	}
	if d.Task.LogPath != nil && !isRegularNonSymlink(*d.Task.LogPath) {
		d.Task.LogPath = nil
	}
	d.Task.FinishedAt, d.Task.BytesPerSecond = ptr(now()), nil
	if isProvisioningCancelled(ctx, prepErr) {
		d.Task.State = "cancelled"
	} else {
		d.Task.State, d.Task.Error = "failed", apiErr
	}
	snap := clone(d.Task)
	s.mu.Unlock()
	s.Bus.Publish("download.state", map[string]any{"task": snap})
}

func newPolystrataModelEntry(req PolystrataModelRequest, state, instPath, dataDir string, cancel context.CancelFunc, apiErr *ApiError) *downloadEntry {
	reqCopy, ts := req, now()
	var instPtr *string
	if t := strings.TrimSpace(instPath); t != "" {
		instPtr = ptr(t)
	}
	task := DownloadTask{
		Kind: "polystrata_model", DisplayName: cmp.Or(strings.TrimSpace(req.Title), "PolyStrata · "+strings.TrimSpace(req.Family)+" · "+strings.TrimSpace(req.Model)),
		TaskId: uuid(), State: state, Stage: "preflight", ModelSource: strings.TrimSpace(req.ModelSource),
		SourceUrl: "polystrata://" + strings.TrimSpace(req.Family) + "/" + strings.TrimSpace(req.Model),
		OutName:   sanitizeEngineUpdateOutName("polystrata", strings.TrimSpace(req.Family)+"-"+strings.TrimSpace(req.Model)),
		OutDir:    strings.TrimSpace(dataDir), TotalBytes: optPositiveInt64(req.TotalBytes), InstallationPath: instPtr, StartedAt: ts, Error: apiErr,
	}
	if apiErr != nil {
		task.FinishedAt = ptr(ts)
	}
	return &downloadEntry{Task: task, cancel: cancel, polystrataModel: &reqCopy, dataDir: strings.TrimSpace(dataDir)}
}

func (s *Service) CreatePolystrataModelAcquire(req PolystrataModelRequest) (DownloadTask, *ApiError) {
	return s.createPolystrataModelAcquireWithRetry(req, nil)
}

func (s *Service) createPolystrataModelAcquireWithRetry(req PolystrataModelRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if strings.TrimSpace(req.Family) == "" || strings.TrimSpace(req.Model) == "" {
		return DownloadTask{}, Err("invalid_request")
	}
	if err := validatePolystrataCommon(req.Context, req.Backend, req.ModelSource, []string{req.Family, req.Model, req.Title, req.CatalogID}, []string{req.Installation, req.DataDir}); err != nil {
		return DownloadTask{}, err
	}
	u := s.userSettings()
	req.ModelSource = cmp.Or(strings.TrimSpace(req.ModelSource), NormalizeDownloadSource(u.DownloadSource))
	instPath, dataDir := strings.TrimSpace(req.Installation), strings.TrimSpace(req.DataDir)
	if instPath == "" {
		reg, checks := s.registry(), s.EngineChecks()
		var fbInst, fbData string
		for _, e := range reg.engines {
			if e.engine.Family != "polystrata" || strings.TrimSpace(e.installation) == "" {
				continue
			}
			wd, dd := readInstallationDirs(e.installation)
			if dd == "" || !filepath.IsAbs(dd) {
				dd = existingPolystrataDataDir(cmp.Or(wd, filepath.Dir(e.installation)))
			}
			if checks.Engines[e.engine.Name].State == EngineCheckEligible {
				instPath, dataDir = e.installation, cmp.Or(dataDir, dd)
				break
			}
			if fbInst == "" {
				fbInst, fbData = e.installation, dd
			}
		}
		if instPath == "" {
			instPath, dataDir = fbInst, cmp.Or(dataDir, fbData)
		}
	}
	if instPath == "" {
		b := s.resolvePolystrataBackend(req.Backend)
		req.Backend = cmp.Or(b, req.Backend)
		if spec, ok := defaultPolystrataPrebuilt(CurrentPlatform()); ok && (b == "" || b == "auto" || b == spec.Backend) {
			reqCopy := req
			return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{EngineOnly: true, DisplayVersion: polystrataPinnedTag, Backend: strings.TrimSpace(req.Backend), DataDir: dataDir}, sanitizeEngineUpdateOutName("polystrata", polystrataPinnedTag), nil, &reqCopy, retry)
		}
		return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{Family: strings.TrimSpace(req.Family), Model: strings.TrimSpace(req.Model), Context: req.Context, Backend: strings.TrimSpace(req.Backend), ModelSource: strings.TrimSpace(req.ModelSource), DataDir: dataDir}, "", nil, nil, retry)
	}
	req.Installation = instPath
	if dataDir == "" {
		if _, dd := readInstallationDirs(instPath); dd != "" && filepath.IsAbs(dd) {
			dataDir = dd
		}
	}
	req.DataDir = s.resolveManagedDataDir(u, dataDir, filepath.Dir(instPath), "polystrata-data", "PolyStrata-data")
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	if active, found := s.activeDownloadKindLocked("polystrata", "polystrata_model"); found {
		if active.Task.Kind == "polystrata_model" && active.polystrataModel != nil &&
			strings.EqualFold(strings.TrimSpace(active.polystrataModel.Family), strings.TrimSpace(req.Family)) &&
			strings.EqualFold(strings.TrimSpace(active.polystrataModel.Model), strings.TrimSpace(req.Model)) &&
			strings.TrimSpace(active.polystrataModel.Installation) == strings.TrimSpace(req.Installation) {
			return clone(active.Task), nil
		}
		return DownloadTask{}, Conflict("polystrata_setup_active")
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := newPolystrataModelEntry(req, "downloading", instPath, req.DataDir, cancel, nil)
	d.retryOf = retryTaskID(retry)
	snap := s.registerDownloadLocked(d)
	go s.runPolystrataModelAcquire(ctx, d)
	return snap, nil
}

func (s *Service) runPolystrataModelAcquire(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	emitter := provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil))
	uvDir := s.polystrataUVDir(ctx, false)
	opts := provisioning.PolystrataModelAcquireOptions{DataDir: d.dataDir, ProxyOrigin: s.downloadProxy(), Emitter: emitter, Env: s.polystrataProvisionEnv(uvDir)}
	if req := d.polystrataModel; req != nil {
		opts.InstallationPath, opts.Family, opts.ModelSize, opts.Backend, opts.ModelSource = strings.TrimSpace(req.Installation), strings.TrimSpace(req.Family), strings.TrimSpace(req.Model), strings.TrimSpace(req.Backend), strings.TrimSpace(req.ModelSource)
		if req.Context > 0 {
			opts.ContextSize = ptr(req.Context)
		}
	}
	run := func(o provisioning.PolystrataModelAcquireOptions) (map[string]any, error) {
		return runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) { return acquirePolystrataModel(c, o) })
	}
	details, prepErr := run(opts)
	if prepErr != nil && s.polystrataMirrorRetryEligible(ctx, prepErr, opts.ModelSource, false) {
		cause := mirrorFallbackCauseOf(prepErr)
		opts.Env = s.polystrataOfficialRetryEnv(uvDir)
		if details, prepErr = run(opts); prepErr == nil {
			s.recordMirrorFallback(d, HFMirrorEndpoint, cause)
		}
	}
	if prepErr == nil && ctx.Err() == nil {
		if cfgRaw := strings.TrimSpace(mapString(details, "model_config_path")); cfgRaw != "" {
			cfgPath, instPath, logPath := cleanOrCanonical(cfgRaw), cleanOrCanonical(mapString(details, "installation_path")), mapString(details, "log_path")
			s.mu.Lock()
			d.Task.FinishedAt, d.Task.State, d.Task.Stage, d.Task.Percent, d.Task.ModelConfigPath = ptr(now()), "done", "", ptr(100.0), ptr(cfgPath)
			advanceDownloadProgress(&d.Task, d.Task)
			if instPath != "" {
				d.Task.InstallationPath = ptr(instPath)
			}
			if logPath != "" && isRegularNonSymlink(logPath) {
				d.Task.LogPath = ptr(logPath)
			}
			snap := clone(d.Task)
			s.mu.Unlock()
			s.Bus.Publish("download.state", map[string]any{"task": snap})
			s.goPostSetup(func(asyncCtx context.Context) {
				if asyncCtx.Err() == nil {
					_ = s.RefreshAssets()
				}
			})
			return
		}
	}
	s.finishProvisioningSetupFailure(ctx, d, prepErr, "")
}

func (s *Service) CreateStrataSetup(req StrataSetupRequest, replaced *replacedEngineTarget) (DownloadTask, *ApiError) {
	return s.createStrataSetup(req, replaced, nil)
}

func (s *Service) createStrataSetup(req StrataSetupRequest, replaced *replacedEngineTarget, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if strings.TrimSpace(req.TerminalURL) == "" {
		if a, ok := strataTerminalArtifact(CurrentPlatform()); ok {
			req.TerminalURL, req.TerminalSHA256, req.DisplayVersion = a.URL, a.SHA256, cmp.Or(req.DisplayVersion, StrataCatalogVersion)
		}
	}
	req.FeedURL = cmp.Or(strings.TrimSpace(req.FeedURL), strataRuntimeFeedURL)
	if req.TerminalURL == "" || !isHex64(req.TerminalSHA256) {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
	if (req.OutName != "" && !ValidDownloadName(req.OutName)) || strings.ContainsAny(req.DisplayVersion+req.FeedURL, "\x00\r\n") ||
		!validEngineSource(req.TerminalURL) || (req.FeedURL != "" && !validEngineSource(req.FeedURL)) ||
		(req.DataDir != "" && (!filepath.IsAbs(req.DataDir) || strings.ContainsAny(req.DataDir, "\x00\r\n"))) {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, apiErr := s.prepareDownloadEnv(ManagedStrataInstallMode)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	if active, found := s.activeDownloadKindLocked(ManagedStrataInstallMode); found {
		if active.strata != nil && *active.strata == req && filepath.IsAbs(active.Task.OutDir) {
			if _, err := Resolve(root, active.Task.OutDir); err == nil {
				return clone(active.Task), nil
			}
		}
		return DownloadTask{}, Conflict("strata_setup_active")
	}
	var outName, outDir string
	var resume bool
	if retry != nil && strings.TrimSpace(retry.prevOutDir) != "" {
		if prev, err := Resolve(root, retry.prevOutDir); err == nil && !s.isEngineDirInUseLocked(prev) &&
			!slices.ContainsFunc(s.downloads, func(o *downloadEntry) bool {
				return sameFileOrPath(o.Task.OutDir, prev) && (o.Task.State == "downloading" || o.Task.State == "done")
			}) {
			if ok, _ := inspectResumeDirectory(prev); ok && ValidDownloadName(retry.prevOutName) && retry.prevOutName == filepath.Base(prev) {
				outName, outDir, resume = retry.prevOutName, prev, true
			}
		}
	}
	if outDir == "" {
		base := "strata"
		if v := strings.TrimSpace(req.DisplayVersion); v != "" {
			base = sanitizeEngineUpdateOutName("strata", v)
		}
		var outErr *ApiError
		if outName, outDir, outErr = s.downloadOutputLocked(root, req.OutName, base); outErr != nil {
			return DownloadTask{}, outErr
		}
	}
	disp := pickStr(strings.TrimSpace(req.DisplayVersion) != "", "Strata · "+strings.TrimSpace(req.DisplayVersion), "Strata")
	reqCopy := req
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{
		Task:   DownloadTask{Kind: ManagedStrataInstallMode, DisplayName: disp, TaskId: uuid(), State: "downloading", Stage: "preflight", SourceUrl: req.TerminalURL, OutName: outName, OutDir: outDir, StartedAt: now()},
		cancel: cancel, resume: resume, retryOf: retryTaskID(retry), strata: &reqCopy, dataDir: s.resolveManagedDataDir(u, req.DataDir, outDir, "Strata-data", "Strata-data"), replacedEngine: replaced,
	}
	snap := s.registerDownloadLocked(d)
	go s.runStrataSetup(ctx, d)
	return snap, nil
}

func (s *Service) runStrataSetup(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	emitter := provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil))
	opts := provisioning.StrataPrepareOptions{OutDir: d.Task.OutDir, DataDir: d.dataDir, Resume: d.resume, ProxyOrigin: s.downloadProxy(), Emitter: emitter}
	if d.strata != nil {
		opts.TerminalSource, opts.ExpectedSHA256, opts.FeedURL, opts.ReleaseVersion = strings.TrimSpace(d.strata.TerminalURL), strings.TrimSpace(d.strata.TerminalSHA256), strings.TrimSpace(d.strata.FeedURL), strings.TrimSpace(d.strata.DisplayVersion)
	}
	details, prepErr := runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) { return prepareStrata(c, opts) })
	if prepErr == nil {
		if instPath := strings.TrimSpace(mapString(details, "installation_path")); instPath != "" {
			s.finishInstalledEngineSetup(ctx, d, instPath, "", "", nil, func(asyncCtx context.Context, regPath string, _ *PolystrataModelRequest) {
				if asyncCtx.Err() == nil {
					s.cleanupReplacedManagedInstallEngine(d.replacedEngine, regPath, func(t *replacedEngineTarget) {
						if !managedVenvHasExternalDependents(t.dir, t.entry.path, s.registry().engines) {
							_ = s.runDeleteManagedDirEngine(t.entry.publicEngine(), "", "", managedStrataScope, managedStrataInstallDirResolver, t)
						}
					})
					s.VerifyEngines()
					_ = s.RefreshAssets()
					s.publishEngineUpdatesEvent(false)
				}
			})
			return
		}
	}
	s.finishProvisioningSetupFailure(ctx, d, prepErr, "")
}

// --- Receipts, Declarations & Managed Install Detection ---

type installationDecl struct {
	Family           string   `json:"family"`
	Version          string   `json:"version"`
	Executable       string   `json:"executable"`
	WorkingDirectory string   `json:"working_directory"`
	DataDir          string   `json:"data_dir"`
	RuntimeRoots     []string `json:"runtime_roots"`
}

func (d installationDecl) referencedPaths() []string {
	return append([]string{d.Executable, d.WorkingDirectory, d.DataDir}, d.RuntimeRoots...)
}
func readInstallationDecl(p string) (installationDecl, bool) {
	clean := filepath.Clean(strings.TrimSpace(p))
	var decl installationDecl
	if clean == "" || clean == "." {
		return decl, false
	}
	raw, err := installationBytes(clean)
	return decl, err == nil && json.Unmarshal(raw, &decl) == nil
}

func readInstallationDirs(p string) (string, string) {
	if decl, ok := readInstallationDecl(p); ok {
		return strings.TrimSpace(decl.WorkingDirectory), strings.TrimSpace(decl.DataDir)
	}
	return "", ""
}

func readRuntimeReceiptFile(dir, wantDef string) (strataRuntimeReceipt, bool) {
	raw, ok := readRegularBoundedFile(filepath.Join(dir, ".inferyard-runtime.json"), maxInstallationBytes)
	var r strataRuntimeReceipt
	return r, ok && json.Unmarshal(raw, &r) == nil && r.Definition == wantDef
}

func readStrataRuntimeReceipt(dir string) (strataRuntimeReceipt, bool) {
	r, ok := readRuntimeReceiptFile(dir, strataRuntimeReceiptDefinition)
	return r, ok && isHex64(r.ArchiveSHA256) && strings.TrimSpace(r.TerminalVersion) != ""
}
func hasStrataRuntimeReceipt(dir string) bool { _, ok := readStrataRuntimeReceipt(dir); return ok }
func readPolystrataRuntimeReceipt(dir string) (string, string, bool) {
	r, ok := readRuntimeReceiptFile(dir, polystrataRuntimeDefinition)
	return strings.TrimSpace(r.Source), strings.TrimSpace(r.ArchiveSHA256), ok
}
func hasPolystrataRuntimeReceipt(dir string) bool {
	_, _, ok := readPolystrataRuntimeReceipt(dir)
	return ok
}

func readPolystrataReceiptVersion(dir string) string {
	src, _, ok := readPolystrataRuntimeReceipt(dir)
	if !ok || src == "" {
		return ""
	}
	if src == polystrataDefaultSourceURL || strings.Contains(src, polystrataPinnedCommit) {
		return polystrataPinnedTag
	}
	if m := polystrataArchiveTagPattern.FindStringSubmatch(src); len(m) >= 2 {
		if _, ok := version.ParseSemverVersion(strings.TrimSpace(m[1])); ok {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func existingPolystrataDataDir(dir string) string {
	for _, rel := range []string{filepath.Join(".inferyard-config", "polystrata", "settings.json"), filepath.Join(".inferyard-config", "PolyStrata", "settings.json"), "installation.json"} {
		if raw, ok := readRegularBoundedFile(filepath.Join(dir, rel), maxInstallationBytes); ok {
			var doc struct {
				DataDir string `json:"data_dir"`
			}
			if json.Unmarshal(raw, &doc) == nil && filepath.IsAbs(strings.TrimSpace(doc.DataDir)) {
				return strings.TrimSpace(doc.DataDir)
			}
		}
	}
	return ""
}

func isManagedPolystrataDir(root string, u UserSettings, dir, sourceURL string) bool {
	if sourceURL != polystrataDefaultSourceURL {
		return false
	}
	target := cleanOrCanonical(dir)
	if filepath.Dir(target) != cleanOrCanonical(root) || !isNonSymlinkDir(target) || !isRegularNonSymlink(filepath.Join(target, "installation.json")) ||
		!slices.ContainsFunc(u.EngineInstallations, func(r string) bool { return filepath.Dir(cleanOrCanonical(r)) == target }) {
		return false
	}
	src, sha, ok := readPolystrataRuntimeReceipt(target)
	return ok && src == sourceURL && sha == polystrataDefaultSourceSHA256
}

func polystrataBuildJSONSubpaths() []string {
	dirs := []string{filepath.Join("terminal", "engine-poly"), filepath.Join("terminal", "engine"), filepath.Join("terminal", "engine-cuda12"), filepath.Join("engine", "build-metal"), "engine-poly", "engine", "build-metal", ""}
	out := make([]string, 0, len(dirs)*3)
	for _, d := range dirs {
		for _, n := range []string{"BUILD.json", "BUILD-poly.json", "BUILD-q36.json"} {
			out = append(out, filepath.Join(d, n))
		}
	}
	return out
}

func readBuildJSONVersion(path string) string {
	raw, ok := readRegularBoundedFile(path, maxBuildJSONBytes)
	var doc map[string]any
	if !ok || json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	for _, key := range []string{"version", "release", "tag", "commit"} {
		if val, ok := doc[key].(string); ok {
			if t := strings.Join(strings.Fields(val), " "); t != "" {
				if key == "commit" && len(t) > 12 {
					return t[:8]
				}
				return t
			}
		}
	}
	return ""
}

func polystrataInstallationDisplayName(instPath, workingDir string) string {
	roots := uniqueCleanPaths([]string{strings.TrimSpace(workingDir), filepath.Dir(instPath)})
	for _, r := range roots {
		if ver := readPolystrataReceiptVersion(r); ver != "" {
			return "PolyStrata · " + ver
		}
		for _, sub := range polystrataBuildJSONSubpaths() {
			if ver := readBuildJSONVersion(filepath.Join(r, sub)); ver != "" {
				return "PolyStrata · " + ver
			}
		}
	}
	if slug := filepath.Base(filepath.Clean(cmp.Or(strings.TrimSpace(workingDir), filepath.Dir(instPath)))); slug != "" && slug != "." && slug != string(filepath.Separator) && !strings.EqualFold(slug, "polystrata") {
		return "PolyStrata · " + slug
	}
	return "PolyStrata"
}

func managedEngineInstallDir(rawInstPath, canonInstPath, wsEnginesRoot string, resultsRoot *string) (string, bool) {
	if strings.TrimSpace(wsEnginesRoot) == "" || canonInstPath == "" || !filepath.IsAbs(canonInstPath) ||
		isSymlinkPath(rawInstPath) || isSymlinkPath(canonInstPath) || (strings.TrimSpace(rawInstPath) != "" && isSymlinkPath(filepath.Dir(strings.TrimSpace(rawInstPath)))) {
		return "", false
	}
	canonWS, err := canonical(wsEnginesRoot)
	installDir := filepath.Dir(canonInstPath)
	if err != nil || !filepath.IsAbs(canonWS) || sameFileOrPath(installDir, canonWS) || !sameFileOrPath(filepath.Dir(installDir), canonWS) ||
		!isNonSymlinkDir(installDir) || overlapsResultsRoot(installDir, resultsRoot) || overlapsResultsRoot(canonInstPath, resultsRoot) {
		return "", false
	}
	return installDir, true
}

func managedPolystrataInstallDir(raw, canon, ws string, res *string) (string, bool) {
	if !hasPolystrataRuntimeReceipt(filepath.Dir(strings.TrimSpace(canon))) {
		return "", false
	}
	return managedEngineInstallDir(raw, canon, ws, res)
}

func managedStrataInstallDir(raw, canon, ws string, res *string) (string, bool) {
	if !hasStrataRuntimeReceipt(filepath.Dir(strings.TrimSpace(canon))) {
		return "", false
	}
	return managedEngineInstallDir(raw, canon, ws, res)
}

// --- Strata Config Discovery, Asset Resolution & Dedupe ---

type assetFileSize struct {
	path string
	size int64
}
type polystrataDedupeScope struct {
	dataDirs     []string
	coveredFiles map[string]bool
	coveredDirs  []string
}
type polystrataManagedScope struct{ installDirs, dataDirs []string }
type polystrataAssetRef struct {
	raw                    string
	expandShards, allowDir bool
}
type strataConfigFile struct {
	full, resolved, declFamily, workDir, dataDir, exe, cwd, modelName, displayName string
	args                                                                           []string
	context                                                                        *int64
	rawMap                                                                         map[string]any
}

func (s polystrataDedupeScope) covers(canonPath string) bool {
	if canonPath == "" || len(s.dataDirs) == 0 {
		return false
	}
	if (strings.EqualFold(filepath.Base(filepath.Dir(canonPath)), "mtp") && strings.HasPrefix(strings.ToLower(filepath.Base(canonPath)), "mtp-")) || platforms.IsPolystrataAuxiliaryGGUF(canonPath) {
		return true
	}
	for _, dir := range s.dataDirs {
		if !pathStrictlyInsideDirSameFS(canonPath, dir) {
			continue
		}
		if rel, err := filepath.Rel(dir, canonPath); err == nil {
			segs := strings.Split(filepath.ToSlash(rel), "/")
			if strings.EqualFold(segs[0], "packs") || slices.ContainsFunc(segs[:len(segs)-1], func(seg string) bool { l := strings.ToLower(seg); return l == "mtp" || strings.HasPrefix(l, "mtp-") }) {
				return true
			}
		}
		if s.coveredFiles[canonPath] || slices.ContainsFunc(s.coveredDirs, func(d string) bool { return pathWithinDirSameFS(d, canonPath) }) {
			return true
		}
		for cf := range s.coveredFiles {
			if sameFileOrPath(canonPath, cf) {
				return true
			}
		}
	}
	return false
}

func extractAllStrataArgValues(args []string, flag string) []string {
	var out []string
	for i, item := range args {
		if item == flag && i+1 < len(args) {
			if v := strings.TrimSpace(args[i+1]); v != "" {
				out = append(out, v)
			}
		} else if after, ok := strings.CutPrefix(item, flag+"="); ok && strings.TrimSpace(after) != "" {
			out = append(out, strings.TrimSpace(after))
		}
	}
	return out
}

func extractPolystrataAssetRefs(args []string, rawMap map[string]any) []polystrataAssetRef {
	var refs []polystrataAssetRef
	addFlags := func(flags []string, shards, dir bool) {
		for _, fl := range flags {
			for _, v := range extractAllStrataArgValues(args, fl) {
				refs = append(refs, polystrataAssetRef{v, shards, dir})
			}
		}
	}
	addKeys := func(m map[string]any, keys []string, shards, dir bool) {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				refs = append(refs, polystrataAssetRef{strings.TrimSpace(v), shards, dir})
			}
		}
	}
	addFlags([]string{"--model", "--native", "--draft-model"}, true, false)
	addFlags([]string{"--ple-gguf", "--embd-gguf", "--mmproj"}, false, false)
	addFlags([]string{"--pack"}, false, true)
	for _, v := range extractAllStrataArgValues(args, "--mtp") {
		if _, err := strconv.Atoi(v); err != nil {
			refs = append(refs, polystrataAssetRef{raw: v, allowDir: true})
		}
	}
	addKeys(rawMap, []string{"gguf", "gguf_path", "model_path", "weights_path"}, true, false)
	addKeys(rawMap, []string{"model_dir", "pack_dir", "weights_dir"}, true, true)
	addKeys(rawMap, []string{"tokenizer", "tokenizer_path", "tokenizer_dir"}, false, true)
	if vision, ok := rawMap["vision"].(map[string]any); ok {
		addKeys(vision, []string{"mmproj"}, false, false)
	}
	return refs
}

func polystrataConfigBases(cwd, workDir, cfgDir, dataDir string) []string {
	var out []string
	if c := strings.TrimSpace(cwd); c != "" {
		if !filepath.IsAbs(c) {
			c = filepath.Join(cmp.Or(strings.TrimSpace(workDir), cfgDir), c)
		}
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			out = append(out, c)
		}
	}
	for _, d := range []string{workDir, cfgDir, dataDir} {
		if d = strings.TrimSpace(d); d != "" {
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				out = append(out, d)
			}
		}
	}
	return uniqueCleanPaths(out)
}

func expandPolystrataAssetDir(canonDir string) string {
	if strings.EqualFold(filepath.Base(canonDir), "rt") {
		if p := filepath.Dir(canonDir); strings.EqualFold(filepath.Base(p), "mtp") && !isSymlinkPath(p) &&
			(isRegularNonSymlink(filepath.Join(p, "mtp-manifest.json")) || isNonSymlinkDir(filepath.Join(p, "tensors"))) {
			return p
		}
	}
	return canonDir
}

func resolvePolystrataAssetRef(raw string, bases []string) (string, bool, bool) {
	ref := strings.TrimSpace(raw)
	if ref == "" || strings.ContainsRune(ref, 0) {
		return "", false, false
	}
	check := func(cand string) (string, bool, bool) {
		info, err := os.Lstat(cand)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return "", false, false
		}
		canon, err := canonical(cand)
		return canon, info.IsDir(), err == nil
	}
	if filepath.IsAbs(ref) {
		return check(ref)
	}
	for _, b := range bases {
		if canon, isDir, ok := check(filepath.Join(b, ref)); ok {
			return canon, isDir, true
		}
	}
	return "", false, false
}

func expandSplitGGUFShardsMode(canonPath string, strict bool) ([]assetFileSize, bool) {
	if prefix, _, tot, ext, ok := parseSplitGGUF(filepath.Base(canonPath)); ok {
		dir, shards := filepath.Dir(canonPath), make([]assetFileSize, 0, tot)
		for i := 1; i <= tot; i++ {
			sp := filepath.Join(dir, fmt.Sprintf("%s-%05d-of-%05d%s", prefix, i, tot, ext))
			info, err := os.Lstat(sp)
			if err != nil || !info.Mode().IsRegular() {
				if strict {
					return nil, false
				}
				continue
			}
			if cand := (assetFileSize{path: cleanOrCanonical(sp), size: info.Size()}); !slices.ContainsFunc(shards, func(existing assetFileSize) bool { return sameDirectoryEntry(existing.path, cand.path) }) {
				shards = append(shards, cand)
			}
		}
		return shards, true
	}
	if strict {
		if m := splitGGUFPattern.FindStringSubmatch(filepath.Base(canonPath)); m != nil {
			if tot, err := strconv.Atoi(m[3]); err == nil && tot > 256 {
				return nil, false
			}
		}
	}
	info, err := os.Lstat(canonPath)
	if strict {
		info, err = os.Stat(canonPath)
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	return []assetFileSize{{path: canonPath, size: info.Size()}}, true
}

func expandSplitGGUFShardsLenient(canonPath string) []assetFileSize {
	s, _ := expandSplitGGUFShardsMode(canonPath, false)
	return s
}

func collectNonSymlinkDirFiles(root string, maxDepth int) []assetFileSize {
	var files []assetFileSize
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink != 0 {
			if d != nil && d.Type()&os.ModeSymlink != 0 && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if rel, rerr := filepath.Rel(root, p); rerr == nil && d.IsDir() && rel != "." && strings.Count(rel, string(filepath.Separator))+1 > maxDepth {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				files = append(files, assetFileSize{path: cleanOrCanonical(p), size: info.Size()})
			}
		}
		return nil
	})
	return files
}

func resolveStrataConfigAssets(args []string, rawMap map[string]any, cfgDir string, bases []string, strict bool) ([]assetFileSize, []string, bool) {
	refs := extractPolystrataAssetRefs(args, rawMap)
	if len(refs) == 0 {
		if !isRegularNonSymlink(filepath.Join(cfgDir, "tokenizer_config.json")) && !isRegularNonSymlink(filepath.Join(cfgDir, "chat_template.jinja")) {
			return nil, nil, false
		}
		canonDir, err := canonical(cfgDir)
		if err != nil {
			return nil, nil, false
		}
		if !strict {
			return nil, []string{canonDir}, true
		}
		files := collectNonSymlinkDirFiles(canonDir, 6)
		sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
		return files, []string{canonDir}, true
	}
	fileSizes, dirSeen, resolvedDirs := map[string]int64{}, map[string]bool{}, []string{}
	for _, ref := range refs {
		canonPath, isDir, ok := resolvePolystrataAssetRef(ref.raw, bases)
		if !ok {
			if strict {
				return nil, nil, false
			}
			if ref.expandShards && splitGGUFPattern.MatchString(filepath.Base(ref.raw)) {
				cands := []string{filepath.Dir(ref.raw)}
				if !filepath.IsAbs(ref.raw) {
					cands = make([]string, len(bases))
					for i, b := range bases {
						cands[i] = filepath.Join(b, filepath.Dir(ref.raw))
					}
				}
				for _, d := range cands {
					if cd, ok := canonicalNonSymlinkDir(d); ok {
						for _, sh := range expandSplitGGUFShardsLenient(filepath.Join(cd, filepath.Base(ref.raw))) {
							fileSizes[sh.path] = sh.size
						}
					}
				}
			}
			continue
		}
		if isDir {
			if !ref.allowDir {
				if strict {
					return nil, nil, false
				}
				continue
			}
			if canonPath = expandPolystrataAssetDir(canonPath); !dirSeen[canonPath] {
				dirSeen[canonPath], resolvedDirs = true, append(resolvedDirs, canonPath)
				if strict {
					for _, f := range collectNonSymlinkDirFiles(canonPath, 6) {
						fileSizes[f.path] = f.size
					}
				}
			}
			continue
		}
		var rf []assetFileSize
		if ref.expandShards {
			rf, ok = expandSplitGGUFShardsMode(canonPath, strict)
		} else if fi, err := os.Stat(canonPath); err == nil && fi.Mode().IsRegular() && (strict || isRegularNonSymlink(canonPath)) {
			rf, ok = []assetFileSize{{path: canonPath, size: fi.Size()}}, true
		}
		if !ok && strict {
			return nil, nil, false
		}
		for _, f := range rf {
			fileSizes[f.path] = f.size
		}
	}
	outFiles := make([]assetFileSize, 0, len(fileSizes))
	for p, sz := range fileSizes {
		outFiles = append(outFiles, assetFileSize{path: p, size: sz})
	}
	sort.Slice(outFiles, func(i, j int) bool { return outFiles[i].path < outFiles[j].path })
	sort.Strings(resolvedDirs)
	return outFiles, resolvedDirs, len(outFiles) > 0 || len(resolvedDirs) > 0
}

func polystrataConfigSearchDirs(workingDir, dataDir string) []string {
	var dirs []string
	if workingDir != "" {
		dirs = append(dirs, workingDir, filepath.Join(workingDir, "install"))
		if td := filepath.Join(workingDir, "terminal"); isNonSymlinkDir(td) {
			dirs = append(dirs, td)
		}
	}
	if dataDir != "" {
		md := filepath.Join(dataDir, "models")
		dirs = append(dirs, dataDir, md)
		if subs, err := os.ReadDir(md); err == nil {
			for _, sub := range subs {
				if sub.Type()&os.ModeSymlink == 0 && sub.IsDir() {
					dirs = append(dirs, filepath.Join(md, sub.Name()))
				}
			}
		}
	}
	return dirs
}

func collectStrataConfigs(installPaths, extraDataDirs []string, allStrataFamilies bool) ([]strataConfigFile, []string, bool) {
	var cfgs []strataConfigFile
	var dataDirs, seen []string
	unreadable := false
	addDD := func(dd string) string {
		if c, ok := canonicalNonSymlinkDir(dd); ok {
			appendUniqueSamePath(&dataDirs, c)
			return c
		}
		return ""
	}
	scanDir := func(dir, fam, wd, dd string) {
		entries, _ := os.ReadDir(dir)
		for _, item := range entries {
			if item.IsDir() || !strings.HasPrefix(item.Name(), "strata-") || !strings.HasSuffix(item.Name(), ".json") {
				continue
			}
			full := filepath.Join(dir, item.Name())
			info, err := os.Lstat(full)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			resolved, rerr := canonical(full)
			if info.Size() > maxStrataConfigBytes || rerr != nil {
				unreadable = true
				continue
			}
			if containsSameDirEntry(seen, resolved) {
				continue
			}
			raw, err := os.ReadFile(full)
			var doc struct {
				Exe, Cwd, ModelName, DisplayName string
				Args                             []string `json:"args"`
				Context                          *int64   `json:"context"`
			}
			if err != nil || json.Unmarshal(raw, &doc) != nil {
				unreadable = true
				continue
			}
			var rawMap map[string]any
			_ = json.Unmarshal(raw, &rawMap)
			seen = append(seen, resolved)
			cfgs = append(cfgs, strataConfigFile{full, resolved, fam, wd, dd, doc.Exe, doc.Cwd, mapString(rawMap, "model_name"), mapString(rawMap, "display_name"), doc.Args, doc.Context, rawMap})
		}
	}
	for _, inst := range installPaths {
		decl, ok := readInstallationDecl(inst)
		if !ok || (allStrataFamilies && !inferyard.SupportsRuntimeConfig(decl.Family)) || (!allStrataFamilies && decl.Family != "polystrata") {
			continue
		}
		addDD(decl.DataDir)
		for _, dir := range polystrataConfigSearchDirs(decl.WorkingDirectory, decl.DataDir) {
			scanDir(dir, decl.Family, decl.WorkingDirectory, decl.DataDir)
		}
	}
	for _, dd := range extraDataDirs {
		if c := addDD(dd); c != "" {
			fam := inferStrataFamilyFromPath(c)
			for _, dir := range polystrataConfigSearchDirs("", c) {
				scanDir(dir, fam, "", c)
			}
		}
	}
	return cfgs, dataDirs, unreadable
}

func inferStrataFamilyFromPath(raw string) string {
	parts := strings.Split(strings.ToLower(filepath.ToSlash(strings.TrimSpace(raw))), "/")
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

func inferStrataPackFamily(declFamily, resolvedPath string, rawMap map[string]any) string {
	arch, modelName, exe, engine := mapString(rawMap, "arch"), mapString(rawMap, "model_name"), mapString(rawMap, "exe"), mapString(rawMap, "engine")
	if strings.TrimSpace(arch) == "qwen4exp_q4_lite" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(modelName)), "qwen4-35b-a3b-") || strings.HasPrefix(strings.TrimSpace(exe), "component:strata-q4-lite") {
		return inferyard.StrataFamily
	}
	exeStem := strings.ToLower(strings.TrimSuffix(filepath.Base(strings.TrimSpace(exe)), filepath.Ext(strings.TrimSpace(exe))))
	if strings.TrimSpace(engine) == "strata-poly" || exeStem == "strata-poly" || exeStem == "strata-glm" {
		return inferyard.PolystrataFamily
	}
	for _, cand := range []string{strings.TrimSpace(exe), strings.TrimSpace(mapString(rawMap, "cwd")), resolvedPath} {
		if fam := inferStrataFamilyFromPath(cand); fam != "" {
			return fam
		}
	}
	if inferyard.SupportsRuntimeConfig(declFamily) {
		return declFamily
	}
	return ""
}

func estimatePolystrataResidentBytes(args, bases []string, assetFiles []assetFileSize, totalSize int64) int64 {
	if len(assetFiles) == 0 || totalSize <= 0 {
		return 0
	}
	pleFiles := map[string]bool{}
	var packDirs, mtpDirs []string
	for _, spec := range []struct {
		flag    string
		wantDir bool
		skipInt bool
		onMatch func(string)
	}{
		{"--ple-gguf", false, false, func(cp string) { pleFiles[cp] = true }},
		{"--pack", true, false, func(cp string) { packDirs = append(packDirs, cp) }},
		{"--mtp", true, true, func(cp string) { mtpDirs = append(mtpDirs, expandPolystrataAssetDir(cp)) }},
	} {
		for _, r := range extractAllStrataArgValues(args, spec.flag) {
			if spec.skipInt {
				if _, err := strconv.Atoi(r); err == nil {
					continue
				}
			}
			if cp, isDir, ok := resolvePolystrataAssetRef(r, bases); ok && isDir == spec.wantDir {
				spec.onMatch(cp)
			}
		}
	}
	mmap, resident := slices.Contains(args, "--mmap-experts"), int64(0)
	for _, f := range assetFiles {
		if f.size <= 0 || pleFiles[f.path] {
			continue
		}
		lower := strings.ToLower(filepath.Base(f.path))
		inDir := func(dirs []string) bool {
			return slices.ContainsFunc(dirs, func(d string) bool { return pathWithinDirSameFS(d, f.path) })
		}
		switch {
		case inDir(mtpDirs):
			if !strings.HasSuffix(lower, ".gguf") {
				resident += pick(mmap && strings.Contains(lower, ".experts."), (f.size+4)/5, f.size)
			}
		case inDir(packDirs):
			resident += f.size
		case mmap && strings.HasSuffix(lower, ".gguf"):
			resident += (f.size + 4) / 5
		default:
			resident += f.size
		}
	}
	return resident
}

func scanPolystrataModelConfigs(installPaths, extraDataDirs []string) ([]registryEntry, polystrataDedupeScope) {
	cfgs, dataDirs, _ := collectStrataConfigs(installPaths, extraDataDirs, true)
	entries, scope := []registryEntry{}, polystrataDedupeScope{dataDirs: dataDirs, coveredFiles: map[string]bool{}}
	for _, cfg := range cfgs {
		if strings.TrimSpace(cfg.exe) == "" || cfg.args == nil {
			continue
		}
		bases := polystrataConfigBases(cfg.cwd, cfg.workDir, filepath.Dir(cfg.full), cfg.dataDir)
		assetFiles, resolvedDirs, assetOK := resolveStrataConfigAssets(cfg.args, cfg.rawMap, filepath.Dir(cfg.full), bases, true)
		available, reason := false, "polystrata_config_model_missing"
		var sizeBytes, residentBytes *int64
		var coveredPaths []string
		if assetOK {
			available, reason = true, ""
			var total int64
			for _, f := range assetFiles {
				total += f.size
				scope.coveredFiles[f.path] = true
				coveredPaths = append(coveredPaths, f.path)
			}
			scope.coveredDirs = append(scope.coveredDirs, resolvedDirs...)
			if total > 0 {
				sizeBytes = ptr(total)
				if res := estimatePolystrataResidentBytes(cfg.args, bases, assetFiles, total); res > 0 && res < total {
					residentBytes = ptr(res)
				}
			}
		} else {
			assetFiles = nil
		}
		var ctxLen *int64
		for _, fl := range []string{"--max-context", "--max-ctx"} {
			if vals := extractAllStrataArgValues(cfg.args, fl); len(vals) > 0 {
				if parsed, err := strconv.ParseInt(vals[0], 10, 64); err == nil && parsed > 0 {
					ctxLen = ptr(parsed)
					break
				}
			}
		}
		if ctxLen == nil && cfg.context != nil && *cfg.context > 0 {
			ctxLen = ptr(*cfg.context)
		}
		base := filepath.Base(cfg.resolved)
		disp := cmp.Or(strings.Join(strings.Fields(cfg.displayName), " "), strings.Join(strings.Fields(cfg.modelName), " "), strings.TrimSuffix(base, filepath.Ext(base)), base)
		entries = append(entries, registryEntry{
			path: cfg.resolved, rawPath: cfg.full, source: l10n.TR("core.registry.source.polystrata_config"), displayName: disp, assetFiles: assetFiles,
			model: ModelAsset{
				Name: disp, Format: "strata_pack", PackFamily: inferStrataPackFamily(cfg.declFamily, cfg.resolved, cfg.rawMap),
				SizeBytes: sizeBytes, ResidentBytes: residentBytes, ContextLength: ctxLen, Available: available, Reason: reason, CoveredPaths: coveredPaths,
			},
		})
	}
	return entries, scope
}

// --- PolyStrata Safety, Dependency Checks & Managed Deletion ---

func defaultManagedPolystrataDataDirs(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	var out []string
	resultsRoot := derivedResultsRoot(u, paths)
	tryAdd := func(parent, name string) {
		if cParent, err := canonical(strings.TrimSpace(parent)); strings.TrimSpace(parent) != "" && err == nil && filepath.IsAbs(cParent) {
			if cCand, ok := canonicalNonSymlinkDir(filepath.Join(cParent, name)); ok && pathStrictlyInsideDirSameFS(cCand, cParent) && !overlapsResultsRoot(cCand, resultsRoot) {
				appendUniqueSamePath(&out, cCand)
			}
		}
	}
	if models := derivedModelsRoot(u, paths); models != nil {
		tryAdd(*models, "polystrata-data")
	}
	tryAdd(wsEnginesRoot, "PolyStrata-data")
	tryAdd(wsEnginesRoot, "polystrata-data")
	return out
}

func polystrataManagedScopeFor(u UserSettings, paths *BoundPaths, wsEnginesRoot string) polystrataManagedScope {
	resultsRoot := derivedResultsRoot(u, paths)
	scope := polystrataManagedScope{dataDirs: defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot)}
	for _, rawInst := range u.EngineInstallations {
		if decl, ok := readInstallationDecl(rawInst); filepath.IsAbs(rawInst) && !strings.ContainsRune(rawInst, 0) && ok && decl.Family == "polystrata" {
			if canonInst, err := canonical(rawInst); err == nil {
				if installDir, ok := managedPolystrataInstallDir(rawInst, canonInst, wsEnginesRoot, resultsRoot); ok {
					appendUniqueSamePath(&scope.installDirs, installDir)
					if canonDD, ok := canonicalNonSymlinkDir(decl.DataDir); ok && !overlapsResultsRoot(canonDD, resultsRoot) && pathStrictlyInsideDirSameFS(canonDD, installDir) {
						appendUniqueSamePath(&scope.dataDirs, canonDD)
					}
				}
			}
		}
	}
	return scope
}

func isManagedPolystrataModelDeletable(rawPath, canonPath string, scope polystrataManagedScope, resultsRoot *string) bool {
	return !isSymlinkPath(rawPath) && !isSymlinkPath(canonPath) && !overlapsResultsRoot(canonPath, resultsRoot) &&
		(pathStrictlyInsideAnySameFS(canonPath, scope.installDirs) || pathStrictlyInsideAnySameFS(canonPath, scope.dataDirs))
}

type protectedPolystrataRefs struct {
	fileInfos         []os.FileInfo
	files, dirs, cfgs []string
	unreadable        bool
}

func (p protectedPolystrataRefs) touchesFile(path string) bool {
	if p.unreadable || slices.ContainsFunc(p.files, func(pf string) bool { return sameFileOrPath(pf, path) }) || slices.ContainsFunc(p.dirs, func(pd string) bool { return pathWithinDirSameFS(pd, path) }) {
		return true
	}
	if info, err := os.Lstat(path); err == nil {
		return slices.ContainsFunc(p.fileInfos, func(pf os.FileInfo) bool { return os.SameFile(info, pf) })
	}
	return false
}

func (p protectedPolystrataRefs) touchesDir(dir string) bool {
	return p.unreadable ||
		slices.ContainsFunc(p.cfgs, func(c string) bool { return pathWithinDirSameFS(dir, c) }) ||
		slices.ContainsFunc(p.dirs, func(pd string) bool { return touchesSameOrWithin(dir, pd) || pathWithinDirSameFS(pd, dir) }) ||
		slices.ContainsFunc(p.files, func(pf string) bool { return pathWithinDirSameFS(dir, pf) })
}

func collectOtherPolystrataProtectedRefs(u UserSettings, paths *BoundPaths, wsEnginesRoot, targetCanonCfg string) protectedPolystrataRefs {
	cfgs, _, unreadable := collectStrataConfigs(allKnownEngineInstallations(u, wsEnginesRoot), defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot), false)
	prot := protectedPolystrataRefs{unreadable: unreadable}
	seenFiles, seenDirs := map[string]bool{}, map[string]bool{}
	recFile := func(p string) {
		if !seenFiles[p] {
			seenFiles[p] = true
			prot.files = append(prot.files, p)
			if info, err := os.Lstat(p); err == nil {
				prot.fileInfos = append(prot.fileInfos, info)
			}
		}
	}
	for _, cfg := range cfgs {
		if targetCanonCfg != "" && sameDirectoryEntry(cfg.resolved, targetCanonCfg) {
			continue
		}
		for _, c := range []string{cfg.resolved, filepath.Clean(cfg.full)} {
			if !containsSameDirEntry(prot.cfgs, c) {
				prot.cfgs = append(prot.cfgs, c)
			}
			recFile(c)
		}
		files, dirs, _ := resolveStrataConfigAssets(cfg.args, cfg.rawMap, filepath.Dir(cfg.resolved), polystrataConfigBases(cfg.cwd, cfg.workDir, filepath.Dir(cfg.resolved), cfg.dataDir), false)
		for _, f := range files {
			recFile(f.path)
		}
		for _, d := range dirs {
			if !seenDirs[d] {
				seenDirs[d] = true
				prot.dirs = append(prot.dirs, d)
			}
			for _, f := range collectNonSymlinkDirFiles(d, 6) {
				recFile(f.path)
			}
		}
	}
	return prot
}

func allKnownEngineInstallations(u UserSettings, wsEnginesRoot string, extraEngineRoots ...string) []string {
	out, seenExec := make([]string, 0, len(u.EngineInstallations)+4), map[string]bool{}
	execKey := func(instPath string) string {
		decl, ok := readInstallationDecl(instPath)
		if !ok || strings.TrimSpace(decl.Family) == "" || strings.TrimSpace(decl.Executable) == "" {
			return ""
		}
		fam, exe := strings.ToLower(strings.TrimSpace(decl.Family)), strings.TrimSpace(decl.Executable)
		if !filepath.IsAbs(exe) {
			exe = filepath.Join(filepath.Dir(instPath), exe)
		}
		if fam == "vllm" || fam == "mlx-lm" || fam == "omlx" {
			if base := strings.ToLower(filepath.Base(filepath.Dir(exe))); base == "bin" || base == "scripts" {
				return fam + "|" + cleanOrCanonical(filepath.Dir(filepath.Dir(exe)))
			}
		}
		return fam + "|" + cleanOrCanonical(exe)
	}
	add := func(raw string, dedupe bool) {
		if t := strings.TrimSpace(raw); t != "" && !containsSameDirEntry(out, t) {
			ek := execKey(t)
			if !dedupe || ek == "" || !seenExec[ek] {
				out = append(out, t)
				if ek != "" {
					seenExec[ek] = true
				}
			}
		}
	}
	for _, r := range u.EngineInstallations {
		add(r, false)
	}
	for _, root := range append([]string{wsEnginesRoot}, extraEngineRoots...) {
		for _, r := range discoverManagedEngineInstallations(root) {
			add(r, true)
		}
	}
	return out
}

func registeredInstallationProtectedPaths(u UserSettings, paths *BoundPaths, wsEnginesRoot string) []string {
	out := protectedPolystrataDataDirs(u, paths, wsEnginesRoot)
	add := func(raw string) {
		if t := strings.TrimSpace(raw); t != "" && !strings.ContainsRune(t, 0) {
			if r := cleanOrCanonical(t); !containsSameDirEntry(out, r) {
				out = append(out, r)
			}
		}
	}
	for _, rawInst := range u.EngineInstallations {
		add(rawInst)
		if decl, ok := readInstallationDecl(rawInst); ok {
			for _, p := range decl.referencedPaths() {
				add(p)
			}
		}
	}
	return out
}

func otherEngineSharesInstallDir(installDir, selfCanonPath string, engines []registryEntry) bool {
	return slices.ContainsFunc(engines, func(o registryEntry) bool {
		if o.path == "" || sameDirectoryEntry(o.path, selfCanonPath) {
			return false
		}
		c, err := canonical(o.path)
		return err == nil && pathWithinDirSameFS(installDir, c)
	})
}

func polystrataInstallHasExternalDependents(u UserSettings, paths *BoundPaths, wsEnginesRoot, canonInstPath, installDir string, engines []registryEntry) bool {
	if otherEngineSharesInstallDir(installDir, canonInstPath, engines) {
		return true
	}
	knownInstalls := allKnownEngineInstallations(u, wsEnginesRoot)
	for _, rawInst := range knownInstalls {
		canonOther, err := canonical(rawInst)
		if err != nil || sameDirectoryEntry(canonOther, canonInstPath) {
			continue
		}
		if pathWithinDirSameFS(installDir, canonOther) {
			return true
		}
		if decl, ok := readInstallationDecl(canonOther); ok && slices.ContainsFunc(decl.referencedPaths(), func(ref string) bool {
			r := cleanOrCanonical(ref)
			return r != "" && pathWithinDirSameFS(installDir, r)
		}) {
			return true
		}
	}
	cfgs, _, unreadable := collectStrataConfigs(knownInstalls, defaultManagedPolystrataDataDirs(u, paths, wsEnginesRoot), false)
	if unreadable {
		return true
	}
	for _, cfg := range cfgs {
		if pathWithinDirSameFS(installDir, cfg.resolved) {
			continue
		}
		files, dirs, _ := resolveStrataConfigAssets(cfg.args, cfg.rawMap, filepath.Dir(cfg.resolved), polystrataConfigBases(cfg.cwd, cfg.workDir, filepath.Dir(cfg.resolved), cfg.dataDir), false)
		if slices.ContainsFunc(files, func(f assetFileSize) bool { return pathWithinDirSameFS(installDir, f.path) }) ||
			slices.ContainsFunc(dirs, func(d string) bool { return touchesSameOrWithin(installDir, d) }) {
			return true
		}
	}
	return false
}

func (s *Service) verifyPolystrataEngineDeleteTarget(u UserSettings, paths *BoundPaths, rawPath, engPath string) (string, *ApiError) {
	wsEngines, resultsRoot := workspaceEnginesRoot(u, paths), derivedResultsRoot(u, paths)
	installDir, ok := managedPolystrataInstallDir(rawPath, engPath, wsEngines, resultsRoot)
	_, archiveSHA, _ := readPolystrataRuntimeReceipt(installDir)
	if !ok || polystrataInstallHasExternalDependents(u, paths, wsEngines, engPath, installDir, s.registry().engines) ||
		verifyAssetTreeSafeOpts(installDir, true, resultsRoot, true, archiveSHA != "") != nil {
		return "", errAssetNotDeletable()
	}
	return installDir, nil
}

func (s *Service) deleteManagedPolystrataInstall(name, engPath, rawFallback, expectedTarget, expectedFP string, replaced *replacedEngineTarget) (bool, *ApiError) {
	stagedDir, installDir, stageErr := func() (string, string, *ApiError) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		u, paths, done, busyErr := s.beginAssetDelete(s.replacedEngineBusyFn(replaced))
		if busyErr != nil {
			return "", "", busyErr
		}
		defer done()
		rawPath := ""
		for _, r := range u.EngineInstallations {
			if c, err := canonical(r); err == nil && sameDirectoryEntry(c, engPath) {
				rawPath = r
				break
			}
		}
		if rawPath = cmp.Or(rawPath, rawFallback, s.findAssetRawPath("engine", name, engPath)); rawPath == "" {
			return "", "", Err("not_found")
		}
		installDir, verifyErr := s.verifyPolystrataEngineDeleteTarget(u, paths, rawPath, engPath)
		if verifyErr != nil {
			return "", "", verifyErr
		}
		if expectedTarget != "" {
			fp, _ := polystrataEngineDeleteSummary(installDir, engPath)
			if !sameFileOrPath(installDir, expectedTarget) || (expectedFP != "" && fp != expectedFP) {
				return "", "", deleteTargetChangedError()
			}
		}
		removeRaw := collectInstallationsWithinDir(u.EngineInstallations, installDir)
		for _, r := range u.EngineInstallations {
			if sameDirectoryEntry(r, rawPath) || sameDirectoryEntry(r, engPath) {
				removeRaw[r] = true
			}
		}
		staged, err := s.stageUninstallManagedDirLocked(u, installDir, removeRaw)
		return staged, installDir, err
	}()
	if stageErr != nil {
		return false, stageErr
	}
	return s.finishUninstallManagedDir(stagedDir, installDir, engPath, true)
}

type polystrataModelDeletePlan struct {
	configPath                         string
	dataDirs, protectedPaths           []string
	files, dirs                        []string
	reclaimableBytes                   int64
	preservedShared, preservedExternal bool
}
type polystrataModelDeleteInput struct {
	rawCfgPath, canonCfgPath string
	models                   []ModelAsset
}

func isProtectedPolystrataContainer(canonDir string, managedDataDirs []string) bool {
	return slices.ContainsFunc(managedDataDirs, func(dd string) bool {
		return sameFileOrPath(canonDir, dd) || sameFileOrPath(canonDir, filepath.Join(dd, "models")) || sameFileOrPath(canonDir, filepath.Join(dd, "packs"))
	})
}

func planPolystrataModelDelete(u UserSettings, paths *BoundPaths, wsEnginesRoot string, input polystrataModelDeleteInput) (polystrataModelDeletePlan, *ApiError) {
	resultsRoot, scope := derivedResultsRoot(u, paths), polystrataManagedScopeFor(u, paths, wsEnginesRoot)
	if !isManagedPolystrataModelDeletable(input.rawCfgPath, input.canonCfgPath, scope, resultsRoot) {
		return polystrataModelDeletePlan{}, errAssetNotDeletable()
	}
	if cfgInfo, err := os.Lstat(input.canonCfgPath); err != nil {
		if os.IsNotExist(err) {
			return polystrataModelDeletePlan{}, Err("not_found")
		}
		return polystrataModelDeletePlan{}, errAssetNotDeletable()
	} else if !cfgInfo.Mode().IsRegular() || isSealedEvidenceMarker(filepath.Base(input.canonCfgPath)) {
		return polystrataModelDeletePlan{}, errAssetNotDeletable()
	}
	cfgDir := filepath.Dir(input.canonCfgPath)
	var workDir, dataDir string
	for _, r := range allKnownEngineInstallations(u, wsEnginesRoot) {
		if decl, ok := readInstallationDecl(r); ok && decl.Family == "polystrata" {
			for _, dir := range polystrataConfigSearchDirs(decl.WorkingDirectory, decl.DataDir) {
				if cd, err := canonical(dir); err == nil && sameFileOrPath(cd, cfgDir) {
					workDir, dataDir = decl.WorkingDirectory, decl.DataDir
					break
				}
			}
		}
	}
	var targetFiles []assetFileSize
	var targetDirs []string
	if raw, err := os.ReadFile(input.canonCfgPath); err == nil {
		var doc struct {
			Args []string `json:"args"`
			Cwd  string   `json:"cwd"`
		}
		var rawMap map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			_ = json.Unmarshal(raw, &rawMap)
			targetFiles, targetDirs, _ = resolveStrataConfigAssets(doc.Args, rawMap, cfgDir, polystrataConfigBases(doc.Cwd, workDir, cfgDir, dataDir), false)
		}
	}
	modelRoots := activeModelRoots(u, paths)
	prot := collectOtherPolystrataProtectedRefs(u, paths, wsEnginesRoot, input.canonCfgPath)
	addNonStrataProtectedRefs(&prot, input.models, modelRoots, scope.dataDirs)
	protectedPaths := registeredInstallationProtectedPaths(u, paths, wsEnginesRoot)
	symlinkRefs := collectModelSymlinkRefs(uniqueCleanPaths(append(slices.Clone(modelRoots), scope.dataDirs...)))
	inManagedInstall := pathStrictlyInsideAnySameFS(input.canonCfgPath, scope.installDirs)

	plan := polystrataModelDeletePlan{configPath: input.canonCfgPath, dataDirs: scope.dataDirs, protectedPaths: append(slices.Clone(protectedPaths), prot.dirs...)}
	for _, d := range targetDirs {
		if slices.ContainsFunc(plan.dirs, func(prev string) bool { return pathWithinDirSameFS(prev, d) }) || isProtectedPolystrataContainer(d, scope.dataDirs) {
			continue
		}
		if !pathStrictlyInsideAnySameFS(d, scope.dataDirs) {
			if !(len(targetFiles) == 0 && len(targetDirs) == 1 && sameFileOrPath(d, cfgDir) && inManagedInstall) {
				plan.preservedExternal = true
			}
			continue
		}
		if prot.touchesDir(d) || slices.ContainsFunc(protectedPaths, func(p string) bool { return touchesSameOrWithin(d, p) }) || isTargetReferencedByOtherModelSymlink(d, d, true, symlinkRefs) {
			plan.preservedShared = true
			continue
		}
		if isSymlinkPath(d) || overlapsResultsRoot(d, resultsRoot) || verifyAssetTreeSafe(d, true) != nil {
			return polystrataModelDeletePlan{}, errAssetNotDeletable()
		}
		plan.dirs = append(plan.dirs, d)
	}
	for _, f := range targetFiles {
		if slices.ContainsFunc(plan.dirs, func(d string) bool { return pathWithinDirSameFS(d, f.path) }) {
			continue
		}
		if !pathStrictlyInsideAnySameFS(f.path, scope.dataDirs) {
			plan.preservedExternal = true
			continue
		}
		if prot.touchesFile(f.path) || slices.ContainsFunc(protectedPaths, func(p string) bool { return sameFileOrPath(f.path, p) }) || isTargetReferencedByOtherModelSymlink(f.path, f.path, false, symlinkRefs) {
			plan.preservedShared = true
			continue
		}
		if isSymlinkPath(f.path) || overlapsResultsRoot(f.path, resultsRoot) || isSealedEvidenceMarker(filepath.Base(f.path)) {
			return polystrataModelDeletePlan{}, errAssetNotDeletable()
		}
		plan.files = append(plan.files, f.path)
		if dm := f.path + ".done"; isRegularNonSymlink(dm) && !prot.touchesFile(dm) && !overlapsResultsRoot(dm, resultsRoot) {
			plan.files = append(plan.files, dm)
		}
	}
	reclaimFiles := slices.Clone(plan.files)
	if !slices.ContainsFunc(plan.dirs, func(d string) bool { return pathWithinDirSameFS(d, input.canonCfgPath) }) {
		reclaimFiles = append(reclaimFiles, plan.configPath)
	}
	plan.reclaimableBytes = reclaimableDiskBytes(plan.dirs, reclaimFiles)
	return plan, nil
}

func (s *Service) runDeleteManagedPolystrataModel(input polystrataModelDeleteInput, expectedTarget, expectedFP string) (bool, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u, paths, done, busyErr := s.beginAssetDelete(nil)
	if busyErr != nil {
		return false, busyErr
	}
	defer done()
	plan, err := planPolystrataModelDelete(u, paths, workspaceEnginesRoot(u, paths), input)
	if err != nil {
		return false, err
	}
	if expectedTarget != "" && (!sameFileOrPath(plan.configPath, expectedTarget) || (expectedFP != "" && polystrataModelDeleteFingerprint(plan) != expectedFP)) {
		return false, deleteTargetChangedError()
	}
	type stagedEntry struct {
		orig, staged string
		isDir        bool
	}
	var targets []stagedEntry
	if !slices.ContainsFunc(plan.dirs, func(d string) bool { return pathWithinDirSameFS(d, plan.configPath) }) {
		targets = append(targets, stagedEntry{orig: plan.configPath})
	}
	for _, d := range plan.dirs {
		targets = append(targets, stagedEntry{orig: d, isDir: true})
	}
	for _, f := range plan.files {
		targets = append(targets, stagedEntry{orig: f})
	}
	staged := make([]stagedEntry, 0, len(targets))
	for _, t := range targets {
		sp := filepath.Join(filepath.Dir(t.orig), ".inferyard-del-"+uuid()+"-"+filepath.Base(t.orig))
		if rerr := os.Rename(t.orig, sp); rerr != nil {
			for i := len(staged) - 1; i >= 0; i-- {
				_ = os.Rename(staged[i].staged, staged[i].orig)
			}
			return false, Err(pickStr(os.IsNotExist(rerr), "not_found", "internal_error"))
		}
		staged = append(staged, stagedEntry{t.orig, sp, t.isDir})
	}
	var removeErr error
	var pruneDirs, removedOrigs []string
	for _, e := range staged {
		rmErr := os.Remove(e.staged)
		if e.isDir {
			rmErr = os.RemoveAll(e.staged)
		}
		if rmErr != nil && !os.IsNotExist(rmErr) {
			removeErr = cmp.Or(removeErr, rmErr)
			continue
		}
		removedOrigs = append(removedOrigs, e.orig)
		if e.isDir || !sameFileOrPath(e.orig, plan.configPath) || pathStrictlyInsideAnySameFS(plan.configPath, plan.dataDirs) {
			pruneDirs = append(pruneDirs, filepath.Dir(e.orig))
		}
	}
	resultsRoot := derivedResultsRoot(u, paths)
	for _, start := range pruneDirs {
		for cur := filepath.Clean(start); pathStrictlyInsideAnySameFS(cur, plan.dataDirs) && !isProtectedPolystrataContainer(cur, plan.dataDirs); cur = filepath.Dir(cur) {
			if isSymlinkPath(cur) || overlapsResultsRoot(cur, resultsRoot) || slices.ContainsFunc(plan.protectedPaths, func(p string) bool { return touchesSameOrWithin(cur, p) }) {
				break
			}
			if entries, rerr := os.ReadDir(cur); rerr != nil || len(entries) != 0 || os.Remove(cur) != nil {
				break
			}
		}
	}
	s.mu.Lock()
	for _, orig := range append(removedOrigs, plan.configPath) {
		s.pruneAssetSnapshotLocked("model", orig)
	}
	s.mu.Unlock()
	if removeErr != nil {
		return true, Err("internal_error")
	}
	return true, nil
}
