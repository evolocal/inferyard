package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/provisioning"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	strataRuntimeReceiptDefinition = "strata-runtime.v1"
	strataRuntimeFeedURL           = strataCatalogDownload
	ManagedStrataInstallMode       = "strata"
)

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

func strataFeedURL(terminalURL string) string {
	trimmed := strings.TrimSuffix(strings.TrimSpace(terminalURL), "/")
	if idx := strings.Index(trimmed, "/releases/download/"); idx > 0 {
		prefix := idx + len("/releases/download/")
		return trimmed[:prefix] + strings.SplitN(trimmed[prefix:], "/", 2)[0]
	}
	return ""
}

func validateStrataSetupRequest(req StrataSetupRequest) *ApiError {
	if (req.OutName != "" && !ValidDownloadName(req.OutName)) ||
		strings.ContainsAny(req.DisplayVersion+req.FeedURL, "\x00\r\n") ||
		(req.TerminalURL != "" && !validEngineSource(req.TerminalURL)) ||
		(req.FeedURL != "" && !validEngineSource(req.FeedURL)) ||
		(req.TerminalSHA256 != "" && !isHex64(req.TerminalSHA256)) ||
		(req.DataDir != "" && (!filepath.IsAbs(req.DataDir) || strings.ContainsAny(req.DataDir, "\x00\r\n"))) {
		return Err("invalid_request")
	}
	return nil
}

func sameStrataRequest(a, b *StrataSetupRequest) bool {
	if a == nil || b == nil {
		return a == b
	}
	return strings.TrimSpace(a.TerminalURL) == strings.TrimSpace(b.TerminalURL) &&
		strings.TrimSpace(a.TerminalSHA256) == strings.TrimSpace(b.TerminalSHA256) &&
		strings.TrimSpace(a.FeedURL) == strings.TrimSpace(b.FeedURL) &&
		strings.TrimSpace(a.OutName) == strings.TrimSpace(b.OutName) &&
		strings.TrimSpace(a.DataDir) == strings.TrimSpace(b.DataDir)
}

func strataSetupDisplayName(req StrataSetupRequest) string {
	if v := strings.TrimSpace(req.DisplayVersion); v != "" {
		return "Strata · " + v
	}
	return "Strata"
}

func (s *Service) activeStrataSetupLocked() (*downloadEntry, bool) {
	for _, d := range s.downloads {
		if d.Task.Kind == ManagedStrataInstallMode && d.Task.State == "downloading" {
			return d, true
		}
	}
	return nil, false
}

func (s *Service) CreateStrataSetup(req StrataSetupRequest, replaced *replacedEngineTarget) (DownloadTask, *ApiError) {
	return s.createStrataSetup(req, replaced, nil)
}

func normalizeStrataSetupRequest(req StrataSetupRequest) (StrataSetupRequest, *ApiError) {
	if strings.TrimSpace(req.TerminalURL) == "" {
		if artifact, ok := strataTerminalArtifact(CurrentPlatform()); ok {
			req.TerminalURL, req.TerminalSHA256 = artifact.URL, artifact.SHA256
			req.DisplayVersion = cmp.Or(req.DisplayVersion, StrataCatalogVersion)
		}
	}
	req.FeedURL = cmp.Or(strings.TrimSpace(req.FeedURL), strataRuntimeFeedURL)
	if req.TerminalURL == "" || !isHex64(req.TerminalSHA256) {
		return req, engineUpdateManualRequiredErr()
	}
	if failure := validateStrataSetupRequest(req); failure != nil {
		return req, failure
	}
	return req, nil
}

func (s *Service) resolveStrataOutputLocked(root string, req StrataSetupRequest, retry *downloadRetrySpec) (string, string, bool, *ApiError) {
	if retry != nil && strings.TrimSpace(retry.prevOutDir) != "" {
		if resolvedPrev, err := Resolve(root, retry.prevOutDir); err == nil {
			activeWriter, hasDone := false, false
			for _, other := range s.downloads {
				if !sameFileOrPath(other.Task.OutDir, resolvedPrev) {
					continue
				}
				if other.Task.State == "downloading" {
					activeWriter = true
					break
				}
				if other.Task.State == "done" {
					hasDone = true
				}
			}
			if !activeWriter && !hasDone && !s.isEngineDirInUseLocked(resolvedPrev) {
				if canReuse, _ := inspectResumeDirectory(resolvedPrev); canReuse &&
					ValidDownloadName(retry.prevOutName) && retry.prevOutName == filepath.Base(resolvedPrev) {
					return retry.prevOutName, resolvedPrev, true, nil
				}
			}
		}
	}
	preferredBase := "strata"
	if v := strings.TrimSpace(req.DisplayVersion); v != "" {
		preferredBase = sanitizeEngineUpdateOutName("strata", v)
	}
	outName, outDir, failure := s.downloadOutputLocked(root, req.OutName, preferredBase)
	if failure != nil {
		return "", "", false, failure
	}
	return outName, outDir, false, nil
}

