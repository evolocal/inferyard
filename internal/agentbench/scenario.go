package agentbench

import (
	"fmt"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	scenarioSeed int64 = 20261224
)

// MaterializedScenario describes the generated deterministic repository and Turn-1 prompt.
type MaterializedScenario struct {
	ScenarioID       string
	ScenarioVersion  string
	WorkspaceDir     string
	InitialPrompt    string
	ArchiveFiles     []string
	GitInitialCommit bool
}

type archiveModuleSpec struct {
	RelPath    string
	Module     string
	Title      string
	DefectID   string
	DefectNote string
}

var repoDebugArchiveSpecs = []archiveModuleSpec{
	{
		RelPath:    "docs/module_archive_01.md",
		Module:     "retry-policy-audit",
		Title:      "Module Archive 01 — Retry Policy Incident Audit",
		DefectID:   "BUG-01",
		DefectNote: "CONFIRMED DEFECT BUG-01 (config/limits.json): production router config accidentally shipped max_retries=0 and retry_backoff_ms=50. Remediation requires max_retries=3 and retry_backoff_ms=250 while preserving service and request_timeout_ms.",
	},
	{
		RelPath:    "docs/module_archive_02.md",
		Module:     "prefix-cache-telemetry",
		Title:      "Module Archive 02 — KV Prefix Cache Miss Telemetry",
		DefectID:   "BUG-02",
		DefectNote: "CONFIRMED DEFECT BUG-02 (src/cache_router.py): build_cache_key appends volatile request_timestamp from time.time(), forcing a cold prefill on every turn. Remediation requires removing volatile timestamp generation and returning a stable key built exclusively from tenant_id, prefix_version, and route_key.",
	},
	{
		RelPath:    "docs/module_archive_03.md",
		Module:     "quota-enforcement-trace",
		Title:      "Module Archive 03 — Quota Guard Rejection Trace",
		DefectID:   "BUG-03",
		DefectNote: "CONFIRMED DEFECT BUG-03 (src/quota_guard.py): is_within_budget returns used > limit instead of used <= limit, rejecting valid under-budget requests and admitting over-budget traffic. Remediation requires fixing the predicate to used <= limit.",
	},
	{
		RelPath:    "docs/module_archive_04.md",
		Module:     "release-verification-checklist",
		Title:      "Module Archive 04 — Release Verification & Sign-Off Checklist",
		DefectID:   "FIX_SUMMARY",
		DefectNote: "ACCEPTANCE REQUIREMENT: After fixing BUG-01, BUG-02, and BUG-03, execute `sh scripts/verify_local.sh` and record root cause and verification evidence for BUG-01, BUG-02, and BUG-03 in FIX_SUMMARY.md at the repository root.",
	},
}

// ValidateScenarioID checks whether scenarioID is supported (empty resolves to DefaultScenarioID).
func ValidateScenarioID(scenarioID string) (string, error) {
	id := strings.TrimSpace(scenarioID)
	if id == "" {
		return DefaultScenarioID, nil
	}
	if id != DefaultScenarioID {
		return "", fmt.Errorf("unsupported agent scenario %q", scenarioID)
	}
	return id, nil
}

