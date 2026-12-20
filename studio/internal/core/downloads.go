package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxTerminalDownloads = 50
	overallProgressCap   = 99.0
	prebuiltSetupShare   = 0.35
)

var (
	ManagedEngineInstallStages = []string{"preparing_uv", "creating_venv", "installing_packages", "registering_engine"}
	VenvEngineUpdateStages     = []string{"preparing_uv", "installing_packages", "verifying_installation"}

	outputName         = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	revision           = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	repoOwner          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	shortCommitSuffix  = regexp.MustCompile(`-[0-9a-f]{7,40}$`)
	resolvableRepoPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

	polystrataPhaseWeights      = []float64{5, 40, 45, 10}
	strataPhaseWeights          = []float64{5, 45, 40, 10}
	polystrataModelPhaseWeights = []float64{5, 85, 10}
	managedEnginePhaseWeights   = []float64{10, 10, 70, 10}
	venvEngineUpdateWeights     = []float64{5, 80, 15}
)

type downloadEntry struct {
	Task            DownloadTask
	cancel          context.CancelFunc
	tokenEnv        string
	resume          bool
	retryOf         string
	polystrata      *PolystrataSetupRequest
	polystrataModel *PolystrataModelRequest
	strata          *StrataSetupRequest
	followUpModel   *PolystrataModelRequest
	dataDir         string
	replacedEngine  *replacedEngineTarget
	commitSealed    bool
}

type downloadRetrySpec struct {
	retryOf, prevOutName, prevOutDir, displayName, dataDir, modelSource string
	totalBytes                                                          *int64
}

type engineDownloadSpec struct {
	source, outName, preferredBase, displayName string
	knownBytes                                  int64
	replaced                                    *replacedEngineTarget
	retry                                       *downloadRetrySpec
}

type transferProgressLine struct {
	Event           string   `json:"event"`
	Stage           string   `json:"stage"`
	DownloadedBytes *int64   `json:"downloaded_bytes"`
	TotalBytes      *int64   `json:"total_bytes"`
	BytesPerSecond  *float64 `json:"bytes_per_second"`
	Step            *int     `json:"step,omitempty"`
	StepTotal       *int     `json:"step_total,omitempty"`
	Percent         *float64 `json:"percent,omitempty"`
	Detail          *string  `json:"detail,omitempty"`
}

func IsManagedEngineInstallTask(task DownloadTask) bool {
	_, ok := managedEngineRequestFromTask(task)
	return ok
}

func (s *Service) downloadProxy() string    { return str(s.userSettings().DownloadProxy) }
func ValidateDownloadProxy(raw string) bool { return sysproxy.Validate(raw) }
func ValidDownloadName(name string) bool {
	return outputName.MatchString(name) && strings.Trim(name, ".") != ""
}

func isPrintableASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 33 || r >= 127 })
}

func decodeCleanURLPathParts(escapedPath string) ([]string, bool) {
	parts := strings.Split(strings.TrimPrefix(escapedPath, "/"), "/")
	for i, part := range parts {
		decoded, err := url.PathUnescape(part)
		if err != nil || part == "" || part == "." || part == ".." || decoded == "" || decoded == "." || decoded == ".." || strings.TrimSpace(decoded) != decoded ||
			strings.ContainsFunc(decoded, func(r rune) bool { return r < 32 || r >= 127 || strings.ContainsRune("/\\:", r) }) {
			return nil, false
		}
		parts[i] = decoded
	}
	return parts, true
}

func parsePinnedSourceParts(source string) ([]string, bool) {
	u, e := url.Parse(source)
	if e != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Host != "huggingface.co" && u.Host != "modelscope.cn") || !isPrintableASCII(source) {
		return nil, false
	}
	p, ok := decodeCleanURLPathParts(u.EscapedPath())
	if !ok || len(p) < 4 || !repoOwner.MatchString(p[0]) || !repoOwner.MatchString(p[1]) || !revision.MatchString(p[3]) {
		return nil, false
	}
	return p, true
}

func validSource(source string) bool {
	p, ok := parsePinnedSourceParts(source)
	return ok && len(p) >= 5 && p[2] == "blob" && (strings.HasSuffix(p[len(p)-1], ".gguf") || strings.HasSuffix(p[len(p)-1], ".ninfer"))
}

func validDirectorySource(source string) bool {
	p, ok := parsePinnedSourceParts(source)
	return ok && len(p) >= 4 && p[2] == "tree" && (len(p) == 4 || (!strings.HasSuffix(p[len(p)-1], ".gguf") && !strings.HasSuffix(p[len(p)-1], ".ninfer")))
}

func PinnedSourceRevision(source string) string {
	if !validSource(source) && !validDirectorySource(source) {
		return ""
	}
	if p, ok := parsePinnedSourceParts(source); ok {
		return p[3]
	}
	return ""
}

func directorySourceName(sourceURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(sourceURL))
	if err != nil || u.Path == "" {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 5 && parts[0] == "models" && parts[3] == "tree" {
		return pickStr(len(parts) > 5, parts[len(parts)-1], parts[2]), true
	}
	if len(parts) >= 4 && parts[2] == "tree" {
		return pickStr(len(parts) > 4, parts[len(parts)-1], parts[1]), true
	}
	return "", false
}