func (s *Service) createStrataSetup(req StrataSetupRequest, replaced *replacedEngineTarget, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	req, failure := normalizeStrataSetupRequest(req)
	if failure != nil {
		return DownloadTask{}, failure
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
	if _, found := s.activePolystrataSetupLocked(); found {
		return DownloadTask{}, Conflict("polystrata_setup_active")
	}
	if active, found := s.activeStrataSetupLocked(); found {
		if sameStrataRequest(active.strata, &req) && filepath.IsAbs(active.Task.OutDir) {
			if _, err := Resolve(root, active.Task.OutDir); err == nil {
				return clone(active.Task), nil
			}
		}
		return DownloadTask{}, Conflict("polystrata_setup_active")
	}
	outName, outDir, resume, outErr := s.resolveStrataOutputLocked(root, req, retry)
	if outErr != nil {
		return DownloadTask{}, outErr
	}
	dataDir := s.resolveManagedDataDir(u, req.DataDir, outDir, "Strata-data", "Strata-data")
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{
		Task: DownloadTask{
			Kind: ManagedStrataInstallMode, DisplayName: strataSetupDisplayName(req), TaskId: uuid(),
			State: "downloading", Stage: "preflight", SourceUrl: req.TerminalURL, OutName: outName, OutDir: outDir, StartedAt: now(),
		},
		cancel: cancel, resume: resume, retryOf: retryTaskID(retry), strata: &req, dataDir: dataDir, replacedEngine: replaced,
	}
	snap := s.registerDownloadLocked(d)
	go s.runStrataSetup(ctx, d)
	return snap, nil
}

func strataPrepareOptions(outDir, dataDir string, req *StrataSetupRequest, resume bool, proxy string, emitter *provisioning.ProgressEmitter) provisioning.StrataPrepareOptions {
	opts := provisioning.StrataPrepareOptions{
		OutDir:      outDir,
		DataDir:     dataDir,
		Resume:      resume,
		ProxyOrigin: proxy,
		Emitter:     emitter,
	}
	if req != nil {
		opts.TerminalSource = strings.TrimSpace(req.TerminalURL)
		opts.ExpectedSHA256 = strings.TrimSpace(req.TerminalSHA256)
		opts.FeedURL = strings.TrimSpace(req.FeedURL)
		opts.ReleaseVersion = strings.TrimSpace(req.DisplayVersion)
	}
	return opts
}

func (s *Service) runStrataSetup(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	emitter := provisioning.NewProgressEmitter(nil, s.newTransferProgressCallback(d, nil))
	opts := strataPrepareOptions(d.Task.OutDir, d.dataDir, d.strata, d.resume, s.downloadProxy(), emitter)
	details, prepErr := s.runProvisioning(ctx, func(callCtx context.Context) (map[string]any, error) {
		return prepareStrata(callCtx, opts)
	})
	if prepErr == nil {
		if instPath := strings.TrimSpace(mapString(details, "installation_path")); instPath != "" {
			s.finishInstalledEngineSetup(ctx, d, installedEngineArtifacts{instPath: instPath}, nil, func(asyncCtx context.Context, registeredPath string, _ *PolystrataModelRequest) {
				if asyncCtx.Err() != nil {
					return
				}
				s.cleanupReplacedManagedStrataEngine(d.replacedEngine, registeredPath)
				s.VerifyEngines()
				_ = s.RefreshAssets()
				s.publishEngineUpdatesEvent(false)
			})
			return
		}
	}
	s.finishProvisioningSetupFailure(ctx, d, prepErr, "")
}

func readStrataRuntimeReceipt(dir string) (strataRuntimeReceipt, bool) {
	receiptPath := filepath.Join(dir, ".inferyard-runtime.json")
	if !isRegularNonSymlink(receiptPath) {
		return strataRuntimeReceipt{}, false
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		return strataRuntimeReceipt{}, false
	}
	var receipt strataRuntimeReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.Definition != strataRuntimeReceiptDefinition ||
		!isHex64(receipt.ArchiveSHA256) || strings.TrimSpace(receipt.TerminalVersion) == "" {
		return strataRuntimeReceipt{}, false
	}
	return receipt, true
}

var strataReleaseDir = regexp.MustCompile(`^strata-v(\d+(?:\.\d+)+)$`)

func strataInstalledVersion(roots []string) string {
	for _, root := range roots {
		if receipt, ok := readStrataRuntimeReceipt(root); ok {
			if v := strings.TrimSpace(receipt.ReleaseVersion); v != "" {
				return v
			}
		}
	}
	for _, root := range roots {
		if m := strataReleaseDir.FindStringSubmatch(filepath.Base(strings.TrimSpace(root))); m != nil {
			return "v" + m[1]
		}
	}
	return ""
}

func hasStrataRuntimeReceipt(dir string) bool { _, ok := readStrataRuntimeReceipt(dir); return ok }

func managedStrataInstallDir(rawInstPath, canonInstPath, wsEnginesRoot string, resultsRoot *string) (string, bool) {
	if !hasStrataRuntimeReceipt(filepath.Dir(strings.TrimSpace(canonInstPath))) {
		return "", false
	}
	return managedEngineInstallDir(rawInstPath, canonInstPath, wsEnginesRoot, resultsRoot)
}
