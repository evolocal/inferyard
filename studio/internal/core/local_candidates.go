package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/studio/internal/inferyard"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type CandidateAssets struct {
	ModelPath          string `json:"model_path"`
	EnginePath         string `json:"engine_path"`
	InstallationSHA256 string `json:"installation_sha256,omitempty"`
}

type LocalCandidateRequest struct {
	ModelName, EngineName string
	Bundles               []string
	ServicePID            int64
	Endpoint              string
	ReasoningMode         string
}

type CandidateRun struct {
	CandidatePath string
	Bundle        string
	Family        string
	Description   *inferyard.CandidateDescription
}

type preparedBundleTarget struct {
	bundle, bundlePath, outputDir string
}

type batchCreateCandidateItem struct {
	Bundle      string          `json:"bundle"`
	BundleID    string          `json:"bundle_id"`
	Out         string          `json:"out"`
	Candidate   string          `json:"candidate"`
	Description json.RawMessage `json:"description"`
}

type batchCreateDetails struct {
	Family            string                     `json:"family"`
	DeclarationSHA256 string                     `json:"declaration_sha256"`
	Candidates        []batchCreateCandidateItem `json:"candidates"`
}

func (s *Service) CandidateAssets(candidate string) (CandidateAssets, *ApiError) {
	desc, failure := s.DescribeCandidate(s.ctx, candidate)
	if failure != nil {
		return CandidateAssets{}, failure
	}
	res := CandidateAssets{ModelPath: desc.Assets.Model.Path}
	if desc.Assets.Installation != nil {
		res.InstallationSHA256 = desc.Assets.Installation.DeclarationSHA256
	} else if desc.Assets.Engine != nil {
		res.EnginePath = desc.Assets.Engine.Path
	}
	return res, nil
}

func (s *Service) candidateEngineArgs(args []string, name, platform string) ([]string, *ApiError) {
	for _, entry := range s.registry().engines {
		if entry.engine.Name != name {
			continue
		}
		if entry.installation != "" {
			return nil, Err("local_engine_requires_explicit_candidate")
		}
		flag, path, opposite := "--engine", entry.path, "--runtime-receipt"
		if platform == "windows" {
			flag, path, opposite = "--runtime-receipt", entry.receipt, "--engine"
			if path == "" {
				return nil, Err("runtime_receipt_missing")
			}
		}
		clean := make([]string, 0, len(args))
		for i := 0; i < len(args); i++ {
			if args[i] == opposite {
				i++
				continue
			}
			clean = append(clean, args[i])
		}
		return resourceArg(clean, flag, path), nil
	}
	return nil, Err("not_found")
}

func (s *Service) candidateFile(candidate string) (string, *ApiError) {
	workspace := workspaceRoot(s.userSettings())
	if workspace == nil {
		return "", Conflict("settings_incomplete")
	}
	path, err := Resolve(*workspace, candidate)
	if err != nil {
		return "", Err("invalid_request")
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		path = filepath.Join(path, "candidate.toml")
	}
	if path, err = Resolve(*workspace, path); err != nil {
		return "", Err("invalid_request")
	}
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return "", Err("not_found")
	}
	return path, nil
}

func installationsFingerprint(installations []string) string {
	if len(installations) == 0 {
		return ""
	}
	var b strings.Builder
	for _, raw := range installations {
		b.WriteString(raw)
		if st, err := os.Stat(raw); err == nil {
			fmt.Fprintf(&b, ":%d:%d;", st.Size(), st.ModTime().UnixNano())
		} else {
			b.WriteString(":missing;")
		}
	}
	return b.String()
}

func statPair(path string) (size, modTime int64, ok bool) {
	if strings.TrimSpace(path) == "" {
		return 0, 0, true
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	return st.Size(), st.ModTime().UnixNano(), true
}

func statMatches(path string, wantSize, wantModTime int64) bool {
	sz, mt, ok := statPair(path)
	return ok && sz == wantSize && mt == wantModTime
}

func dirExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return true
	}
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func candidateEngineExecPath(desc inferyard.CandidateDescription) string {
	if desc.Assets.Engine != nil && strings.TrimSpace(desc.Assets.Engine.Path) != "" {
		return desc.Assets.Engine.Path
	}
	if desc.Launch.Kind == "direct_process" && len(desc.Launch.Argv) > 0 {
		return strings.TrimSpace(desc.Launch.Argv[0])
	}
	return ""
}