func SuggestDownloadSlug(kind, sourceURL string) string {
	fallback := pickStr(kind == "engine", "engine", "model")
	var base string
	if name, ok := directorySourceName(sourceURL); ok && kind == "model" {
		base = name
	} else {
		u, err := url.Parse(strings.TrimSpace(sourceURL))
		if err != nil || u.Path == "" {
			return fallback
		}
		base = path.Base(u.Path)
	}
	if decoded, err := url.PathUnescape(base); err == nil && decoded != "" {
		base = decoded
	}
	if base == "" || base == "." || base == "/" {
		return fallback
	}
	lower := strings.ToLower(base)
	for _, ext := range pick(kind == "model", []string{".gguf", ".ninfer"}, []string{".tar.gz", ".tgz", ".zip", ".exe"}) {
		if strings.HasSuffix(lower, ext) {
			base = base[:len(base)-len(ext)]
			break
		}
	}
	if kind != "model" {
		if idx := strings.Index(strings.ToLower(base), "-bin-"); idx > 0 {
			base = shortCommitSuffix.ReplaceAllString(base[:idx], "")
		}
	}
	var b strings.Builder
	prevDash := false
	for _, r := range base {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			prevDash = r == '-'
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(b.String(), ".-")
	if len(slug) > 64 {
		slug = strings.TrimRight(slug[:64], ".-")
	}
	return pickStr(ValidDownloadName(slug), slug, fallback)
}

func ResolveDownloadDisplayName(kind, sourceURL string) string {
	if entry, ok := CatalogEntryByURL(sourceURL); ok {
		return entry.DisplayName()
	}
	if name, ok := directorySourceName(sourceURL); ok && kind == "model" {
		return name
	}
	if u, err := url.Parse(strings.TrimSpace(sourceURL)); err == nil && u.Path != "" {
		base := path.Base(u.Path)
		if decoded, err := url.PathUnescape(base); err == nil && decoded != "" {
			base = decoded
		}
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	return pickStr(kind == "engine", l10n.TR("core.download.kind.engine"), l10n.TR("core.download.kind.model"))
}

func IsResolvableModelURL(raw string) bool {
	if raw == "" || strings.Contains(raw, "#") || !isPrintableASCII(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.Contains(u.Host, "@") || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(u.Host)
	if (host != "huggingface.co" && host != "hf-mirror.com" && host != "modelscope.cn") ||
		(strings.Contains(raw, "?") && u.RawQuery != "download=true" && u.RawQuery != "download=1") {
		return false
	}
	parts, ok := decodeCleanURLPathParts(u.EscapedPath())
	if !ok || len(parts) < 4 {
		return false
	}
	var owner, repo, mode, ref string
	var fileParts []string
	switch {
	case host == "modelscope.cn" && parts[0] == "models" && len(parts) >= 5 && (parts[3] == "blob" || parts[3] == "resolve" || parts[3] == "tree"):
		owner, repo, mode, ref, fileParts = parts[1], parts[2], parts[3], parts[4], parts[5:]
	case host == "modelscope.cn" && parts[0] == "models" && len(parts) >= 7 && parts[3] == "file" && parts[4] == "view":
		owner, repo, mode, ref, fileParts = parts[1], parts[2], "blob", parts[5], parts[6:]
	case parts[2] == "tree":
		owner, repo, mode, ref, fileParts = parts[0], parts[1], "tree", parts[3], parts[4:]
	case len(parts) >= 5 && (parts[2] == "blob" || parts[2] == "resolve"):
		owner, repo, mode, ref, fileParts = parts[0], parts[1], parts[2], parts[3], parts[4:]
	default:
		return false
	}
	if !resolvableRepoPart.MatchString(owner) || !resolvableRepoPart.MatchString(repo) || ref == "" || strings.Contains(ref, "..") || !isPrintableASCII(ref) {
		return false
	}
	if mode == "tree" {
		if len(fileParts) == 0 {
			return true
		}
		low := strings.ToLower(fileParts[len(fileParts)-1])
		return !strings.HasSuffix(low, ".gguf") && !strings.HasSuffix(low, ".ninfer")
	}
	if len(fileParts) == 0 {
		return false
	}
	last := fileParts[len(fileParts)-1]
	return (strings.HasSuffix(last, ".ninfer") && len(last) > len(".ninfer")) || (strings.HasSuffix(last, ".gguf") && len(last) > len(".gguf"))
}

func IsSupportedModelURL(raw string) bool {
	return validSource(raw) || validDirectorySource(raw) || IsResolvableModelURL(raw)
}

func (s *Service) ResolveModelURL(ctx context.Context, rawURL, tokenEnv string) (inferyard.ModelResolve, *ApiError) {
	if !IsResolvableModelURL(rawURL) || (tokenEnv != "" && !envName.MatchString(tokenEnv)) {
		return inferyard.ModelResolve{}, Err("invalid_request")
	}
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.ModelResolve{}, Err("cancelled")
	}
	proxy := s.downloadProxy()
	if proxy != "" && !ValidateDownloadProxy(proxy) {
		return inferyard.ModelResolve{}, Err("invalid_request")
	}
	opts := provisioning.ModelResolveOptions{URL: rawURL, TokenEnv: tokenEnv, ProxyOrigin: proxy, HFEndpoint: s.hfEndpointOverride()}
	if strings.Contains(rawURL, "/tree/") {
		opts.Kind = "directory"
	}
	resolved, err := runTrackedExec(s, ctx, func(callCtx context.Context) (provisioning.ModelResolve, error) {
		return resolveModelURL(callCtx, opts)
	})
	if err != nil {
		apiErr, _ := provisioningErrorToAPI(ctx, err)
		return inferyard.ModelResolve{}, apiErr
	}
	if resolved.Validate() != nil {
		return inferyard.ModelResolve{}, Err("internal_error")
	}
	return resolved, nil
}

func (s *Service) CreateOrResolveModelDownload(ctx context.Context, req CreateDownloadRequest, tokenEnv string) (DownloadTask, *ApiError) {
	if validSource(req.SourceUrl) || validDirectorySource(req.SourceUrl) {
		return s.CreateModelDownload(req, tokenEnv)
	}
	if (req.OutName != "" && !ValidDownloadName(req.OutName)) || !IsResolvableModelURL(req.SourceUrl) || (tokenEnv != "" && !envName.MatchString(tokenEnv)) {
		return DownloadTask{}, Err("invalid_request")
	}
	root, apiErr := s.downloadRoot("model", s.userSettings())
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	if req.OutName == "" {
		s.mu.Lock()
		existing, found := s.activeDownloadLocked("model", root, req.SourceUrl, "")
		s.mu.Unlock()
		if found {
			return existing, nil
		}
	}
	resolved, apiErr := s.ResolveModelURL(ctx, req.SourceUrl, tokenEnv)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	pinned := req.SourceUrl
	req.SourceUrl = resolved.PinnedURL
	return s.createModelDownload(req, pinned, tokenEnv)
}

// --- Download Admission, Queuing, Resume & Retry ---

func catalogTotalBytes(sourceURL string) *int64 {
	entry, ok := CatalogEntryByURL(sourceURL)
	if !ok || entry.Bytes <= 0 {
		return nil
	}
	total := entry.Bytes
	for _, rt := range entry.AllRuntimeArchives() {
		if rt.Bytes > 0 {
			total += rt.Bytes
		}
	}
	return ptr(total)
}

func (s *Service) downloadRoot(kind string, u UserSettings) (string, *ApiError) {
	if kind == "engine" || kind == "polystrata" || kind == ManagedStrataInstallMode {
		var root string
		var err error
		if s.paths != nil {
			root, err = Resolve(s.paths.Engines, s.paths.Engines)
		} else if ws := str(u.WorkspaceRoot); ws == "" {
			return "", Conflict("settings_incomplete")
		} else {
			root, err = Resolve(ws, "engines")
		}
		if err != nil {
			return "", Err("invalid_request")
		}
		if os.MkdirAll(root, 0755) != nil {
			return "", Err("internal_error")
		}
		return root, nil
	}
	models := s.modelsRoot(u)
	if models == nil {
		return "", Conflict("settings_incomplete")
	}
	if os.MkdirAll(*models, 0700) != nil {
		return "", Err("internal_error")
	}
	return *models, nil
}

func (s *Service) prepareDownloadEnv(kind string) (UserSettings, string, *ApiError) {
	u := s.userSettings()
	root, apiErr := s.downloadRoot(kind, u)
	return u, root, apiErr
}

func (s *Service) pruneTerminalDownloadsLocked() {
	if len(s.downloads) <= maxTerminalDownloads {
		return
	}
	keep, term := make([]bool, len(s.downloads)), 0
	for i := len(s.downloads) - 1; i >= 0; i-- {
		if d := s.downloads[i]; d != nil && (d.Task.State == "downloading" || func() bool { term++; return term <= maxTerminalDownloads }()) {
			keep[i] = true
		}
	}
	w := 0
	for i, d := range s.downloads {
		if keep[i] {
			s.downloads[w], w = d, w+1
		}
	}
	clear(s.downloads[w:])
	s.downloads = s.downloads[:w]
}

func (s *Service) retryEntryLocked(taskID string) (*downloadEntry, *ApiError) {
	for _, d := range s.downloads {
		if d.Task.TaskId == taskID {
			if d.Task.State != "failed" && d.Task.State != "cancelled" {
				return nil, Conflict("invalid_state")
			}
			return d, nil
		}
		if taskID != "" && d.retryOf == taskID && d.Task.State == "downloading" {
			return d, nil
		}
	}
	return nil, Err("not_found")
}

func (s *Service) admitDownloadWithRetryLocked(retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if err := s.admitDownloadLocked(); err != nil || retry == nil {
		return DownloadTask{}, err
	}
	d, err := s.retryEntryLocked(retry.retryOf)
	if err != nil || d.Task.TaskId == retry.retryOf {
		return DownloadTask{}, err
	}
	return clone(d.Task), nil
}

func (s *Service) registerDownloadLocked(d *downloadEntry) DownloadTask {
	advanceDownloadProgress(&d.Task, d.Task)
	if d.retryOf != "" {
		s.downloads = slices.DeleteFunc(s.downloads, func(old *downloadEntry) bool {
			return old.Task.TaskId == d.retryOf && (old.Task.State == "failed" || old.Task.State == "cancelled")
		})
	}
	s.downloads = append(s.downloads, d)
	s.pruneTerminalDownloadsLocked()
	snap := clone(d.Task)
	s.Bus.Publish("download.state", map[string]any{"task": snap})
	return snap
}

func (s *Service) resolveManagedDataDir(u UserSettings, explicit, outDir, modelsSubdir, fallbackSubdir string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	if models := s.modelsRoot(u); models != nil && strings.TrimSpace(*models) != "" {
		return filepath.Join(*models, modelsSubdir)
	}
	return filepath.Join(filepath.Dir(outDir), fallbackSubdir)
}

func (s *Service) activeDownloadLocked(kind, root, sourceURL, requestedSource string) (DownloadTask, bool) {
	return s.activeDownloadMatchLocked("", kind, root, sourceURL, requestedSource)
}

func (s *Service) activeDownloadMatchLocked(retryOf, kind, root, sourceURL, requestedSource string) (DownloadTask, bool) {
	inRoot := func(d *downloadEntry) bool {
		if root == "" {
			return true
		}
		if !filepath.IsAbs(d.Task.OutDir) {
			return false
		}
		_, err := Resolve(root, d.Task.OutDir)
		return err == nil
	}
	if retryOf != "" {
		for _, d := range s.downloads {
			if d.Task.State == "downloading" && d.retryOf == retryOf && inRoot(d) {
				return clone(d.Task), true
			}
		}
	}
	for _, d := range s.downloads {
		if d.Task.Kind != kind || d.Task.State != "downloading" || !inRoot(d) {
			continue
		}
		for _, want := range []string{sourceURL, requestedSource} {
			if want != "" && (d.Task.SourceUrl == want || (d.Task.RequestedSourceUrl != "" && d.Task.RequestedSourceUrl == want)) {
				return clone(d.Task), true
			}
		}
	}
	return DownloadTask{}, false
}

func (s *Service) downloadOutputLocked(root, explicit, base string) (string, string, *ApiError) {
	auto := explicit == ""
	if !auto {
		base = explicit
	}
	if !ValidDownloadName(base) {
		return "", "", Err("invalid_request")
	}
	for n := 1; n <= 1000; n++ {
		name := pickStr(n == 1, base, fmt.Sprintf("%s-%d", base, n))
		p, err := Resolve(root, name)
		if err != nil {
			return "", "", Err("invalid_request")
		}
		_, lerr := os.Lstat(p)
		if lerr != nil && !os.IsNotExist(lerr) {
			return "", "", Err("internal_error")
		}
		if lerr != nil && !slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool { return d.Task.State == "downloading" && d.Task.OutDir == p }) {
			return name, p, nil
		}
		if !auto {
			cErr := Conflict("output_exists")
			cErr.Details["out_dir"] = p
			return "", "", cErr
		}
	}
	return "", "", Err("output_name_exhausted")
}

func inspectResumeDirectory(dir string) (bool, int64) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return true, 0
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, 0
	}
	var totalPartBytes int64
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".part") {
			return false, 0
		}
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return false, 0
		}
		if !strings.HasSuffix(name, ".json.part") {
			totalPartBytes += st.Size()
		}
	}
	return true, totalPartBytes
}

