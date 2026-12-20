package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// --- Engine Check & Eligibility ---

const (
	EngineCheckChecking   = "checking"
	EngineCheckEligible   = "eligible"
	EngineCheckIneligible = "ineligible"
	EngineCheckUnknown    = "unknown"
	engineCheckCLIKey     = "go"
)

var (
	checkEngineMu sync.RWMutex
	checkEngine   = engines.Check
)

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

type EngineEligibility struct {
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

type EngineCheckOverview struct {
	Supported bool                         `json:"supported"`
	Checking  int                          `json:"checking"`
	Engines   map[string]EngineEligibility `json:"engines"`
}

type engineCheckEntry struct {
	key      string
	verified bool
	failedAt time.Time
	result   EngineEligibility
}

type engineCheckTarget struct {
	name, path, receipt, key, installation string
	generation                             uint64
	checkFn                                func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error)
}

func libraryFingerprint(enginePath string) string {
	dir := filepath.Dir(enginePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	ext := cmp.Or(map[string]string{"windows": ".dll", "linux": ".so"}[runtime.GOOS], ".dylib")
	var records []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (ext == ".so" && !strings.Contains(name, ".so")) || (ext != ".so" && !strings.HasSuffix(strings.ToLower(name), ext)) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			p := filepath.Join(dir, name)
			target, linkErr := os.Readlink(p)
			rec := fmt.Sprintf("%s|link|%s|%v", name, target, linkErr)
			if info, err := os.Stat(p); err == nil {
				rec += fmt.Sprintf("|%d|%d", info.Size(), info.ModTime().UnixNano())
			} else {
				rec += "|dangling"
			}
			records = append(records, rec)
		} else if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			records = append(records, fmt.Sprintf("%s|%d|%d", name, info.Size(), info.ModTime().UnixNano()))
		}
	}
	sort.Strings(records)
	h := sha256.New()
	for _, r := range records {
		h.Write([]byte(r))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func runEngineCheckOpts(ctx context.Context, fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error), opts engines.CheckOptions) (inferyard.EngineCheck, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return inferyard.EngineCheck{}, Err("cancelled")
	}
	execRes, err := fn(ctx, opts)
	if isContextCancelled(ctx, err) {
		return inferyard.EngineCheck{}, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return inferyard.EngineCheck{}, Err("engine_check_error")
	}
	result, err := execRes.TypedResult()
	if err != nil {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	if execRes.ExitCode == inferyard.ExitBlocked || execRes.ExitCode == inferyard.ExitCancelled || execRes.ExitCode == inferyard.ExitToolError {
		e := Err(cmp.Or(map[int]string{inferyard.ExitBlocked: "cli_blocked", inferyard.ExitCancelled: "cancelled"}[execRes.ExitCode], "engine_check_error"))
		populateDirectExecutionError(e, result.Limitations, result.ErrorDetails)
		return result, e
	}
	return result, nil
}

func checkInstallationDirect(ctx context.Context, fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error), p string) (inferyard.EngineCheck, *ApiError) {
	result, failure := runEngineCheckOpts(ctx, fn, engines.CheckOptions{InstallationPath: p})
	if failure == nil && result.VerificationScope != "installation_runtime_closure_only" {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	if failure == nil && !result.Eligible {
		r := str(result.Reason)
		result.Reason = ptr(pickStr(knownLocalInstallationReasons[r], r, "local_engine_installation_ineligible"))
	}
	return result, failure
}

func (s *Service) VerifyEngines() {
	if s.Closing() {
		return
	}
	entries, fn := s.registryEngines(), currentCheckEngine()
	targets := make([]engineCheckTarget, 0, len(entries))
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
	if s.checkCLI != engineCheckCLIKey {
		s.resetEngineCheckCacheLocked(engineCheckCLIKey)
	}
	var todo []engineCheckTarget
	for i := range targets {
		targets[i].generation = s.checkGeneration
		t := targets[i]
		if entry, ok := s.checks[t.path]; ok && entry.key == t.key && (entry.verified || time.Since(entry.failedAt) < s.checkRetry) {
			continue
		}
		if !s.checkInflight[t.path] {
			s.checkInflight[t.path] = true
			todo = append(todo, t)
		}
	}
	s.checkNames, s.checkSupported = targets, true
	s.checkMu.Unlock()
	for _, t := range todo {
		if !s.beginExec() {
			s.checkMu.Lock()
			delete(s.checkInflight, t.path)
			s.checkMu.Unlock()
			continue
		}
		go func(target engineCheckTarget) {
			defer s.execWG.Done()
			s.runEngineCheck(target)
		}(t)
	}
}

func evaluateEngineCheckTarget(parentCtx context.Context, t engineCheckTarget) (EngineEligibility, bool) {
	if t.installation == "" && runtime.GOOS == "windows" && t.receipt == "" {
		return EngineEligibility{State: EngineCheckUnknown, Reason: "runtime_receipt_missing"}, false
	}
	ctx, cancel := context.WithTimeout(normalizeProgressCtx(parentCtx), pick(t.installation != "", installationCheckTimeout, 30*time.Second))
	defer cancel()
	fn := t.checkFn
	if fn == nil {
		fn = currentCheckEngine()
	}
	var result inferyard.EngineCheck
	var e *ApiError
	if t.installation != "" {
		result, e = checkInstallationDirect(ctx, fn, t.installation)
	} else {
		opts := engines.CheckOptions{EnginePath: t.path}
		if runtime.GOOS == "windows" {
			opts = engines.CheckOptions{RuntimeReceiptPath: t.receipt}
		}
		result, e = runEngineCheckOpts(ctx, fn, opts)
		if e == nil && result.VerificationScope != "" {
			result, e = inferyard.EngineCheck{}, Err("engine_check_invalid_response")
		}
	}
	eligibility, verified := EngineEligibility{State: EngineCheckUnknown, Reason: "engine_check_error"}, false
	switch {
	case e == nil && result.Eligible:
		eligibility, verified = eligibleFromCheckResult(result, false), true
	case e == nil:
		eligibility, verified = EngineEligibility{State: EngineCheckIneligible, Reason: str(result.Reason), Release: result.ExpectedRelease}, true
	default:
		detail := ""
		if raw, ok := e.Details["detail"].(string); ok {
			if single := strings.Join(strings.Fields(sanitizeErrorDetail(raw)), " "); single != "" {
				detail = truncateUTF8Bytes(single, 200)
			}
		}
		eligibility = EngineEligibility{State: EngineCheckUnknown, Reason: e.Code, Detail: detail}
		if len(e.Limitations) > 0 {
			eligibility.Reason = e.Limitations[0]
		}
	}
	if t.installation != "" {
		eligibility.Family, eligibility.DeclarationSHA256, eligibility.VerificationScope = str(result.Family), result.DeclarationSHA256, "installation_runtime_closure_only"
	}
	return eligibility, verified
}

func (s *Service) runEngineCheck(t engineCheckTarget) {
	s.checkSem <- struct{}{}
	defer func() { <-s.checkSem }()
	s.checkMu.Lock()
	if t.generation != s.checkGeneration {
		s.checkMu.Unlock()
		return
	}
	s.checkMu.Unlock()
	eligibility, verified := evaluateEngineCheckTarget(s.ctx, t)
	s.checkMu.Lock()
	if t.generation != s.checkGeneration {
		s.checkMu.Unlock()
		return
	}
	delete(s.checkInflight, t.path)
	entry := engineCheckEntry{key: t.key, verified: verified, result: eligibility}
	if !verified {
		entry.failedAt = time.Now()
	}
	s.checks[t.path] = entry
	s.checkMutSeq.Add(1)
	s.checkMu.Unlock()
	s.Bus.Publish("engine.check", map[string]any{"engine": t.name, "eligibility": eligibility})
}

func eligibleFromCheckResult(result inferyard.EngineCheck, installation bool) EngineEligibility {
	el := EngineEligibility{State: EngineCheckEligible, Version: str(result.ReportedVersion), Release: result.ExpectedRelease, Mode: str(result.Mode)}
	if result.Modes != nil {
		el.Modes = map[string]bool{"cpu": result.Modes.CPU, "metal": result.Modes.Metal}
	}
	if installation {
		el.Family, el.DeclarationSHA256, el.VerificationScope = str(result.Family), result.DeclarationSHA256, "installation_runtime_closure_only"
	}
	return el
}

func (s *Service) resetEngineCheckCacheLocked(cliKey string) {
	s.checkCLI, s.checks, s.checkInflight, s.checkSupported = cliKey, map[string]engineCheckEntry{}, map[string]bool{}, true
	s.checkGeneration++
	s.checkMutSeq.Add(1)
}

func (s *Service) captureCheckGeneration() (string, uint64) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if s.checks == nil {
		s.checks = map[string]engineCheckEntry{}
	}
	if s.checkInflight == nil {
		s.checkInflight = map[string]bool{}
	}
	if s.checkCLI == "" {
		s.checkCLI, s.checkSupported = engineCheckCLIKey, true
	} else if s.checkCLI != engineCheckCLIKey {
		s.resetEngineCheckCacheLocked(engineCheckCLIKey)
	}
	return engineCheckCLIKey, s.checkGeneration
}

