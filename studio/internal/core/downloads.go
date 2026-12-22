package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"math"
	"net/http"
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

const maxTerminalDownloads, overallProgressCap, prebuiltSetupShare = 50, 99.0, 0.35

var (
	ManagedEngineInstallStages = []string{"preparing_uv", "creating_venv", "installing_packages", "registering_engine"}
	VenvEngineUpdateStages     = []string{"preparing_uv", "installing_packages", "verifying_installation"}
	outputName                 = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	revision                   = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	repoOwner                  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	shortCommitSuffix          = regexp.MustCompile(`-[0-9a-f]{7,40}$`)
	nonSlugRun                 = regexp.MustCompile(`-[^A-Za-z0-9._-]+|[^A-Za-z0-9._-]+`)
)

type (
	downloadEntry struct {
		Task                           DownloadTask
		cancel                         context.CancelFunc
		tokenEnv, retryOf, dataDir     string
		expectedSHA256                 string
		resume, commitSealed           bool
		polystrata                     *PolystrataSetupRequest
		polystrataModel, followUpModel *PolystrataModelRequest
		strata                         *StrataSetupRequest
		replacedEngine                 *replacedEngineTarget
	}
	downloadRetrySpec struct {
		retryOf, prevOutName, prevOutDir, displayName, dataDir, modelSource string
		totalBytes                                                          *int64
	}
	transferProgressLine struct {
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
)

// Shared helpers used across core files.
func readJSONFile(p string, dst any) bool {
	raw, err := os.ReadFile(p)
	return err == nil && json.Unmarshal(raw, dst) == nil
}
func readBoundedJSONFile(p string, n int64, dst any) bool {
	raw, ok := readRegularBoundedFile(p, n)
	return ok && json.Unmarshal(raw, dst) == nil
}
func decodeJSONVia(src, dst any) bool {
	raw, err := json.Marshal(src)
	return err == nil && json.Unmarshal(raw, dst) == nil
}
func putOptPtr[T any](m map[string]any, k string, p *T) {
	if p != nil {
		m[k] = *p
	}
}
func httpGetBounded(ctx context.Context, client *http.Client, rawURL, accept, ua string, maxBytes int64) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || int64(len(body)) > maxBytes {
		return resp.StatusCode, nil, cmp.Or(err, fmt.Errorf("response body exceeds %d bytes", maxBytes))
	}
	return resp.StatusCode, body, nil
}
func (s *Service) finishDownloadTaskLocked(d *downloadEntry, state string, apiErr *ApiError) bool {
	d.Task.FinishedAt, d.Task.BytesPerSecond, d.Task.State, d.Task.Error = ptr(now()), nil, state, apiErr
	if state == "done" {
		d.Task.Stage = ""
		advanceDownloadProgress(&d.Task, d.Task)
	}
	s.pruneTerminalDownloadsLocked()
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	return state == "done"
}
func (s *Service) refreshAfterEngineChange(pub bool) {
	s.VerifyEngines()
	_ = s.RefreshAssets()
	if pub {
		s.publishEngineUpdatesEvent(false)
	}
}

