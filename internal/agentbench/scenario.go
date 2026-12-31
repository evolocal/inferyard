package agentbench

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	embeddedbenchmarks "inferyard/internal/embedded/benchmarks"
)

var scenarioFS fs.FS = embeddedbenchmarks.FS()

type ScenarioCatalog struct {
	SchemaVersion int                    `json:"schema_version"`
	Scenarios     []ScenarioCatalogEntry `json:"scenarios"`
}
type ScenarioCatalogEntry struct {
	ID                    string            `json:"id"`
	File                  string            `json:"file"`
	Version               string            `json:"version"`
	Default               bool              `json:"default"`
	DisplayName           map[string]string `json:"display_name"`
	Description           map[string]string `json:"description"`
	PredictsWorkload      map[string]string `json:"predicts_workload"`
	DefaultContextTier    int64             `json:"default_context_tier"`
	SupportedContextTiers []int64           `json:"supported_context_tiers"`
}
type ScenarioDefect struct {
	ID          string `json:"id"`
	File        string `json:"file"`
	Symbol      string `json:"symbol"`
	Symptom     string `json:"symptom"`
	ExpectedFix string `json:"expected_fix"`
}
type ScenarioWorkspaceFile struct {
	Path           string `json:"path"`
	Role           string `json:"role"`
	DefectID       string `json:"defect_id,omitempty"`
	RequiredIntact bool   `json:"required_intact,omitempty"`
}
type ScenarioFillerModule struct {
	Path         string `json:"path"`
	Module       string `json:"module"`
	TargetTokens int    `json:"target_tokens"`
	DefectHint   string `json:"defect_hint"`
}
type ScenarioAssertion struct {
	ID          string `json:"id"`
	Target      string `json:"target"`
	Description string `json:"description"`
}
type ScenarioDefinition struct {
	SchemaVersion         int                     `json:"schema_version"`
	ID                    string                  `json:"id"`
	Version               string                  `json:"version"`
	Seed                  int64                   `json:"seed"`
	DefaultContextTier    int64                   `json:"default_context_tier"`
	SupportedContextTiers []int64                 `json:"supported_context_tiers"`
	DisplayName           map[string]string       `json:"display_name"`
	Description           map[string]string       `json:"description"`
	PredictsWorkload      map[string]string       `json:"predicts_workload"`
	Defects               []ScenarioDefect        `json:"defects"`
	WorkspaceFiles        []ScenarioWorkspaceFile `json:"workspace_files"`
	FillerModules         []ScenarioFillerModule  `json:"filler_modules"`
	Assertions            []ScenarioAssertion     `json:"assertions"`
}
type MaterializedScenario struct {
	ScenarioID, ScenarioVersion, WorkspaceDir, InitialPrompt string
	ArchiveFiles                                             []string
	GitInitialCommit                                         bool
}
type archiveModuleSpec struct {
	RelPath, Module, Title, DefectID, DefectNote string
	TargetTokens                                 int
}