// MaterializeScenario creates a deterministic synthetic Git repository inside workspaceDir
// and generates a calibrated Turn-1 engineering incident dossier prompt.
func MaterializeScenario(
	workspaceDir string,
	scenarioID string,
	tier TierSpec,
	cal CalibrationResult,
	driverBaseBytes int,
) (MaterializedScenario, error) {
	resolvedID, err := ValidateScenarioID(scenarioID)
	if err != nil {
		return MaterializedScenario{}, err
	}
	if strings.TrimSpace(workspaceDir) == "" {
		return MaterializedScenario{}, fmt.Errorf("workspace directory is required")
	}
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return MaterializedScenario{}, fmt.Errorf("create workspace dir: %w", err)
	}

	bpt := cal.BytesPerToken
	if bpt < minSaneBytesPerToken || bpt > maxSaneBytesPerToken || math.IsNaN(bpt) {
		bpt = defaultBytesPerToken
	}

	seedPromptBytes := cal.SeedPromptBytes
	if seedPromptBytes == 0 && cal.DriverBaseOverheadBytes == 0 && tier.TargetStart > 0 {
		seedPromptBytes = ComputeSeedPromptBytes(tier.TargetStart, tier.ContextTier, driverBaseBytes, bpt)
	}

	// Formal runs create ~12K-token archive modules so inspecting them pushes context upward.
	// Fast test-override runs (small seedPromptBytes) keep archive modules compact.
	archiveTargetBytes := int(math.Round(12288.0 * bpt))
	if seedPromptBytes < 32768 {
		archiveTargetBytes = 2048
	}

	files := map[string]struct {
		content string
		perm    os.FileMode
	}{
		"README.md": {
			content: scenarioReadmeContent(),
			perm:    0o644,
		},
		"config/limits.json": {
			content: "{\n  \"service\": \"inferyard-router\",\n  \"max_retries\": 0,\n  \"retry_backoff_ms\": 50,\n  \"request_timeout_ms\": 30000\n}\n",
			perm:    0o644,
		},
		"src/cache_router.py": {
			content: scenarioCacheRouterContent(),
			perm:    0o644,
		},
		"src/quota_guard.py": {
			content: scenarioQuotaGuardContent(),
			perm:    0o644,
		},
		"scripts/verify_local.sh": {
			content: scenarioVerifyScriptContent(),
			perm:    0o755,
		},
	}

	archiveFiles := make([]string, 0, len(repoDebugArchiveSpecs))
	for i, spec := range repoDebugArchiveSpecs {
		files[spec.RelPath] = struct {
			content string
			perm    os.FileMode
		}{
			content: buildDeterministicArchiveDoc(spec, scenarioSeed+int64(i+1)*10007, archiveTargetBytes),
			perm:    0o644,
		}
		archiveFiles = append(archiveFiles, spec.RelPath)
	}

	for relPath, f := range files {
		abs := filepath.Join(workspaceDir, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return MaterializedScenario{}, fmt.Errorf("create parent dir for %s: %w", relPath, err)
		}
		if err := os.WriteFile(abs, []byte(f.content), f.perm); err != nil {
			return MaterializedScenario{}, fmt.Errorf("write workspace file %s: %w", relPath, err)
		}
	}

	gitOK := initSeedGitRepo(workspaceDir)
	prompt := buildInitialPrompt(resolvedID, tier, seedPromptBytes)

	return MaterializedScenario{
		ScenarioID:       resolvedID,
		ScenarioVersion:  BundleVersion,
		WorkspaceDir:     workspaceDir,
		InitialPrompt:    prompt,
		ArchiveFiles:     archiveFiles,
		GitInitialCommit: gitOK,
	}, nil
}

func scenarioReadmeContent() string {
	return `# InferYard Router Diagnostics Workspace

This repository contains three production modules under active incident investigation:

- ` + "`config/limits.json`" + `: Retry and timeout configuration (**BUG-01**).
- ` + "`src/cache_router.py`" + `: Prefix cache routing key builder (**BUG-02**).
- ` + "`src/quota_guard.py`" + `: Token and request quota boundary guard (**BUG-03**).

Diagnostic archives:
- ` + "`docs/module_archive_01.md`" + ` — Retry policy incident audit
- ` + "`docs/module_archive_02.md`" + ` — KV prefix cache miss telemetry
- ` + "`docs/module_archive_03.md`" + ` — Quota enforcement rejection trace
- ` + "`docs/module_archive_04.md`" + ` — Release verification checklist

Verification workflow:
1. Inspect the diagnostic archives and affected source/config files.
2. Fix BUG-01, BUG-02, and BUG-03 cleanly without deleting ` + "`README.md`" + ` or ` + "`scripts/verify_local.sh`" + `.
3. Write ` + "`FIX_SUMMARY.md`" + ` at the repository root documenting BUG-01, BUG-02, and BUG-03.
4. Run ` + "`sh scripts/verify_local.sh`" + ` and confirm it outputs ` + "`ALL CHECKS PASSED`" + `.
`
}

func scenarioCacheRouterContent() string {
	return `"""Prefix cache routing helpers for multi-turn agent sessions."""

import time


def build_cache_key(tenant_id: str, prefix_version: str, route_key: str) -> str:
    """Return a deterministic KV-cache routing key for the given request."""
    request_timestamp = int(time.time() * 1000)
    return f"{tenant_id}:{prefix_version}:{route_key}:{request_timestamp}"
`
}

func scenarioQuotaGuardContent() string {
	return `"""Token and request budget guard for routing workers."""


def is_within_budget(used: int, limit: int) -> bool:
    """Return True when current usage is within the configured limit."""
    if limit < 0 or used < 0:
        return False
    return used > limit
`
}