func (s *Service) cacheInstallationCheck(cliKey string, generation uint64, p, key string, result inferyard.EngineCheck) {
	if !result.Eligible {
		return
	}
	eligibility := eligibleFromCheckResult(result, true)
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if s.checkCLI != cliKey || s.checkGeneration != generation || s.checkInflight[p] {
		return
	}
	if s.checks == nil {
		s.checks = map[string]engineCheckEntry{}
	}
	s.checks[p] = engineCheckEntry{key: key, verified: true, result: eligibility}
	s.checkMutSeq.Add(1)
}

func (s *Service) pruneEngineCheckPaths(matches func(string) bool) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	for p := range s.checks {
		if matches(p) {
			delete(s.checks, p)
			s.checkMutSeq.Add(1)
		}
	}
	for p := range s.checkInflight {
		if matches(p) {
			delete(s.checkInflight, p)
		}
	}
	s.checkNames = slices.DeleteFunc(s.checkNames, func(t engineCheckTarget) bool { return matches(t.path) })
}

func (s *Service) EngineChecks() EngineCheckOverview {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	out := EngineCheckOverview{Supported: s.checkSupported, Engines: map[string]EngineEligibility{}}
	for _, n := range s.checkNames {
		if entry, ok := s.checks[n.path]; ok && entry.key == n.key {
			out.Engines[n.name] = entry.result
		} else if s.checkInflight[n.path] || s.checkSupported {
			out.Engines[n.name] = EngineEligibility{State: EngineCheckChecking}
			out.Checking++
		} else {
			out.Engines[n.name] = EngineEligibility{State: EngineCheckUnknown, Reason: "cli_outdated"}
		}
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

// --- Engine Version Keys, Defaults & Track Selection ---

var (
	engineBuildKeyPattern  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{3,})(?:[^0-9]|$)`)
	engineSemverKeyPattern = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-([0-9a-zA-Z.-]+))?(?:\.post(\d+))?$`)
	enginePEP440KeyPattern = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:(a|b|rc)(\d+))$`)
)

type EngineVersionKey struct {
	Class, Post int
	Nums        [3]int
	Pre         []string
	Raw         string
}

func EngineFamilyKey(family, name string) string {
	return cmp.Or(version.NormalizeCatalogFamilyID(family, name), strings.ToLower(strings.TrimSpace(family)), strings.ToLower(strings.TrimSpace(name)))
}

func EngineDefaultTrackKey(eng EngineAsset) string {
	key := EngineFamilyKey(eng.Family, eng.Name)
	return pickStr(IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution), key+":prism", key)
}

func EngineVariantLabel(eng EngineAsset) string {
	return pickStr(IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution), "PrismML", "")
}

func EngineDisplayVersion(eng EngineAsset) string {
	ver := strings.TrimSpace(eng.Version)
	if ver == "" {
		return ""
	}
	if EngineFamilyKey(eng.Family, eng.Name) == "vllm" && NormalizeComputeBackend(eng.Backend) == "metal" {
		if base, meta, ok := strings.Cut(ver, "+"); ok && strings.EqualFold(strings.TrimSpace(meta), "cpu") && strings.TrimSpace(base) != "" {
			return strings.TrimSpace(base)
		}
	}
	if IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution) && strings.HasPrefix(strings.ToLower(ver), "prism-") {
		if n, ok := version.ParseBuildVersion(ver); ok {
			return fmt.Sprintf("b%d", n)
		}
	}
	return ver
}

func EngineDisambiguatorLabel(eng EngineAsset) string {
	raw := strings.TrimSpace(eng.Path)
	if raw == "" {
		return ""
	}
	clean := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
	base := path.Base(clean)
	var cand string
	switch {
	case strings.EqualFold(base, "installation.json"):
		cand = path.Base(path.Dir(clean))
	case strings.HasSuffix(strings.ToLower(base), ".json"):
		cand = strings.TrimSuffix(base, path.Ext(base))
	default:
		dir := path.Base(path.Dir(clean))
		cand = pickStr(strings.EqualFold(dir, "bin"), path.Base(path.Dir(path.Dir(clean))), dir)
	}
	cand = strings.TrimSpace(cand)
	if cand == "" || cand == "." || cand == "/" || strings.HasSuffix(cand, ":") || slices.Contains([]string{"engines", "engine", "bin", "venv"}, strings.ToLower(cand)) {
		return ""
	}
	return cand
}

func parseSemverTripletNums(m []string) ([3]int, bool) {
	var nums [3]int
	for i := 1; i <= 3; i++ {
		if m[i] != "" {
			n, err := strconv.Atoi(m[i])
			if err != nil {
				return [3]int{}, false
			}
			nums[i-1] = n
		}
	}
	return nums, true
}

func ParseEngineVersionKey(ver string) EngineVersionKey {
	trimmed, _, _ := strings.Cut(strings.TrimSpace(ver), "+")
	if trimmed = strings.TrimSpace(trimmed); trimmed == "" {
		return EngineVersionKey{Class: 2}
	}
	if m := enginePEP440KeyPattern.FindStringSubmatch(trimmed); m != nil {
		if nums, ok := parseSemverTripletNums(m); ok {
			if n, err := strconv.Atoi(m[5]); err == nil {
				return EngineVersionKey{Class: 0, Nums: nums, Pre: []string{strings.ToLower(m[4]), strconv.Itoa(n)}, Raw: trimmed}
			}
		}
	}
	if m := engineSemverKeyPattern.FindStringSubmatch(trimmed); m != nil {
		if nums, ok := parseSemverTripletNums(m); ok {
			post := 0
			if m[5] != "" {
				var err error
				if post, err = strconv.Atoi(m[5]); err != nil {
					return EngineVersionKey{Raw: trimmed, Class: 2}
				}
			}
			var pre []string
			if m[4] != "" {
				pre = strings.Split(strings.ToLower(m[4]), ".")
			}
			return EngineVersionKey{Class: 0, Post: post, Nums: nums, Pre: pre, Raw: trimmed}
		}
	}
	key := EngineVersionKey{Raw: trimmed, Class: 2}
	if m := engineBuildKeyPattern.FindStringSubmatch(trimmed); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			key.Class, key.Nums[0] = 1, n
		}
	}
	return key
}

func CompareEngineVersionKeys(a, b EngineVersionKey) int {
	if d := cmp.Or(cmp.Compare(b.Class, a.Class), cmp.Compare(a.Nums[0], b.Nums[0]), cmp.Compare(a.Nums[1], b.Nums[1]), cmp.Compare(a.Nums[2], b.Nums[2])); d != 0 {
		return d
	}
	if (len(a.Pre) == 0) != (len(b.Pre) == 0) {
		return pick(len(a.Pre) == 0, 1, -1)
	}
	for i := range min(len(a.Pre), len(b.Pre)) {
		numA, errA := strconv.Atoi(a.Pre[i])
		numB, errB := strconv.Atoi(b.Pre[i])
		var d int
		switch {
		case errA == nil && errB == nil:
			d = cmp.Compare(numA, numB)
		case errA == nil:
			d = -1
		case errB == nil:
			d = 1
		default:
			d = cmp.Compare(a.Pre[i], b.Pre[i])
		}
		if d != 0 {
			return d
		}
	}
	return cmp.Or(cmp.Compare(len(a.Pre), len(b.Pre)), cmp.Compare(a.Post, b.Post), cmp.Compare(b.Raw, a.Raw))
}

func CompareEngineVersionLabels(a, b string) int {
	return CompareEngineVersionKeys(ParseEngineVersionKey(a), ParseEngineVersionKey(b))
}

func engineEligibilityRank(state string) int {
	return pick(state == EngineCheckEligible, 2, pick(state == EngineCheckIneligible, 0, 1))
}

func engineDirMatchesVersion(eng EngineAsset) bool {
	slug := strings.ToLower(EngineDisambiguatorLabel(eng))
	ver := strings.ToLower(strings.TrimSpace(cmp.Or(EngineDisplayVersion(eng), eng.Version)))
	return slug != "" && ver != "" && (strings.Contains(slug, ver) || strings.Contains(slug, strings.TrimPrefix(ver, "v")))
}

func cmpBoolTrueFirst(a, b bool) int {
	if a == b {
		return 0
	}
	return pick(a, -1, 1)
}

func CompareEngineTiebreak(a, b EngineAsset) int {
	return cmp.Or(
		cmpBoolTrueFirst(a.Managed, b.Managed),
		cmpBoolTrueFirst(engineDirMatchesVersion(a), engineDirMatchesVersion(b)),
		CompareEngineVersionLabels(EngineDisambiguatorLabel(b), EngineDisambiguatorLabel(a)),
		cmp.Compare(a.Name, b.Name),
	)
}

func CompareEnginePreference(a, b EngineAsset, stateA, stateB string) int {
	return cmp.Or(
		cmpBoolTrueFirst(a.IsDefault, b.IsDefault),
		cmp.Compare(engineEligibilityRank(stateB), engineEligibilityRank(stateA)),
		CompareEngineVersionLabels(b.Version, a.Version),
		CompareEngineTiebreak(a, b),
	)
}

func ApplyDefaultEngineFlags(engines []EngineAsset, pinned, stateByPath map[string]string) {
	byTrack := map[string][]int{}
	for i := range engines {
		engines[i].TrackKey = cmp.Or(strings.TrimSpace(engines[i].TrackKey), EngineDefaultTrackKey(engines[i]))
		engines[i].IsDefault = false
		byTrack[engines[i].TrackKey] = append(byTrack[engines[i].TrackKey], i)
	}
	stateFor := func(p string) string {
		if len(stateByPath) == 0 {
			return ""
		}
		return cmp.Or(stateByPath[p], stateByPath[cleanOrCanonical(p)])
	}
	for track, idxs := range byTrack {
		if pinnedPath := strings.TrimSpace(pinned[track]); pinnedPath != "" {
			if pos := slices.IndexFunc(idxs, func(idx int) bool { return sameFileOrPath(engines[idx].Path, pinnedPath) }); pos >= 0 {
				engines[idxs[pos]].IsDefault = true
				continue
			}
		}
		best, bestState := idxs[0], stateFor(engines[idxs[0]].Path)
		for _, idx := range idxs[1:] {
			if candState := stateFor(engines[idx].Path); CompareEnginePreference(engines[idx], engines[best], candState, bestState) < 0 {
				best, bestState = idx, candState
			}
		}
		engines[best].IsDefault = true
	}
}

func (s *Service) SetDefaultEngine(engineName string) (SettingsResponse, *ApiError) {
	trimmed := strings.TrimSpace(engineName)
	if trimmed == "" {
		return SettingsResponse{}, Err("invalid_request")
	}
	reg := s.Registry()
	idx := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == trimmed })
	if idx < 0 || strings.TrimSpace(reg.Engines[idx].Path) == "" {
		return SettingsResponse{}, Err("not_found")
	}
	target := reg.Engines[idx]
	trackKey, canonPath := cmp.Or(strings.TrimSpace(target.TrackKey), EngineDefaultTrackKey(target)), cleanOrCanonical(target.Path)
	if trackKey == "" || canonPath == "" {
		return SettingsResponse{}, Err("invalid_request")
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	next := maps.Clone(u.DefaultEngines)
	if next == nil {
		next = map[string]string{}
	}
	next[trackKey] = canonPath
	u.DefaultEngines = next
	return s.saveSettings(u)
}

func pruneDefaultEngines(u *UserSettings, deletedPath string) bool {
	if u == nil || len(u.DefaultEngines) == 0 || strings.TrimSpace(deletedPath) == "" {
		return false
	}
	canonDel, changed, next := cleanOrCanonical(deletedPath), false, map[string]string{}
	for k, v := range u.DefaultEngines {
		if canonV := cleanOrCanonical(v); sameFileOrPath(canonV, canonDel) || pathWithinDirSameFS(canonDel, canonV) {
			changed = true
			continue
		}
		next[k] = v
	}
	if !changed {
		return false
	}
	if len(next) == 0 {
		u.DefaultEngines = nil
	} else {
		u.DefaultEngines = next
	}
	return true
}

func (s *Service) pruneDefaultEnginePath(deletedPath string) {
	if strings.TrimSpace(deletedPath) == "" {
		return
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	if pruneDefaultEngines(&u, deletedPath) {
		_, _ = s.saveSettings(u)
	}
}

// --- Superseded Engine Cleanup ---

type OldEngineCleanupItem struct {
	Name, Path, FamilyID, Version, TrackKey, TargetPath, Fingerprint string
	ReclaimableBytes                                                 *int64
}
type OldEngineCleanupPlan struct {
	FamilyID      string
	Items         []OldEngineCleanupItem
	TotalBytes    int64
	HasSizedItems bool
}

func CleanupCandidateEngines(familyID string, engines []EngineAsset, stateByName map[string]string) []EngineAsset {
	wantFamily, byTrack := EngineFamilyKey(familyID, familyID), map[string][]EngineAsset{}
	for _, eng := range engines {
		if EngineFamilyKey(eng.Family, eng.Name) == wantFamily {
			track := cmp.Or(strings.TrimSpace(eng.TrackKey), EngineDefaultTrackKey(eng))
			byTrack[track] = append(byTrack[track], eng)
		}
	}
	var candidates []EngineAsset
	for _, track := range slices.Sorted(maps.Keys(byTrack)) {
		list := byTrack[track]
		if len(list) <= 1 {
			continue
		}
		best := list[0]
		for _, cur := range list[1:] {
			if cmp.Or(
				cmp.Compare(engineEligibilityRank(stateByName[cur.Name]), engineEligibilityRank(stateByName[best.Name])),
				CompareEngineVersionLabels(cur.Version, best.Version),
				cmpBoolTrueFirst(best.IsDefault, cur.IsDefault),
				-CompareEngineTiebreak(cur, best),
			) > 0 {
				best = cur
			}
		}
		var trackCands []EngineAsset
		for _, eng := range list {
			if !eng.IsDefault && eng.Name != best.Name && eng.Managed && eng.Deletable && stateByName[eng.Name] != EngineCheckChecking {
				trackCands = append(trackCands, eng)
			}
		}
		sort.SliceStable(trackCands, func(i, j int) bool {
			return cmp.Or(CompareEngineVersionLabels(trackCands[j].Version, trackCands[i].Version), CompareEngineTiebreak(trackCands[i], trackCands[j])) < 0
		})
		candidates = append(candidates, trackCands...)
	}
	return candidates
}

func (s *Service) engineStatesByName(engines []EngineAsset) map[string]string {
	stateByPath := s.engineCheckStatesByPath()
	out := make(map[string]string, len(engines))
	for _, eng := range engines {
		out[eng.Name] = stateByPath[cleanOrCanonical(eng.Path)]
	}
	return out
}

func (s *Service) InspectOldEngineCleanup(familyID string) (OldEngineCleanupPlan, *ApiError) {
	wantFamily := EngineFamilyKey(familyID, familyID)
	if wantFamily == "" {
		return OldEngineCleanupPlan{}, Err("invalid_request")
	}
	reg := s.Registry()
	plan := OldEngineCleanupPlan{FamilyID: wantFamily}
	for _, eng := range CleanupCandidateEngines(wantFamily, reg.Engines, s.engineStatesByName(reg.Engines)) {
		info, apiErr := s.InspectDeleteAsset("engine", eng.Name)
		if apiErr != nil {
			continue
		}
		if info.ReclaimableBytes != nil {
			plan.TotalBytes += *info.ReclaimableBytes
			plan.HasSizedItems = true
		}
		plan.Items = append(plan.Items, OldEngineCleanupItem{
			Name: eng.Name, Path: eng.Path, FamilyID: wantFamily, Version: cmp.Or(EngineDisplayVersion(eng), eng.Version),
			TrackKey: eng.TrackKey, TargetPath: info.TargetPath, Fingerprint: info.Fingerprint, ReclaimableBytes: info.ReclaimableBytes,
		})
	}
	return plan, nil
}

func (s *Service) notifyEngineDeleted(publishUpdates bool) {
	s.mu.Lock()
	if s.batchDeleteRefreshDepth > 0 {
		s.batchDeleteRefreshPending = true
		s.batchDeletePublishUpdates = s.batchDeletePublishUpdates || publishUpdates
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.VerifyEngines()
	_ = s.RefreshAssets()
	if publishUpdates {
		s.publishEngineUpdatesEvent(false)
	}
}

func (s *Service) CleanupOldEngines(items []OldEngineCleanupItem) (int, *ApiError) {
	if len(items) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	busy := s.assetWorkspaceBusyLocked()
	if !busy {
		s.batchDeleteRefreshDepth++
	}
	s.mu.Unlock()
	if busy {
		return 0, workspaceBusyError()
	}
	defer func() {
		s.mu.Lock()
		s.batchDeleteRefreshDepth--
		run, pub := s.batchDeleteRefreshDepth == 0 && s.batchDeleteRefreshPending, s.batchDeletePublishUpdates
		if run {
			s.batchDeleteRefreshPending, s.batchDeletePublishUpdates = false, false
		}
		s.mu.Unlock()
		if run {
			s.VerifyEngines()
			_ = s.RefreshAssets()
			if pub {
				s.publishEngineUpdatesEvent(false)
			}
		}
	}()
	deleted, skipped := 0, 0
	for _, item := range items {
		reg, wantPath := s.Registry(), cleanOrCanonical(item.Path)
		idx := slices.IndexFunc(reg.Engines, func(eng EngineAsset) bool {
			return pick(wantPath != "", sameFileOrPath(cleanOrCanonical(eng.Path), wantPath), eng.Name == item.Name)
		})
		if idx < 0 {
			skipped++
			continue
		}
		matched := reg.Engines[idx]
		wantFamily, matchedPath := cmp.Or(EngineFamilyKey(item.FamilyID, item.FamilyID), EngineFamilyKey(matched.Family, matched.Name)), cleanOrCanonical(matched.Path)
		cands := CleanupCandidateEngines(wantFamily, reg.Engines, s.engineStatesByName(reg.Engines))
		ci := slices.IndexFunc(cands, func(c EngineAsset) bool {
			return c.Name == matched.Name && sameFileOrPath(cleanOrCanonical(c.Path), matchedPath)
		})
		if ci < 0 {
			skipped++
			continue
		}
		if apiErr := s.DeleteManagedAssetVerified("engine", cands[ci].Name, item.TargetPath, item.Fingerprint); apiErr != nil {
			return deleted, apiErr
		}
		deleted++
	}
	if deleted == 0 && skipped > 0 {
		return 0, deleteTargetChangedError()
	}
	return deleted, nil
}

// --- Managed Engine Manifest & Receipts ---

const (
	managedEngineDefinition      = "inferyard-managed-engine.v1"
	managedEngineReceiptName     = ".inferyard-managed-engine.json"
	managedEngineVenvInstallMode = "managed_venv"
	enginesManifestDefinition    = "inferyard-engines-manifest.v1"
	enginesManifestFilename      = "engines.manifest.json"
	maxEngineManifestBytes       = 4 << 20
)

type managedEngineReceipt struct {
	Definition  string `json:"definition"`
	Family      string `json:"family"`
	Version     string `json:"version"`
	ReleaseID   string `json:"release_id"`
	BuildID     string `json:"build_id"`
	InstallMode string `json:"install_mode"`
	SourceURL   string `json:"source_url"`
	InstalledAt string `json:"installed_at"`
}

type enginesManifestFile struct {
	Definition string                          `json:"definition"`
	UpdatedAt  string                          `json:"updated_at"`
	Engines    map[string]managedEngineReceipt `json:"engines"`
}

var engineManifestMu sync.Mutex

func sanitizeReceiptSourceURL(raw string) string {
	text := strings.TrimSpace(raw)
	u, err := url.Parse(text)
	if text == "" || err != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") {
		return text
	}
	u.User, u.ForceQuery, u.RawQuery, u.Fragment, u.RawFragment = nil, false, "", "", ""
	return u.String()
}

func engineManifestPathAndKey(engineDir string) (string, string, bool) {
	trimmed := strings.TrimSpace(engineDir)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", "", false
	}
	clean := filepath.Clean(trimmed)
	parent, key := filepath.Dir(clean), filepath.Base(clean)
	if parent == "" || parent == clean || key == "" || key == "." || key == ".." || key == string(filepath.Separator) {
		return "", "", false
	}
	return filepath.Join(parent, enginesManifestFilename), key, true
}

func isValidManagedReceipt(r managedEngineReceipt) bool {
	return r.Definition == managedEngineDefinition && strings.TrimSpace(r.Family) != "" && strings.TrimSpace(r.InstallMode) != ""
}

func sanitizeManagedReceiptForWrite(r managedEngineReceipt) (managedEngineReceipt, error) {
	r.Definition = cmp.Or(strings.TrimSpace(r.Definition), managedEngineDefinition)
	r.Family, r.Version, r.ReleaseID, r.BuildID = strings.TrimSpace(r.Family), strings.TrimSpace(r.Version), strings.TrimSpace(r.ReleaseID), strings.TrimSpace(r.BuildID)
	r.InstallMode, r.SourceURL, r.InstalledAt = strings.TrimSpace(r.InstallMode), sanitizeReceiptSourceURL(r.SourceURL), strings.TrimSpace(r.InstalledAt)
	if !isValidManagedReceipt(r) {
		return managedEngineReceipt{}, os.ErrInvalid
	}
	return r, nil
}

func readRegularBoundedFile(p string, maxBytes int64) ([]byte, bool) {
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxBytes {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil && int64(len(raw)) <= maxBytes
}

func loadEngineManifestLocked(manifestPath string) (enginesManifestFile, bool, error) {
	empty := enginesManifestFile{Definition: enginesManifestDefinition, Engines: map[string]managedEngineReceipt{}}
	if _, err := os.Lstat(manifestPath); os.IsNotExist(err) {
		return empty, false, nil
	}
	raw, ok := readRegularBoundedFile(manifestPath, maxEngineManifestBytes)
	if !ok {
		return empty, false, os.ErrInvalid
	}
	var doc enginesManifestFile
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Definition != enginesManifestDefinition {
		return empty, false, os.ErrInvalid
	}
	if doc.Engines == nil {
		doc.Engines = map[string]managedEngineReceipt{}
	}
	return doc, true, nil
}

func saveEngineManifestLocked(manifestPath string, doc enginesManifestFile) error {
	if isSymlinkPath(manifestPath) {
		return os.ErrInvalid
	}
	doc.Definition, doc.UpdatedAt = enginesManifestDefinition, now()
	if doc.Engines == nil {
		doc.Engines = map[string]managedEngineReceipt{}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomicPath(manifestPath, append(raw, '\n'), 0o700, 0o600)
}

func removeEngineManifestEntry(engineDir string) error {
	manifestPath, key, ok := engineManifestPathAndKey(engineDir)
	if !ok {
		return nil
	}
	engineManifestMu.Lock()
	defer engineManifestMu.Unlock()
	doc, exists, err := loadEngineManifestLocked(manifestPath)
	if !exists || err != nil {
		return err
	}
	if _, present := doc.Engines[key]; !present {
		return nil
	}
	delete(doc.Engines, key)
	return saveEngineManifestLocked(manifestPath, doc)
}

func writeManagedEngineReceipt(installDir string, receipt managedEngineReceipt) *ApiError {
	receiptPath := filepath.Join(installDir, managedEngineReceiptName)
	manifestPath, key, ok := engineManifestPathAndKey(installDir)
	if !ok || isSymlinkPath(installDir) || isSymlinkPath(receiptPath) {
		return Err("internal_error")
	}
	clean, err := sanitizeManagedReceiptForWrite(receipt)
	if err != nil {
		return Err("internal_error")
	}
	raw, err := json.MarshalIndent(clean, "", "  ")
	if err != nil || writeFileAtomicPath(receiptPath, append(raw, '\n'), 0o700, 0o600) != nil {
		return Err("internal_error")
	}
	engineManifestMu.Lock()
	doc, _, lerr := loadEngineManifestLocked(manifestPath)
	if lerr == nil {
		doc.Engines[key] = clean
		lerr = saveEngineManifestLocked(manifestPath, doc)
	}
	engineManifestMu.Unlock()
	if lerr != nil {
		return Err("internal_error")
	}
	return nil
}

func readManagedEngineReceipt(installDir string) (managedEngineReceipt, bool) {
	installDir = filepath.Clean(strings.TrimSpace(installDir))
	if installDir == "" || installDir == "." {
		return managedEngineReceipt{}, false
	}
	if manifestPath, key, ok := engineManifestPathAndKey(installDir); ok {
		engineManifestMu.Lock()
		doc, exists, err := loadEngineManifestLocked(filepath.Clean(manifestPath))
		engineManifestMu.Unlock()
		if exists && err == nil {
			if entry, found := doc.Engines[key]; found {
				entry.SourceURL = sanitizeReceiptSourceURL(entry.SourceURL)
				if isValidManagedReceipt(entry) {
					return entry, true
				}
			}
		}
	}
	if raw, ok := readRegularBoundedFile(filepath.Join(installDir, managedEngineReceiptName), maxInstallationBytes); ok {
		var r managedEngineReceipt
		if json.Unmarshal(raw, &r) == nil && isValidManagedReceipt(r) {
			r.SourceURL = sanitizeReceiptSourceURL(r.SourceURL)
			return r, true
		}
	}
	if r, ok := readStrataRuntimeReceipt(installDir); ok {
		return managedEngineReceipt{Definition: managedEngineDefinition, Family: "strata", Version: strings.TrimSpace(r.ReleaseVersion), InstallMode: ManagedStrataInstallMode, SourceURL: sanitizeReceiptSourceURL(r.Source)}, true
	}
	if hasPolystrataRuntimeReceipt(installDir) {
		return managedEngineReceipt{Definition: managedEngineDefinition, Family: "polystrata", Version: readInstallationVersion(filepath.Join(installDir, "installation.json")), InstallMode: "polystrata"}, true
	}
	return managedEngineReceipt{}, false
}

func isSelfContainedEngineInstallation(dir, instPath string) bool {
	decl, ok := readInstallationDecl(instPath)
	if !ok || !slices.Contains(validLocalEngineFamilies, decl.Family) || strings.TrimSpace(decl.Executable) == "" {
		return false
	}
	exe := strings.TrimSpace(decl.Executable)
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(dir, exe)
	}
	if _, err := os.Stat(exe); err != nil {
		return false
	}
	canonDir, e1 := canonical(dir)
	canonExeParent, e2 := canonical(filepath.Dir(exe))
	return e1 == nil && e2 == nil && (sameFileOrPath(canonDir, canonExeParent) || withinCanonicalDir(canonDir, canonExeParent))
}

func discoverManagedEngineInstallations(root string) []string {
	entries, err := os.ReadDir(strings.TrimSpace(root))
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		p := filepath.Join(dir, "installation.json")
		if !isRegularNonSymlink(p) {
			continue
		}
		receipt, managed := readManagedEngineReceipt(dir)
		if (managed && (receipt.InstallMode == managedEngineVenvInstallMode || receipt.Family == "ninfer")) ||
			hasPolystrataRuntimeReceipt(dir) || hasStrataRuntimeReceipt(dir) || isSelfContainedEngineInstallation(dir, p) {
			out = append(out, p)
		}
	}
	return out
}

func managedBinaryReceipt(sourceURL string) managedEngineReceipt {
	sourceURL = sanitizeReceiptSourceURL(sourceURL)
	receipt := managedEngineReceipt{Definition: managedEngineDefinition, Family: "llama-cpp", InstallMode: "binary", SourceURL: sourceURL, InstalledAt: now()}
	for _, family := range DefaultEngineCatalog().Families() {
		for _, release := range family.Releases {
			for _, build := range release.Builds {
				if build.AcquireMode == EngineAcquireDirect && build.PrimaryURL() == sourceURL {
					receipt.Family, receipt.Version, receipt.ReleaseID, receipt.BuildID = family.ID, release.Version, release.ID, build.ID
					return receipt
				}
			}
		}
	}
	if tag := cmp.Or(version.ExtractTagFromReleaseURL(sourceURL), version.ExtractRawTagFromReleaseURL(sourceURL)); tag != "" {
		receipt.Version = tag
	}
	if strings.Contains(strings.ToLower(sourceURL), "kvmem/kvmem") {
		receipt.Family = "ninfer"
	}
	return receipt
}

// --- Managed Venv Engine Install & Progress ---

type ManagedEngineInstallRequest struct {
	Family         string `json:"family"`
	ReleaseID      string `json:"release_id"`
	BuildID        string `json:"build_id"`
	TargetPlatform string `json:"target_platform,omitempty"`
}

var (
	managedEngineFindUV        = func(ctx context.Context, toolsDir string) (string, bool) { return findUV(ctx, toolsDir, true) }
	managedEngineDownloadUV    = downloadUV
	managedEngineCommandOutput = installCommandOutput
)

type installLineSinkCtxKey struct{}

func withInstallLineSink(ctx context.Context, fn func(string)) context.Context {
	return context.WithValue(ctx, installLineSinkCtxKey{}, fn)
}
func installLineSinkFromContext(ctx context.Context) func(string) {
	fn, _ := ctx.Value(installLineSinkCtxKey{}).(func(string))
	return fn
}

func runCombinedOutput(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	sink := installLineSinkFromContext(ctx)
	if sink == nil {
		return cmd.CombinedOutput()
	}
	var buf bytes.Buffer
	split := provisioning.NewLineSplitWriters(1, sink)[0]
	w := io.MultiWriter(&buf, split)
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	split.Flush()
	return buf.Bytes(), err
}

const managedInstallerPublishInterval = 250 * time.Millisecond

func (s *Service) setManagedEngineStage(d *downloadEntry, stage string, step int) {
	s.mu.Lock()
	prev := d.Task
	d.Task.Stage, d.Task.Step, d.Task.Percent, d.Task.Detail = stage, ptr(step), nil, nil
	advanceDownloadProgress(&d.Task, prev)
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	s.mu.Unlock()
}

func (s *Service) managedInstallerSink(d *downloadEntry) func(string) {
	inst := &provisioning.InstallerProgress{}
	var lastPublish time.Time
	return func(line string) {
		u := inst.Feed(line)
		if u.Kind == provisioning.InstallerLineIgnored {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if d.Task.State != "downloading" {
			return
		}
		prev := d.Task
		if u.Percent != nil {
			d.Task.Percent = ptr(*u.Percent)
		}
		if u.Detail != "" {
			d.Task.Detail = ptr(u.Detail)
		}
		advanceDownloadProgress(&d.Task, prev)
		if at := time.Now(); (u.Percent != nil && *u.Percent >= 100) || at.Sub(lastPublish) >= managedInstallerPublishInterval {
			lastPublish = at
			s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
		}
	}
}

func managedEngineRequestFromTask(task DownloadTask) (ManagedEngineInstallRequest, bool) {
	parts := strings.Split(task.RequestedSourceUrl, ":")
	if task.Kind != "engine" || len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ManagedEngineInstallRequest{}, false
	}
	return ManagedEngineInstallRequest{Family: parts[0], ReleaseID: parts[1], BuildID: parts[2]}, true
}

func managedEngineSourceURL(release EngineRelease, build EnginePlatformBuild) string {
	if build.ManagedSpec != nil && len(build.ManagedSpec.WheelURLs) > 0 {
		return build.ManagedSpec.WheelURLs[0]
	}
	return cmp.Or(build.PrimaryURL(), release.ReleaseURL)
}

func (s *Service) CreateManagedEngineInstall(ctx context.Context, req ManagedEngineInstallRequest) (DownloadTask, *ApiError) {
	return s.createManagedEngineInstallWithRetry(ctx, req, nil)
}

func (s *Service) createManagedEngineInstallWithRetry(ctx context.Context, req ManagedEngineInstallRequest, retry *downloadRetrySpec) (DownloadTask, *ApiError) {
	if isProvisioningCancelled(ctx, nil) {
		return DownloadTask{}, Err("cancelled")
	}
	plat := cmp.Or(strings.TrimSpace(req.TargetPlatform), CurrentPlatform())
	if plat != CurrentPlatform() {
		return DownloadTask{}, Err("invalid_request")
	}
	family, ok := DefaultEngineCatalog().FamilyByID(strings.TrimSpace(req.Family))
	var release EngineRelease
	var build EnginePlatformBuild
	foundBuild := false
	if ok {
		for _, r := range family.ReleasesForPlatform(plat, false) {
			if r.ID == strings.TrimSpace(req.ReleaseID) {
				if bi := slices.IndexFunc(r.Builds, func(b EnginePlatformBuild) bool {
					return b.ID == strings.TrimSpace(req.BuildID) && b.CanManagedVenvInstallOn(plat)
				}); bi >= 0 {
					release, build, foundBuild = r, r.Builds[bi], true
					break
				}
			}
		}
	}
	if !foundBuild {
		return DownloadTask{}, Err("invalid_request")
	}
	u, root, failure := s.prepareDownloadEnv("engine")
	if failure != nil {
		return DownloadTask{}, failure
	}
	sourceURL, identity := managedEngineSourceURL(release, build), family.ID+":"+release.ID+":"+build.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	if isProvisioningCancelled(ctx, nil) {
		return DownloadTask{}, Err("cancelled")
	}
	if existing, err := s.admitDownloadWithRetryLocked(retry); err != nil || existing.TaskId != "" {
		return existing, err
	}
	retryOf := retryTaskID(retry)
	if existing, found := s.activeDownloadMatchLocked(retryOf, "engine", root, sourceURL, identity); found {
		return existing, nil
	}
	outName, outDir, _, _, failure := s.resolveOutputWithRetryLocked(root, "engine", u, sourceURL, "", sanitizeEngineUpdateOutName(family.ID, strings.TrimPrefix(release.Version, "v")), retry)
	if failure != nil {
		return DownloadTask{}, failure
	}
	taskCtx, cancel := context.WithCancel(cmp.Or[context.Context](s.ctx, context.Background()))
	d := &downloadEntry{Task: DownloadTask{
		Kind: "engine", DisplayName: family.Name + " · " + release.Version, TaskId: uuid(),
		State: "downloading", Stage: "preparing_uv", SourceUrl: sourceURL, RequestedSourceUrl: identity,
		OutName: outName, OutDir: outDir, Step: ptr(1), StepTotal: ptr(4), StartedAt: now(),
	}, cancel: cancel, retryOf: retryOf}
	snap := s.registerDownloadLocked(d)
	go s.runManagedEngineInstall(taskCtx, d, family, release, build)
	return snap, nil
}

func managedEnginePython(venvDir string) string {
	return pickStr(runtime.GOOS == "windows", filepath.Join(venvDir, "Scripts", "python.exe"), filepath.Join(venvDir, "bin", "python3"))
}

func (s *Service) runManagedEngineCommand(ctx context.Context, p string, args ...string) *ApiError {
	if s != nil {
		if !s.beginExec() {
			return Err("cancelled")
		}
		defer s.execWG.Done()
	}
	out, err := managedEngineCommandOutput(ctx, p, args...)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return Err("cancelled")
	}
	apiErr := Err("engine_install_failed")
	apiErr.Message = l10n.TR("core.managed_engine.err.command_failed")
	if tail := summarizeLogTail(string(out), 8); tail != "" {
		apiErr.Details = map[string]any{"log_tail": tail}
	} else if detail := sanitizeErrorDetail(err.Error()); detail != "" {
		apiErr.Details = map[string]any{"detail": detail}
	}
	return apiErr
}

func (s *Service) cleanupPartialManagedInstall(outDir string) {
	if !isNonSymlinkDir(outDir) {
		return
	}
	enginesRoot := workspaceEnginesRoot(s.userSettings(), s.paths)
	if canonOut, err := canonical(outDir); enginesRoot != "" && err == nil {
		if _, ok := strictlyInsideAnyRoot(canonOut, []string{enginesRoot}); ok {
			_ = os.RemoveAll(canonOut)
			_ = removeEngineManifestEntry(canonOut)
		}
	}
}

func (s *Service) runManagedEngineInstall(ctx context.Context, d *downloadEntry, family EngineFamilyCatalog, release EngineRelease, build EnginePlatformBuild) {
	defer d.cancel()
	ctx = withInstallDownloadSource(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), s.DownloadSource())
	failCleanup := func(failure *ApiError) {
		s.cleanupPartialManagedInstall(d.Task.OutDir)
		s.finishManagedEngineInstall(ctx, d, "", failure)
	}
	toolsDir := s.toolsDir()
	var uvPath string
	if s.beginExec() {
		uvPath, _ = managedEngineFindUV(ctx, toolsDir)
		s.execWG.Done()
	}
	var failure *ApiError
	if uvPath == "" {
		uvPath, failure = managedEngineDownloadUV(ctx, toolsDir)
	}
	if failure != nil || ctx.Err() != nil {
		s.finishManagedEngineInstall(ctx, d, "", failure)
		return
	}
	if os.MkdirAll(d.Task.OutDir, 0o700) != nil {
		s.finishManagedEngineInstall(ctx, d, "", Err("internal_error"))
		return
	}
	s.setManagedEngineStage(d, "creating_venv", 2)
	venvDir := filepath.Join(d.Task.OutDir, "venv")
	if failure := s.runManagedEngineCommand(ctx, uvPath, "venv", "--python", cmp.Or(strings.TrimSpace(build.ManagedSpec.Python), "3.12"), venvDir); failure != nil || ctx.Err() != nil {
		failCleanup(failure)
		return
	}
	s.setManagedEngineStage(d, "installing_packages", 3)
	wheelSpecs, wheelCleanup, failure := s.stageManagedInstallWheels(ctx, build.ManagedSpec.WheelURLs)
	if wheelCleanup != nil {
		defer wheelCleanup()
	}
	if failure != nil || ctx.Err() != nil {
		failCleanup(failure)
		return
	}
	args := append(append([]string{"pip", "install", "--python", managedEnginePython(venvDir)}, wheelSpecs...), build.ManagedSpec.Packages...)
	installCtx, cancel := context.WithTimeout(withInstallLineSink(ctx, s.managedInstallerSink(d)), 30*time.Minute)
	failure = s.runManagedEngineCommand(installCtx, uvPath, args...)
	cancel()
	if failure != nil || ctx.Err() != nil {
		failCleanup(failure)
		return
	}
	receipt := managedEngineReceipt{
		Definition: managedEngineDefinition, Family: family.ID, Version: release.Version, ReleaseID: release.ID,
		BuildID: build.ID, InstallMode: managedEngineVenvInstallMode, SourceURL: managedEngineSourceURL(release, build), InstalledAt: now(),
	}
	if failure := writeManagedEngineReceipt(d.Task.OutDir, receipt); failure != nil || ctx.Err() != nil {
		failCleanup(failure)
		return
	}
	s.setManagedEngineStage(d, "registering_engine", 4)
	instPath := filepath.Join(d.Task.OutDir, "installation.json")
	parsed, failure := runInitEngineInstallation(ctx, engines.InitInstallationOptions{
		Family: family.ID, Executable: managedEnginePython(venvDir), OutPath: instPath, WorkingDirectory: d.Task.OutDir, RuntimeRoots: []string{venvDir},
	}, "")
	if failure == nil && !sameInstallationOutPath(parsed.Out, instPath) {
		failure = Err("engine_init_invalid_response")
	}
	if failure == nil {
		_, failure = s.registerEngineInstallationForDownload(ctx, instPath, d)
	}
	if failure != nil {
		instPath = ""
		s.cleanupPartialManagedInstall(d.Task.OutDir)
	}
	if s.finishManagedEngineInstall(ctx, d, instPath, failure) {
		s.VerifyEngines()
		_ = s.RefreshAssets()
		s.publishEngineUpdatesEvent(false)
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
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return nil, nil, Err("cancelled")
	}
	if provisioning.IsWheelStageNetworkError(ctx, err) {
		return wheelURLs, nil, nil
	}
	apiErr := apiErrorWithDetail("engine_install_failed", err.Error())
	apiErr.Message = l10n.TR("core.managed_engine.err.command_failed")
	return nil, nil, apiErr
}

func (s *Service) finishManagedEngineInstall(ctx context.Context, d *downloadEntry, installationPath string, failure *ApiError) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	d.Task.FinishedAt, d.Task.Stage = ptr(now()), ""
	switch {
	case failure == nil && d.commitSealed, failure == nil && ctx.Err() == nil:
		d.Task.State, d.Task.Percent, d.Task.InstallationPath, d.Task.EnginePath = "done", ptr(100.0), ptr(installationPath), ptr(installationPath)
		advanceDownloadProgress(&d.Task, d.Task)
	case ctx.Err() != nil || (failure != nil && failure.Code == "cancelled"):
		d.Task.State = "cancelled"
	default:
		d.Task.State, d.Task.Error = "failed", failure
	}
	doneOK := d.Task.State == "done"
	s.pruneTerminalDownloadsLocked()
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	return doneOK
}

// --- Managed Engine Delete & Directory Safety ---

type inodeAcc struct {
	size         int64
	nlink, count uint64
}
type inodeByteCounter struct {
	inodes map[fileInodeKey]*inodeAcc
	direct int64
}

func newInodeByteCounter() *inodeByteCounter {
	return &inodeByteCounter{inodes: map[fileInodeKey]*inodeAcc{}}
}

func (c *inodeByteCounter) add(p string, info os.FileInfo) {
	if info == nil || !info.Mode().IsRegular() {
		return
	}
	if key, nlink, ok := fileInodeLinks(p, info); ok {
		acc, exists := c.inodes[key]
		if !exists {
			acc = &inodeAcc{size: info.Size(), nlink: nlink}
			c.inodes[key] = acc
		}
		acc.count++
		return
	}
	c.direct += info.Size()
}

func (c *inodeByteCounter) total() int64 {
	total := c.direct
	for _, acc := range c.inodes {
		if acc.count >= acc.nlink {
			total += acc.size
		}
	}
	return total
}

func (s *Service) beginAssetDelete(busyFn func() bool) (UserSettings, *BoundPaths, func(), *ApiError) {
	s.mu.Lock()
	busy := s.assetWorkspaceBusyLocked()
	if busyFn != nil {
		busy = busyFn()
	}
	if busy {
		s.mu.Unlock()
		return UserSettings{}, nil, nil, workspaceBusyError()
	}
	s.deletingAssets++
	u, paths := clone(s.settings), s.paths
	s.mu.Unlock()
	return u, paths, func() { s.mu.Lock(); s.deletingAssets--; s.mu.Unlock() }, nil
}

func (s *Service) stageUninstallManagedDirLocked(u UserSettings, installDir string, removeRaw map[string]bool) (string, *ApiError) {
	stagedDir := filepath.Join(filepath.Dir(installDir), ".inferyard-uninstall-"+filepath.Base(installDir)+"-"+uuid())
	if os.Rename(installDir, stagedDir) != nil {
		return "", Err("internal_error")
	}
	nextU := clone(u)
	prunedDefault := pruneDefaultEngines(&nextU, installDir)
	if len(removeRaw) > 0 || prunedDefault {
		if len(removeRaw) > 0 {
			nextU.EngineInstallations = slices.DeleteFunc(slices.Clone(nextU.EngineInstallations), func(raw string) bool { return removeRaw[raw] })
		}
		if _, saveErr := s.saveSettings(nextU); saveErr != nil {
			_ = os.Rename(stagedDir, installDir)
			return "", saveErr
		}
	}
	return stagedDir, nil
}

func (s *Service) finishUninstallManagedDir(stagedDir, installDir, engPath string, pruneModels bool) (bool, *ApiError) {
	rmErr := removeStagedManagedEngineDir(stagedDir)
	_ = removeEngineManifestEntry(installDir)
	s.mu.Lock()
	s.pruneAssetSnapshotLocked("engine", installDir)
	if pruneModels {
		s.pruneAssetSnapshotLocked("model", installDir)
	}
	s.mu.Unlock()
	s.pruneEngineCheckPaths(func(p string) bool {
		return (engPath != "" && sameDirectoryEntry(p, engPath)) || pathWithinDirSameFS(installDir, p)
	})
	if rmErr != nil && !os.IsNotExist(rmErr) {
		apiErr := Err("internal_error")
		apiErr.Message = l10n.TR("core.asset.err.polystrata_staged_cleanup_failed")
		return true, apiErr
	}
	return true, nil
}

func (s *Service) deleteManagedLocalInstallationEngine(name string, eng EngineAsset, expectedTarget, expectedFP string) *ApiError {
	switch {
	case eng.Family == "polystrata":
		unregistered, err := s.deleteManagedPolystrataInstall(name, eng.Path, "", expectedTarget, expectedFP, nil)
		if unregistered || err == nil {
			s.notifyEngineDeleted(false)
		}
		return err
	case eng.Family == "strata":
		err := s.runDeleteManagedDirEngine(eng, expectedTarget, expectedFP, managedStrataScope, managedStrataInstallDirResolver, nil)
		if err == nil {
			s.notifyEngineDeleted(true)
		}
		return err
	case eng.InstallMode == managedEngineVenvInstallMode || (eng.InstallMode == "binary" && eng.Family == "ninfer"):
		err := s.runDeleteManagedDirEngine(eng, expectedTarget, expectedFP, managedVenvScope, managedVenvInstallDirResolver, nil)
		if err == nil {
			s.notifyEngineDeleted(true)
		}
		return err
	default:
		return errAssetNotDeletable()
	}
}

func managedVenvHasExternalDependents(installDir, selfCanonPath string, engines []registryEntry) bool {
	if otherEngineSharesInstallDir(installDir, selfCanonPath, engines) {
		return true
	}
	for _, other := range engines {
		if other.installation == "" || sameDirectoryEntry(other.path, selfCanonPath) {
			continue
		}
		if decl, ok := readInstallationDecl(other.installation); ok && slices.ContainsFunc(decl.referencedPaths(), func(raw string) bool {
			t := strings.TrimSpace(raw)
			return t != "" && (pathWithinDirSameFS(installDir, t) || pathWithinDirSameFS(installDir, cleanOrCanonical(t)))
		}) {
			return true
		}
	}
	return false
}

func managedVenvInstallDir(rawInstPath, canonInstPath, wsEnginesRoot string, resultsRoot *string) (string, managedEngineReceipt, bool) {
	if filepath.Base(canonInstPath) != "installation.json" {
		return "", managedEngineReceipt{}, false
	}
	installDir, ok := managedEngineInstallDir(rawInstPath, canonInstPath, wsEnginesRoot, resultsRoot)
	if !ok {
		return "", managedEngineReceipt{}, false
	}
	receipt, ok := readManagedEngineReceipt(installDir)
	if !ok || !(receipt.InstallMode == managedEngineVenvInstallMode || (receipt.InstallMode == "binary" && receipt.Family == "ninfer")) {
		return "", managedEngineReceipt{}, false
	}
	decl, ok := readInstallationDecl(canonInstPath)
	if !ok || decl.Family != receipt.Family {
		return "", managedEngineReceipt{}, false
	}
	return installDir, receipt, true
}

func inspectDirTree(root string) (int64, string, error) {
	counter, h := newInodeByteCounter(), sha256.New()
	var safetyErr error
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			safetyErr = cmp.Or(safetyErr, walkErr)
			_, _ = fmt.Fprintf(h, "err|%s|%v\n", p, walkErr)
			return nil
		}
		if !d.IsDir() && isSealedEvidenceMarker(d.Name()) && safetyErr == nil {
			safetyErr = errUnsafeAssetTree
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			rel = p
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(p)
			_, _ = fmt.Fprintf(h, "sym|%s|%s\n", rel, target)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			_, _ = fmt.Fprintf(h, "dir|%s\n", rel)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			_, _ = fmt.Fprintf(h, "stat|%s|%v\n", rel, err)
			return nil
		}
		_, _ = fmt.Fprintf(h, "file|%s|%d|%d\n", rel, info.Size(), info.ModTime().UnixNano())
		counter.add(p, info)
		return nil
	})
	return counter.total(), hex.EncodeToString(h.Sum(nil)), safetyErr
}

var removeStagedManagedEngineDir = os.RemoveAll

type managedInstallDirResolver func(u UserSettings, paths *BoundPaths, rawPath, canonPath string) (string, bool)

const (
	managedVenvScope   = "managed_venv_engine"
	managedStrataScope = "managed_strata_engine"
)

func managedVenvInstallDirResolver(u UserSettings, paths *BoundPaths, rawPath, canonPath string) (string, bool) {
	installDir, _, ok := managedVenvInstallDir(rawPath, canonPath, workspaceEnginesRoot(u, paths), derivedResultsRoot(u, paths))
	return installDir, ok
}
func managedStrataInstallDirResolver(u UserSettings, paths *BoundPaths, rawPath, canonPath string) (string, bool) {
	return managedStrataInstallDir(rawPath, canonPath, workspaceEnginesRoot(u, paths), derivedResultsRoot(u, paths))
}

func (s *Service) inspectManagedDirEngineDelete(u UserSettings, paths *BoundPaths, eng EngineAsset, scope string, resolve managedInstallDirResolver) (AssetDeleteInfo, *ApiError) {
	installDir, ok := resolve(u, paths, s.findAssetRawPath("engine", eng.Name, eng.Path), eng.Path)
	if !ok {
		return AssetDeleteInfo{}, errAssetNotDeletable()
	}
	reclaimable, manifestHash, safeErr := inspectDirTree(installDir)
	if safeErr != nil || managedVenvHasExternalDependents(installDir, eng.Path, s.registry().engines) {
		return AssetDeleteInfo{}, errAssetNotDeletable()
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|true|%d|%s", scope, installDir, reclaimable, manifestHash)))
	return AssetDeleteInfo{Kind: "engine", Name: eng.Name, TargetPath: installDir, Fingerprint: hex.EncodeToString(sum[:]), ReclaimableBytes: ptr(reclaimable), Scope: scope}, nil
}

func (s *Service) replacedEngineBusyFn(replaced *replacedEngineTarget) func() bool {
	if replaced == nil {
		return nil
	}
	return func() bool {
		return s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 ||
			s.deletingAssets > 0 || s.isEngineActiveLocked(replaced.name, replaced.entry) || s.isEngineDirInUseLocked(replaced.dir)
	}
}

func collectInstallationsWithinDir(installations []string, installDir string) map[string]bool {
	removeRaw := map[string]bool{}
	for _, rawInst := range installations {
		if canon, err := canonical(rawInst); err == nil && pathWithinDirSameFS(installDir, canon) {
			removeRaw[rawInst] = true
		}
	}
	return removeRaw
}

func (s *Service) runDeleteManagedDirEngine(eng EngineAsset, expectedTarget, expectedFP, scope string, resolve managedInstallDirResolver, replaced *replacedEngineTarget) *ApiError {
	rawPath := s.findAssetRawPath("engine", eng.Name, eng.Path)
	if replaced != nil {
		rawPath = cmp.Or(entryRawOrPath(replaced.entry), rawPath)
	}
	stagedDir, installDir, stageErr := func() (string, string, *ApiError) {
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
		u, paths, done, busyErr := s.beginAssetDelete(s.replacedEngineBusyFn(replaced))
		if busyErr != nil {
			return "", "", busyErr
		}
		defer done()
		dir, ok := resolve(u, paths, rawPath, eng.Path)
		if !ok || managedVenvHasExternalDependents(dir, eng.Path, s.registry().engines) {
			return "", "", errAssetNotDeletable()
		}
		if _, _, err := inspectDirTree(dir); err != nil {
			return "", "", errAssetNotDeletable()
		}
		if expectedTarget != "" && (!sameFileOrPath(dir, expectedTarget) || (expectedFP != "" && standardAssetDeleteFingerprint(scope, dir) != expectedFP)) {
			return "", "", deleteTargetChangedError()
		}
		staged, err := s.stageUninstallManagedDirLocked(u, dir, collectInstallationsWithinDir(u.EngineInstallations, dir))
		return staged, dir, err
	}()
	if stageErr != nil {
		return stageErr
	}
	_, apiErr := s.finishUninstallManagedDir(stagedDir, installDir, "", false)
	return apiErr
}
