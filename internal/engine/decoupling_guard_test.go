package engine

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var reHardcodedEngineBranch = regexp.MustCompile(`(?:==|!=|case)\s*"(llama-cpp|mlx-lm|vllm|omlx|strata|polystrata|ninfer|splash)"`)

// zeroCouplingPaths lists packages and files that have been completely decoupled
// from built-in engine-name branching and must remain at 0 occurrences.
var zeroCouplingPaths = []string{
	"internal/tuning/classify.go",
	"internal/supervisor/env.go",
	"internal/supervisor/probe_payload.go",
	"internal/analysis/compare_trials.go",
	"internal/matrix/trial.go",
	"internal/matrix/trial_agent_bench.go",
	"internal/matrix/trial_helpers.go",
	"internal/matrix/trial_tuning.go",
	"internal/community/launch_config.go",
	"internal/adapters/local_adapter.go",
	"internal/adapters/local_protocol.go",
	"internal/evidence/protocols_local.go",
	"internal/engines/detect_venv.go",
	"internal/config/plan_comparison.go",
	"studio/internal/inferyard/types.go",
	"studio/internal/localnode/service.go",
	"studio/internal/remotenode/agent.go",
	"studio/internal/remotenode/services_jobs.go",
	"studio/internal/core/version/version.go",
	"studio/internal/desktop/tray.go",
	"studio/internal/pages/community_space.go",
	"studio/internal/pages/launch_recipe.go",
	"studio/internal/pages/sweeps_result.go",
	"studio/internal/pages/window_shell.go",
	"studio/internal/pages/target_adapter.go",
}

func repoRootFromEnginePkg(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("could not locate repo root from %q: %v", wd, err)
	}
	return root
}

func TestDecoupledFilesHaveZeroHardcodedEngineBranches(t *testing.T) {
	root := repoRootFromEnginePkg(t)
	for _, rel := range zeroCouplingPaths {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		raw, err := os.ReadFile(abs)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if matches := reHardcodedEngineBranch.FindAllString(string(raw), -1); len(matches) > 0 {
			t.Errorf("%s regressed with hardcoded engine branch(es): %v; dispatch via internal/engine capabilities/specs instead", rel, matches)
		}
	}
}

func TestGlobalHardcodedEngineBranchRatchet(t *testing.T) {
	root := repoRootFromEnginePkg(t)
	// Ceiling on total non-test Go files outside internal/engine/ that still
	// reference built-in engine IDs in ==/!=/case (wire task kinds, format
	// enums, legacy schemas, or per-engine CLI flag tables). Must only shrink.
	const maxFilesWithEngineBranches = 56

	var offendingFiles []string
	for _, dir := range []string{"internal", "cmd", "studio"} {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "build" || name == "dist" || name == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			relSlash := filepath.ToSlash(rel)
			if strings.HasPrefix(relSlash, "internal/engine/") {
				return nil
			}
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if reHardcodedEngineBranch.Match(raw) {
				offendingFiles = append(offendingFiles, relSlash)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if len(offendingFiles) > maxFilesWithEngineBranches {
		t.Fatalf("hardcoded engine-name branching spread to %d files (ratchet ceiling %d); use internal/engine Driver capabilities/specs instead",
			len(offendingFiles), maxFilesWithEngineBranches)
	}
}

func TestDriverHelpersAndManifestExport(t *testing.T) {
	manifest := ExportManifest()
	if len(manifest) != len(All()) {
		t.Fatalf("ExportManifest len = %d, want %d", len(manifest), len(All()))
	}
	ordered := CatalogOrderedIDs()
	for i, m := range manifest {
		if m.ID != ordered[i] {
			t.Fatalf("manifest[%d].ID = %q, want %q", i, m.ID, ordered[i])
		}
		if m.DisplayName == "" || m.PrimaryFormat == "" || m.UpdateStrategy == "" {
			t.Fatalf("manifest[%d] (%q) missing required fields: %+v", i, m.ID, m)
		}
		if !m.SupportsAgentBench {
			t.Fatalf("manifest[%d] (%q) must declare SupportsAgentBench=true", i, m.ID)
		}
		wantNativeResp := m.ID == "splash"
		if m.SupportsNativeResponsesAPI != wantNativeResp {
			t.Fatalf("manifest[%d] (%q) SupportsNativeResponsesAPI=%v, want %v", i, m.ID, m.SupportsNativeResponsesAPI, wantNativeResp)
		}
		wantCached := slices.Contains([]string{"llama-cpp", "splash", "omlx", "polystrata", "strata", "vllm"}, m.ID)
		if m.ReportsCachedTokens != wantCached {
			t.Fatalf("manifest[%d] (%q) ReportsCachedTokens=%v, want %v", i, m.ID, m.ReportsCachedTokens, wantCached)
		}
	}

	if got := BackendDisplayName("vllm", "metal"); got != "vllm-metal" {
		t.Fatalf("BackendDisplayName(vllm, metal) = %q, want vllm-metal", got)
	}
	if got := BackendDisplayName("vllm", "cuda"); got != "vLLM" {
		t.Fatalf("BackendDisplayName(vllm, cuda) = %q, want vLLM", got)
	}
	if got := WebUIURL("omlx", "http://127.0.0.1:8000/", false); got != "http://127.0.0.1:8000/admin" {
		t.Fatalf("WebUIURL(omlx) = %q", got)
	}
	if got := WebUIURL("mlx-lm", "http://127.0.0.1:8000", false); got != "" {
		t.Fatalf("WebUIURL(mlx-lm) = %q, want empty", got)
	}
	if fam, ok := InferFamilyFromBinary("/opt/bin/llama-server"); !ok || fam != "llama-cpp" {
		t.Fatalf("InferFamilyFromBinary(llama-server) = (%q, %v)", fam, ok)
	}
	if fam, ok := InferFamilyFromBinary(`C:\bin\ninfer-kvmem-server.exe`); !ok || fam != "ninfer" {
		t.Fatalf("InferFamilyFromBinary(ninfer-kvmem-server.exe) = (%q, %v)", fam, ok)
	}
	if fam, ok := InferFamilyFromArgv([]string{"python3", "-m", "mlx_vlm.server", "--model", "/tmp/m"}); !ok || fam != "mlx-lm" {
		t.Fatalf("InferFamilyFromArgv(mlx_vlm) = (%q, %v)", fam, ok)
	}
	if !SamePrimaryFormat("mlx-lm", "omlx") || SamePrimaryFormat("llama-cpp", "mlx-lm") {
		t.Fatal("SamePrimaryFormat mismatch")
	}
	if venvs := IDsByStrategy(UpdateStrategyManagedVenv); !slices.Equal(venvs, []string{"mlx-lm", "vllm", "omlx"}) {
		t.Fatalf("IDsByStrategy(managed_venv) = %v", venvs)
	}
}
