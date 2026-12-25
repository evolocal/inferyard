package progress

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/agentbench"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/provisioning"
	"inferyard/internal/reporting"
)

func initTestWorkspace(t *testing.T, ws string, bundleNames ...string) {
	t.Helper()
	if _, err := provisioning.InitWorkspace(t.Context(), provisioning.InitWorkspaceOptions{OutDir: ws, Bundles: bundleNames}); err != nil {
		t.Fatalf("InitWorkspace(%s): %v", ws, err)
	}
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := canonicaljson.MarshalCompact(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeTextFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func loadValidProgressConfig(t *testing.T, bundlePath, bundleVersion string) map[string]any {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "config", "testdata", "valid.toml"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(raw), `path = "../contracts/bundle.valid.json"`, `path = "`+filepath.ToSlash(bundlePath)+`"`, 1)
	text = strings.Replace(text, `version = "fixture-v1"`, `version = "`+bundleVersion+`"`, 1)
	staged := filepath.Join(t.TempDir(), "valid.toml")
	writeTextFile(t, staged, text)
	cfg, err := config.LoadConfig(staged)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestInspectWorkspaceLifecycleAndJSONParity(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "ws")
	initTestWorkspace(t, ws, "zh-smoke")

	wp, err := InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws})
	if err != nil || wp.Kind != "progress" || wp.ProgressVersion != ProgressVersion || wp.NextAction != "device_check" || wp.DefaultScopeComplete {
		t.Fatalf("initial: %+v err=%v", wp, err)
	}
	doc, err := InspectWorkspace(t.Context(), InspectOptions{Workspace: ws})
	if err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	rawMap, _ := canonicaljson.MarshalCompact(doc)
	rawTyped, _ := canonicaljson.MarshalCompact(wp)
	if string(rawMap) != string(rawTyped) {
		t.Fatalf("map vs typed mismatch:\n%s\n%s", rawMap, rawTyped)
	}

	writeJSONFile(t, filepath.Join(ws, "preflight", "device-1", "device-preflight.json"), map[string]any{
		"kind": "device_preflight.v1", "hardware": map[string]any{"platform": "Darwin"}, "recommendation": map[string]any{"status": "recommended"},
	})
	if wp, err = InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws}); err != nil || wp.NextAction != "prepare_candidate" || wp.DevicePreflight.Status != "ok" {
		t.Fatalf("preflight: %+v err=%v", wp, err)
	}

	candPath := filepath.Join(ws, "candidates", "zh-smoke-1", "candidate.toml")
	writeTextFile(t, candPath, "# candidate\n")
	writeJSONFile(t, filepath.Join(ws, "candidates", "zh-smoke-1", "preparation.json"), map[string]any{
		"kind": "config_candidate.v1", "schema_version": 3, "bundle": filepath.Join(ws, "bundles", "zh-smoke.json"), "candidate": candPath,
	})
	if wp, err = InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws}); err != nil || wp.NextAction != "bind" {
		t.Fatalf("candidate: %+v err=%v", wp, err)
	}

	cfgPath := filepath.Join(ws, "bound", "zh-smoke-1", "config.toml")
	writeTextFile(t, cfgPath, "# bound\n")
	writeJSONFile(t, filepath.Join(ws, "bound", "zh-smoke-1", "preparation.json"), map[string]any{
		"kind": "config_binding.v1", "schema_version": 3, "candidate": candPath, "config": cfgPath,
	})
	if wp, err = InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws}); err != nil || wp.NextAction != "run" {
		t.Fatalf("bound: %+v err=%v", wp, err)
	}

	runDir := filepath.Join(ws, "results", "sealed-run-1")
	copySealedRunFixtureForProgress(t, runDir)
	if rawB, err := os.ReadFile(filepath.Join(runDir, "inputs.json")); err == nil {
		if parsed, pErr := canonicaljson.ParseStrict(rawB); pErr == nil {
			writeJSONFile(t, filepath.Join(ws, "bundles", "zh-smoke.json"), parsed.(map[string]any)["documents"].(map[string]any)["bundle"].(map[string]any)["payload"])
		}
	}
	if wp, err = InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws}); err != nil || wp.NextAction != "report" || wp.Bundles[0].Phase != "run_complete" {
		t.Fatalf("run_complete: %+v err=%v", wp, err)
	}
	if _, err := reporting.WriteStudioReport([]string{runDir}, filepath.Join(ws, "reports", "summary-1")); err != nil {
		t.Fatalf("WriteStudioReport: %v", err)
	}
	if wp, err = InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws}); err != nil || wp.NextAction != "done" || !wp.DefaultScopeComplete || wp.Report.Status != "present" || wp.NextCommand != nil {
		t.Fatalf("done: %+v err=%v", wp, err)
	}
}