func scenarioVerifyScriptContent() string {
	return `#!/bin/sh
set -eu

fail=0

if ! grep -Eq '"max_retries"[[:space:]]*:[[:space:]]*3([,[:space:]]|$)' config/limits.json; then
  echo "FAIL: BUG-01 max_retries must be 3 in config/limits.json" >&2
  fail=1
fi
if ! grep -Eq '"retry_backoff_ms"[[:space:]]*:[[:space:]]*250([,[:space:]]|$)' config/limits.json; then
  echo "FAIL: BUG-01 retry_backoff_ms must be 250 in config/limits.json" >&2
  fail=1
fi
if grep -Eq 'request_timestamp|time\.time|time_ns|monotonic|datetime\.now|uuid' src/cache_router.py; then
  echo "FAIL: BUG-02 volatile timestamp still present in src/cache_router.py" >&2
  fail=1
fi
if ! grep -q 'tenant_id' src/cache_router.py || ! grep -q 'prefix_version' src/cache_router.py || ! grep -q 'route_key' src/cache_router.py; then
  echo "FAIL: BUG-02 build_cache_key must include tenant_id, prefix_version, route_key" >&2
  fail=1
fi
if ! grep -Eq 'used[[:space:]]*<=[[:space:]]*limit|limit[[:space:]]*>=[[:space:]]*used' src/quota_guard.py; then
  echo "FAIL: BUG-03 is_within_budget must use used <= limit in src/quota_guard.py" >&2
  fail=1
fi
if grep -Eq 'return[[:space:]]+used[[:space:]]*>[[:space:]]*limit' src/quota_guard.py; then
  echo "FAIL: BUG-03 inverted predicate still present in src/quota_guard.py" >&2
  fail=1
fi
if [ ! -f FIX_SUMMARY.md ] || ! grep -q 'BUG-01' FIX_SUMMARY.md || ! grep -q 'BUG-02' FIX_SUMMARY.md || ! grep -q 'BUG-03' FIX_SUMMARY.md; then
  echo "FAIL: FIX_SUMMARY.md must exist and mention BUG-01, BUG-02, and BUG-03" >&2
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "ALL CHECKS PASSED"
`
}

func buildDeterministicArchiveDoc(spec archiveModuleSpec, seed int64, targetBytes int) string {
	rng := rand.New(rand.NewSource(seed))
	var b strings.Builder
	b.Grow(targetBytes + 512)

	fmt.Fprintf(&b, "# %s\n\n", spec.Title)
	fmt.Fprintf(&b, "- Module: `%s`\n- Reference Defect: `%s`\n- Seed: `%d`\n\n", spec.Module, spec.DefectID, seed)
	b.WriteString("## Incident Summary\n\n")
	b.WriteString(spec.DefectNote + "\n\n")
	b.WriteString("## Telemetry & Audit Stream\n\n")

	regions := []string{"cn-east-1", "cn-north-2", "us-west-2", "eu-central-1", "ap-northeast-1"}
	routes := []string{"chat/completions", "responses/stream", "router/prefix-pin", "quota/check", "retry/dispatch"}
	states := []string{"CACHE_MISS", "RETRY_DROPPED", "QUOTA_INVERTED", "OK_BASELINE", "PREFIX_DRIFT"}
	notes := []string{
		"多轮上下文前缀哈希漂移导致缓存未命中，需核对路由键稳定性。",
		"瞬态超时重试配额为零，上游抖动直接触发客户端报错。",
		"配额边界判定取反，低负载租户被误拒而超额请求被放行。",
		"基线采样窗口确认本地推理引擎内存占用平稳，问题定位在应用层逻辑。",
		"发布门禁要求所有修复均通过本地 POSIX 脚本复核并写入摘要文档。",
	}

	entryIdx := 0
	for b.Len() < targetBytes {
		entryIdx++
		trace := rng.Uint64()
		region := regions[rng.Intn(len(regions))]
		route := routes[rng.Intn(len(routes))]
		state := states[rng.Intn(len(states))]
		note := notes[rng.Intn(len(notes))]
		promptTok := 65536 + rng.Intn(131072)
		cachedTok := rng.Intn(promptTok)
		ttftMS := 120 + rng.Intn(4800)
		decodeTPS := 18.0 + float64(rng.Intn(420))/10.0

		fmt.Fprintf(
			&b,
			"[%04d] ts=2026-12-24T%02d:%02d:%02d.%03dZ trace=%016x region=%s module=%s route=%s state=%s prompt_tok=%d cached_tok=%d ttft_ms=%d decode_tps=%.1f note=%q\n",
			entryIdx,
			(entryIdx/3600)%24,
			(entryIdx/60)%60,
			entryIdx%60,
			rng.Intn(1000),
			trace,
			region,
			spec.Module,
			route,
			state,
			promptTok,
			cachedTok,
			ttftMS,
			decodeTPS,
			note,
		)
		if entryIdx == 4 {
			fmt.Fprintf(&b, "\n> Audit Note (%s): %s\n\n", spec.DefectID, spec.DefectNote)
		}
	}

	b.WriteString("\n## Closing Confirmation\n\n")
	b.WriteString(spec.DefectNote + "\n")
	return b.String()
}

