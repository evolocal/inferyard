package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"inferyard/internal/engines"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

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
	fn := checkEngine
	checkEngineMu.RUnlock()
	return fn
}

func SetTestCheckEngine(fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error)) func() {
	checkEngineMu.Lock()
	prev := checkEngine
	checkEngine = fn
	checkEngineMu.Unlock()
	return func() {
		checkEngineMu.Lock()
		checkEngine = prev
		checkEngineMu.Unlock()
	}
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

func legacyEngineCheckOptions(path, receipt string) engines.CheckOptions {
	if runtime.GOOS == "windows" {
		return engines.CheckOptions{RuntimeReceiptPath: receipt}
	}
	return engines.CheckOptions{EnginePath: path}
}

func libraryFingerprint(enginePath string) string {
	dir := filepath.Dir(enginePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	extension := map[string]string{"windows": ".dll", "linux": ".so"}[runtime.GOOS]
	if extension == "" {
		extension = ".dylib"
	}
	var records []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if (extension == ".so" && !strings.Contains(name, ".so")) || (extension != ".so" && !strings.HasSuffix(strings.ToLower(name), extension)) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			p := filepath.Join(dir, name)
			target, linkErr := os.Readlink(p)
			record := fmt.Sprintf("%s|link|%s|%v", name, target, linkErr)
			if info, err := os.Stat(p); err == nil {
				record += fmt.Sprintf("|%d|%d", info.Size(), info.ModTime().UnixNano())
			} else {
				record += "|dangling"
			}
			records = append(records, record)
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			records = append(records, fmt.Sprintf("%s|%d|%d", name, info.Size(), info.ModTime().UnixNano()))
		}
	}
	sort.Strings(records)
	h := sha256.New()
	for _, record := range records {
		h.Write([]byte(record))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func engineCheckKey(path, receipt string, modified time.Time) string {
	stamp := "missing"
	if info, err := os.Stat(receipt); err == nil {
		stamp = fmt.Sprintf("%d|%d", info.ModTime().UnixNano(), info.Size())
	}
	return fmt.Sprintf("%d|%s|%s|%s", modified.UnixNano(), libraryFingerprint(path), receipt, stamp)
}

func checkEngineDirect(
	ctx context.Context,
	fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error),
	path, receipt string,
) (inferyard.EngineCheck, *ApiError) {
	result, failure := runEngineCheckOpts(ctx, fn, legacyEngineCheckOptions(path, receipt))
	if failure == nil && result.VerificationScope != "" {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	return result, failure
}

func checkInstallationDirect(
	ctx context.Context,
	fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error),
	path string,
) (inferyard.EngineCheck, *ApiError) {
	result, failure := runEngineCheckOpts(ctx, fn, engines.CheckOptions{InstallationPath: path})
	if failure == nil && result.VerificationScope != "installation_runtime_closure_only" {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	if failure == nil && !result.Eligible {
		result.Reason = ptr(localInstallationReason(str(result.Reason)))
	}
	return result, failure
}

func runEngineCheckOpts(
	ctx context.Context,
	fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error),
	opts engines.CheckOptions,
) (inferyard.EngineCheck, *ApiError) {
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
	return parseEngineCheckExecution(execRes)
}

func parseEngineCheckExecution(execRes *engines.CheckExecution) (inferyard.EngineCheck, *ApiError) {
	raw, err := commandEnvelope("engine check", execRes.Status, execRes.Completeness, execRes.Limitations, execRes.Details)
	if err != nil {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	result, err := inferyard.ParseEngineCheck(raw, execRes.ExitCode)
	if err != nil {
		return inferyard.EngineCheck{}, Err("engine_check_invalid_response")
	}
	if execRes.ExitCode == inferyard.ExitBlocked || execRes.ExitCode == inferyard.ExitCancelled || execRes.ExitCode == inferyard.ExitToolError {
		code := "engine_check_error"
		if execRes.ExitCode == inferyard.ExitBlocked {
			code = "cli_blocked"
		} else if execRes.ExitCode == inferyard.ExitCancelled {
			code = "cancelled"
		}
		e := Err(code)
		populateCLIExecutionError(e, &inferyard.CommandResult{Limitations: result.Limitations, Details: result.ErrorDetails}, nil)
		return result, e
	}
	return result, nil
}

func collectEngineCheckTargets(
	entries []registryEntry,
	fn func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error),
) []engineCheckTarget {
	targets := make([]engineCheckTarget, 0, len(entries))
	for _, e := range entries {
		key := engineCheckKey(e.path, e.receipt, e.modified)
		if e.installation != "" {
			key = installationKey(e.installation)
		}
		targets = append(targets, engineCheckTarget{
			name: e.engine.Name, path: e.path, receipt: e.receipt, installation: e.installation,
			key: key, checkFn: fn,
		})
	}
	return targets
}

func (s *Service) selectPendingEngineChecksLocked(targets []engineCheckTarget) []engineCheckTarget {
	var todo []engineCheckTarget
	for _, t := range targets {
		if entry, ok := s.checks[t.path]; ok && entry.key == t.key && (entry.verified || time.Since(entry.failedAt) < s.checkRetry) {
			continue
		}
		if !s.checkInflight[t.path] {
			s.checkInflight[t.path] = true
			todo = append(todo, t)
		}
	}
	return todo
}

func (s *Service) VerifyEngines() {
	if s.Closing() {
		return
	}
	engines := s.registryEngines()
	targets := collectEngineCheckTargets(engines, currentCheckEngine())
	s.checkMu.Lock()
	if s.checkCLI != engineCheckCLIKey {
		s.resetEngineCheckCacheLocked(engineCheckCLIKey)
	}
	for i := range targets {
		targets[i].generation = s.checkGeneration
	}
	s.checkNames = targets
	s.checkSupported = true
	todo := s.selectPendingEngineChecksLocked(targets)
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

func eligibilityFromCheckError(e *ApiError) EngineEligibility {
	el := EngineEligibility{State: EngineCheckUnknown, Reason: e.Code, Detail: engineCheckErrorDetail(e)}
	if len(e.Limitations) > 0 {
		el.Reason = e.Limitations[0]
	}
	return el
}

func evaluateEngineCheckTarget(parentCtx context.Context, t engineCheckTarget) (EngineEligibility, bool) {
	if t.installation == "" && runtime.GOOS == "windows" && t.receipt == "" {
		return EngineEligibility{State: EngineCheckUnknown, Reason: "runtime_receipt_missing"}, false
	}
	timeout := 30 * time.Second
	if t.installation != "" {
		timeout = installationCheckTimeout
	}
	ctx, cancel := context.WithTimeout(normalizeProgressCtx(parentCtx), timeout)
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
		result, e = checkEngineDirect(ctx, fn, t.path, t.receipt)
	}
	eligibility, verified := EngineEligibility{State: EngineCheckUnknown, Reason: "engine_check_error"}, false
	switch {
	case e == nil && result.Eligible:
		eligibility, verified = eligibleFromCheckResult(result, false), true
	case e == nil:
		eligibility, verified = EngineEligibility{State: EngineCheckIneligible, Reason: str(result.Reason), Release: result.ExpectedRelease}, true
	default:
		eligibility = eligibilityFromCheckError(e)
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

func engineCheckErrorDetail(e *ApiError) string {
	if e == nil || len(e.Details) == 0 {
		return ""
	}
	if raw, ok := e.Details["detail"].(string); ok {
		if single := strings.Join(strings.Fields(sanitizeErrorDetail(raw)), " "); single != "" {
			return truncateUTF8Bytes(single, 200)
		}
	}
	return ""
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
	cliKey := engineCheckCLIKey
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if s.checks == nil {
		s.checks = map[string]engineCheckEntry{}
	}
	if s.checkInflight == nil {
		s.checkInflight = map[string]bool{}
	}
	if s.checkCLI == "" {
		s.checkCLI, s.checkSupported = cliKey, true
	} else if s.checkCLI != cliKey {
		s.resetEngineCheckCacheLocked(cliKey)
	}
	return cliKey, s.checkGeneration
}

func (s *Service) cacheInstallationCheck(cliKey string, generation uint64, path, key string, result inferyard.EngineCheck) {
	if !result.Eligible {
		return
	}
	eligibility := eligibleFromCheckResult(result, true)
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	if s.checkCLI != cliKey || s.checkGeneration != generation || s.checkInflight[path] {
		return
	}
	if s.checks == nil {
		s.checks = map[string]engineCheckEntry{}
	}
	s.checks[path] = engineCheckEntry{key: key, verified: true, result: eligibility}
	s.checkMutSeq.Add(1)
}

func (s *Service) resetEngineChecks() {
	if s == nil {
		return
	}
	s.checkMu.Lock()
	s.resetEngineCheckCacheLocked("")
	s.checkMu.Unlock()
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