func candidateDescribeCacheKey() string {
	return "go|" + strings.TrimSpace(os.Getenv("INFERYARD_NODE_STATE_DIR"))
}

func isContextCancel(ctx context.Context, err error) bool {
	return (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func candidateDescribeLimitationError(code, limitation string) *ApiError {
	e := Err(code)
	if trimmed := strings.TrimSpace(limitation); trimmed != "" {
		e.Limitations = []string{trimmed}
	}
	return e
}

func classifyCandidateDescribeError(err error) *ApiError {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Err("cancelled")
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		e := Err("cli_blocked")
		e.Limitations = []string{"invalid_input"}
		e.Details = map[string]any{
			"field":  sanitizeErrorDetail(ce.Field),
			"reason": sanitizeErrorDetail(ce.Reason),
			"detail": sanitizeErrorDetail(ce.Error()),
		}
		return e
	}
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		return candidateDescribeLimitationError("cli_blocked", pe.Code)
	}
	var prep *iyconfig.PreparationError
	if errors.As(err, &prep) {
		code := "cli_blocked"
		if prep.Code == 4 {
			code = "cli_error"
		}
		return candidateDescribeLimitationError(code, prep.Reason)
	}
	var uf *evidence.UnsupportedFormatError
	if errors.As(err, &uf) {
		return candidateDescribeLimitationError("cli_blocked", "unsupported_format")
	}
	var ee *evidence.EvidenceError
	if errors.As(err, &ee) {
		return candidateDescribeLimitationError("cli_error", ee.Code)
	}
	return apiErrorWithDetail("cli_error", err.Error())
}

func parseDescribedCandidate(rawDesc map[string]any) (inferyard.CandidateDescription, *ApiError) {
	envelope := map[string]any{
		"command":      "config describe",
		"status":       "prepared",
		"completeness": "complete",
		"run_id":       nil,
		"evidence_dir": nil,
		"limitations":  []any{},
		"details":      rawDesc,
	}
	encoded, err := canonicaljson.MarshalCompact(envelope)
	if err != nil {
		return inferyard.CandidateDescription{}, Err("candidate_description_invalid")
	}
	parsed, err := inferyard.ParseCandidateDescription(encoded, 0)
	if err != nil {
		return inferyard.CandidateDescription{}, Err("candidate_description_invalid")
	}
	return parsed, nil
}

func (s *Service) lookupCachedCandidate(path string, u UserSettings) (inferyard.CandidateDescription, bool) {
	st, err := os.Stat(path)
	if err != nil {
		return inferyard.CandidateDescription{}, false
	}
	cliKey, instKey := candidateDescribeCacheKey(), installationsFingerprint(u.EngineInstallations)
	s.caches.mu.Lock()
	entry, ok := s.caches.candidates[path]
	s.caches.mu.Unlock()
	if !ok || entry.size != st.Size() || entry.modTime != st.ModTime().UnixNano() || entry.cliKey != cliKey || entry.installsKey != instKey {
		return inferyard.CandidateDescription{}, false
	}
	if !statMatches(entry.enginePath, entry.engineSize, entry.engineMTime) ||
		!statMatches(entry.installPath, entry.installSize, entry.installMTime) ||
		!dirExists(entry.workDir) ||
		!statMatches(entry.modelPath, entry.modelSize, entry.modelMTime) {
		return inferyard.CandidateDescription{}, false
	}
	return cloneCandidateDescription(entry.desc), true
}

func (s *Service) evictCachedCandidate(path string) {
	s.caches.mu.Lock()
	delete(s.caches.candidates, path)
	s.caches.mu.Unlock()
}

