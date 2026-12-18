package evidence

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRealV2TrialEvidenceEndToEndAndRejectsLegacyV1(t *testing.T) {
	tmp := t.TempDir()
	v2Dir := generateRealV2Run(t, tmp, "go-real-v2", true)

	lims, err := VerifyManifest(v2Dir)
	if err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest(v2) = %v, %v; want nil, nil", lims, err)
	}

	ev2, err := LoadTrialEvidence(v2Dir, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(v2) failed: %v", err)
	}
	if ev2.LayoutVersion() != LayoutVersionV2 || !ev2.Sealed() || ev2.RunID() != "go-real-v2" {
		t.Fatalf("unexpected v2 identity: layout=%d sealed=%v runID=%q", ev2.LayoutVersion(), ev2.Sealed(), ev2.RunID())
	}
	if ev2.Manifest() == nil || ev2.Reads() == nil || len(ev2.Limitations()) != 0 {
		t.Fatalf("unexpected v2 metadata: manifest=%v lims=%v", ev2.Manifest() != nil, ev2.Limitations())
	}
	for _, kind := range InputKinds {
		doc, err := ev2.Input(kind)
		if err != nil || doc == nil {
			t.Fatalf("v2 Input(%s): %v", kind, err)
		}
		ref, err := ev2.InputDocumentRef(kind)
		if err != nil {
			t.Fatalf("v2 InputDocumentRef(%s): %v", kind, err)
		}
		if err := VerifyReference(v2Dir, ref, ev2); err != nil {
			t.Fatalf("VerifyReference(v2 input %s) failed: %v", kind, err)
		}
		if err := VerifyReference(v2Dir, ref, nil); err != nil {
			t.Fatalf("VerifyReference(v2 input %s, nil trial) failed: %v", kind, err)
		}
	}
	if src, err := ev2.ConfigurationSource(); err != nil || src.MediaType != "application/toml" || len(src.Data) == 0 {
		t.Fatalf("v2 ConfigurationSource = %+v, %v", src, err)
	}
	allObs, err := ev2.AllObservations()
	if err != nil || len(allObs) != 5 {
		t.Fatalf("v2 AllObservations = %d, %v; want 5", len(allObs), err)
	}
	envObs, err := ev2.ObservationsByKind("environment")
	if err != nil || len(envObs) != 2 {
		t.Fatalf("v2 ObservationsByKind(environment) = %d, %v; want 2", len(envObs), err)
	}
	if _, err := ev2.Observation("environment", "", ""); !IsEvidenceCode(err, "ambiguous_observation_query") {
		t.Fatalf("ambiguous observation query got %v, want ambiguous_observation_query", err)
	}
	obsRef, err := ev2.ObservationRef("service_properties", "post_idle", "")
	if err != nil || obsRef == nil {
		t.Fatalf("v2 ObservationRef: %v", err)
	}
	if err := VerifyReference(v2Dir, obsRef, ev2); err != nil {
		t.Fatalf("VerifyReference(v2 obs): %v", err)
	}
	caps, err := ev2.BoundCapabilities()
	if err != nil || !caps.Verified() {
		t.Fatalf("v2 BoundCapabilities = %+v, %v; want Verified", caps, err)
	}
	if sealed, err := ev2.ObservationSealed("token_budgets", "prepare", ""); err != nil || !sealed {
		t.Fatalf("v2 ObservationSealed(token_budgets) = %v, %v", sealed, err)
	}
	reqIDs, err := ev2.PreparedRequestIDs()
	if err != nil || len(reqIDs) != 2 {
		t.Fatalf("v2 PreparedRequestIDs = %v, %v", reqIDs, err)
	}
	for _, rid := range reqIDs {
		rec, err := ev2.PreparedRequest(rid)
		if err != nil || rec.Body == nil {
			t.Fatalf("v2 PreparedRequest(%s): %v", rid, err)
		}
		ref, err := ev2.PreparedRequestRef(rid)
		if err != nil {
			t.Fatalf("v2 PreparedRequestRef(%s): %v", rid, err)
		}
		if err := VerifyReference(v2Dir, ref, ev2); err != nil {
			t.Fatalf("VerifyReference(v2 request %s): %v", rid, err)
		}
	}
	if err := VerifyMessageSnapshots(ev2); err != nil {
		t.Fatalf("v2 VerifyMessageSnapshots: %v", err)
	}
	events, _, err := ev2.Events()
	if err != nil || len(events) == 0 {
		t.Fatalf("v2 Events: %d, %v", len(events), err)
	}
	if mems, _, err := ev2.MemorySamples(); err != nil || len(mems) != 2 {
		t.Fatalf("v2 MemorySamples = %d, %v", len(mems), err)
	}
	if _, _, err := ev2.EnvironmentSamples(); err != nil {
		t.Fatalf("v2 EnvironmentSamples: %v", err)
	}
	if _, _, err := ev2.ScheduleSamples(); err != nil {
		t.Fatalf("v2 ScheduleSamples: %v", err)
	}
	ledger, err := ReduceTrialEvents(ev2, false)
	if err != nil || ledger.StopReason != "plan_finished" || len(ledger.Requests) != 2 {
		t.Fatalf("v2 ReduceTrialEvents: %+v, %v", ledger, err)
	}
	if ledger.Requests[0]["execution_state"] != "completed" || ledger.Requests[0]["quality_state"] != "pass" {
		t.Fatalf("v2 unexpected row0: %+v", ledger.Requests[0])
	}
	projLedger, err := ReduceTrialEvents(ev2, true)
	if err != nil || len(projLedger.Requests) != 2 || projLedger.StopReason != "plan_finished" {
		t.Fatalf("v2 projection ReduceTrialEvents: %+v, %v", projLedger, err)
	}
	if drain := ServiceDrain(events, true, false, nil); drain == nil || drain["completion_scope"] != "engine_idle" {
		t.Fatalf("v2 ServiceDrain = %v", drain)
	}
	cfg, _ := ev2.Config()
	sel, _ := ev2.Selection()
	caseIDs, _ := stringSliceField(sel, "case_ids")
	if name, budgets, err := ReadTokenBudgets(ev2, cfg, caseIDs, "run"); err != nil || name != "token_budgets" || budgets == nil {
		t.Fatalf("v2 ReadTokenBudgets: %q %v %v", name, budgets != nil, err)
	}

	// Legacy flat-file v1 run directory must be rejected as UnsupportedFormatError.
	v1Dir := filepath.Join(tmp, "legacy-v1")
	if err := os.MkdirAll(v1Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v1Dir, "run.json"), []byte(`{"schema_version":3,"run_id":"old"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var ufe *UnsupportedFormatError
	if _, err := LoadTrialEvidence(v1Dir, LoadOptions{AllowUnsealed: true}); !errors.As(err, &ufe) || ufe.Artifact != "run.evidence_layout_version" {
		t.Fatalf("LoadTrialEvidence(legacy v1) got %v, want *UnsupportedFormatError(run.evidence_layout_version)", err)
	}
}