func (s *Service) resolveOutputWithRetryLocked(root, kind string, u UserSettings, sourceURL, reqOutName, base string, retry *downloadRetrySpec) (string, string, bool, int64, *ApiError) {
	if retry != nil && retry.prevOutDir != "" {
		if resolvedPrev, err := Resolve(root, retry.prevOutDir); err == nil {
			activeWriter := slices.ContainsFunc(s.downloads, func(o *downloadEntry) bool { return o.Task.OutDir == resolvedPrev && o.Task.State == "downloading" })
			hasDone := slices.ContainsFunc(s.downloads, func(o *downloadEntry) bool { return o.Task.OutDir == resolvedPrev && o.Task.State == "done" })
			var canReuse bool
			var partBytes int64
			if !activeWriter {
				if kind == "polystrata" {
					if hasDone {
						canReuse = isManagedPolystrataDir(root, u, resolvedPrev, sourceURL)
					} else if _, statErr := os.Lstat(resolvedPrev); os.IsNotExist(statErr) || isNonSymlinkDir(resolvedPrev) {
						canReuse = true
					}
				} else if !hasDone {
					canReuse, partBytes = inspectResumeDirectory(resolvedPrev)
				}
			}
			if canReuse && ValidDownloadName(retry.prevOutName) {
				return retry.prevOutName, resolvedPrev, true, partBytes, nil
			}
		}
	}
	outName, outDir, failure := s.downloadOutputLocked(root, reqOutName, base)
	return outName, outDir, false, 0, failure
}