func IsManagedEngineInstallTask(t DownloadTask) bool {
	_, ok := managedEngineRequestFromTask(t)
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
func hasModelFileExt(s string) bool {
	return strings.HasSuffix(s, ".gguf") || strings.HasSuffix(s, ".ninfer")
}
func retryTaskID(r *downloadRetrySpec) string { return cmp.Or(r, &downloadRetrySpec{}).retryOf }

func parseModelURL(raw string, pinned bool) (mode, ref string, ok bool) {
	u, err := url.Parse(raw)
	if raw == "" || strings.Contains(raw, "#") || !isPrintableASCII(raw) || err != nil || u.Scheme != "https" || u.User != nil || strings.Contains(u.Host, "@") || u.Fragment != "" {
		return "", "", false
	}
	host := pickStr(pinned, u.Host, strings.ToLower(u.Host))
	if (pinned && ((host != "huggingface.co" && host != "modelscope.cn") || u.RawQuery != "")) || (!pinned && (!slices.Contains([]string{"huggingface.co", "hf-mirror.com", "modelscope.cn"}, host) || (strings.Contains(raw, "?") && u.RawQuery != "download=true" && u.RawQuery != "download=1"))) {
		return "", "", false
	}
	p := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	for i, part := range p {
		if d, err := url.PathUnescape(part); err != nil || part == "" || part == "." || part == ".." || d == "" || d == "." || d == ".." || strings.TrimSpace(d) != d || strings.ContainsFunc(d, func(r rune) bool { return r < 32 || r >= 127 || strings.ContainsRune("/\\:", r) }) {
			return "", "", false
		} else {
			p[i] = d
		}
	}
	var owner, repo string
	var files []string
	switch {
	case len(p) < 4:
		return "", "", false
	case !pinned && host == "modelscope.cn" && p[0] == "models" && len(p) >= 5 && slices.Contains([]string{"blob", "resolve", "tree"}, p[3]):
		owner, repo, mode, ref, files = p[1], p[2], p[3], p[4], p[5:]
	case !pinned && host == "modelscope.cn" && p[0] == "models" && len(p) >= 7 && p[3] == "file" && p[4] == "view":
		owner, repo, mode, ref, files = p[1], p[2], "blob", p[5], p[6:]
	case p[2] == "tree", len(p) >= 5 && (p[2] == "blob" || (!pinned && p[2] == "resolve")):
		owner, repo, mode, ref, files = p[0], p[1], p[2], p[3], p[4:]
	default:
		return "", "", false
	}
	if !repoOwner.MatchString(owner) || !repoOwner.MatchString(repo) || !pick(pinned, revision.MatchString(ref), ref != "" && !strings.Contains(ref, "..") && isPrintableASCII(ref)) {
		return "", "", false
	}
	if mode == "tree" {
		ok = len(files) == 0 || !hasModelFileExt(pickStr(pinned, files[len(files)-1], strings.ToLower(files[len(files)-1])))
	} else if len(files) > 0 {
		last := files[len(files)-1]
		ok = pick(pinned, hasModelFileExt(last), (strings.HasSuffix(last, ".ninfer") && len(last) > 7) || (strings.HasSuffix(last, ".gguf") && len(last) > 5))
	}
	return mode, pickStr(ok, ref, ""), ok
}
func validSource(s string) bool { m, _, ok := parseModelURL(s, true); return ok && m == "blob" }
func validDirectorySource(s string) bool {
	m, _, ok := parseModelURL(s, true)
	return ok && m == "tree"
}
func PinnedSourceRevision(s string) string { _, r, _ := parseModelURL(s, true); return r }
func IsResolvableModelURL(s string) bool   { _, _, ok := parseModelURL(s, false); return ok }
func IsSupportedModelURL(s string) bool {
	_, _, ok := parseModelURL(s, true)
	return ok || IsResolvableModelURL(s)
}

func urlSourceBaseName(kind, sourceURL string) string {
	u, err := url.Parse(strings.TrimSpace(sourceURL))
	if err != nil || u.Path == "" {
		return ""
	}
	if p := strings.Split(strings.Trim(u.Path, "/"), "/"); kind == "model" && len(p) >= 5 && p[0] == "models" && p[3] == "tree" {
		return pickStr(len(p) > 5, p[len(p)-1], p[2])
	} else if kind == "model" && len(p) >= 4 && p[2] == "tree" {
		return pickStr(len(p) > 4, p[len(p)-1], p[1])
	}
	base := path.Base(u.Path)
	if d, err := url.PathUnescape(base); err == nil && d != "" {
		base = d
	}
	return pickStr(base == "" || base == "." || base == "/", "", base)
}
func SuggestDownloadSlug(kind, sourceURL string) string {
	fb, base := pickStr(kind == "engine", "engine", "model"), urlSourceBaseName(kind, sourceURL)
	if base == "" {
		return fb
	}
	for _, ext := range pick(kind == "model", []string{".gguf", ".ninfer"}, []string{".tar.gz", ".tgz", ".zip", ".exe"}) {
		if strings.HasSuffix(strings.ToLower(base), ext) {
			base = base[:len(base)-len(ext)]
			break
		}
	}
	if idx := strings.Index(strings.ToLower(base), "-bin-"); kind != "model" && idx > 0 {
		base = shortCommitSuffix.ReplaceAllString(base[:idx], "")
	}
	slug := strings.Trim(nonSlugRun.ReplaceAllString(base, "-"), ".-")
	slug = strings.TrimRight(slug[:min(len(slug), 64)], ".-")
	return pickStr(ValidDownloadName(slug), slug, fb)
}
func ResolveDownloadDisplayName(kind, sourceURL string) string {
	if entry, ok := CatalogEntryByURL(sourceURL); ok {
		return entry.DisplayName()
	}
	return cmp.Or(urlSourceBaseName(kind, sourceURL), l10n.TR(pickStr(kind == "engine", "core.download.kind.engine", "core.download.kind.model")))
}
func (s *Service) ResolveModelURL(ctx context.Context, rawURL, tokenEnv string) (inferyard.ModelResolve, *ApiError) {
	proxy := s.downloadProxy()
	if !IsResolvableModelURL(rawURL) || (tokenEnv != "" && !envName.MatchString(tokenEnv)) || (proxy != "" && !ValidateDownloadProxy(proxy)) {
		return inferyard.ModelResolve{}, Err("invalid_request")
	}
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.ModelResolve{}, Err("cancelled")
	}
	opts := provisioning.ModelResolveOptions{URL: rawURL, TokenEnv: tokenEnv, ProxyOrigin: proxy, HFEndpoint: s.hfEndpointOverride(), Kind: pickStr(strings.Contains(rawURL, "/tree/"), "directory", "")}
	resolved, err := runTrackedExec(s, ctx, func(c context.Context) (provisioning.ModelResolve, error) { return resolveModelURL(c, opts) })
	if err != nil {
		apiErr, _ := provisioningErrorToAPI(ctx, err)
		return inferyard.ModelResolve{}, apiErr
	}
	return pick(resolved.Validate() == nil, resolved, inferyard.ModelResolve{}), pick(resolved.Validate() == nil, (*ApiError)(nil), Err("internal_error"))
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
		if ex, ok := func() (DownloadTask, bool) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.activeDownloadMatchLocked("", "model", root, req.SourceUrl, "")
		}(); ok {
			return ex, nil
		}
	}
	resolved, apiErr := s.ResolveModelURL(ctx, req.SourceUrl, tokenEnv)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	orig := req.SourceUrl
	req.SourceUrl = resolved.PinnedURL
	return s.createModelDownload(req, orig, tokenEnv)
}
func catalogTotalBytes(sourceURL string) *int64 {
	entry, ok := CatalogEntryByURL(sourceURL)
	if !ok || entry.Bytes <= 0 {
		return nil
	}
	total := entry.Bytes
	for _, rt := range entry.AllRuntimeArchives() {
		total += max(int64(0), rt.Bytes)
	}
	return ptr(total)
}
func (s *Service) downloadRoot(kind string, u UserSettings) (string, *ApiError) {
	if kind != "engine" && kind != "polystrata" && kind != ManagedStrataInstallMode {
		if m := s.modelsRoot(u); m == nil {
			return "", Conflict("settings_incomplete")
		} else {
			return *m, pick(os.MkdirAll(*m, 0700) != nil, Err("internal_error"), (*ApiError)(nil))
		}
	}
	if s.paths == nil && str(u.WorkspaceRoot) == "" {
		return "", Conflict("settings_incomplete")
	}
	root, err := Resolve(pickStr(s.paths != nil, cmp.Or(s.paths, &BoundPaths{}).Engines, str(u.WorkspaceRoot)), pickStr(s.paths != nil, cmp.Or(s.paths, &BoundPaths{}).Engines, "engines"))
	if err != nil {
		return "", Err("invalid_request")
	}
	if os.MkdirAll(root, 0755) != nil {
		return root, Err("internal_error")
	}
	return root, nil
}
func (s *Service) prepareDownloadEnv(kind string) (UserSettings, string, *ApiError) {
	u := s.userSettings()
	root, apiErr := s.downloadRoot(kind, u)
	return u, root, apiErr
}
func (s *Service) pruneTerminalDownloadsLocked() {
	for i, term := len(s.downloads)-1, 0; len(s.downloads) > maxTerminalDownloads && i >= 0; i-- {
		if d := s.downloads[i]; d == nil || (d.Task.State != "downloading" && func() bool { term++; return term > maxTerminalDownloads }()) {
			s.downloads[i] = nil
		}
	}
	s.downloads = slices.DeleteFunc(s.downloads, func(d *downloadEntry) bool { return d == nil })
}
func (s *Service) retryEntryLocked(taskID string) (*downloadEntry, *ApiError) {
	for _, d := range s.downloads {
		if d.Task.TaskId == taskID {
			ok := d.Task.State == "failed" || d.Task.State == "cancelled"
			return pick(ok, d, (*downloadEntry)(nil)), pick(ok, (*ApiError)(nil), Conflict("invalid_state"))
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
	if d, err := s.retryEntryLocked(retry.retryOf); err != nil || d.Task.TaskId == retry.retryOf {
		return DownloadTask{}, err
	} else {
		return clone(d.Task), nil
	}
}
func (s *Service) registerDownloadLocked(d *downloadEntry) DownloadTask {
	advanceDownloadProgress(&d.Task, d.Task)
	if d.retryOf != "" {
		s.downloads = slices.DeleteFunc(s.downloads, func(o *downloadEntry) bool {
			return o.Task.TaskId == d.retryOf && (o.Task.State == "failed" || o.Task.State == "cancelled")
		})
	}
	s.downloads = append(s.downloads, d)
	s.pruneTerminalDownloadsLocked()
	snap := clone(d.Task)
	s.Bus.Publish("download.state", map[string]any{"task": snap})
	return snap
}
func (s *Service) resolveManagedDataDir(u UserSettings, explicit, outDir, modelsSubdir, fallbackSubdir string) string {
	if t := strings.TrimSpace(explicit); t != "" {
		return t
	}
	if m := s.modelsRoot(u); m != nil && strings.TrimSpace(*m) != "" {
		return filepath.Join(*m, modelsSubdir)
	}
	return filepath.Join(filepath.Dir(outDir), fallbackSubdir)
}
func (s *Service) activeDownloadMatchLocked(retryOf, kind, root, sourceURL, requestedSource string) (DownloadTask, bool) {
	for _, d := range s.downloads {
		if _, err := Resolve(root, d.Task.OutDir); d.Task.State != "downloading" || (root != "" && (!filepath.IsAbs(d.Task.OutDir) || err != nil)) {
			continue
		}
		if (retryOf != "" && d.retryOf == retryOf) || (d.Task.Kind == kind && ((sourceURL != "" && (d.Task.SourceUrl == sourceURL || d.Task.RequestedSourceUrl == sourceURL)) || (requestedSource != "" && (d.Task.SourceUrl == requestedSource || d.Task.RequestedSourceUrl == requestedSource)))) {
			return clone(d.Task), true
		}
	}
	return DownloadTask{}, false
}
func (s *Service) downloadOutputLocked(root, explicit, base string) (string, string, *ApiError) {
	auto := explicit == ""
	if base = pickStr(auto, base, explicit); !ValidDownloadName(base) {
		return "", "", Err("invalid_request")
	}
	for n := 1; n <= 1000; n++ {
		name := pickStr(n == 1, base, fmt.Sprintf("%s-%d", base, n))
		p, err := Resolve(root, name)
		if err != nil {
			return "", "", Err("invalid_request")
		}
		if _, lerr := os.Lstat(p); lerr != nil && !os.IsNotExist(lerr) {
			return "", "", Err("internal_error")
		} else if lerr != nil && !slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool { return d.Task.State == "downloading" && d.Task.OutDir == p }) {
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
	entries, rErr := os.ReadDir(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || rErr != nil {
		return false, 0
	}
	var total int64
	for _, e := range entries {
		if st, err := os.Lstat(filepath.Join(dir, e.Name())); !strings.HasSuffix(e.Name(), ".part") || err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return false, 0
		} else if !strings.HasSuffix(e.Name(), ".json.part") {
			total += st.Size()
		}
	}
	return true, total
}
func (s *Service) resolveOutputWithRetryLocked(root, kind string, u UserSettings, sourceURL, reqOutName, base string, retry *downloadRetrySpec) (string, string, bool, int64, *ApiError) {
	if retry != nil && retry.prevOutDir != "" && ValidDownloadName(retry.prevOutName) {
		if prev, err := Resolve(root, retry.prevOutDir); err == nil && !slices.ContainsFunc(s.downloads, func(o *downloadEntry) bool { return o.Task.OutDir == prev && o.Task.State == "downloading" }) {
			hasDone := slices.ContainsFunc(s.downloads, func(o *downloadEntry) bool { return o.Task.OutDir == prev && o.Task.State == "done" })
			canReuse, partBytes := false, int64(0)
			if kind == "polystrata" {
				_, lerr := os.Lstat(prev)
				canReuse = pick(hasDone, isManagedPolystrataDir(root, u, prev, sourceURL), os.IsNotExist(lerr) || isNonSymlinkDir(prev))
			} else if !hasDone {
				canReuse, partBytes = inspectResumeDirectory(prev)
			}
			if canReuse {
				return retry.prevOutName, prev, true, partBytes, nil
			}
		}
	}
	outName, outDir, failure := s.downloadOutputLocked(root, reqOutName, base)
	return outName, outDir, false, 0, failure
}
func (s *Service) RetryDownload(taskID string) (DownloadTask, *ApiError) {
	s.mu.Lock()
	orig, err := s.retryEntryLocked(taskID)
	if err != nil || orig.Task.TaskId != taskID {
		snap := pick(err == nil && orig != nil, clone(cmp.Or(orig, &downloadEntry{}).Task), DownloadTask{})
		s.mu.Unlock()
		return snap, err
	}
	if apiErr := s.admitDownloadLocked(); apiErr != nil {
		s.mu.Unlock()
		return DownloadTask{}, apiErr
	}
	task, strata, ps, psModel, followUp, tokenEnv, expectedSHA, replaced := clone(orig.Task), clone(orig.strata), clone(orig.polystrata), clone(orig.polystrataModel), clone(orig.followUpModel), orig.tokenEnv, orig.expectedSHA256, orig.replacedEngine
	retry := &downloadRetrySpec{retryOf: taskID, prevOutName: task.OutName, prevOutDir: task.OutDir, displayName: task.DisplayName, totalBytes: task.TotalBytes, dataDir: orig.dataDir, modelSource: strings.TrimSpace(task.ModelSource)}
	s.mu.Unlock()
	switch task.Kind {
	case ManagedStrataInstallMode:
		return s.createStrataSetup(*cmp.Or(strata, &StrataSetupRequest{}), replaced, retry)
	case "polystrata_model":
		if psModel == nil {
			return DownloadTask{}, Err("invalid_request")
		}
		return s.createPolystrataModelAcquireWithRetry(*psModel, retry)
	case "polystrata":
		req := PolystrataSetupRequest{Source: task.SourceUrl}
		if ps != nil {
			req, retry.modelSource = *ps, cmp.Or(retry.modelSource, strings.TrimSpace(ps.ModelSource))
		}
		return s.createPolystrataSetupWithRetry(req, "", replaced, followUp, retry)
	case "engine":
		if managedReq, ok := managedEngineRequestFromTask(task); ok {
			return s.createManagedEngineInstallWithRetry(s.ctx, managedReq, retry)
		}
		return s.startTransferDownload("engine", task.SourceUrl, "", "", "", task.DisplayName, "", 0, expectedSHA, replaced, retry, s.downloadEngine)
	default:
		return s.startTransferDownload("model", task.SourceUrl, task.RequestedSourceUrl, "", "", "", tokenEnv, 0, "", nil, retry, s.download)
	}
}
func (s *Service) Downloads() []DownloadTask {
	return withMu(&s.mu, func() []DownloadTask {
		out := make([]DownloadTask, len(s.downloads))
		for i, d := range s.downloads {
			out[len(s.downloads)-1-i] = clone(d.Task)
		}
		return out
	})
}
func (s *Service) CancelDownload(id string) (DownloadTask, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.downloads, func(d *downloadEntry) bool { return d.Task.TaskId == id }); i < 0 {
		return DownloadTask{}, Err("not_found")
	} else if d := s.downloads[i]; d.Task.State != "downloading" || d.commitSealed {
		return DownloadTask{}, Conflict("invalid_state")
	} else {
		d.cancel()
		return clone(d.Task), nil
	}
}
func (s *Service) sealDownloadCommit(ctx context.Context, d *downloadEntry) bool {
	if d == nil {
		return ctx == nil || ctx.Err() == nil
	}
	return withMu(&s.mu, func() bool {
		ok := (ctx == nil || ctx.Err() == nil) && d.Task.State == "downloading"
		d.commitSealed = d.commitSealed || ok
		return ok
	})
}

func (s *Service) CreateModelDownload(r CreateDownloadRequest, tok string) (DownloadTask, *ApiError) {
	return s.createModelDownload(r, "", tok)
}
func (s *Service) createModelDownload(r CreateDownloadRequest, reqSrc, tok string) (DownloadTask, *ApiError) {
	return s.startTransferDownload("model", r.SourceUrl, reqSrc, r.OutName, "", "", tok, 0, "", nil, nil, s.download)
}
func (s *Service) CreateEngineDownload(src, out string) (DownloadTask, *ApiError) {
	return s.createEngineDownloadTask(src, out, "", "", 0, "", nil)
}
func (s *Service) createEngineDownloadTask(src, out, base, name string, bytes int64, expectedSHA256 string, rep *replacedEngineTarget) (DownloadTask, *ApiError) {
	return s.startTransferDownload("engine", src, "", out, base, name, "", bytes, expectedSHA256, rep, nil, s.downloadEngine)
}
func (s *Service) startTransferDownload(kind, sourceURL, reqSource, reqOutName, preferredBase, displayName, tokenEnv string, knownBytes int64, expectedSHA256 string, replaced *replacedEngineTarget, retry *downloadRetrySpec, run func(context.Context, *downloadEntry)) (DownloadTask, *ApiError) {
	if (reqOutName != "" && !ValidDownloadName(reqOutName)) || (kind == "engine" && !validEngineSource(sourceURL)) || (kind == "model" && ((!validSource(sourceURL) && !validDirectorySource(sourceURL)) || (tokenEnv != "" && !envName.MatchString(tokenEnv)))) {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, apiErr := s.prepareDownloadEnv(kind)
	if apiErr != nil {
		return DownloadTask{}, apiErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	retryOf := retryTaskID(retry)
	if retry != nil || reqOutName == "" {
		if existing, found := s.activeDownloadMatchLocked(retryOf, kind, root, sourceURL, pickStr(retry == nil, reqSource, "")); found {
			return existing, nil
		}
	}
	outName, dir, resume, partBytes, failure := s.resolveOutputWithRetryLocked(root, kind, u, sourceURL, reqOutName, pickStr(preferredBase != "" && ValidDownloadName(preferredBase), preferredBase, SuggestDownloadSlug(kind, sourceURL)), retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	totalBytes := catalogTotalBytes(sourceURL)
	if retry != nil {
		displayName, totalBytes = cmp.Or(displayName, retry.displayName), cmp.Or(cloneValPtr(retry.totalBytes), totalBytes)
	}
	totalBytes = cmp.Or(totalBytes, pick(knownBytes > 0, ptr(knownBytes), (*int64)(nil)))
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{Task: DownloadTask{Kind: kind, DisplayName: cmp.Or(strings.TrimSpace(displayName), ResolveDownloadDisplayName(kind, sourceURL)), TaskId: uuid(), State: "downloading", SourceUrl: sourceURL, RequestedSourceUrl: reqSource, OutName: outName, OutDir: dir, DownloadedBytes: partBytes, TotalBytes: totalBytes, StartedAt: now(), ProgressReason: pick(kind == "engine" && partBytes == 0, ptr("engine_transfer_progress_unavailable"), (*string)(nil))}, cancel: cancel, tokenEnv: tokenEnv, expectedSHA256: strings.TrimSpace(expectedSHA256), resume: resume, retryOf: retryOf, replacedEngine: replaced}
	snap := s.registerDownloadLocked(d)
	go run(ctx, d)
	return snap, nil
}
func findActivePartFile(dir string) (string, int64, bool) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".part") && !strings.HasSuffix(n, ".json.part") {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				return n, info.Size(), true
			}
		}
	}
	return "", 0, false
}
func (s *Service) finishTransferResult(ctx context.Context, d *downloadEntry, runErr error, ok, unseal bool, applyDone func()) bool {
	state, apiErr := pickStr(isProvisioningCancelled(ctx, runErr), "cancelled", pickStr(runErr == nil && ok, "done", "failed")), (*ApiError)(nil)
	if state == "failed" {
		apiErr = Err("internal_error")
		if runErr != nil {
			apiErr, _ = provisioningErrorToAPI(ctx, runErr)
		}
	}
	return withMu(&s.mu, func() bool {
		d.commitSealed = d.commitSealed && !unseal
		if state == "done" {
			applyDone()
		}
		return s.finishDownloadTaskLocked(d, state, apiErr)
	})
}
func (s *Service) download(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	var streamSeen atomic.Bool
	done, details, runErr := make(chan struct{}), map[string]any(nil), error(nil)
	go func() {
		opts := provisioning.ModelAcquireOptions{Source: d.Task.SourceUrl, OutDir: d.Task.OutDir, Kind: pickStr(validDirectorySource(d.Task.SourceUrl), "directory", "auto"), TokenEnv: d.tokenEnv, ProxyOrigin: s.downloadProxy(), Resume: d.resume, RequirePinned: true, OnProgress: s.newTransferProgressCallback(d, &streamSeen), HFEndpoint: s.hfEndpointOverride()}
		details, runErr = runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) { return acquireModel(c, opts) })
		close(done)
	}()
	ticker, winT, winN := time.NewTicker(time.Second), []time.Time(nil), []int64(nil)
	defer ticker.Stop()
	pollPart := func() {
		name, size, ok := findActivePartFile(d.Task.OutDir)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if streamSeen.Load() {
			d.Task.FileName = cmp.Or(d.Task.FileName, ptr(name))
			return
		}
		at := time.Now()
		winT, winN = append(winT, at), append(winN, size)
		winT, winN = winT[max(0, len(winT)-5):], winN[max(0, len(winN)-5):]
		dt := at.Sub(winT[0]).Seconds()
		rate := pick(len(winT) > 1 && size >= winN[0] && dt > 0, ptr(float64(size-winN[0])/max(dt, 1e-9)), (*float64)(nil))
		d.Task.FileName, d.Task.DownloadedBytes, d.Task.BytesPerSecond = ptr(name), size, rate
		s.Bus.Publish("download.progress", map[string]any{"task_id": d.Task.TaskId, "downloaded_bytes": size, "total_bytes": d.Task.TotalBytes, "bytes_per_second": rate, "utc": now()})
	}
	for {
		select {
		case <-ticker.C:
			pollPart()
		case <-done:
			pollPart()
			var res DownloadResult
			ok := runErr == nil && ((details != nil && decodeJSONVia(details, &res) && res.Sha256 != "") || readJSONFile(filepath.Join(d.Task.OutDir, "source.json"), &res)) && res.Bytes >= 0 && len(res.Sha256) == 64
			if s.finishTransferResult(ctx, d, runErr, ok, false, func() { d.Task.Result, d.Task.DownloadedBytes = &res, res.Bytes }) {
				_ = s.RefreshAssets()
			}
			return
		}
	}
}
func resolveEnginePrepareOptions(sourceURL, expectedSHA256 string) (sha256Hex, profile string, runtimes []provisioning.RuntimeSourceSpec) {
	sha256Hex = strings.TrimSpace(expectedSHA256)
	cat := enginecatalog.Active()
	if _, _, build, ok := cat.BuildByURL(sourceURL); ok {
		if art, hasArt := build.PrimaryArtifact(); hasArt {
			sha256Hex = cmp.Or(strings.TrimSpace(art.SHA256), sha256Hex)
		}
		profile = strings.TrimSpace(build.Profile)
		for _, rt := range cat.RuntimesForBuild(build) {
			runtimes = append(runtimes, provisioning.RuntimeSourceSpec{URL: rt.URL, ExpectedSHA256: rt.SHA256})
		}
		return sha256Hex, profile, runtimes
	}
	if art, ok := cat.ArtifactByURL(sourceURL); ok {
		sha256Hex = cmp.Or(strings.TrimSpace(art.SHA256), sha256Hex)
	}
	if entry, ok := CatalogEntryByURL(sourceURL); ok {
		sha256Hex = cmp.Or(sha256Hex, strings.TrimSpace(entry.SHA256))
		profile = cmp.Or(profile, strings.TrimSpace(entry.Profile))
		for _, rt := range entry.AllRuntimeArchives() {
			runtimes = append(runtimes, provisioning.RuntimeSourceSpec{URL: rt.URL, ExpectedSHA256: rt.SHA256})
		}
	}
	return sha256Hex, profile, runtimes
}
func (s *Service) downloadEngine(ctx context.Context, d *downloadEntry) {
	defer d.cancel()
	if d.Task.ProgressReason != nil {
		s.Bus.Publish("download.progress", map[string]any{"task_id": d.Task.TaskId, "downloaded_bytes": nil, "bytes_per_second": nil, "total_bytes": d.Task.TotalBytes, "progress_reason": d.Task.ProgressReason, "utc": now()})
	}
	opts := provisioning.EnginePrepareOptions{Source: d.Task.SourceUrl, OutDir: d.Task.OutDir, ProxyOrigin: s.downloadProxy(), Resume: d.resume, OnProgress: s.newTransferProgressCallback(d, nil)}
	opts.ExpectedSHA256, opts.Profile, opts.RuntimeSources = resolveEnginePrepareOptions(d.Task.SourceUrl, d.expectedSHA256)
	details, prepErr := runTrackedExec(s, ctx, func(c context.Context) (map[string]any, error) { return prepareEngine(c, opts) })
	var pd struct {
		Engine, Sha256 string
		Bytes          int64
	}
	sealed := false
	if prepErr == nil && ctx.Err() == nil && details != nil && decodeJSONVia(details, &pd) && pd.Engine != "" && pd.Bytes >= 0 && len(pd.Sha256) == 64 && writeManagedEngineReceipt(d.Task.OutDir, managedBinaryReceipt(d.Task.SourceUrl)) == nil {
		if !s.sealDownloadCommit(ctx, d) {
			if ctx.Err() == nil {
				return
			}
		} else {
			sealed = true
			s.cleanupReplacedManagedBinaryEngine(d.replacedEngine, d.Task.OutDir)
		}
	} else {
		pd.Engine = ""
	}
	if s.finishTransferResult(ctx, d, prepErr, pd.Engine != "", sealed, func() {
		d.Task.EnginePath, d.Task.Result = ptr(pd.Engine), &DownloadResult{Bytes: pd.Bytes, Sha256: pd.Sha256}
	}) {
		go s.refreshAfterEngineChange(true)
	}
}
func downloadPhaseWeights(task DownloadTask) []float64 {
	if task.Kind == "engine" {
		return pick(IsManagedEngineInstallTask(task), []float64{10, 10, 70, 10}, nil)
	}
	return map[string][]float64{"polystrata": {5, 40, 45, 10}, ManagedStrataInstallMode: {5, 45, 40, 10}, "polystrata_model": {5, 85, 10}, "engine_update": {5, 80, 15}}[task.Kind]
}
func downloadPhaseIndex(task DownloadTask, n int) int {
	if task.Step != nil && *task.Step >= 1 && *task.Step <= n && (task.StepTotal == nil || *task.StepTotal == n) {
		return *task.Step - 1
	}
	return min(max(map[string]int{"downloading_runtime": 1, "extracting": 1, "creating_venv": 1, "upgrading": 1, "setup_engine": pick(task.Kind == "engine_update", 1, 2), "installing_packages": pick(task.Kind == "engine_update", 1, 2), "downloading_model": pick(task.Kind == "polystrata_model", 1, 3), "verifying": n - 1, "verifying_installation": n - 1, "registering_engine": n - 1}[task.Stage], 0), n-1)
}
func advanceDownloadProgress(task *DownloadTask, prev DownloadTask) {
	prevW, w := downloadPhaseWeights(prev), downloadPhaseWeights(*task)
	if task.State == "downloading" && ((prevW != nil) != (w != nil) || (w != nil && downloadPhaseIndex(prev, len(prevW)) != downloadPhaseIndex(*task, len(w))) || (w == nil && prev.Stage != task.Stage)) {
		task.setupBytesSeen, task.StageStartedAt = false, now()
	} else if task.State == "downloading" && task.StageStartedAt == "" {
		task.StageStartedAt = now()
	}
	if w == nil || (task.State != "done" && task.State != "downloading") {
		return
	}
	if task.State == "done" {
		task.OverallPercent = ptr(100.0)
		return
	}
	idx, base, total := downloadPhaseIndex(*task, len(w)), 0.0, 0.0
	for i, v := range w {
		base, total = base+pick(i < idx, v, 0.0), total+v
	}
	pct := pick(task.Percent != nil && !math.IsNaN(*cmp.Or(task.Percent, new(float64))) && !math.IsInf(*cmp.Or(task.Percent, new(float64)), 0), ptr(min(1, max(0, *cmp.Or(task.Percent, new(float64))/100))), (*float64)(nil))
	bytes := pick(task.TotalBytes != nil && *cmp.Or(task.TotalBytes, new(int64)) > 0, ptr(min(1, max(0, float64(task.DownloadedBytes)/float64(max(*cmp.Or(task.TotalBytes, new(int64)), 1))))), (*float64)(nil))
	frac := *cmp.Or(pct, bytes, ptr(0.0))
	if task.Stage == "setup_engine" {
		if pct == nil && bytes != nil {
			task.setupBytesSeen, frac = true, prebuiltSetupShare**bytes
		} else if pct != nil {
			floor := pick(task.setupBytesSeen, prebuiltSetupShare, 0.0)
			frac = floor + (1-floor)**pct
		} else {
			frac = 0
		}
	}
	if overall := math.Round(min(overallProgressCap, 100*(base+w[idx]*frac)/total)*100) / 100; task.OverallPercent == nil || overall > *task.OverallPercent {
		task.OverallPercent = ptr(overall)
	}
}
func (s *Service) applyTransferProgress(d *downloadEntry, ev transferProgressLine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.Task.State != "downloading" {
		return
	}
	prev, t := d.Task, &d.Task
	if t.Kind == "polystrata" || t.Kind == ManagedStrataInstallMode {
		if (ev.Stage != "" && ev.Stage != t.Stage) || (ev.Step != nil && (t.Step == nil || *ev.Step != *t.Step)) {
			t.Percent, t.TotalBytes, t.Detail, t.BytesPerSecond = nil, nil, nil, nil
		} else {
			if ev.TotalBytes == nil {
				t.TotalBytes, t.BytesPerSecond = nil, pick(ev.DownloadedBytes == nil || *cmp.Or(ev.DownloadedBytes, new(int64)) == 0, (*float64)(nil), t.BytesPerSecond)
			}
			if ev.Percent == nil && (strings.HasPrefix(strings.TrimSpace(str(ev.Detail)), "Step ") || (ev.Stage == "downloading_model" && ev.TotalBytes == nil)) {
				t.Percent = nil
			}
		}
	}
	t.Stage, t.DownloadedBytes, t.TotalBytes, t.Step, t.StepTotal, t.Percent, t.Detail = cmp.Or(ev.Stage, t.Stage), *cmp.Or(ev.DownloadedBytes, &t.DownloadedBytes), cmp.Or(cloneValPtr(ev.TotalBytes), t.TotalBytes), cmp.Or(cloneValPtr(ev.Step), t.Step), cmp.Or(cloneValPtr(ev.StepTotal), t.StepTotal), cmp.Or(cloneValPtr(ev.Percent), t.Percent), cmp.Or(optStrPtr(strings.TrimSpace(str(ev.Detail))), t.Detail)
	t.BytesPerSecond = pick(ev.BytesPerSecond != nil, cloneValPtr(ev.BytesPerSecond), pick(ev.Stage != "" && !slices.Contains([]string{"downloading", "downloading_runtime", "downloading_model"}, ev.Stage), (*float64)(nil), t.BytesPerSecond))
	if ev.DownloadedBytes != nil || ev.TotalBytes != nil || ev.BytesPerSecond != nil || ev.Percent != nil {
		t.ProgressReason = nil
	}
	if t.FileName == nil {
		name, _, _ := findActivePartFile(t.OutDir)
		t.FileName = optStrPtr(name)
	}
	advanceDownloadProgress(t, prev)
	payload := map[string]any{"task_id": t.TaskId, "stage": t.Stage, "downloaded_bytes": t.DownloadedBytes, "total_bytes": t.TotalBytes, "bytes_per_second": t.BytesPerSecond, "utc": now()}
	putOptPtr(payload, "step", t.Step)
	putOptPtr(payload, "step_total", t.StepTotal)
	putOptPtr(payload, "percent", t.Percent)
	putOptPtr(payload, "overall_percent", t.OverallPercent)
	putOptPtr(payload, "detail", t.Detail)
	putOptPtr(payload, "stage_started_at", optStrPtr(t.StageStartedAt))
	s.Bus.Publish("download.progress", payload)
}
func errWithMsg(code, msg string) *ApiError {
	e := Err(code)
	e.Message = msg
	return e
}