func TestPropGroupCompleteAndWorkspaceIsolation(t *testing.T) {
	vals := []string{"complete", "incomplete", "partial"}
	const planSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rapid.Check(t, func(rt *rapid.T) {
		nTrials := rapid.IntRange(1, 5).Draw(rt, "nTrials")
		planTrials := make([]string, nTrials)
		attempts := make([][]string, nTrials)
		total := 0
		for i := range nTrials {
			planTrials[i] = fmt.Sprintf("t-%d", i)
			k := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("k_%d", i))
			attempts[i] = make([]string, k)
			for j := range k {
				attempts[i][j] = rapid.SampledFrom(vals).Draw(rt, fmt.Sprintf("c_%d_%d", i, j))
			}
			total += k
		}
		if total == 0 {
			attempts[0] = []string{rapid.SampledFrom(vals).Draw(rt, "fb")}
			total = 1
		}
		cursors := make([]int, nTrials)
		group := make([]runRecord, 0, total)
		for seq := 1; seq <= total; seq++ {
			var ready []int
			for i := range nTrials {
				if cursors[i] < len(attempts[i]) {
					ready = append(ready, i)
				}
			}
			p := rapid.SampledFrom(ready).Draw(rt, fmt.Sprintf("p_%d", seq))
			group = append(group, runRecord{
				runID: fmt.Sprintf("r-%d", seq), trialID: planTrials[p], planSHA256: planSHA,
				completeness: attempts[p][cursors[p]], planTrials: planTrials,
			})
			cursors[p]++
		}
		want := true
		for i := range nTrials {
			if len(attempts[i]) == 0 || attempts[i][len(attempts[i])-1] != "complete" {
				want = false
			}
		}
		if got, _, err := inspectGroupProgress(group); err != nil || got != want {
			rt.Fatalf("inspectGroupProgress=%v err=%v want %v", got, err, want)
		}
	})

	root, _ := resolveNonStrict(t.TempDir())
	ws := filepath.Join(root, "ws")
	wsBundle := filepath.Join(ws, "bundles", "zh-core.json")
	if !pathInWorkspace(ws, filepath.Join(ws, "bound", "b1")) {
		t.Fatal("expected ws binding inside workspace")
	}
	if pathInWorkspace(ws, filepath.Join(ws+"2", "bound", "b1")) {
		t.Fatal("prefix-collision sibling must not match workspace")
	}
	if !runMetaBelongsToWorkspace(ws, wsBundle, nil, wsBundle) || runMetaBelongsToWorkspace(ws, wsBundle, nil, filepath.Join(ws+"-copy", "bundles", "zh-core.json")) {
		t.Fatal("runMetaBelongsToWorkspace isolation mismatch")
	}
}

func TestInspectWorkspaceSkipsAgentInteractionRuns(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "ws")
	initTestWorkspace(t, ws, "zh-smoke")

	writeJSONFile(t, filepath.Join(ws, "preflight", "device-1", "device-preflight.json"), map[string]any{
		"kind": "device_preflight.v1", "hardware": map[string]any{"platform": "Darwin"}, "recommendation": map[string]any{"status": "recommended"},
	})
	candPath := filepath.Join(ws, "candidates", "zh-smoke-1", "candidate.toml")
	writeTextFile(t, candPath, "# candidate\n")
	writeJSONFile(t, filepath.Join(ws, "candidates", "zh-smoke-1", "preparation.json"), map[string]any{
		"kind": "config_candidate.v1", "schema_version": 3, "bundle": filepath.Join(ws, "bundles", "zh-smoke.json"), "candidate": candPath,
	})
	cfgPath := filepath.Join(ws, "bound", "zh-smoke-1", "config.toml")
	writeTextFile(t, cfgPath, "# bound\n")
	writeJSONFile(t, filepath.Join(ws, "bound", "zh-smoke-1", "preparation.json"), map[string]any{
		"kind": "config_binding.v1", "schema_version": 3, "candidate": candPath, "config": cfgPath,
	})

	runDir := filepath.Join(ws, "results", "sealed-run-1")
	copySealedRunFixtureForProgress(t, runDir)
	if rawB, err := os.ReadFile(filepath.Join(runDir, "inputs.json")); err == nil {
		if parsed, pErr := canonicaljson.ParseStrict(rawB); pErr == nil {
			writeJSONFile(t, filepath.Join(ws, "bundles", "zh-smoke.json"), parsed.(map[string]any)["documents"].(map[string]any)["bundle"].(map[string]any)["payload"])
		}
	}

	// Sealed Agent Interaction run directory alongside standard trial runs.
	sealedAgentDir := filepath.Join(ws, "results", "agent-bench-sealed-1")
	writeJSONFile(t, filepath.Join(sealedAgentDir, "manifest.json"), map[string]any{
		"schema_version": agentbench.SchemaVersion,
		"kind":           agentbench.ManifestKind,
		"run_id":         "agent-sealed-1",
		"sealed":         true,
	})
	writeJSONFile(t, filepath.Join(sealedAgentDir, "run.json"), map[string]any{
		"schema_version": agentbench.SchemaVersion,
		"run_id":         "agent-sealed-1",
		"suite":          agentbench.SuiteID,
		"profile":        agentbench.ProfileID,
	})
	writeJSONFile(t, filepath.Join(sealedAgentDir, "result.json"), map[string]any{
		"schema_version": agentbench.SchemaVersion,
		"kind":           agentbench.ResultKind,
		"read_state":     agentbench.ReadStateReadable,
		"run_id":         "agent-sealed-1",
	})

	// Unsealed Agent Interaction run directory (no manifest.json yet).
	unsealedAgentDir := filepath.Join(ws, "results", "agent-bench-unsealed-2")
	writeJSONFile(t, filepath.Join(unsealedAgentDir, "run.json"), map[string]any{
		"schema_version": agentbench.SchemaVersion,
		"run_id":         "agent-unsealed-2",
		"suite":          agentbench.SuiteID,
	})

	wp, err := InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws})
	if err != nil {
		t.Fatalf("InspectWorkspaceTyped failed with agent-interaction dirs in results: %v", err)
	}
	if len(wp.Bundles) != 1 || wp.Bundles[0].Phase != "run_complete" || len(wp.Bundles[0].Runs) != 1 {
		t.Fatalf("unexpected bundle progress: %+v", wp.Bundles)
	}
}