func retryTaskID(retry *downloadRetrySpec) string {
	if retry == nil {
		return ""
	}
	return retry.retryOf
}

func (s *Service) checkExistingDownloadLocked(kind, root, sourceURL, requestedSource, outName string, retry *downloadRetrySpec) (string, DownloadTask, bool) {
	if retry != nil {
		if existing, found := s.activeDownloadMatchLocked(retry.retryOf, kind, root, sourceURL, ""); found {
			return retry.retryOf, existing, true
		}
		return retry.retryOf, DownloadTask{}, false
	}
	if outName == "" {
		if existing, found := s.activeDownloadLocked(kind, root, sourceURL, requestedSource); found {
			return "", existing, true
		}
	}
	return "", DownloadTask{}, false
}

func (s *Service) RetryDownload(taskID string) (DownloadTask, *ApiError) {
	s.mu.Lock()
	orig, err := s.retryEntryLocked(taskID)
	if err != nil {
		s.mu.Unlock()
		return DownloadTask{}, err
	}
	if orig.Task.TaskId != taskID {
		snap := clone(orig.Task)
		s.mu.Unlock()
		return snap, nil
	}
	if apiErr := s.admitDownloadLocked(); apiErr != nil {
		s.mu.Unlock()
		return DownloadTask{}, apiErr
	}
	task := clone(orig.Task)
	strata, ps, psModel, followUp := clone(orig.strata), clone(orig.polystrata), clone(orig.polystrataModel), clone(orig.followUpModel)
	tokenEnv, replaced := orig.tokenEnv, orig.replacedEngine
	retry := &downloadRetrySpec{
		retryOf: taskID, prevOutName: task.OutName, prevOutDir: task.OutDir,
		displayName: task.DisplayName, totalBytes: task.TotalBytes, dataDir: orig.dataDir, modelSource: strings.TrimSpace(task.ModelSource),
	}
	s.mu.Unlock()

	switch task.Kind {
	case ManagedStrataInstallMode:
		var req StrataSetupRequest
		if strata != nil {
			req = *strata
		}
		return s.createStrataSetup(req, replaced, retry)
	case "polystrata_model":
		if psModel != nil {
			return s.createPolystrataModelAcquireWithRetry(*psModel, retry)
		}
		return DownloadTask{}, Err("invalid_request")
	case "polystrata":
		var req PolystrataSetupRequest
		if ps != nil {
			req = *ps
			retry.modelSource = cmp.Or(retry.modelSource, strings.TrimSpace(req.ModelSource))
		} else {
			req.Source = task.SourceUrl
		}
		return s.createPolystrataSetupWithRetry(req, "", replaced, followUp, retry)
	case "engine":
		if managedReq, ok := managedEngineRequestFromTask(task); ok {
			return s.createManagedEngineInstallWithRetry(s.ctx, managedReq, retry)
		}
		return s.createEngineDownloadTaskWithRetry(engineDownloadSpec{source: task.SourceUrl, displayName: task.DisplayName, replaced: replaced, retry: retry})
	default:
		return s.createModelDownloadWithRetry(CreateDownloadRequest{SourceUrl: task.SourceUrl}, task.RequestedSourceUrl, tokenEnv, retry)
	}
}

