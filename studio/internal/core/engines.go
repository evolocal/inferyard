package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const EngineCheckChecking, EngineCheckEligible, EngineCheckIneligible, EngineCheckUnknown = "checking", "eligible", "ineligible", "unknown"
const legacyEngineCheckTimeout = 75 * time.Second
const managedEngineDefinition, managedEngineReceiptName, managedEngineVenvInstallMode = provisioning.ManagedEngineDefinition, provisioning.ManagedEngineReceiptName, provisioning.ManagedVenvInstallMode

type (
	EngineEligibility struct {
		Family            string          `json:"family,omitempty"`
		DeclarationSHA256 *string         `json:"declaration_sha256,omitempty"`
		VerificationScope string          `json:"verification_scope,omitempty"`
		State             string          `json:"state"`
		Reason            string          `json:"reason"`
		Detail            string          `json:"detail,omitempty"`
		Version           string          `json:"version"`
		Release           string          `json:"release"`
		Modes             map[string]bool `json:"modes,omitempty"`
		Mode              string          `json:"mode,omitempty"`
	}
	EngineCheckOverview struct {
		Supported bool                         `json:"supported"`
		Checking  int                          `json:"checking"`
		Engines   map[string]EngineEligibility `json:"engines"`
	}
	engineCheckEntry struct {
		key      string
		verified bool
		failedAt time.Time
		result   EngineEligibility
	}
	engineCheckTarget struct {
		name, path, receipt, key, installation string
		generation                             uint64
		checkFn                                func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error)
	}
	OldEngineCleanupItem struct {
		Name, Path, FamilyID, Version, TrackKey, TargetPath, Fingerprint string
		ReclaimableBytes                                                 *int64
	}
	OldEngineCleanupPlan struct {
		FamilyID      string
		Items         []OldEngineCleanupItem
		TotalBytes    int64
		HasSizedItems bool
	}
	managedEngineReceipt struct {
		Definition  string `json:"definition"`
		Family      string `json:"family"`
		Version     string `json:"version"`
		ReleaseID   string `json:"release_id"`
		BuildID     string `json:"build_id"`
		InstallMode string `json:"install_mode"`
		SourceURL   string `json:"source_url"`
		InstalledAt string `json:"installed_at"`
	}
	ManagedEngineInstallRequest struct {
		Family         string `json:"family"`
		ReleaseID      string `json:"release_id"`
		BuildID        string `json:"build_id"`
		TargetPlatform string `json:"target_platform,omitempty"`
	}
	installLineSinkCtxKey     struct{}
	managedInstallDirResolver func(u UserSettings, paths *BoundPaths, rawPath, canonPath string) (string, bool)
)

var checkEngineMu sync.RWMutex
var checkEngine = engines.Check