func (s *Service) describeCandidate(ctx context.Context, candidate string, useCache bool) (inferyard.CandidateDescription, *ApiError) {
	var result inferyard.CandidateDescription
	path, failure := s.candidateFile(candidate)
	if failure != nil {
		return result, failure
	}
	u := s.userSettings()
	if useCache {
		if cached, ok := s.lookupCachedCandidate(path, u); ok {
			return cached, nil
		}
	}
	if ctx == nil {
		ctx = s.ctx
	}
	if ctx.Err() != nil {
		return result, Err("cancelled")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	rawDesc, err := iyconfig.DescribeCandidate(ctx, path, iyconfig.DescribeOptions{})
	if isContextCancel(ctx, err) {
		return result, Err("cancelled")
	}
	if err != nil {
		s.evictCachedCandidate(path)
		return result, classifyCandidateDescribeError(err)
	}
	parsed, failure := parseDescribedCandidate(rawDesc)
	if failure != nil {
		s.evictCachedCandidate(path)
		return result, failure
	}
	s.cacheCandidateDescription(path, InferyardProbe{}, u, parsed)
	return parsed, nil
}

func (s *Service) describeCandidateCached(ctx context.Context, candidate string) (inferyard.CandidateDescription, *ApiError) {
	return s.describeCandidate(ctx, candidate, true)
}

func (s *Service) DescribeCandidate(ctx context.Context, candidate string) (inferyard.CandidateDescription, *ApiError) {
	return s.describeCandidate(ctx, candidate, false)
}

func (s *Service) cacheCandidateDescription(path string, _ InferyardProbe, u UserSettings, result inferyard.CandidateDescription) {
	st, statErr := os.Stat(path)
	if statErr != nil {
		return
	}
	engPath := candidateEngineExecPath(result)
	instPath := ""
	if result.Assets.Installation != nil {
		instPath = strings.TrimSpace(result.Assets.Installation.Path)
	}
	workDir := strings.TrimSpace(str(result.Launch.WorkingDirectory))
	modPath := result.Assets.Model.Path
	engSz, engMT, engOK := statPair(engPath)
	instSz, instMT, instOK := statPair(instPath)
	modSz, modMT, modOK := statPair(modPath)
	if !engOK || !instOK || !modOK || !dirExists(workDir) {
		return
	}
	stored := cachedCandidateDesc{
		size: st.Size(), modTime: st.ModTime().UnixNano(),
		cliKey: candidateDescribeCacheKey(), installsKey: installationsFingerprint(u.EngineInstallations),
		enginePath: engPath, engineSize: engSz, engineMTime: engMT,
		installPath: instPath, installSize: instSz, installMTime: instMT,
		workDir: workDir,
		modelPath: modPath, modelSize: modSz, modelMTime: modMT, desc: cloneCandidateDescription(result),
	}
	s.caches.mu.Lock()
	if s.caches.candidates == nil {
		s.caches.candidates = map[string]cachedCandidateDesc{}
	}
	if len(s.caches.candidates) >= 256 {
		clear(s.caches.candidates)
	}
	s.caches.candidates[path] = stored
	s.caches.mu.Unlock()
}

func readInstallationFamilyFast(installationPath string) string {
	if decl, ok := readInstallationDecl(installationPath); ok {
		return strings.TrimSpace(decl.Family)
	}
	return ""
}

func (s *Service) resolveEngineFamilyFast(selected *registryEntry) string {
	if selected.installation == "" {
		return "llama-cpp"
	}
	key := installationKey(selected.installation)
	s.checkMu.Lock()
	if cached, ok := s.checks[selected.path]; ok && cached.verified && cached.key == key && cached.result.Family != "" {
		fam := cached.result.Family
		s.checkMu.Unlock()
		return fam
	}
	s.checkMu.Unlock()
	return cmp.Or(selected.family, selected.engine.Family, readInstallationFamilyFast(selected.installation))
}

func parseHTTPBareEndpoint(endpoint string) (host string, port int, ok bool) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return "", 0, false
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil || p < 1 || p > 65535 {
		return "", 0, false
	}
	return u.Hostname(), p, true
}

func localEndpointPort(endpoint string) (string, *ApiError) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return "", Err("invalid_request")
	}
	if u.Hostname() != "127.0.0.1" {
		return "", Err("engine_host_not_loopback")
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil || p < 1 || p > 65535 {
		return "", Err("invalid_request")
	}
	return strconv.Itoa(p), nil
}

func NextOutput(workspace, category, prefix string) (string, *ApiError) {
	if workspace == "" || !ValidDownloadName(prefix) {
		return "", Err("invalid_request")
	}
	for i := 1; i <= 1000; i++ {
		path, err := Resolve(workspace, filepath.Join(category, prefix+"-"+strconv.Itoa(i)))
		if err != nil {
			return "", Err("invalid_request")
		}
		if _, err = os.Lstat(path); os.IsNotExist(err) {
			return path, nil
		} else if err != nil {
			return "", Err("internal_error")
		}
	}
	return "", Err("output_name_exhausted")
}

func validBindingEndpoint(endpoint string) bool {
	if strings.ContainsRune(endpoint, 0) {
		return false
	}
	host, _, ok := parseHTTPBareEndpoint(endpoint)
	return ok && (host == "localhost" || net.ParseIP(host).IsLoopback())
}