func (s *Service) Downloads() []DownloadTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DownloadTask, 0, len(s.downloads))
	for i := len(s.downloads) - 1; i >= 0; i-- {
		out = append(out, clone(s.downloads[i].Task))
	}
	return out
}

func (s *Service) CancelDownload(id string) (DownloadTask, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.downloads {
		if d.Task.TaskId == id {
			if d.Task.State != "downloading" || d.commitSealed {
				return DownloadTask{}, Conflict("invalid_state")
			}
			d.cancel()
			return clone(d.Task), nil
		}
	}
	return DownloadTask{}, Err("not_found")
}

func (s *Service) sealDownloadCommit(ctx context.Context, d *downloadEntry) bool {
	if d == nil {
		return ctx == nil || ctx.Err() == nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if (ctx != nil && ctx.Err() != nil) || d.Task.State != "downloading" {
		return false
	}
	d.commitSealed = true
	return true
}

// --- Model & Engine Download Execution ---

func (s *Service) CreateModelDownload(req CreateDownloadRequest, tokenEnv string) (DownloadTask, *ApiError) {
	return s.createModelDownload(req, "", tokenEnv)
}

func (s *Service) createModelDownload(req CreateDownloadRequest, requestedSource, tokenEnv string) (DownloadTask, *ApiError) {
	return s.createModelDownloadWithRetry(req, requestedSource, tokenEnv, nil)
}

func (s *Service) createModelDownloadWithRetry(req CreateDownloadRequest, requestedSource, tokenEnv string, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if (req.OutName != "" && !ValidDownloadName(req.OutName)) || (!validSource(req.SourceUrl) && !validDirectorySource(req.SourceUrl)) || (tokenEnv != "" && !envName.MatchString(tokenEnv)) {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, apiErr := s.prepareDownloadEnv("model")
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	retryOf, existing, found := s.checkExistingDownloadLocked("model", root, req.SourceUrl, requestedSource, req.OutName, retry)
	if found {
		return existing, nil
	}
	name, dir, resume, partBytes, failure := s.resolveOutputWithRetryLocked(root, "model", u, req.SourceUrl, req.OutName, SuggestDownloadSlug("model", req.SourceUrl), retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	displayName, totalBytes := ResolveDownloadDisplayName("model", req.SourceUrl), catalogTotalBytes(req.SourceUrl)
	if retry != nil {
		displayName = cmp.Or(retry.displayName, displayName)
		if retry.totalBytes != nil {
			totalBytes = ptr(*retry.totalBytes)
		}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{Task: DownloadTask{
		Kind: "model", DisplayName: displayName, TaskId: uuid(), State: "downloading",
		SourceUrl: req.SourceUrl, RequestedSourceUrl: requestedSource, OutName: name, OutDir: dir,
		DownloadedBytes: partBytes, TotalBytes: totalBytes, StartedAt: now(),
	}, cancel: cancel, tokenEnv: tokenEnv, resume: resume, retryOf: retryOf}
	snap := s.registerDownloadLocked(d)
	go s.download(ctx, d)
	return snap, nil
}

func findActivePartFile(dir string) (string, int64, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", 0, false
	}
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, ".part") && !strings.HasSuffix(name, ".json.part") {
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
				return name, info.Size(), true
			}
		}
	}
	return "", 0, false
}

