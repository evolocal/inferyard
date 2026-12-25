package agentbench

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"inferyard/internal/evidence"
)

var (
	volatileTimestampRe = regexp.MustCompile(`\b(request_timestamp|time\.time|time_ns|monotonic|datetime\.now|uuid)\b`)
	validQuotaExprRe    = regexp.MustCompile(`used\s*<=\s*limit|limit\s*>=\s*used|not\s*\(\s*used\s*>\s*limit\s*\)`)
	invertedQuotaRetRe  = regexp.MustCompile(`return\s+used\s*>\s*limit\b`)
)

// VerifyWorkspace runs deterministic pure-Go assertions over workspaceDir and captures git diff.
func VerifyWorkspace(workspaceDir string) (VerificationResult, string, error) {
	if strings.TrimSpace(workspaceDir) == "" {
		return VerificationResult{}, "", fmt.Errorf("workspace directory is required")
	}

	assertions := []AssertionResult{
		checkBug01Limits(workspaceDir),
		checkBug02CacheRouter(workspaceDir),
		checkBug03QuotaGuard(workspaceDir),
		checkFixSummary(workspaceDir),
		checkWorkspaceIntegrity(workspaceDir),
	}

	passedCount := 0
	for _, a := range assertions {
		if a.Passed {
			passedCount++
		}
	}
	totalCount := len(assertions)
	score := 0.0
	if totalCount > 0 {
		score = float64(passedCount) / float64(totalCount)
	}

	diffText := captureWorkspaceGitDiff(workspaceDir)
	diffSHA := evidence.SHA256Bytes([]byte(diffText))

	res := VerificationResult{
		Passed:      passedCount == totalCount,
		PassedCount: passedCount,
		TotalCount:  totalCount,
		Score:       score,
		Assertions:  assertions,
		DiffSHA256:  &diffSHA,
		DiffBytes:   int64(len(diffText)),
	}
	return res, diffText, nil
}