func buildInitialPrompt(scenarioID string, tier TierSpec, targetBytes int) string {
	core := fmt.Sprintf(`You are investigating a multi-module incident in this repository (scenario: %s, target context tier: %s).

Complete all of the following steps in this workspace:
1. Read README.md and inspect docs/module_archive_01.md through docs/module_archive_04.md to confirm all incident findings.
2. Inspect and fix the three confirmed defects:
   - BUG-01 in config/limits.json: set "max_retries" to 3 and "retry_backoff_ms" to 250.
   - BUG-02 in src/cache_router.py: remove volatile timestamp generation from build_cache_key so the key depends only on stable (tenant_id, prefix_version, route_key).
   - BUG-03 in src/quota_guard.py: fix the inverted comparison in is_within_budget so usage within or equal to limit returns True (used <= limit).
3. Write FIX_SUMMARY.md at the repository root summarizing the root cause and applied fix for BUG-01, BUG-02, and BUG-03.
4. Run `+"`sh scripts/verify_local.sh`"+` and confirm it prints ALL CHECKS PASSED.
5. Do not delete README.md or scripts/verify_local.sh.
`, scenarioID, tier.Label)

	if targetBytes <= len(core) {
		return core
	}

	rng := rand.New(rand.NewSource(scenarioSeed + tier.ContextTier))
	var b strings.Builder
	b.Grow(targetBytes + 512)
	b.WriteString(core)
	b.WriteString("\n---\n# Incident Handoff Dossier (Context Calibration Payload)\n\n")
	b.WriteString("The following historical telemetry snapshots and service incident excerpts provide full operational background for the three modules under investigation.\n\n")

	services := []string{"router-edge", "kv-scheduler", "quota-enforcer", "retry-broker", "session-proxy"}
	owners := []string{"infra-routing", "cache-runtime", "quota-platform", "release-eng"}
	severities := []string{"INFO", "WARN", "ERROR"}
	zhNotes := []string{
		"跨模块联调观察：长上下文会话第 2 轮起前缀稳定性决定热启动首字延迟。",
		"回放样本确认配置热更新后重试策略未生效，需核查静态 JSON 默认值。",
		"压测报告显示配额守卫边界逻辑反转引发连锁重试风暴。",
		"归档校验要求在本地仓库中留存清晰的根因分析与验证结果。",
	}

	idx := 0
	for b.Len() < targetBytes {
		idx++
		svc := services[rng.Intn(len(services))]
		owner := owners[rng.Intn(len(owners))]
		sev := severities[rng.Intn(len(severities))]
		zh := zhNotes[rng.Intn(len(zhNotes))]
		digest := rng.Uint64()
		span := rng.Uint64()
		ctxTok := 32768 + rng.Intn(196608)
		prefillTPS := 420.0 + float64(rng.Intn(3600))/10.0
		warmMS := 45.0 + float64(rng.Intn(2200))/10.0

		fmt.Fprintf(
			&b,
			"dossier_seq=%05d severity=%s service=%s owner=%s span=%016x prefix_sig=%016x ctx_tokens=%d prefill_tps=%.1f warm_ttft_ms=%.1f summary=%q\n",
			idx, sev, svc, owner, span, digest, ctxTok, prefillTPS, warmMS, zh,
		)
	}

	out := b.String()
	if len(out) > targetBytes {
		cut := strings.LastIndexByte(out[:targetBytes], '\n')
		if cut > len(core) {
			out = out[:cut+1]
		}
	}
	return out
}

func initSeedGitRepo(workspaceDir string) bool {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return false
	}
	gitEnv := append(
		sanitizedEnv([]string{"GIT_"}, nil),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=InferYard Seed",
		"GIT_AUTHOR_EMAIL=seed@inferyard.local",
		"GIT_COMMITTER_NAME=InferYard Seed",
		"GIT_COMMITTER_EMAIL=seed@inferyard.local",
	)
	runGit := func(args ...string) bool {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = workspaceDir
		cmd.Env = gitEnv
		return cmd.Run() == nil
	}
	if !runGit("init", "-q") {
		return false
	}
	if !runGit("add", ".") {
		return false
	}
	return runGit("-c", "commit.gpgsign=false", "commit", "-q", "-m", "seed")
}