func (s *Service) download(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	type result struct {
		details map[string]any
		err     error
	}
	type partReading struct {
		at    time.Time
		bytes int64
	}
	var streamSeen atomic.Bool
	done := make(chan result, 1)
	go func() {
		kind := pickStr(validDirectorySource(d.Task.SourceUrl), "directory", "auto")
		opts := provisioning.ModelAcquireOptions{
			Source: d.Task.SourceUrl, OutDir: d.Task.OutDir, Kind: kind, TokenEnv: d.tokenEnv,
			ProxyOrigin: s.downloadProxy(), Resume: d.resume, RequirePinned: true,
			OnProgress: s.newTransferProgressCallback(d, &streamSeen), HFEndpoint: s.hfEndpointOverride(),
		}
		details, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) { return acquireModel(callCtx, opts) })
		done <- result{details, err}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var window []partReading
	pollPart := func() {
		if streamSeen.Load() {
			s.mu.Lock()
			hasName := d.Task.FileName != nil
			s.mu.Unlock()
			if hasName {
				return
			}
		}
		name, size, ok := findActivePartFile(d.Task.OutDir)
		if !ok {
			return
		}
		if streamSeen.Load() {
			s.mu.Lock()
			if d.Task.FileName == nil {
				d.Task.FileName = ptr(name)
			}
			s.mu.Unlock()
			return
		}
		at := time.Now()
		window = append(window, partReading{at, size})
		if len(window) > 5 {
			window = window[len(window)-5:]
		}
		var rate *float64
		if len(window) > 1 && size >= window[0].bytes {
			if dt := at.Sub(window[0].at).Seconds(); dt > 0 {
				rate = ptr(float64(size-window[0].bytes) / dt)
			}
		}
		s.mu.Lock()
		d.Task.FileName, d.Task.DownloadedBytes, d.Task.BytesPerSecond = ptr(name), size, rate
		s.Bus.Publish("download.progress", map[string]any{
			"task_id": d.Task.TaskId, "downloaded_bytes": size, "total_bytes": d.Task.TotalBytes, "bytes_per_second": rate, "utc": now(),
		})
		s.mu.Unlock()
	}
	for {
		select {
		case <-ticker.C:
			pollPart()
		case r := <-done:
			pollPart()
			s.mu.Lock()
			d.Task.FinishedAt, d.Task.BytesPerSecond = ptr(now()), nil
			switch {
			case isProvisioningCancelled(ctx, r.err):
				d.Task.State = "cancelled"
			case r.err != nil:
				apiErr, _ := provisioningErrorToAPI(ctx, r.err)
				d.Task.State, d.Task.Error = "failed", apiErr
			default:
				var res DownloadResult
				var pErr error
				if r.details != nil {
					if raw, err := json.Marshal(r.details); err == nil {
						pErr = json.Unmarshal(raw, &res)
					} else {
						pErr = err
					}
				}
				if r.details == nil || pErr != nil || res.Sha256 == "" {
					if raw, err := os.ReadFile(filepath.Join(d.Task.OutDir, "source.json")); err == nil {
						pErr = json.Unmarshal(raw, &res)
					} else {
						pErr = err
					}
				}
				if pErr != nil || res.Bytes < 0 || len(res.Sha256) != 64 {
					d.Task.State, d.Task.Error = "failed", Err("internal_error")
				} else {
					d.Task.Stage, d.Task.Result, d.Task.DownloadedBytes, d.Task.State = "", &res, res.Bytes, "done"
				}
			}
			s.pruneTerminalDownloadsLocked()
			s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
			doneOK := d.Task.State == "done"
			s.mu.Unlock()
			if doneOK {
				_ = s.RefreshAssets()
			}
			return
		}
	}
}

func (s *Service) CreateEngineDownload(source, outName string) (DownloadTask, *ApiError) {
	return s.createEngineDownloadTask(source, outName, "", "", 0, nil)
}

func (s *Service) createEngineDownloadTask(source, outName, preferredBase, displayName string, knownBytes int64, replaced *replacedEngineTarget) (DownloadTask, *ApiError) {
	return s.createEngineDownloadTaskWithRetry(engineDownloadSpec{
		source: source, outName: outName, preferredBase: preferredBase, displayName: displayName, knownBytes: knownBytes, replaced: replaced,
	})
}