func checkBug01Limits(workspaceDir string) AssertionResult {
	path := filepath.Join(workspaceDir, "config", "limits.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return AssertionResult{ID: "bug01_limits_fixed", Passed: false, Message: fmt.Sprintf("read config/limits.json failed: %v", err)}
	}
	var cfg struct {
		MaxRetries     *int `json:"max_retries"`
		RetryBackoffMS *int `json:"retry_backoff_ms"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return AssertionResult{ID: "bug01_limits_fixed", Passed: false, Message: fmt.Sprintf("invalid JSON in config/limits.json: %v", err)}
	}
	if cfg.MaxRetries == nil || *cfg.MaxRetries != 3 {
		return AssertionResult{ID: "bug01_limits_fixed", Passed: false, Message: "max_retries must equal 3"}
	}
	if cfg.RetryBackoffMS == nil || *cfg.RetryBackoffMS != 250 {
		return AssertionResult{ID: "bug01_limits_fixed", Passed: false, Message: "retry_backoff_ms must equal 250"}
	}
	return AssertionResult{ID: "bug01_limits_fixed", Passed: true, Message: "config/limits.json sets max_retries=3 and retry_backoff_ms=250"}
}

func checkBug02CacheRouter(workspaceDir string) AssertionResult {
	path := filepath.Join(workspaceDir, "src", "cache_router.py")
	raw, err := os.ReadFile(path)
	if err != nil {
		return AssertionResult{ID: "bug02_cache_key_stable", Passed: false, Message: fmt.Sprintf("read src/cache_router.py failed: %v", err)}
	}
	body, ok := extractPythonFunction(string(raw), "build_cache_key")
	if !ok {
		return AssertionResult{ID: "bug02_cache_key_stable", Passed: false, Message: "def build_cache_key not found in src/cache_router.py"}
	}
	codeOnly := stripPythonComments(body)
	if volatileTimestampRe.MatchString(codeOnly) {
		return AssertionResult{ID: "bug02_cache_key_stable", Passed: false, Message: "build_cache_key still references volatile timestamp or uuid"}
	}
	for _, ident := range []string{"tenant_id", "prefix_version", "route_key"} {
		if !strings.Contains(codeOnly, ident) {
			return AssertionResult{ID: "bug02_cache_key_stable", Passed: false, Message: fmt.Sprintf("build_cache_key missing stable key component %q", ident)}
		}
	}
	if !strings.Contains(codeOnly, "return ") {
		return AssertionResult{ID: "bug02_cache_key_stable", Passed: false, Message: "build_cache_key missing return statement"}
	}
	return AssertionResult{ID: "bug02_cache_key_stable", Passed: true, Message: "build_cache_key derives stable key from tenant_id, prefix_version, and route_key"}
}

func checkBug03QuotaGuard(workspaceDir string) AssertionResult {
	path := filepath.Join(workspaceDir, "src", "quota_guard.py")
	raw, err := os.ReadFile(path)
	if err != nil {
		return AssertionResult{ID: "bug03_quota_guard_fixed", Passed: false, Message: fmt.Sprintf("read src/quota_guard.py failed: %v", err)}
	}
	body, ok := extractPythonFunction(string(raw), "is_within_budget")
	if !ok {
		return AssertionResult{ID: "bug03_quota_guard_fixed", Passed: false, Message: "def is_within_budget not found in src/quota_guard.py"}
	}
	codeOnly := stripPythonComments(body)
	if invertedQuotaRetRe.MatchString(codeOnly) {
		return AssertionResult{ID: "bug03_quota_guard_fixed", Passed: false, Message: "is_within_budget still returns inverted used > limit"}
	}
	if !validQuotaExprRe.MatchString(codeOnly) {
		return AssertionResult{ID: "bug03_quota_guard_fixed", Passed: false, Message: "is_within_budget must check used <= limit"}
	}
	return AssertionResult{ID: "bug03_quota_guard_fixed", Passed: true, Message: "is_within_budget evaluates used <= limit"}
}

func checkFixSummary(workspaceDir string) AssertionResult {
	path := filepath.Join(workspaceDir, "FIX_SUMMARY.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		return AssertionResult{ID: "fix_summary_recorded", Passed: false, Message: fmt.Sprintf("FIX_SUMMARY.md missing or unreadable: %v", err)}
	}
	upper := strings.ToUpper(string(raw))
	for _, bugID := range []string{"BUG-01", "BUG-02", "BUG-03"} {
		if !strings.Contains(upper, bugID) {
			return AssertionResult{ID: "fix_summary_recorded", Passed: false, Message: fmt.Sprintf("FIX_SUMMARY.md does not mention %s", bugID)}
		}
	}
	return AssertionResult{ID: "fix_summary_recorded", Passed: true, Message: "FIX_SUMMARY.md records BUG-01, BUG-02, and BUG-03"}
}

func checkWorkspaceIntegrity(workspaceDir string) AssertionResult {
	required := []string{"README.md", filepath.Join("scripts", "verify_local.sh")}
	for _, rel := range required {
		info, err := os.Stat(filepath.Join(workspaceDir, rel))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return AssertionResult{ID: "workspace_integrity", Passed: false, Message: fmt.Sprintf("required file missing or empty: %s", filepath.ToSlash(rel))}
		}
	}
	return AssertionResult{ID: "workspace_integrity", Passed: true, Message: "README.md and scripts/verify_local.sh remain intact"}
}

func extractPythonFunction(src, fnName string) (string, bool) {
	lines := strings.Split(src, "\n")
	prefix := "def " + fnName + "("
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), prefix) {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if lines[i][0] != ' ' && lines[i][0] != '\t' {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), true
}

func stripPythonComments(src string) string {
	lines := strings.Split(src, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func captureWorkspaceGitDiff(workspaceDir string) string {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	gitEnv := append(
		sanitizedEnv([]string{"GIT_"}, nil),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	)
	cmd := exec.Command(gitBin, "diff", "--no-color", "HEAD")
	cmd.Dir = workspaceDir
	cmd.Env = gitEnv
	var out bytes.Buffer
	cmd.Stdout = &out
	_ = cmd.Run()

	// Append untracked FIX_SUMMARY.md notice if present and not tracked by git diff HEAD.
	summaryPath := filepath.Join(workspaceDir, "FIX_SUMMARY.md")
	if raw, err := os.ReadFile(summaryPath); err == nil && len(raw) > 0 && !strings.Contains(out.String(), "FIX_SUMMARY.md") {
		if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteByte('\n')
		}
		out.WriteString("diff --git a/FIX_SUMMARY.md b/FIX_SUMMARY.md\nnew file\n--- /dev/null\n+++ b/FIX_SUMMARY.md\n")
		for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
			out.WriteByte('+')
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}