func readScenarioJSONFile(fsys fs.FS, rel string) ([]byte, error) {
	clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(rel, `\`, "/"), "/"))
	for _, cand := range []string{path.Join("benchmarks", clean), clean} {
		if raw, err := fs.ReadFile(fsys, cand); err == nil {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("read agent scenario file %q: not found", clean)
}

func LoadScenarioCatalogFromFS(fsys fs.FS) (ScenarioCatalog, error) {
	if fsys == nil {
		return ScenarioCatalog{}, fmt.Errorf("agent scenario filesystem is nil")
	}
	raw, err := readScenarioJSONFile(fsys, "agent-scenarios/catalog.json")
	if err != nil {
		return ScenarioCatalog{}, err
	}
	var cat ScenarioCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return ScenarioCatalog{}, fmt.Errorf("parse agent scenario catalog: %w", err)
	}
	if cat.SchemaVersion != 1 || len(cat.Scenarios) == 0 {
		return ScenarioCatalog{}, fmt.Errorf("invalid agent scenario catalog: schema_version=%d scenarios=%d", cat.SchemaVersion, len(cat.Scenarios))
	}
	seen := make(map[string]bool, len(cat.Scenarios))
	for _, entry := range cat.Scenarios {
		id := strings.TrimSpace(entry.ID)
		if id == "" || strings.TrimSpace(entry.File) == "" || strings.TrimSpace(entry.Version) == "" {
			return ScenarioCatalog{}, fmt.Errorf("invalid agent scenario catalog entry %q", entry.ID)
		}
		if strings.TrimSpace(entry.PredictsWorkload["en"]) == "" || strings.TrimSpace(entry.PredictsWorkload["zh-Hans"]) == "" {
			return ScenarioCatalog{}, fmt.Errorf("agent scenario %q requires bilingual predicts_workload", id)
		}
		if seen[id] {
			return ScenarioCatalog{}, fmt.Errorf("duplicate agent scenario id %q", id)
		}
		seen[id] = true
	}
	return cat, nil
}

func LoadScenarioDefinitionFromFS(fsys fs.FS, scenarioID string) (ScenarioDefinition, error) {
	cat, err := LoadScenarioCatalogFromFS(fsys)
	if err != nil {
		return ScenarioDefinition{}, err
	}
	wantID := strings.TrimSpace(scenarioID)
	var chosen *ScenarioCatalogEntry
	for i := range cat.Scenarios {
		e := &cat.Scenarios[i]
		if wantID == "" && e.Default {
			chosen = e
			break
		}
		if wantID != "" && e.ID == wantID {
			chosen = e
			break
		}
	}
	if chosen == nil && wantID == "" {
		chosen = &cat.Scenarios[0]
	}
	if chosen == nil {
		return ScenarioDefinition{}, fmt.Errorf("unsupported agent scenario %q", scenarioID)
	}
	raw, err := readScenarioJSONFile(fsys, chosen.File)
	if err != nil {
		return ScenarioDefinition{}, err
	}
	var def ScenarioDefinition
	if err := json.Unmarshal(raw, &def); err != nil {
		return ScenarioDefinition{}, fmt.Errorf("parse agent scenario %q: %w", chosen.ID, err)
	}
	if err := validateScenarioDefinition(def, *chosen); err != nil {
		return ScenarioDefinition{}, err
	}
	return def, nil
}

func validateScenarioDefinition(def ScenarioDefinition, entry ScenarioCatalogEntry) error {
	if def.SchemaVersion != 1 {
		return fmt.Errorf("scenario %q unsupported schema_version %d", entry.ID, def.SchemaVersion)
	}
	if def.ID != entry.ID {
		return fmt.Errorf("scenario %q definition id mismatch: got %q", entry.ID, def.ID)
	}
	if strings.TrimSpace(def.Version) == "" || def.Version != entry.Version {
		return fmt.Errorf("scenario %q version mismatch: def=%q catalog=%q", entry.ID, def.Version, entry.Version)
	}
	if strings.TrimSpace(def.PredictsWorkload["en"]) == "" || strings.TrimSpace(def.PredictsWorkload["zh-Hans"]) == "" {
		return fmt.Errorf("scenario %q requires bilingual predicts_workload", entry.ID)
	}
	if def.Seed == 0 || len(def.Defects) == 0 || len(def.WorkspaceFiles) == 0 || len(def.FillerModules) == 0 || len(def.Assertions) == 0 {
		return fmt.Errorf("scenario %q definition incomplete", entry.ID)
	}
	for _, fm := range def.FillerModules {
		if strings.TrimSpace(fm.Path) == "" || strings.TrimSpace(fm.Module) == "" {
			return fmt.Errorf("scenario %q has invalid filler module entry", entry.ID)
		}
	}
	return nil
}

func LoadScenarioDefinition(scenarioID string) (ScenarioDefinition, error) {
	return LoadScenarioDefinitionFromFS(scenarioFS, scenarioID)
}
func ValidateScenarioID(scenarioID string) (string, error) {
	def, err := LoadScenarioDefinition(scenarioID)
	if err != nil {
		return "", err
	}
	return def.ID, nil
}
func buildArchiveSpecsFromDefinition(def ScenarioDefinition) []archiveModuleSpec {
	defectByID, defectIDs := make(map[string]ScenarioDefect, len(def.Defects)), make([]string, 0, len(def.Defects))
	for _, d := range def.Defects {
		defectByID[d.ID], defectIDs = d, append(defectIDs, d.ID)
	}
	joinedIDs := strings.Join(defectIDs, ", ")
	specs := make([]archiveModuleSpec, 0, len(def.FillerModules))
	for i, fm := range def.FillerModules {
		note := fmt.Sprintf("ACCEPTANCE REQUIREMENT: After fixing %s, execute `sh scripts/verify_local.sh` and record root cause and verification evidence for %s in FIX_SUMMARY.md at the repository root.", joinedIDs, joinedIDs)
		if d, ok := defectByID[fm.DefectHint]; ok {
			note = fmt.Sprintf("CONFIRMED DEFECT %s (%s): %s Remediation: %s", d.ID, d.File, d.Symptom, d.ExpectedFix)
		}
		targetTok := fm.TargetTokens
		if targetTok <= 0 {
			targetTok = 12288
		}
		specs = append(specs, archiveModuleSpec{RelPath: fm.Path, Module: fm.Module, Title: fmt.Sprintf("Module Archive %02d — %s", i+1, fm.Module), DefectID: fm.DefectHint, DefectNote: note, TargetTokens: targetTok})
	}
	return specs
}

func MaterializeScenario(workspaceDir, scenarioID string, tier TierSpec, cal CalibrationResult, driverBaseBytes int) (MaterializedScenario, error) {
	def, err := LoadScenarioDefinition(scenarioID)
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
	type wsFile struct {
		content string
		perm    os.FileMode
	}
	files := map[string]wsFile{
		"README.md":               {scenarioReadmeContent(def), 0o644},
		"config/limits.json":      {"{\n  \"service\": \"inferyard-router\",\n  \"max_retries\": 0,\n  \"retry_backoff_ms\": 50,\n  \"request_timeout_ms\": 30000\n}\n", 0o644},
		"src/cache_router.py":     {scenarioCacheRouterContent(), 0o644},
		"src/quota_guard.py":      {scenarioQuotaGuardContent(), 0o644},
		"scripts/verify_local.sh": {scenarioVerifyScriptContent(), 0o755},
	}
	archiveSpecs := buildArchiveSpecsFromDefinition(def)
	archiveFiles := make([]string, 0, len(archiveSpecs))
	for i, spec := range archiveSpecs {
		targetBytes := int(math.Round(float64(spec.TargetTokens) * bpt))
		if seedPromptBytes < 32768 {
			targetBytes = 2048
		}
		files[spec.RelPath] = wsFile{buildDeterministicArchiveDoc(spec, def.Seed+int64(i+1)*10007, targetBytes), 0o644}
		archiveFiles = append(archiveFiles, spec.RelPath)
	}
	for _, wf := range def.WorkspaceFiles {
		if _, ok := files[wf.Path]; !ok {
			return MaterializedScenario{}, fmt.Errorf("scenario %q workspace file %q has no template", def.ID, wf.Path)
		}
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
	return MaterializedScenario{
		ScenarioID: def.ID, ScenarioVersion: def.Version, WorkspaceDir: workspaceDir,
		InitialPrompt: buildInitialPrompt(def, tier, seedPromptBytes), ArchiveFiles: archiveFiles, GitInitialCommit: initSeedGitRepo(workspaceDir),
	}, nil
}

func scenarioReadmeContent(def ScenarioDefinition) string {
	var b strings.Builder
	b.WriteString("# InferYard Router Diagnostics Workspace\n\n")
	b.WriteString("This repository contains production modules under active incident investigation:\n\n")
	for _, d := range def.Defects {
		fmt.Fprintf(&b, "- `%s` (**%s**): %s\n", d.File, d.ID, d.Symptom)
	}
	b.WriteString("\nDiagnostic archives:\n")
	for _, fm := range def.FillerModules {
		fmt.Fprintf(&b, "- `%s` — %s\n", fm.Path, fm.Module)
	}
	b.WriteString("\nVerification workflow:\n")
	b.WriteString("1. Inspect the diagnostic archives and affected source/config files.\n")
	b.WriteString("2. Fix all confirmed defects cleanly without deleting `README.md` or `scripts/verify_local.sh`.\n")
	b.WriteString("3. Write `FIX_SUMMARY.md` at the repository root documenting every defect.\n")
	b.WriteString("4. Run `sh scripts/verify_local.sh` and confirm it outputs `ALL CHECKS PASSED`.\n")
	return b.String()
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

	fmt.Fprintf(&b, "# %s\n\n- Module: `%s`\n- Reference Defect: `%s`\n- Seed: `%d`\n\n## Incident Summary\n\n%s\n\n## Telemetry & Audit Stream\n\n",
		spec.Title, spec.Module, spec.DefectID, seed, spec.DefectNote)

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

	for entryIdx := 1; b.Len() < targetBytes; entryIdx++ {
		promptTok := 65536 + rng.Intn(131072)
		fmt.Fprintf(
			&b,
			"[%04d] ts=2026-12-24T%02d:%02d:%02d.%03dZ trace=%016x region=%s module=%s route=%s state=%s prompt_tok=%d cached_tok=%d ttft_ms=%d decode_tps=%.1f note=%q\n",
			entryIdx, (entryIdx/3600)%24, (entryIdx/60)%60, entryIdx%60, rng.Intn(1000),
			rng.Uint64(), regions[rng.Intn(len(regions))], spec.Module, routes[rng.Intn(len(routes))],
			states[rng.Intn(len(states))], promptTok, rng.Intn(promptTok), 120+rng.Intn(4800),
			18.0+float64(rng.Intn(420))/10.0, notes[rng.Intn(len(notes))],
		)
		if entryIdx == 4 {
			fmt.Fprintf(&b, "\n> Audit Note (%s): %s\n\n", spec.DefectID, spec.DefectNote)
		}
	}

	fmt.Fprintf(&b, "\n## Closing Confirmation\n\n%s\n", spec.DefectNote)
	return b.String()
}

func buildInitialPrompt(def ScenarioDefinition, tier TierSpec, targetBytes int) string {
	var coreBuf strings.Builder
	fmt.Fprintf(&coreBuf, "You are investigating a multi-module incident in this repository (scenario: %s, version: %s, target context tier: %s).\n\n", def.ID, def.Version, tier.Label)
	coreBuf.WriteString("Complete all of the following steps in this workspace:\n")
	archives := make([]string, 0, len(def.FillerModules))
	for _, fm := range def.FillerModules {
		archives = append(archives, fm.Path)
	}
	fmt.Fprintf(&coreBuf, "1. Read README.md and inspect diagnostic archives (%s) to confirm all incident findings.\n", strings.Join(archives, ", "))
	coreBuf.WriteString("2. Inspect and fix the confirmed defects:\n")
	defectIDs := make([]string, 0, len(def.Defects))
	for _, d := range def.Defects {
		defectIDs = append(defectIDs, d.ID)
		fmt.Fprintf(&coreBuf, "   - %s in %s: %s\n", d.ID, d.File, d.ExpectedFix)
	}
	fmt.Fprintf(&coreBuf, "3. Write FIX_SUMMARY.md at the repository root summarizing the root cause and applied fix for %s.\n", strings.Join(defectIDs, ", "))
	coreBuf.WriteString("4. Run `sh scripts/verify_local.sh` and confirm it prints ALL CHECKS PASSED.\n")
	coreBuf.WriteString("5. Do not delete README.md or scripts/verify_local.sh.\n")
	core := coreBuf.String()

	if targetBytes <= len(core) {
		return core
	}

	rng := rand.New(rand.NewSource(def.Seed + tier.ContextTier))
	var b strings.Builder
	b.Grow(targetBytes + 512)
	b.WriteString(core)
	b.WriteString("\n---\n# Incident Handoff Dossier (Context Calibration Payload)\n\n")
	b.WriteString("The following historical telemetry snapshots and service incident excerpts provide full operational background for the modules under investigation.\n\n")

	services := []string{"router-edge", "kv-scheduler", "quota-enforcer", "retry-broker", "session-proxy"}
	owners := []string{"infra-routing", "cache-runtime", "quota-platform", "release-eng"}
	severities := []string{"INFO", "WARN", "ERROR"}
	zhNotes := []string{
		"跨模块联调观察：长上下文会话第 2 轮起前缀稳定性决定热启动首字延迟。",
		"回放样本确认配置热更新后重试策略未生效，需核查静态 JSON 默认值。",
		"压测报告显示配额守卫边界逻辑反转引发连锁重试风暴。",
		"归档校验要求在本地仓库中留存清晰的根因分析与验证结果。",
	}

	for idx := 1; b.Len() < targetBytes; idx++ {
		fmt.Fprintf(
			&b,
			"dossier_seq=%05d severity=%s service=%s owner=%s span=%016x prefix_sig=%016x ctx_tokens=%d prefill_tps=%.1f warm_ttft_ms=%.1f summary=%q\n",
			idx, severities[rng.Intn(len(severities))], services[rng.Intn(len(services))],
			owners[rng.Intn(len(owners))], rng.Uint64(), rng.Uint64(), 32768+rng.Intn(196608),
			420.0+float64(rng.Intn(3600))/10.0, 45.0+float64(rng.Intn(2200))/10.0, zhNotes[rng.Intn(len(zhNotes))],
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
	gitEnv := append(sanitizedEnv([]string{"GIT_"}, nil),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=InferYard Seed", "GIT_AUTHOR_EMAIL=seed@inferyard.local",
		"GIT_COMMITTER_NAME=InferYard Seed", "GIT_COMMITTER_EMAIL=seed@inferyard.local",
	)
	runGit := func(args ...string) bool {
		cmd := exec.Command(gitBin, args...)
		cmd.Dir, cmd.Env = workspaceDir, gitEnv
		return cmd.Run() == nil
	}
	return runGit("init", "-q") && runGit("add", ".") && runGit("-c", "commit.gpgsign=false", "commit", "-q", "-m", "seed")
}
