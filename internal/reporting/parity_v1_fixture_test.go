package reporting

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"inferyard/internal/evidence"
)

func convertV2ToV1(t *testing.T, v2Dir, v1Dir string) string {
	t.Helper()
	ev, err := evidence.LoadTrialEvidence(v2Dir, evidence.LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(%s): %v", v2Dir, err)
	}
	if err := os.MkdirAll(v1Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	inputMap := map[string]string{
		"run": "run.json", "plan": "plan.json", "selection": "selection.json",
		"config": "config.frozen.json", "bundle": "bundle.json",
	}
	for kind, fname := range inputMap {
		doc, err := ev.Input(kind)
		if err != nil {
			t.Fatalf("Input(%s): %v", kind, err)
		}
		writeCanonicalFile(t, filepath.Join(v1Dir, fname), doc)
	}
	for _, logName := range []string{"events.jsonl", "memory.jsonl", "environment.jsonl", "schedule.jsonl"} {
		rc, _, err := evidence.OpenLog(v2Dir, logName)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(v1Dir, logName), raw, 0o600)
	}
	for _, obsSpec := range [][3]string{
		{"environment", "start", "environment.start.json"},
		{"environment", "end", "environment.end.json"},
		{"service_properties", "post_idle", "service.props.json"},
		{"identity", "post_probe", "identity.json"},
	} {
		obs, err := ev.Observation(obsSpec[0], obsSpec[1], "")
		if err == nil && obs != nil {
			writeCanonicalFile(t, filepath.Join(v1Dir, obsSpec[2]), obs)
		}
	}
	if src, err := ev.ConfigurationSource(); err == nil && src != nil && len(src.Data) > 0 {
		_ = os.WriteFile(filepath.Join(v1Dir, "config.input.toml"), src.Data, 0o600)
	}
	runDoc, _ := ev.Input("run")
	runID := asString(runDoc["run_id"])
	events, _, err := ev.Events()
	if err != nil {
		t.Fatal(err)
	}
	ordinal := 0
	for _, event := range events {
		if asString(event["event_type"]) == "request_started" {
			ordinal++
			body, err := ev.RequestBody(event)
			if err != nil {
				t.Fatal(err)
			}
			snapName, err := evidence.SnapshotFilename(runID, asString(event["phase"]), ordinal)
			if err != nil {
				t.Fatal(err)
			}
			writeCanonicalFile(t, filepath.Join(v1Dir, snapName), body)
		}
	}
	entries, err := os.ReadDir(v1Dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	files := map[string]any{}
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(v1Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = map[string]any{"sha256": evidence.SHA256Bytes(raw), "bytes": int64(len(raw)), "derived": false}
	}
	writeCanonicalFile(t, filepath.Join(v1Dir, "manifest.json"), map[string]any{
		"schema_version": evidence.SchemaVersion, "run_id": runID, "sealed": true, "files": files,
		"kind": runDoc["kind"], "execution_mode": runDoc["execution_mode"],
		"origin": runDoc["origin"], "experiment_id": runDoc["experiment_id"], "trial_id": runDoc["trial_id"],
	})
	return v1Dir
}

func generateParityFixtures(t *testing.T) parityFixtureSet {
	t.Helper()
	base, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bndPath, bnd, answers := buildStudioFixtureBundle(t, base)
	v2Sealed := buildStudioV2Run(t, filepath.Join(base, "v2-sealed-root"), "parity-v2-sealed", true, "parity-model-v2", bndPath, bnd, answers)
	v2ForV1 := buildStudioV2Run(t, filepath.Join(base, "v2-for-v1-root"), "parity-v1-sealed", true, "hf", bndPath, bnd, answers)
	v1Sealed := convertV2ToV1(t, v2ForV1, filepath.Join(base, "v1-sealed-run"))
	v2Unsealed := buildStudioV2Run(t, filepath.Join(base, "v2-unsealed-root"), "parity-v2-unsealed", false, "parity-unsealed", bndPath, bnd, answers)
	return parityFixtureSet{
		ToolVersion: "0.1.0-test",
		V2Sealed:    v2Sealed,
		V1Sealed:    v1Sealed,
		V2Unsealed:  v2Unsealed,
	}
}