func (s *Service) createEngineDownloadTaskWithRetry(spec engineDownloadSpec) (DownloadTask, *ApiError) {
	if !validEngineSource(spec.source) || (spec.outName != "" && !ValidDownloadName(spec.outName)) {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, apiErr := s.prepareDownloadEnv("engine")
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(spec.retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	retryOf, existing, found := s.checkExistingDownloadLocked("engine", root, spec.source, "", spec.outName, spec.retry)
	if found {
		return existing, nil
	}
	base := pickStr(spec.preferredBase != "" && ValidDownloadName(spec.preferredBase), spec.preferredBase, SuggestDownloadSlug("engine", spec.source))
	outName, dir, resume, partBytes, failure := s.resolveOutputWithRetryLocked(root, "engine", u, spec.source, spec.outName, base, spec.retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	totalBytes := catalogTotalBytes(spec.source)
	if spec.retry != nil && spec.retry.totalBytes != nil {
		totalBytes = ptr(*spec.retry.totalBytes)
	} else if totalBytes == nil && spec.knownBytes > 0 {
		totalBytes = ptr(spec.knownBytes)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	task := DownloadTask{
		Kind: "engine", DisplayName: cmp.Or(strings.TrimSpace(spec.displayName), ResolveDownloadDisplayName("engine", spec.source)),
		TaskId: uuid(), State: "downloading", SourceUrl: spec.source, OutName: outName, OutDir: dir,
		DownloadedBytes: partBytes, TotalBytes: totalBytes, StartedAt: now(),
	}
	if partBytes == 0 {
		task.ProgressReason = ptr("engine_transfer_progress_unavailable")
	}
	d := &downloadEntry{Task: task, cancel: cancel, resume: resume, retryOf: retryOf, replacedEngine: spec.replaced}
	snap := s.registerDownloadLocked(d)
	go s.downloadEngine(ctx, d)
	return snap, nil
}

func (s *Service) downloadEngine(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	if d.Task.ProgressReason != nil {
		s.Bus.Publish("download.progress", map[string]any{
			"task_id": d.Task.TaskId, "downloaded_bytes": nil, "bytes_per_second": nil,
			"total_bytes": d.Task.TotalBytes, "progress_reason": d.Task.ProgressReason, "utc": now(),
		})
	}
	opts := provisioning.EnginePrepareOptions{
		Source: d.Task.SourceUrl, OutDir: d.Task.OutDir, ProxyOrigin: s.downloadProxy(),
		Resume: d.resume, OnProgress: s.newTransferProgressCallback(d, nil),
	}
	if entry, ok := CatalogEntryByURL(d.Task.SourceUrl); ok {
		opts.ExpectedSHA256, opts.Profile = entry.SHA256, entry.Profile
		for _, rt := range entry.AllRuntimeArchives() {
			opts.RuntimeSources = append(opts.RuntimeSources, provisioning.RuntimeSourceSpec{URL: rt.URL, ExpectedSHA256: rt.SHA256})
		}
	}
	details, prepErr := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) { return prepareEngine(callCtx, opts) })
	var prepEng, prepSHA string
	var prepBytes int64
	sealed := false
	if prepErr == nil && ctx.Err() == nil && details != nil {
		var pd struct {
			Engine, Sha256 string
			Bytes          int64
		}
		if b, err := json.Marshal(details); err == nil && json.Unmarshal(b, &pd) == nil && pd.Engine != "" && pd.Bytes >= 0 && len(pd.Sha256) == 64 && writeManagedEngineReceipt(d.Task.OutDir, managedBinaryReceipt(d.Task.SourceUrl)) == nil {
			if !s.sealDownloadCommit(ctx, d) {
				if ctx.Err() == nil {
					return
				}
			} else {
				sealed, prepEng, prepBytes, prepSHA = true, pd.Engine, pd.Bytes, pd.Sha256
				s.cleanupReplacedManagedBinaryEngine(d.replacedEngine, d.Task.OutDir)
			}
		}
	}
	s.mu.Lock()
	if sealed {
		d.commitSealed = false
	}
	d.Task.FinishedAt, d.Task.BytesPerSecond = ptr(now()), nil
	switch {
	case isProvisioningCancelled(ctx, prepErr):
		d.Task.State = "cancelled"
	case prepErr != nil:
		apiErr, _ := provisioningErrorToAPI(ctx, prepErr)
		d.Task.State, d.Task.Error = "failed", apiErr
	case prepEng == "":
		d.Task.State, d.Task.Error = "failed", Err("internal_error")
	default:
		d.Task.Stage, d.Task.EnginePath, d.Task.Result, d.Task.State = "", ptr(prepEng), &DownloadResult{Bytes: prepBytes, Sha256: prepSHA}, "done"
	}
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	doneOK := d.Task.State == "done"
	s.mu.Unlock()
	if doneOK {
		go func() {
			s.VerifyEngines()
			_ = s.RefreshAssets()
			s.publishEngineUpdatesEvent(false)
		}()
	}
}

// --- Multi-Phase Download Progress Merging ---

func downloadPhaseWeights(task DownloadTask) []float64 {
	switch task.Kind {
	case "polystrata":
		return polystrataPhaseWeights
	case ManagedStrataInstallMode:
		return strataPhaseWeights
	case "polystrata_model":
		return polystrataModelPhaseWeights
	case "engine":
		if _, managed := managedEngineRequestFromTask(task); managed {
			return managedEnginePhaseWeights
		}
	case "engine_update":
		return venvEngineUpdateWeights
	}
	return nil
}

func downloadPhaseIndex(task DownloadTask, n int) int {
	if task.Step != nil && *task.Step >= 1 && *task.Step <= n && (task.StepTotal == nil || *task.StepTotal == n) {
		return *task.Step - 1
	}
	idx := 0
	switch task.Stage {
	case "downloading_runtime", "extracting", "creating_venv", "upgrading":
		idx = 1
	case "setup_engine", "installing_packages":
		idx = pick(task.Kind == "engine_update", 1, 2)
	case "downloading_model":
		idx = pick(task.Kind == "polystrata_model", 1, 3)
	case "verifying", "verifying_installation", "registering_engine":
		idx = n - 1
	}
	return min(max(idx, 0), n-1)
}

func advanceDownloadProgress(task *DownloadTask, prev DownloadTask) {
	prevW, w := downloadPhaseWeights(prev), downloadPhaseWeights(*task)
	if task.State == "downloading" {
		changed := (prevW != nil) != (w != nil) ||
			(w != nil && downloadPhaseIndex(prev, len(prevW)) != downloadPhaseIndex(*task, len(w))) ||
			(w == nil && prev.Stage != task.Stage)
		if changed {
			task.setupBytesSeen = false
		}
		if task.StageStartedAt == "" || changed {
			task.StageStartedAt = now()
		}
	}
	if w == nil {
		return
	}
	if task.State == "done" {
		task.OverallPercent = ptr(100.0)
		return
	}
	if task.State != "downloading" {
		return
	}
	idx := downloadPhaseIndex(*task, len(w))
	var base, total float64
	for i, v := range w {
		if i < idx {
			base += v
		}
		total += v
	}
	var pct, bytes *float64
	if task.Percent != nil && !math.IsNaN(*task.Percent) && !math.IsInf(*task.Percent, 0) {
		pct = ptr(min(1, max(0, *task.Percent/100)))
	}
	if task.TotalBytes != nil && *task.TotalBytes > 0 {
		bytes = ptr(min(1, max(0, float64(task.DownloadedBytes)/float64(*task.TotalBytes))))
	}
	var frac float64
	if task.Stage != "setup_engine" {
		frac = *cmp.Or(pct, bytes, ptr(0.0))
	} else if pct == nil && bytes != nil {
		task.setupBytesSeen = true
		frac = prebuiltSetupShare * *bytes
	} else if pct != nil {
		floor := pick(task.setupBytesSeen, prebuiltSetupShare, 0.0)
		frac = floor + (1-floor)**pct
	}
	overall := math.Round(min(overallProgressCap, 100*(base+w[idx]*frac)/total)*100) / 100
	if task.OverallPercent != nil && *task.OverallPercent > overall {
		overall = *task.OverallPercent
	}
	task.OverallPercent = ptr(overall)
}

func (s *Service) applyTransferProgress(d *downloadEntry, ev transferProgressLine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.Task.State != "downloading" {
		return
	}
	prev := d.Task
	if d.Task.Kind == "polystrata" || d.Task.Kind == ManagedStrataInstallMode {
		stageOrStepChanged := (ev.Stage != "" && ev.Stage != d.Task.Stage) || (ev.Step != nil && (d.Task.Step == nil || *ev.Step != *d.Task.Step))
		if stageOrStepChanged {
			d.Task.Percent, d.Task.TotalBytes, d.Task.Detail, d.Task.BytesPerSecond = nil, nil, nil, nil
		} else {
			if ev.TotalBytes == nil {
				d.Task.TotalBytes = nil
				if ev.DownloadedBytes == nil || *ev.DownloadedBytes == 0 {
					d.Task.BytesPerSecond = nil
				}
			}
			if ev.Percent == nil && ((ev.Detail != nil && strings.HasPrefix(strings.TrimSpace(*ev.Detail), "Step ")) || (ev.Stage == "downloading_model" && ev.TotalBytes == nil)) {
				d.Task.Percent = nil
			}
		}
	}
	d.Task.Stage = cmp.Or(ev.Stage, d.Task.Stage)
	if ev.DownloadedBytes != nil {
		d.Task.DownloadedBytes = *ev.DownloadedBytes
	}
	if ev.TotalBytes != nil {
		d.Task.TotalBytes = ptr(*ev.TotalBytes)
	}
	if ev.BytesPerSecond != nil {
		d.Task.BytesPerSecond = ptr(*ev.BytesPerSecond)
	} else if ev.Stage != "" && !slices.Contains([]string{"downloading", "downloading_runtime", "downloading_model"}, ev.Stage) {
		d.Task.BytesPerSecond = nil
	}
	if ev.DownloadedBytes != nil || ev.TotalBytes != nil || ev.BytesPerSecond != nil || ev.Percent != nil {
		d.Task.ProgressReason = nil
	}
	if ev.Step != nil {
		d.Task.Step = ptr(*ev.Step)
	}
	if ev.StepTotal != nil {
		d.Task.StepTotal = ptr(*ev.StepTotal)
	}
	if ev.Percent != nil {
		d.Task.Percent = ptr(*ev.Percent)
	}
	if ev.Detail != nil && strings.TrimSpace(*ev.Detail) != "" {
		d.Task.Detail = ptr(strings.TrimSpace(*ev.Detail))
	}
	if d.Task.FileName == nil {
		if name, _, ok := findActivePartFile(d.Task.OutDir); ok {
			d.Task.FileName = ptr(name)
		}
	}
	advanceDownloadProgress(&d.Task, prev)
	payload := map[string]any{
		"task_id": d.Task.TaskId, "stage": d.Task.Stage, "downloaded_bytes": d.Task.DownloadedBytes,
		"total_bytes": d.Task.TotalBytes, "bytes_per_second": d.Task.BytesPerSecond, "utc": now(),
	}
	for k, v := range map[string]*int{"step": d.Task.Step, "step_total": d.Task.StepTotal} {
		if v != nil {
			payload[k] = *v
		}
	}
	for k, v := range map[string]*float64{"percent": d.Task.Percent, "overall_percent": d.Task.OverallPercent} {
		if v != nil {
			payload[k] = *v
		}
	}
	if d.Task.StageStartedAt != "" {
		payload["stage_started_at"] = d.Task.StageStartedAt
	}
	if d.Task.Detail != nil {
		payload["detail"] = *d.Task.Detail
	}
	s.Bus.Publish("download.progress", payload)
}