func currentCheckEngine() func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
	checkEngineMu.RLock()
	defer checkEngineMu.RUnlock()
	return checkEngine
}
func SetTestCheckEngine(fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error)) func() {
	checkEngineMu.Lock()
	prev := checkEngine
	checkEngine = fn
	checkEngineMu.Unlock()
	return func() { checkEngineMu.Lock(); checkEngine = prev; checkEngineMu.Unlock() }
}
func libraryFingerprint(enginePath string) string {
	dir := filepath.Dir(enginePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	ext, recs := cmp.Or(map[string]string{"windows": ".dll", "linux": ".so"}[runtime.GOOS], ".dylib"), []string(nil)
	for _, e := range entries {
		if n := e.Name(); e.IsDir() || (ext == ".so" && !strings.Contains(n, ".so")) || (ext != ".so" && !strings.HasSuffix(strings.ToLower(n), ext)) {
			continue
		} else if e.Type()&os.ModeSymlink != 0 {
			p, extra := filepath.Join(dir, n), "|dangling"
			target, linkErr := os.Readlink(p)
			if info, err := os.Stat(p); err == nil {
				extra = fmt.Sprintf("|%d|%d", info.Size(), info.ModTime().UnixNano())
			}
			recs = append(recs, fmt.Sprintf("%s|link|%s|%v%s", n, target, linkErr, extra))
		} else if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			recs = append(recs, fmt.Sprintf("%s|%d|%d", n, info.Size(), info.ModTime().UnixNano()))
		}
	}
	slices.Sort(recs)
	return sha256HexString(strings.Join(recs, "\x00") + "\x00")[:16]
}
func runEngineCheckOpts(ctx context.Context, fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error), opts engines.CheckOptions) (inferyard.EngineCheck, *ApiError) {
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.EngineCheck{}, Err(pickStr(errors.Is(ctx.Err(), context.Canceled), "cancelled", "engine_check_error"))
	}
	execRes, err := fn(ctx, opts)
	if isContextCancelled(ctx, err) || err != nil || execRes == nil {
		cancelled := errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled)
		return inferyard.EngineCheck{}, Err(pickStr(cancelled, "cancelled", "engine_check_error"))
	}
	result, err := execRes.TypedResult()
	if err != nil {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	if code := map[int]string{inferyard.ExitBlocked: "cli_blocked", inferyard.ExitCancelled: "cancelled", inferyard.ExitToolError: "engine_check_error"}[execRes.ExitCode]; code != "" {
		e := Err(code)
		populateDirectExecutionError(e, result.Limitations, result.ErrorDetails)
		return result, e
	}
	return result, nil
}
func checkInstallationDirect(ctx context.Context, fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error), p string) (inferyard.EngineCheck, *ApiError) {
	res, err := runEngineCheckOpts(ctx, fn, engines.CheckOptions{InstallationPath: p})
	if err == nil && res.VerificationScope != "installation_runtime_closure_only" {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	if err == nil && !res.Eligible {
		res.Reason = ptr(pickStr(strings.HasPrefix(str(res.Reason), "local_engine_"), str(res.Reason), "local_engine_installation_ineligible"))
	}
	return res, err
}
func eligibleFromCheckResult(res inferyard.EngineCheck, inst bool) EngineEligibility {
	el := EngineEligibility{State: EngineCheckEligible, Version: str(res.ReportedVersion), Release: res.ExpectedRelease, Mode: str(res.Mode), Family: str(res.Family), DeclarationSHA256: pick(inst, res.DeclarationSHA256, (*string)(nil)), VerificationScope: pickStr(inst, "installation_runtime_closure_only", "")}
	if res.Modes != nil {
		el.Modes = map[string]bool{"cpu": res.Modes.CPU, "metal": res.Modes.Metal}
	}
	return el
}
func (s *Service) VerifyEngines() {
	if s.Closing() {
		return
	}
	entries, fn := s.registryEngines(), currentCheckEngine()
	targets, todo := make([]engineCheckTarget, 0, len(entries)), []engineCheckTarget(nil)
	for _, e := range entries {
		key := installationKey(e.installation)
		if e.installation == "" {
			stamp := "missing"
			if info, err := os.Stat(e.receipt); err == nil {
				stamp = fmt.Sprintf("%d|%d", info.ModTime().UnixNano(), info.Size())
			}
			key = fmt.Sprintf("%d|%s|%s|%s", e.modified.UnixNano(), libraryFingerprint(e.path), e.receipt, stamp)
		}
		targets = append(targets, engineCheckTarget{name: e.engine.Name, path: e.path, receipt: e.receipt, installation: e.installation, key: key, checkFn: fn})
	}
	s.checkMu.Lock()
	if s.checkCLI != "go" {
		s.resetEngineCheckCacheLocked("go")
	}
	for i := range targets {
		targets[i].generation = s.checkGeneration
		t := targets[i]
		if entry, ok := s.checks[t.path]; !s.checkInflight[t.path] && (!ok || entry.key != t.key || (!entry.verified && time.Since(entry.failedAt) >= s.checkRetry)) {
			s.checkInflight[t.path], todo = true, append(todo, t)
		}
	}
	s.checkNames, s.checkSupported = targets, true
	s.checkMu.Unlock()
	for _, t := range todo {
		if s.beginExec() {
			go func(target engineCheckTarget) { defer s.execWG.Done(); s.runEngineCheck(target) }(t)
		} else {
			s.checkMu.Lock()
			delete(s.checkInflight, t.path)
			s.checkMu.Unlock()
		}
	}
}
func (s *Service) runEngineCheck(t engineCheckTarget) {
	s.checkSem <- struct{}{}
	defer func() { <-s.checkSem }()
	if withMu(&s.checkMu, func() bool { return t.generation != s.checkGeneration }) {
		return
	}
	el, verified := EngineEligibility{State: EngineCheckUnknown, Reason: "runtime_receipt_missing"}, false
	if t.installation != "" || runtime.GOOS != "windows" || t.receipt != "" {
		ctx, cancel := context.WithTimeout(normalizeProgressCtx(s.ctx), pick(t.installation != "", installationCheckTimeout, legacyEngineCheckTimeout))
		fn, res, e := pick(t.checkFn != nil, t.checkFn, currentCheckEngine()), inferyard.EngineCheck{}, (*ApiError)(nil)
		if t.installation != "" {
			res, e = checkInstallationDirect(ctx, fn, t.installation)
		} else if res, e = runEngineCheckOpts(ctx, fn, pick(runtime.GOOS == "windows", engines.CheckOptions{RuntimeReceiptPath: t.receipt}, engines.CheckOptions{EnginePath: t.path})); e == nil && res.VerificationScope != "" {
			res, e = inferyard.EngineCheck{}, Err("engine_check_invalid_response")
		}
		cancel()
		if e == nil {
			verified, el = true, pick(res.Eligible, eligibleFromCheckResult(res, false), EngineEligibility{State: EngineCheckIneligible, Reason: str(res.Reason), Release: res.ExpectedRelease})
		} else {
			raw, _ := e.Details["detail"].(string)
			el = EngineEligibility{State: EngineCheckUnknown, Reason: pickStr(len(e.Limitations) > 0, append(e.Limitations, "")[0], e.Code), Detail: pickStr(raw != "", truncateUTF8Bytes(strings.Join(strings.Fields(sanitizeErrorDetail(raw)), " "), 200), "")}
		}
		if t.installation != "" {
			el.Family, el.DeclarationSHA256, el.VerificationScope = str(res.Family), res.DeclarationSHA256, "installation_runtime_closure_only"
		}
	}
	if withMu(&s.checkMu, func() bool {
		if t.generation != s.checkGeneration {
			return false
		}
		delete(s.checkInflight, t.path)
		s.checks[t.path] = engineCheckEntry{key: t.key, verified: verified, failedAt: pick(verified, time.Time{}, time.Now()), result: el}
		s.checkMutSeq.Add(1)
		return true
	}) {
		s.Bus.Publish("engine.check", map[string]any{"engine": t.name, "eligibility": el})
	}
}
func (s *Service) resetEngineCheckCacheLocked(cliKey string) {
	s.checkCLI, s.checks, s.checkInflight, s.checkSupported = cliKey, map[string]engineCheckEntry{}, map[string]bool{}, true
	s.checkGeneration++
	s.checkMutSeq.Add(1)
}
func (s *Service) captureCheckGeneration() (string, uint64) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if s.checkCLI == "" {
		s.checkCLI, s.checkSupported = "go", true
	} else if s.checkCLI != "go" {
		s.resetEngineCheckCacheLocked("go")
	}
	return "go", s.checkGeneration
}
func (s *Service) cacheInstallationCheck(cliKey string, generation uint64, p, key string, result inferyard.EngineCheck) {
	if result.Eligible {
		el := eligibleFromCheckResult(result, true)
		s.checkMu.Lock()
		if s.checkCLI == cliKey && s.checkGeneration == generation && !s.checkInflight[p] {
			mapPut(&s.checks, p, engineCheckEntry{key: key, verified: true, result: el})
			s.checkMutSeq.Add(1)
		}
		s.checkMu.Unlock()
	}
}
func (s *Service) pruneEngineCheckPaths(matches func(string) bool) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	before := len(s.checks)
	maps.DeleteFunc(s.checks, func(p string, _ engineCheckEntry) bool { return matches(p) })
	if len(s.checks) != before {
		s.checkMutSeq.Add(1)
	}
	maps.DeleteFunc(s.checkInflight, func(p string, _ bool) bool { return matches(p) })
	s.checkNames = slices.DeleteFunc(s.checkNames, func(t engineCheckTarget) bool { return matches(t.path) })
}
func (s *Service) EngineChecks() EngineCheckOverview {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	out := EngineCheckOverview{Supported: s.checkSupported, Engines: map[string]EngineEligibility{}}
	for _, n := range s.checkNames {
		entry, ok := s.checks[n.path]
		ch := (!ok || entry.key != n.key) && (s.checkInflight[n.path] || s.checkSupported)
		out.Engines[n.name] = pick(ok && entry.key == n.key, entry.result, pick(ch, EngineEligibility{State: EngineCheckChecking}, EngineEligibility{State: EngineCheckUnknown, Reason: "cli_outdated"}))
		out.Checking += pick(ch, 1, 0)
	}
	return out
}
func (s *Service) engineCheckStatesByPath() map[string]string {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	out := make(map[string]string, len(s.checks)+len(s.checkInflight))
	for p, entry := range s.checks {
		out[cleanOrCanonical(p)] = entry.result.State
	}
	for p, active := range s.checkInflight {
		if active {
			out[cleanOrCanonical(p)] = EngineCheckChecking
		}
	}
	return out
}
func EngineFamilyKey(f, n string) string {
	return cmp.Or(version.NormalizeCatalogFamilyID(f, n), strings.ToLower(strings.TrimSpace(f)), strings.ToLower(strings.TrimSpace(n)))
}
func EngineDefaultTrackKey(e EngineAsset) string {
	return pickStr(IsPrismLlamaEngine(e.Name, e.Version, e.Distribution), EngineFamilyKey(e.Family, e.Name)+":prism", EngineFamilyKey(e.Family, e.Name))
}
func EngineVariantLabel(e EngineAsset) string {
	return pickStr(IsPrismLlamaEngine(e.Name, e.Version, e.Distribution), "PrismML", "")
}
func cmpBoolTrueFirst(a, b bool) int { return pick(a == b, 0, pick(a, -1, 1)) }
func EngineDisplayVersion(eng EngineAsset) string {
	ver := strings.TrimSpace(eng.Version)
	if base, meta, ok := strings.Cut(ver, "+"); ok && EngineFamilyKey(eng.Family, eng.Name) == "vllm" && NormalizeComputeBackend(eng.Backend) == "metal" && strings.EqualFold(strings.TrimSpace(meta), "cpu") && strings.TrimSpace(base) != "" {
		return strings.TrimSpace(base)
	}
	if n, ok := version.ParseBuildVersion(ver); ok && IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution) && strings.HasPrefix(strings.ToLower(ver), "prism-") {
		return fmt.Sprintf("b%d", n)
	}
	return ver
}
func EngineDisambiguatorLabel(eng EngineAsset) string {
	raw := strings.TrimSpace(eng.Path)
	if raw == "" {
		return ""
	}
	clean := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
	base, dir := path.Base(clean), path.Base(path.Dir(clean))
	cand := strings.TrimSpace(pickStr(strings.EqualFold(base, "installation.json"), dir, pickStr(strings.HasSuffix(strings.ToLower(base), ".json"), strings.TrimSuffix(base, path.Ext(base)), pickStr(strings.EqualFold(dir, "bin"), path.Base(path.Dir(path.Dir(clean))), dir))))
	return pickStr(cand == "" || cand == "." || cand == "/" || strings.HasSuffix(cand, ":") || slices.Contains([]string{"engines", "engine", "bin", "venv"}, strings.ToLower(cand)), "", cand)
}
func compareEngineVersionLabels(a, b string) int {
	a, _, _ = strings.Cut(strings.TrimSpace(a), "+")
	b, _, _ = strings.Cut(strings.TrimSpace(b), "+")
	if c, ok := version.CompareEngineVersions(strings.TrimSpace(a), strings.TrimSpace(b)); ok {
		return c
	}
	rank := func(s string) int {
		_, sem := version.ParseSemverVersion(s)
		_, bld := version.ParseBuildVersion(s)
		return pick(sem, 2, pick(bld, 1, 0))
	}
	return cmp.Or(cmp.Compare(rank(strings.TrimSpace(a)), rank(strings.TrimSpace(b))), cmp.Compare(strings.TrimSpace(b), strings.TrimSpace(a)))
}
func engineDirMatchesVersion(eng EngineAsset) bool {
	slug, ver := strings.ToLower(EngineDisambiguatorLabel(eng)), strings.ToLower(strings.TrimSpace(cmp.Or(EngineDisplayVersion(eng), eng.Version)))
	return slug != "" && ver != "" && (strings.Contains(slug, ver) || strings.Contains(slug, strings.TrimPrefix(ver, "v")))
}
func CompareEngineTiebreak(a, b EngineAsset) int {
	return cmp.Or(cmpBoolTrueFirst(a.Managed, b.Managed), cmpBoolTrueFirst(engineDirMatchesVersion(a), engineDirMatchesVersion(b)), compareEngineVersionLabels(EngineDisambiguatorLabel(b), EngineDisambiguatorLabel(a)), cmp.Compare(a.Name, b.Name))
}
func CompareEnginePreference(a, b EngineAsset, stateA, stateB string) int {
	r := map[string]int{EngineCheckEligible: 1, EngineCheckIneligible: -1}
	return cmp.Or(cmpBoolTrueFirst(a.IsDefault, b.IsDefault), cmp.Compare(r[stateB], r[stateA]), compareEngineVersionLabels(b.Version, a.Version), CompareEngineTiebreak(a, b))
}
func ApplyDefaultEngineFlags(engines []EngineAsset, pinned, stateByPath map[string]string) {
	byTrack := map[string][]int{}
	for i := range engines {
		engines[i].TrackKey, engines[i].IsDefault = cmp.Or(strings.TrimSpace(engines[i].TrackKey), EngineDefaultTrackKey(engines[i])), false
		byTrack[engines[i].TrackKey] = append(byTrack[engines[i].TrackKey], i)
	}
	for track, idxs := range byTrack {
		if pp := strings.TrimSpace(pinned[track]); pp != "" {
			if pos := slices.IndexFunc(idxs, func(idx int) bool { return sameFileOrPath(engines[idx].Path, pp) }); pos >= 0 {
				engines[idxs[pos]].IsDefault = true
				continue
			}
		}
		engines[slices.MinFunc(idxs, func(a, b int) int {
			return CompareEnginePreference(engines[a], engines[b], cmp.Or(stateByPath[engines[a].Path], stateByPath[cleanOrCanonical(engines[a].Path)]), cmp.Or(stateByPath[engines[b].Path], stateByPath[cleanOrCanonical(engines[b].Path)]))
		})].IsDefault = true
	}
}
func (s *Service) SetDefaultEngine(engineName string) (SettingsResponse, *ApiError) {
	trimmed, reg := strings.TrimSpace(engineName), s.Registry()
	idx := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return trimmed != "" && e.Name == trimmed })
	if trimmed == "" || idx < 0 || strings.TrimSpace(reg.Engines[idx].Path) == "" {
		return SettingsResponse{}, Err(pickStr(trimmed == "", "invalid_request", "not_found"))
	}
	trackKey, canonPath := cmp.Or(strings.TrimSpace(reg.Engines[idx].TrackKey), EngineDefaultTrackKey(reg.Engines[idx])), cleanOrCanonical(reg.Engines[idx].Path)
	if trackKey == "" || canonPath == "" {
		return SettingsResponse{}, Err("invalid_request")
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	u.DefaultEngines = maps.Clone(u.DefaultEngines)
	mapPut(&u.DefaultEngines, trackKey, canonPath)
	return s.saveSettings(u)
}
func pruneDefaultEngines(u *UserSettings, deletedPath string) bool {
	if u == nil || len(u.DefaultEngines) == 0 || strings.TrimSpace(deletedPath) == "" {
		return false
	}
	canonDel, next := cleanOrCanonical(deletedPath), maps.Clone(u.DefaultEngines)
	maps.DeleteFunc(next, func(_ string, v string) bool {
		return sameFileOrPath(cleanOrCanonical(v), canonDel) || pathWithinDirSameFS(canonDel, cleanOrCanonical(v))
	})
	if len(next) == len(u.DefaultEngines) {
		return false
	}
	u.DefaultEngines = pick(len(next) == 0, map[string]string(nil), next)
	return true
}
func (s *Service) pruneDefaultEnginePath(deletedPath string) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if u := s.userSettings(); strings.TrimSpace(deletedPath) != "" && pruneDefaultEngines(&u, deletedPath) {
		_, _ = s.saveSettings(u)
	}
}
func CleanupCandidateEngines(familyID string, engines []EngineAsset, stateByName map[string]string) (candidates []EngineAsset) {
	wantFamily, byTrack := EngineFamilyKey(familyID, familyID), map[string][]EngineAsset{}
	for _, eng := range engines {
		if EngineFamilyKey(eng.Family, eng.Name) == wantFamily {
			k := cmp.Or(strings.TrimSpace(eng.TrackKey), EngineDefaultTrackKey(eng))
			byTrack[k] = append(byTrack[k], eng)
		}
	}
	for _, track := range slices.Sorted(maps.Keys(byTrack)) {
		list := byTrack[track]
		if len(list) <= 1 {
			continue
		}
		r := map[string]int{EngineCheckEligible: 1, EngineCheckIneligible: -1}
		best := slices.MinFunc(list, func(a, b EngineAsset) int {
			return cmp.Or(cmp.Compare(r[stateByName[b.Name]], r[stateByName[a.Name]]), compareEngineVersionLabels(b.Version, a.Version), cmpBoolTrueFirst(a.IsDefault, b.IsDefault), CompareEngineTiebreak(a, b))
		})
		trackCands := slices.DeleteFunc(slices.Clone(list), func(eng EngineAsset) bool {
			return eng.IsDefault || eng.Name == best.Name || !eng.Managed || !eng.Deletable || stateByName[eng.Name] == EngineCheckChecking
		})
		slices.SortStableFunc(trackCands, func(a, b EngineAsset) int {
			return cmp.Or(compareEngineVersionLabels(b.Version, a.Version), CompareEngineTiebreak(a, b))
		})
		candidates = append(candidates, trackCands...)
	}
	return candidates
}
func (s *Service) engineStatesByName(engines []EngineAsset) map[string]string {
	byPath, out := s.engineCheckStatesByPath(), make(map[string]string, len(engines))
	for _, eng := range engines {
		out[eng.Name] = byPath[cleanOrCanonical(eng.Path)]
	}
	return out
}
func (s *Service) InspectOldEngineCleanup(familyID string) (OldEngineCleanupPlan, *ApiError) {
	wantFamily := EngineFamilyKey(familyID, familyID)
	if wantFamily == "" {
		return OldEngineCleanupPlan{}, Err("invalid_request")
	}
	reg, plan := s.Registry(), OldEngineCleanupPlan{FamilyID: wantFamily}
	for _, eng := range CleanupCandidateEngines(wantFamily, reg.Engines, s.engineStatesByName(reg.Engines)) {
		if info, apiErr := s.InspectDeleteAsset("engine", eng.Name); apiErr == nil {
			if info.ReclaimableBytes != nil {
				plan.TotalBytes, plan.HasSizedItems = plan.TotalBytes+*info.ReclaimableBytes, true
			}
			plan.Items = append(plan.Items, OldEngineCleanupItem{Name: eng.Name, Path: eng.Path, FamilyID: wantFamily, Version: cmp.Or(EngineDisplayVersion(eng), eng.Version), TrackKey: eng.TrackKey, TargetPath: info.TargetPath, Fingerprint: info.Fingerprint, ReclaimableBytes: info.ReclaimableBytes})
		}
	}
	return plan, nil
}
func (s *Service) CleanupOldEngines(items []OldEngineCleanupItem) (int, *ApiError) {
	if len(items) == 0 {
		return 0, nil
	}
	s.refreshLocalOwnerAndLock()
	if s.assetWorkspaceBusyLocked() {
		s.mu.Unlock()
		return 0, workspaceBusyError()
	}
	s.batchDeleteRefreshDepth++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.batchDeleteRefreshDepth--
		run, pub := s.batchDeleteRefreshDepth == 0 && s.batchDeleteRefreshPending, s.batchDeletePublishUpdates
		s.batchDeleteRefreshPending, s.batchDeletePublishUpdates = s.batchDeleteRefreshPending && !run, s.batchDeletePublishUpdates && !run
		s.mu.Unlock()
		if run {
			s.refreshAfterEngineChange(pub)
		}
	}()
	deleted, skipped := 0, 0
	for _, item := range items {
		reg, wantPath := s.Registry(), cleanOrCanonical(item.Path)
		idx := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool {
			return pick(wantPath != "", sameFileOrPath(cleanOrCanonical(e.Path), wantPath), e.Name == item.Name)
		})
		if idx < 0 {
			skipped++
			continue
		}
		m := reg.Engines[idx]
		cands := CleanupCandidateEngines(cmp.Or(EngineFamilyKey(item.FamilyID, item.FamilyID), EngineFamilyKey(m.Family, m.Name)), reg.Engines, s.engineStatesByName(reg.Engines))
		if ci := slices.IndexFunc(cands, func(c EngineAsset) bool {
			return c.Name == m.Name && sameFileOrPath(cleanOrCanonical(c.Path), cleanOrCanonical(m.Path))
		}); ci < 0 {
			skipped++
		} else if apiErr := s.DeleteManagedAssetVerified("engine", cands[ci].Name, item.TargetPath, item.Fingerprint); apiErr != nil {
			return deleted, apiErr
		} else {
			deleted++
		}
	}
	return deleted, pick(deleted == 0 && skipped > 0, deleteTargetChangedError(), (*ApiError)(nil))
}
func sanitizeReceiptSourceURL(raw string) string {
	t := strings.TrimSpace(raw)
	if u, err := url.Parse(t); t != "" && err == nil && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		u.User, u.ForceQuery, u.RawQuery, u.Fragment, u.RawFragment = nil, false, "", "", ""
		return u.String()
	}
	return t
}
func readRegularBoundedFile(p string, maxBytes int64) ([]byte, bool) {
	if info, err := os.Lstat(p); err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxBytes {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil && int64(len(raw)) <= maxBytes
}
func writeManagedEngineReceipt(installDir string, r managedEngineReceipt) *ApiError {
	rp := filepath.Join(installDir, managedEngineReceiptName)
	r.Definition, r.Family, r.Version, r.ReleaseID, r.BuildID, r.InstallMode, r.SourceURL, r.InstalledAt = cmp.Or(strings.TrimSpace(r.Definition), managedEngineDefinition), strings.TrimSpace(r.Family), strings.TrimSpace(r.Version), strings.TrimSpace(r.ReleaseID), strings.TrimSpace(r.BuildID), strings.TrimSpace(r.InstallMode), sanitizeReceiptSourceURL(r.SourceURL), strings.TrimSpace(r.InstalledAt)
	if strings.TrimSpace(installDir) == "" || isSymlinkPath(installDir) || isSymlinkPath(rp) || r.Definition != managedEngineDefinition || r.Family == "" || r.InstallMode == "" {
		return Err("internal_error")
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	return pick(err != nil || writeFileAtomicPath(rp, append(raw, '\n'), 0o700, 0o600) != nil, Err("internal_error"), (*ApiError)(nil))
}
func readManagedEngineReceipt(installDir string) (managedEngineReceipt, bool) {
	if installDir = filepath.Clean(strings.TrimSpace(installDir)); installDir == "" || installDir == "." {
		return managedEngineReceipt{}, false
	}
	var r managedEngineReceipt
	if readBoundedJSONFile(filepath.Join(installDir, managedEngineReceiptName), maxInstallationBytes, &r) && r.Definition == managedEngineDefinition && strings.TrimSpace(r.Family) != "" && strings.TrimSpace(r.InstallMode) != "" {
		r.SourceURL = sanitizeReceiptSourceURL(r.SourceURL)
		return r, true
	}
	if sr, ok := readStrataRuntimeReceipt(installDir); ok {
		return managedEngineReceipt{Definition: managedEngineDefinition, Family: "strata", Version: strings.TrimSpace(sr.ReleaseVersion), InstallMode: ManagedStrataInstallMode, SourceURL: sanitizeReceiptSourceURL(sr.Source)}, true
	}
	if hasPolystrataRuntimeReceipt(installDir) {
		return managedEngineReceipt{Definition: managedEngineDefinition, Family: "polystrata", Version: readInstallationVersion(filepath.Join(installDir, "installation.json")), InstallMode: "polystrata"}, true
	}
	return managedEngineReceipt{}, false
}
func isSelfContainedEngineInstallation(dir, instPath string) bool {
	decl, ok := readInstallationDecl(instPath)
	exe := strings.TrimSpace(decl.Executable)
	if !ok || !engine.Has(decl.Family) || exe == "" {
		return false
	}
	cDir, e1 := canonical(dir)
	cParent, e2 := canonical(filepath.Dir(pickStr(filepath.IsAbs(exe), exe, filepath.Join(dir, exe))))
	_, sErr := os.Stat(pickStr(filepath.IsAbs(exe), exe, filepath.Join(dir, exe)))
	return sErr == nil && e1 == nil && e2 == nil && (sameFileOrPath(cDir, cParent) || withinCanonicalDir(cDir, cParent))
}
func discoverManagedEngineInstallations(root string) (out []string) {
	entries, _ := os.ReadDir(strings.TrimSpace(root))
	for _, entry := range entries {
		dir, p := filepath.Join(root, entry.Name()), filepath.Join(root, entry.Name(), "installation.json")
		if r, ok := readManagedEngineReceipt(dir); entry.IsDir() && entry.Type()&os.ModeSymlink == 0 && isRegularNonSymlink(p) && ((ok && (r.InstallMode == provisioning.ManagedVenvInstallMode || engine.Has(r.Family))) || isSelfContainedEngineInstallation(dir, p)) {
			out = append(out, p)
		}
	}
	return out
}
func inferDirectBinaryFamilyFromURL(sourceURL string) string {
	lower := strings.ToLower(sourceURL)
	for _, id := range engine.IDsByStrategy(engine.UpdateStrategyDirectBinary) {
		if spec, ok := engine.UpdateSpecOf(id); ok {
			for _, repo := range spec.GitHubRepos {
				if repo != "" && strings.Contains(lower, strings.ToLower(repo)) {
					return id
				}
			}
		}
	}
	return "llama-cpp"
}
func managedBinaryReceipt(sourceURL string) managedEngineReceipt {
	sourceURL = sanitizeReceiptSourceURL(sourceURL)
	rec := managedEngineReceipt{Definition: managedEngineDefinition, Family: inferDirectBinaryFamilyFromURL(sourceURL), InstallMode: "binary", SourceURL: sourceURL, InstalledAt: now()}
	for _, fam := range DefaultEngineCatalog().Families() {
		for _, rel := range fam.Releases {
			if bi := slices.IndexFunc(rel.Builds, func(b EnginePlatformBuild) bool {
				return b.AcquireMode == EngineAcquireDirect && b.PrimaryURL() == sourceURL
			}); bi >= 0 {
				rec.Family, rec.Version, rec.ReleaseID, rec.BuildID = fam.ID, rel.Version, rel.ID, rel.Builds[bi].ID
				return rec
			}
		}
	}
	rec.Version = cmp.Or(version.ExtractTagFromReleaseURL(sourceURL), version.ExtractRawTagFromReleaseURL(sourceURL))
	return rec
}
func withInstallLineSink(ctx context.Context, fn func(string)) context.Context {
	return context.WithValue(ctx, installLineSinkCtxKey{}, fn)
}
func runCombinedOutput(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	sink, _ := ctx.Value(installLineSinkCtxKey{}).(func(string))
	if sink == nil {
		return cmd.CombinedOutput()
	}
	var buf bytes.Buffer
	split := provisioning.NewLineSplitWriters(1, sink)[0]
	cmd.Stdout, cmd.Stderr = io.MultiWriter(&buf, split), io.MultiWriter(&buf, split)
	err := cmd.Run()
	split.Flush()
	return buf.Bytes(), err
}
func (s *Service) setManagedEngineStage(d *downloadEntry, stage string, step int) {
	s.mu.Lock()
	prev := d.Task
	d.Task.Stage, d.Task.Step, d.Task.Percent, d.Task.Detail = stage, ptr(step), nil, nil
	advanceDownloadProgress(&d.Task, prev)
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	s.mu.Unlock()
}
func (s *Service) managedInstallerSink(d *downloadEntry) func(string) {
	inst, lastPub := &provisioning.InstallerProgress{}, time.Time{}
	return func(line string) {
		if u := inst.Feed(line); u.Kind != provisioning.InstallerLineIgnored {
			s.mu.Lock()
			if d.Task.State == "downloading" {
				prev := d.Task
				d.Task.Percent, d.Task.Detail = cmp.Or(cloneValPtr(u.Percent), d.Task.Percent), cmp.Or(optStrPtr(u.Detail), d.Task.Detail)
				advanceDownloadProgress(&d.Task, prev)
				if at := time.Now(); (u.Percent != nil && *u.Percent >= 100) || at.Sub(lastPub) >= 250*time.Millisecond {
					lastPub = at
					s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
				}
			}
			s.mu.Unlock()
		}
	}
}
func managedEngineRequestFromTask(task DownloadTask) (ManagedEngineInstallRequest, bool) {
	p := strings.Split(task.RequestedSourceUrl, ":")
	ok := task.Kind == "engine" && len(p) == 3 && p[0] != "" && p[1] != "" && p[2] != ""
	return pick(ok, ManagedEngineInstallRequest{Family: append(p, "", "", "")[0], ReleaseID: append(p, "", "", "")[1], BuildID: append(p, "", "", "")[2]}, ManagedEngineInstallRequest{}), ok
}
func managedEngineSourceURL(rel EngineRelease, b EnginePlatformBuild) string {
	if b.ManagedSpec != nil && len(b.ManagedSpec.WheelURLs) > 0 {
		return b.ManagedSpec.WheelURLs[0]
	}
	return cmp.Or(b.PrimaryURL(), rel.ReleaseURL)
}
func (s *Service) CreateManagedEngineInstall(ctx context.Context, req ManagedEngineInstallRequest) (DownloadTask, *ApiError) {
	return s.createManagedEngineInstallWithRetry(ctx, req, nil)
}
func (s *Service) createManagedEngineInstallWithRetry(ctx context.Context, req ManagedEngineInstallRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if isProvisioningCancelled(ctx, nil) {
		return DownloadTask{}, Err("cancelled")
	}
	plat, family, ok := cmp.Or(strings.TrimSpace(req.TargetPlatform), CurrentPlatform()), EngineFamilyCatalog{}, false
	family, ok = DefaultEngineCatalog().FamilyByID(strings.TrimSpace(req.Family))
	release, build, found := EngineRelease{}, EnginePlatformBuild{}, false
	for _, r := range pick(plat == CurrentPlatform() && ok, family.ReleasesForPlatform(plat, false), nil) {
		if r.ID == strings.TrimSpace(req.ReleaseID) {
			if bi := slices.IndexFunc(r.Builds, func(b EnginePlatformBuild) bool {
				return b.ID == strings.TrimSpace(req.BuildID) && b.CanManagedVenvInstallOn(plat)
			}); bi >= 0 {
				release, build, found = r, r.Builds[bi], true
				break
			}
		}
	}
	u, root, failure := s.prepareDownloadEnv("engine")
	if !found || failure != nil {
		return DownloadTask{}, pick(!found, Err("invalid_request"), failure)
	}
	sourceURL, identity, retryOf := managedEngineSourceURL(release, build), family.ID+":"+release.ID+":"+build.ID, retryTaskID(retry)
	s.mu.Lock()
	defer s.mu.Unlock()
	if isProvisioningCancelled(ctx, nil) {
		return DownloadTask{}, Err("cancelled")
	}
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	if existing, hit := s.activeDownloadMatchLocked(retryOf, "engine", root, sourceURL, identity); hit {
		return existing, nil
	}
	outName, outDir, _, _, failure := s.resolveOutputWithRetryLocked(root, "engine", u, sourceURL, "", sanitizeEngineUpdateOutName(family.ID, strings.TrimPrefix(release.Version, "v")), retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	taskCtx, cancel := context.WithCancel(normalizeProgressCtx(s.ctx))
	d := &downloadEntry{Task: DownloadTask{Kind: "engine", DisplayName: family.Name + " · " + release.Version, TaskId: uuid(), State: "downloading", Stage: "preparing_uv", SourceUrl: sourceURL, RequestedSourceUrl: identity, OutName: outName, OutDir: outDir, Step: ptr(1), StepTotal: ptr(4), StartedAt: now()}, cancel: cancel, retryOf: retryOf}
	snap := s.registerDownloadLocked(d)
	go s.runManagedEngineInstall(taskCtx, d, family, release, build)
	return snap, nil
}
func (s *Service) runManagedEngineCommand(ctx context.Context, p string, args ...string) *ApiError {
	if !s.beginExec() {
		return Err("cancelled")
	}
	defer s.execWG.Done()
	out, err := installCommandOutput(ctx, p, args...)
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return pick(err == nil, (*ApiError)(nil), Err("cancelled"))
	}
	apiErr := errWithMsg("engine_install_failed", l10n.TR("core.managed_engine.err.command_failed"))
	if tail, det := summarizeLogTail(string(out), 8), sanitizeErrorDetail(err.Error()); tail != "" || det != "" {
		apiErr.Details = map[string]any{pickStr(tail != "", "log_tail", "detail"): cmp.Or(tail, det)}
	}
	return apiErr
}
func (s *Service) runManagedEngineInstall(ctx context.Context, d *downloadEntry, family EngineFamilyCatalog, release EngineRelease, build EnginePlatformBuild) {
	defer d.cancel()
	ctx = withInstallDownloadSource(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), s.DownloadSource())
	venvDir, instPath := filepath.Join(d.Task.OutDir, "venv"), filepath.Join(d.Task.OutDir, "installation.json")
	venvPy := pickStr(runtime.GOOS == "windows", filepath.Join(venvDir, "Scripts", "python.exe"), filepath.Join(venvDir, "bin", "python3"))
	uvPath, _, failure := s.resolveUVForSetup(ctx, true, "")
	created, ok := false, func() bool { return failure == nil && ctx.Err() == nil }
	if ok() && uvPath != "" {
		if created = os.MkdirAll(d.Task.OutDir, 0o700) == nil; !created {
			failure = Err("internal_error")
		} else {
			s.setManagedEngineStage(d, "creating_venv", 2)
			if failure = s.runManagedEngineCommand(ctx, uvPath, "venv", "--python", cmp.Or(strings.TrimSpace(build.ManagedSpec.Python), "3.12"), venvDir); ok() {
				s.setManagedEngineStage(d, "installing_packages", 3)
				wheelSpecs, wheelCleanup, wErr := s.stageManagedInstallWheels(ctx, build.ManagedSpec.WheelURLs)
				if wheelCleanup != nil {
					defer wheelCleanup()
				}
				if failure = wErr; ok() {
					installCtx, cancel := context.WithTimeout(withInstallLineSink(ctx, s.managedInstallerSink(d)), 30*time.Minute)
					failure = s.runManagedEngineCommand(installCtx, uvPath, append(append([]string{"pip", "install", "--python", venvPy}, wheelSpecs...), build.ManagedSpec.Packages...)...)
					cancel()
				}
			}
			if ok() {
				failure = writeManagedEngineReceipt(d.Task.OutDir, managedEngineReceipt{Definition: managedEngineDefinition, Family: family.ID, Version: release.Version, ReleaseID: release.ID, BuildID: build.ID, InstallMode: provisioning.ManagedVenvInstallMode, SourceURL: managedEngineSourceURL(release, build), InstalledAt: now()})
			}
			if ok() {
				s.setManagedEngineStage(d, "registering_engine", 4)
				if parsed, err := runInitEngineInstallation(ctx, engines.InitInstallationOptions{Family: family.ID, Executable: venvPy, OutPath: instPath, WorkingDirectory: d.Task.OutDir, RuntimeRoots: []string{venvDir}}, ""); err != nil || !sameInstallationOutPath(parsed.Out, instPath) {
					failure = cmp.Or(err, Err("engine_init_invalid_response"))
				} else {
					_, failure = s.registerEngineInstallationForDownload(ctx, instPath, d)
				}
			}
		}
	}
	if root := workspaceEnginesRoot(s.userSettings(), s.paths); !ok() && created && root != "" && isNonSymlinkDir(d.Task.OutDir) {
		if cOut, err := canonical(d.Task.OutDir); err == nil && pathStrictlyInsideAnySameFS(cOut, []string{root}) {
			_ = os.RemoveAll(cOut)
		}
	}
	state := pickStr(failure == nil && (d.commitSealed || ctx.Err() == nil), "done", pickStr(ctx.Err() != nil || (failure != nil && failure.Code == "cancelled"), "cancelled", "failed"))
	s.mu.Lock()
	if state == "done" {
		d.Task.Percent, d.Task.InstallationPath, d.Task.EnginePath = ptr(100.0), ptr(instPath), ptr(instPath)
	}
	doneOK := s.finishDownloadTaskLocked(d, state, pick(state == "failed", failure, (*ApiError)(nil)))
	s.mu.Unlock()
	if doneOK {
		s.refreshAfterEngineChange(true)
	}
}
func (s *Service) stageManagedInstallWheels(ctx context.Context, wheelURLs []string) ([]string, func(), *ApiError) {
	if !provisioning.HasPinnedTier2Wheel(wheelURLs) {
		return wheelURLs, nil, nil
	}
	stageDir, err := os.MkdirTemp("", "inferyard-wheels-*")
	if err != nil {
		return wheelURLs, nil, nil
	}
	staged, err := provisioning.StagePinnedWheels(ctx, wheelURLs, stageDir, provisioning.StagePinnedWheelsOptions{ProxyOrigin: s.downloadProxy()})
	if err == nil {
		return staged, func() { _ = os.RemoveAll(stageDir) }, nil
	}
	_ = os.RemoveAll(stageDir)
	if cancelled := ctx.Err() != nil || errors.Is(err, context.Canceled); cancelled || provisioning.IsWheelStageNetworkError(ctx, err) {
		return pick(cancelled, []string(nil), wheelURLs), nil, pick(cancelled, Err("cancelled"), (*ApiError)(nil))
	}
	apiErr := apiErrorWithDetail("engine_install_failed", err.Error())
	apiErr.Message = l10n.TR("core.managed_engine.err.command_failed")
	return nil, nil, apiErr
}
func (s *Service) beginAssetDelete(busyFn func() bool) (UserSettings, *BoundPaths, func(), *ApiError) {
	s.refreshLocalOwnerAndLock()
	defer s.mu.Unlock()
	if (busyFn != nil && busyFn()) || (busyFn == nil && s.assetWorkspaceBusyLocked()) {
		return UserSettings{}, nil, nil, workspaceBusyError()
	}
	s.deletingAssets++
	return clone(s.settings), s.paths, func() { s.mu.Lock(); s.deletingAssets--; s.mu.Unlock() }, nil
}
func inspectDirTree(root string) (total int64, digest string, safetyErr error) {
	h := sha256.New()
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			safetyErr = cmp.Or(safetyErr, walkErr)
			_, _ = fmt.Fprintf(h, "err|%s|%v\n", p, walkErr)
			return nil
		}
		if !d.IsDir() && isSealedEvidenceMarker(d.Name()) {
			safetyErr = cmp.Or(safetyErr, errUnsafeAssetTree)
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		rel = filepath.ToSlash(pickStr(err == nil, rel, p))
		if d.Type()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(p)
			_, _ = fmt.Fprintf(h, "sym|%s|%s\n", rel, target)
			return pick(d.IsDir(), filepath.SkipDir, error(nil))
		}
		if d.IsDir() {
			_, _ = fmt.Fprintf(h, "dir|%s\n", rel)
		} else if info, err := d.Info(); err != nil {
			_, _ = fmt.Fprintf(h, "stat|%s|%v\n", rel, err)
		} else {
			_, _ = fmt.Fprintf(h, "file|%s|%d|%d\n", rel, info.Size(), info.ModTime().UnixNano())
			total += pick(info.Mode().IsRegular(), info.Size(), int64(0))
		}
		return nil
	})
	return total, fmt.Sprintf("%x", h.Sum(nil)), safetyErr
}
func managedDirEngineSpec(eng EngineAsset) (string, managedInstallDirResolver, bool, bool) {
	w := func(fn func(r, c, ws string, res *string) (string, bool)) managedInstallDirResolver {
		return func(u UserSettings, p *BoundPaths, r, c string) (string, bool) {
			return fn(r, c, workspaceEnginesRoot(u, p), derivedResultsRoot(u, p))
		}
	}
	if eng.Family == "polystrata" {
		return "polystrata_engine", w(managedPolystrataInstallDir), true, true
	}
	if eng.Family == "strata" || eng.InstallMode == ManagedStrataInstallMode {
		return "managed_strata_engine", w(managedStrataInstallDir), false, true
	}
	if eng.InstallMode != provisioning.ManagedVenvInstallMode && !(eng.InstallMode == "binary" && eng.Family == "ninfer") {
		return "", nil, false, false
	}
	return "managed_venv_engine", w(func(r, c, ws string, res *string) (string, bool) {
		d, ok := managedEngineInstallDir(r, c, ws, res)
		rec, rok := readManagedEngineReceipt(d)
		decl, dok := readInstallationDecl(c)
		return d, filepath.Base(c) == "installation.json" && ok && rok && dok && decl.Family == rec.Family && (rec.InstallMode == provisioning.ManagedVenvInstallMode || (rec.InstallMode == "binary" && rec.Family == "ninfer"))
	}), false, true
}
func (s *Service) verifyManagedDirEngineTarget(u UserSettings, paths *BoundPaths, rawPath, canonPath, scope string, resolve managedInstallDirResolver, isPoly bool) (string, int64, string, *ApiError) {
	dir, ok := resolve(u, paths, rawPath, canonPath)
	if !ok || installDirHasExternalDependents(u, paths, workspaceEnginesRoot(u, paths), canonPath, dir, s.registry().engines, isPoly) {
		return "", 0, "", errAssetNotDeletable()
	}
	reclaim, hash, safeErr := inspectDirTree(dir)
	if !isPoly {
		return pickStr(safeErr == nil, dir, ""), pick(safeErr == nil, reclaim, int64(0)), pickStr(safeErr == nil, sha256HexString(fmt.Sprintf("%s|%s|true|%d|%s", scope, dir, reclaim, hash)), ""), pick(safeErr == nil, (*ApiError)(nil), errAssetNotDeletable())
	}
	_, archiveSHA, _ := readPolystrataRuntimeReceipt(dir)
	info, err := os.Lstat(canonPath)
	if verifyAssetTreeSafeOpts(dir, true, derivedResultsRoot(u, paths), true, archiveSHA != "") != nil || err != nil {
		return "", 0, "", errAssetNotDeletable()
	}
	return dir, reclaim, sha256HexString(fmt.Sprintf("%s|%s|%d|%d|%s", dir, canonPath, reclaim, info.ModTime().UnixNano(), hash)), nil
}
func (s *Service) inspectManagedDirEngineDelete(u UserSettings, paths *BoundPaths, eng EngineAsset, scope string, resolve managedInstallDirResolver, isPoly bool) (AssetDeleteInfo, *ApiError) {
	dir, reclaim, fp, verifyErr := s.verifyManagedDirEngineTarget(u, paths, s.findAssetRawPath("engine", eng.Name, eng.Path), eng.Path, scope, resolve, isPoly)
	if verifyErr != nil {
		return AssetDeleteInfo{}, verifyErr
	}
	info := AssetDeleteInfo{Kind: "engine", Name: eng.Name, TargetPath: dir, Fingerprint: fp, ReclaimableBytes: ptr(reclaim), Scope: scope}
	if isPoly {
		_, dd := readInstallationDirs(eng.Path)
		if cdd, err := canonical(cmp.Or(dd, existingPolystrataDataDir(dir))); err == nil && !pathWithinDirSameFS(dir, cdd) {
			info.KeepsModelData = slices.ContainsFunc(defaultManagedPolystrataDataDirs(u, paths, workspaceEnginesRoot(u, paths)), func(mdd string) bool { return sameFileOrPath(cdd, mdd) && reclaimableDiskBytes([]string{cdd}, nil) > 0 })
		}
	}
	return info, nil
}
func (s *Service) uninstallManagedDirEngine(eng EngineAsset, rawFallback, expectedTarget, expectedFP, scope string, resolve managedInstallDirResolver, isPoly bool, replaced *replacedEngineTarget) (bool, *ApiError) {
	busyFn := pick(replaced != nil, func() bool {
		return len(s.orphanedServices) > 0 || s.localOwnerHasOrphanLocked() || len(s.preparingServices) > 0 || s.deletingAssets > 0 || s.isEngineActiveLocked(replaced.name, replaced.entry) || s.isEngineDirInUseLocked(replaced.dir)
	}, (func() bool)(nil))
	var stagedDir, installDir string
	s.settingsMu.Lock()
	stageErr := func() *ApiError {
		u, paths, done, err := s.beginAssetDelete(busyFn)
		if err != nil {
			return err
		}
		defer done()
		rawPath := cmp.Or(rawFallback, s.findAssetRawPath("engine", eng.Name, eng.Path))
		if idx := slices.IndexFunc(pick(isPoly, u.EngineInstallations, nil), func(r string) bool { c, e := canonical(r); return e == nil && sameDirectoryEntry(c, eng.Path) }); idx >= 0 {
			rawPath = u.EngineInstallations[idx]
		}
		if rawPath == "" {
			return Err("not_found")
		}
		dir, _, fp, vErr := s.verifyManagedDirEngineTarget(u, paths, rawPath, eng.Path, scope, resolve, isPoly)
		if vErr != nil || (expectedTarget != "" && (!sameFileOrPath(dir, expectedTarget) || (expectedFP != "" && fp != expectedFP))) {
			return cmp.Or(vErr, deleteTargetChangedError())
		}
		if stagedDir = filepath.Join(filepath.Dir(dir), ".inferyard-uninstall-"+filepath.Base(dir)+"-"+uuid()); os.Rename(dir, stagedDir) != nil {
			return Err("internal_error")
		}
		installDir = dir
		nextU := clone(u)
		nextU.EngineInstallations = slices.DeleteFunc(slices.Clone(u.EngineInstallations), func(r string) bool {
			c, e := canonical(r)
			return (e == nil && pathWithinDirSameFS(dir, c)) || (isPoly && (sameDirectoryEntry(r, rawPath) || sameDirectoryEntry(r, eng.Path)))
		})
		if pruned := pruneDefaultEngines(&nextU, dir); len(nextU.EngineInstallations) != len(u.EngineInstallations) || pruned {
			if _, saveErr := s.saveSettings(nextU); saveErr != nil {
				_ = os.Rename(stagedDir, dir)
				return saveErr
			}
		}
		return nil
	}()
	s.settingsMu.Unlock()
	if stageErr != nil {
		return false, stageErr
	}
	rmErr := os.RemoveAll(stagedDir)
	s.mu.Lock()
	s.pruneAssetSnapshotLocked("engine", installDir)
	if isPoly {
		s.pruneAssetSnapshotLocked("model", installDir)
	}
	s.mu.Unlock()
	s.pruneEngineCheckPaths(func(p string) bool {
		return (isPoly && sameDirectoryEntry(p, eng.Path)) || pathWithinDirSameFS(installDir, p)
	})
	return true, pick(rmErr != nil && !os.IsNotExist(rmErr), errWithMsg("internal_error", l10n.TR("core.asset.err.polystrata_staged_cleanup_failed")), (*ApiError)(nil))
}
func (s *Service) deleteManagedLocalInstallationEngine(eng EngineAsset, expectedTarget, expectedFP string) *ApiError {
	scope, resolve, isPoly, ok := managedDirEngineSpec(eng)
	if !ok {
		return errAssetNotDeletable()
	}
	unreg, err := s.uninstallManagedDirEngine(eng, "", expectedTarget, expectedFP, scope, resolve, isPoly, nil)
	if err == nil || (isPoly && unreg) {
		s.mu.Lock()
		deferred := s.batchDeleteRefreshDepth > 0
		if deferred {
			s.batchDeleteRefreshPending, s.batchDeletePublishUpdates = true, s.batchDeletePublishUpdates || !isPoly
		}
		s.mu.Unlock()
		if !deferred {
			s.refreshAfterEngineChange(!isPoly)
		}
	}
	return err
}
