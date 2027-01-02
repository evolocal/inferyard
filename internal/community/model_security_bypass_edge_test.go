package community

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/modelguard"
	"inferyard/internal/store"
)

func seedImportedTrialDB(t *testing.T, tmp, runID string, indexed bool, sidecarJSON string) (string, store.RunRecord) {
	t.Helper()
	ctx := context.Background()
	src := buildRealSealedTrialDir(t, tmp, runID)
	dir := filepath.Join(tmp, "imported-"+runID)
	mustNoErr(t, os.CopyFS(dir, os.DirFS(src)))
	if sidecarJSON != "" {
		mustNoErr(t, os.WriteFile(filepath.Join(src, "candidate.json"), []byte(sidecarJSON), 0o600))
	}
	td, err := analysis.ReadTrial(src, analysis.ReadTrialOptions{})
	mustNoErr(t, err)
	rec, err := analysis.BackfillTrialToStore(ctx, openTempWS(t, filepath.Join(tmp, "ref-"+runID)), td, src, "")
	mustNoErr(t, err)
	rec.RunPath = ""
	rec.TelemetryIndexed = indexed
	mustNoErr(t, os.WriteFile(filepath.Join(tmp, "preparation.json"), []byte(`{"kind":"community_init.v1"}`), 0o600))
	db := openTempWS(t, tmp)
	mustNoErr(t, db.UpsertRun(ctx, rec))
	return dir, rec
}

func TestResealBackfillEnrichesOverridesWithoutError(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		sidecarJSON string
		wantSec     bool
		wantMem     bool
	}{
		{"security_override", `{"security_override":true}`, true, false},
		{"memory_override", `{"memory_override":true}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, calls, _, _ := setupSecurityBypassMockSubmit(t)
			tmp := t.TempDir()
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
			dir := buildRealSealedTrialDir(t, tmp, "reseal-"+tc.name)
			td, err := analysis.ReadTrial(dir, analysis.ReadTrialOptions{})
			mustNoErr(t, err)
			rec, err := analysis.BackfillTrialToStore(ctx, openTempWS(t, filepath.Join(tmp, "ref")), td, dir, "")
			mustNoErr(t, err)

			db := openTempWS(t, filepath.Join(tmp, "legacy"))
			rec.Sealed = false
			rec.TelemetryIndexed = false
			mustNoErr(t, db.UpsertRun(ctx, rec))
			_, err = db.SealRun(ctx, store.RunSealParams{
				RunID: rec.RunID, RunDigest: rec.RunDigest, PassedCases: rec.PassedCases, ValidCases: rec.ValidCases,
				TotalCases: rec.TotalCases, PassRate: rec.PassRate, DecodeTPS: rec.DecodeTPS, OutputTPS: rec.OutputTPS,
				PrefillTPS: rec.PrefillTPS, LatencyP50MS: rec.LatencyP50MS, LatencyP95MS: rec.LatencyP95MS,
				PeakMemoryBytes: rec.PeakMemoryBytes, PeakGPUMemoryBytes: rec.PeakGPUMemoryBytes, ResumableByEvents: rec.ResumableByEvents,
			})
			mustNoErr(t, err)

			mustNoErr(t, os.WriteFile(filepath.Join(dir, "candidate.json"), []byte(tc.sidecarJSON), 0o600))
			updated, err := analysis.BackfillTrialToStore(ctx, db, td, dir, "")
			mustNoErr(t, err)
			got, found, err := db.GetRun(ctx, rec.RunID)
			mustNoErr(t, err)
			if !found || !got.TelemetryIndexed || got.RunDigest != rec.RunDigest || updated.RunDigest != rec.RunDigest {
				t.Fatalf("unexpected resealed row: found=%v indexed=%v digest=%q want=%q", found, got.TelemetryIndexed, got.RunDigest, rec.RunDigest)
			}
			if got.MemoryOverride != tc.wantMem {
				t.Fatalf("MemoryOverride = %v, want %v", got.MemoryOverride, tc.wantMem)
			}
			sub, err := ProjectStoreRun(ctx, db, rec.RunID, ProjectOptions{Visibility: "public"})
			mustNoErr(t, err)
			if sub.SecurityOverride != tc.wantSec {
				t.Fatalf("SecurityOverride = %v, want %v", sub.SecurityOverride, tc.wantSec)
			}
			_, subErr := SubmitPayloadForUser(ctx, "uid-1", sub, srv.Client())
			if tc.wantSec {
				if subErr == nil || !strings.Contains(subErr.Error(), ErrorCodeSecurityOverrideNotAllowed) || calls.Load() != 0 {
					t.Fatalf("expected security block, got err=%v posts=%d", subErr, calls.Load())
				}
			} else if subErr != nil || calls.Load() != 1 || sub.LaunchConfig == nil || !sub.LaunchConfig.MemoryOverride {
				t.Fatalf("expected memory-only allowed, err=%v posts=%d launch=%+v", subErr, calls.Load(), sub.LaunchConfig)
			}
		})
	}
}

func TestAgentTOMLModelPathsBlockedInStudioAndAllowedForMemoryOnly(t *testing.T) {
	ctx := context.Background()
	blockedHash := strings.Repeat("c", 64)
	modelguard.SetRuntimePolicy(modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion, Definition: modelguard.PolicyDefinition,
		Advisories: []modelguard.Advisory{
			{ID: "EVO-SEC-AGENT-TOML", Status: "active", Severity: modelguard.VerdictBlock, Scope: "sha256", SHA256: []string{blockedHash}, Summary: "Blocked agent model", AddedAt: "2026-12-30"},
		},
	})
	t.Cleanup(modelguard.ClearRuntimePolicy)

	for _, file := range []string{"candidate.toml", "config.toml"} {
		t.Run("security_override_"+file, func(t *testing.T) {
			srv, calls, _, _ := setupSecurityBypassMockSubmit(t)
			tmp := t.TempDir()
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
			dir := filepath.Join(tmp, "agent")
			writeAgentRunDirFixture(t, dir)
			model := writeModelFixture(t, filepath.Join(tmp, "secret-models"), "model.gguf", `{"security_override":true}`)
			mustNoErr(t, os.WriteFile(filepath.Join(dir, file), []byte(fmt.Sprintf("[model]\nlocal_path = %q\n", model)), 0o600))
			db := openTempWS(t, filepath.Join(tmp, "ws"))
			rec, err := analysis.BackfillAgentInteractionToStore(ctx, db, dir, "")
			mustNoErr(t, err)
			opts := ProjectOptions{WorkspaceDB: db, RunID: rec.RunID, Visibility: "public", Backend: "metal", HardwareLabel: "Apple M3 Max · 64GB"}
			if _, cliErr := SubmitRunDir(ctx, dir, opts, true, srv.Client()); cliErr == nil || !strings.Contains(cliErr.Error(), ErrorCodeSecurityOverrideNotAllowed) {
				t.Fatalf("CLI expected security block, got %v", cliErr)
			}
			p, err := ProjectStudioRun(dir, StudioRunInput{Model: rec.ModelName}, opts)
			mustNoErr(t, err)
			wire, err := json.Marshal(p)
			mustNoErr(t, err)
			if strings.Contains(string(wire), "secret-models") {
				t.Fatalf("wire JSON leaked local model path: %s", string(wire))
			}
			if _, err := SubmitPayloadForUser(ctx, "uid-1", p, srv.Client()); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) || calls.Load() != 0 {
				t.Fatalf("Studio expected security block, got err=%v posts=%d", err, calls.Load())
			}
		})

		t.Run("modelguard_sha256_"+file, func(t *testing.T) {
			srv, calls, _, _ := setupSecurityBypassMockSubmit(t)
			tmp := t.TempDir()
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
			dir := filepath.Join(tmp, "agent")
			writeAgentRunDirFixture(t, dir)
			model := writeModelFixture(t, filepath.Join(tmp, "blocked-models"), "model.gguf", fmt.Sprintf(`{"sha256":%q}`, blockedHash))
			mustNoErr(t, os.WriteFile(filepath.Join(dir, file), []byte(fmt.Sprintf("[model]\nlocal_path = %q\n", model)), 0o600))
			db := openTempWS(t, filepath.Join(tmp, "ws"))
			rec, err := analysis.BackfillAgentInteractionToStore(ctx, db, dir, "")
			mustNoErr(t, err)
			opts := ProjectOptions{WorkspaceDB: db, RunID: rec.RunID, Visibility: "public", Backend: "metal", HardwareLabel: "Apple M3 Max · 64GB"}
			p, err := ProjectStudioRun(dir, StudioRunInput{Model: rec.ModelName}, opts)
			mustNoErr(t, err)
			if _, err := SubmitPayloadForUser(ctx, "uid-1", p, srv.Client()); err == nil || !strings.Contains(err.Error(), modelguard.ErrorCodeBlocked) || calls.Load() != 0 {
				t.Fatalf("Studio expected modelguard block, got err=%v posts=%d", err, calls.Load())
			}
			mustNoErr(t, os.RemoveAll(dir))
			afterDel, err := ProjectStoreRun(ctx, db, rec.RunID, opts)
			mustNoErr(t, err)
			if _, err := SubmitPayloadForUser(ctx, "uid-1", afterDel, srv.Client()); err == nil || !strings.Contains(err.Error(), modelguard.ErrorCodeBlocked) || calls.Load() != 0 {
				t.Fatalf("post-delete ProjectStoreRun expected modelguard block, got err=%v posts=%d", err, calls.Load())
			}
		})
	}

	t.Run("memory_override_only_allowed", func(t *testing.T) {
		srv, calls, lastBody, mu := setupSecurityBypassMockSubmit(t)
		tmp := t.TempDir()
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
		dir := filepath.Join(tmp, "agent-mem")
		writeAgentRunDirFixture(t, dir)
		model := writeModelFixture(t, filepath.Join(tmp, "clean-model"), "model.gguf", `{"platform":"huggingface","repository":"Qwen/Qwen3-32B"}`)
		mustNoErr(t, os.WriteFile(filepath.Join(dir, "candidate.toml"), []byte(fmt.Sprintf("memory_override = true\n[model]\nlocal_path = %q\n", model)), 0o600))
		db := openTempWS(t, filepath.Join(tmp, "ws"))
		rec, err := analysis.BackfillAgentInteractionToStore(ctx, db, dir, "")
		mustNoErr(t, err)
		opts := ProjectOptions{WorkspaceDB: db, RunID: rec.RunID, Visibility: "public", Backend: "metal", HardwareLabel: "Apple M3 Max · 64GB"}
		p, err := ProjectStudioRun(dir, StudioRunInput{Model: rec.ModelName}, opts)
		mustNoErr(t, err)
		if p.SecurityOverride || p.LaunchConfig == nil || !p.LaunchConfig.MemoryOverride {
			t.Fatalf("unexpected memory-only projection: sec=%v launch=%+v", p.SecurityOverride, p.LaunchConfig)
		}
		if _, err := SubmitPayloadForUser(ctx, "uid-1", p, srv.Client()); err != nil || calls.Load() != 1 {
			t.Fatalf("memory-only agent run should succeed, err=%v posts=%d", err, calls.Load())
		}
		mu.Lock()
		wire := string(*lastBody)
		mu.Unlock()
		if !strings.Contains(wire, `"memory_override":true`) || strings.Contains(wire, "clean-model") {
			t.Fatalf("unexpected wire payload: %s", wire)
		}
	})
}

func TestUnindexedSealedStoreRowPreservesOverridesPreloadedAndModelPath(t *testing.T) {
	ctx := context.Background()
	blockedHash := strings.Repeat("b", 64)
	modelguard.SetRuntimePolicy(modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion, Definition: modelguard.PolicyDefinition,
		Advisories: []modelguard.Advisory{
			{ID: "EVO-SEC-UNINDEXED", Status: "active", Severity: modelguard.VerdictBlock, Scope: "sha256", SHA256: []string{blockedHash}, Summary: "Blocked unindexed model", AddedAt: "2026-12-30"},
		},
	})
	t.Cleanup(modelguard.ClearRuntimePolicy)

	t.Run("preserves_config_security_override", func(t *testing.T) {
		srv, calls, _, _ := setupSecurityBypassMockSubmit(t)
		tmp := t.TempDir()
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
		dir, rec := seedImportedTrialDB(t, tmp, "unidx-sec", false, `{"security_override":true}`)
		db := openTempWS(t, tmp)
		opts := ProjectOptions{WorkspaceDB: db, RunID: rec.RunID, Visibility: "public"}
		p, err := ProjectRunDir(dir, opts)
		mustNoErr(t, err)
		studio, err := ProjectStudioRun(dir, StudioRunInput{Model: rec.ModelName}, opts)
		mustNoErr(t, err)
		if !p.SecurityOverride || !studio.SecurityOverride {
			t.Fatalf("expected SecurityOverride=true, got dir=%v studio=%v", p.SecurityOverride, studio.SecurityOverride)
		}
		_, sErr := SubmitPayloadForUser(ctx, "uid-1", studio, srv.Client())
		_, cErr := SubmitRunDir(ctx, dir, opts, true, srv.Client())
		if sErr == nil || cErr == nil || !strings.Contains(sErr.Error(), ErrorCodeSecurityOverrideNotAllowed) || !strings.Contains(cErr.Error(), ErrorCodeSecurityOverrideNotAllowed) || calls.Load() != 0 {
			t.Fatalf("expected both blocked, studio=%v cli=%v posts=%d", sErr, cErr, calls.Load())
		}
	})

	t.Run("preserves_preloaded_flags_and_rec_model_path", func(t *testing.T) {
		srv, calls, _, _ := setupSecurityBypassMockSubmit(t)
		tmp := t.TempDir()
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
		dir, rec := seedImportedTrialDB(t, tmp, "unidx-mp", false, "")
		blockedModel := writeModelFixture(t, filepath.Join(tmp, "blocked-m"), "m.gguf", fmt.Sprintf(`{"sha256":%q}`, blockedHash))
		rec.ModelPath = blockedModel
		rec.MemoryOverride = true
		db := openTempWS(t, tmp)
		mustNoErr(t, db.DeleteRun(ctx, rec.RunID))
		mustNoErr(t, db.UpsertRun(ctx, rec))

		opts := ProjectOptions{WorkspaceDB: db, RunID: rec.RunID, Visibility: "public"}
		dirSub, err := ProjectRunDir(dir, opts)
		mustNoErr(t, err)
		if dirSub.LaunchConfig == nil || !dirSub.LaunchConfig.MemoryOverride {
			t.Fatalf("expected rec.MemoryOverride preserved, got %+v", dirSub.LaunchConfig)
		}
		if _, err := SubmitPayloadForUser(ctx, "uid-1", dirSub, srv.Client()); err == nil || !strings.Contains(err.Error(), modelguard.ErrorCodeBlocked) {
			t.Fatalf("expected rec.ModelPath modelguard block, got %v", err)
		}

		studioSub, err := ProjectStudioRun(dir, StudioRunInput{Model: rec.ModelName, SecurityOverride: true, MemoryOverride: true}, opts)
		mustNoErr(t, err)
		if !studioSub.SecurityOverride || studioSub.LaunchConfig == nil || !studioSub.LaunchConfig.MemoryOverride {
			t.Fatalf("expected preloaded overrides preserved, sec=%v launch=%+v", studioSub.SecurityOverride, studioSub.LaunchConfig)
		}
		if _, err := SubmitPayloadForUser(ctx, "uid-1", studioSub, srv.Client()); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) || calls.Load() != 0 {
			t.Fatalf("expected preloaded SecurityOverride block, got err=%v posts=%d", err, calls.Load())
		}
	})
}

func TestCLISubmitRunDirDiscoversDBRunByVerifiedSealedIdentity(t *testing.T) {
	ctx := context.Background()
	for _, indexed := range []bool{true, false} {
		t.Run(fmt.Sprintf("indexed_%v", indexed), func(t *testing.T) {
			srv, calls, _, _ := setupSecurityBypassMockSubmit(t)
			tmp := t.TempDir()
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
			dir, _ := seedImportedTrialDB(t, tmp, fmt.Sprintf("cli-db-%v", indexed), indexed, `{"security_override":true}`)
			_, cliErr := SubmitRunDir(ctx, dir, ProjectOptions{Visibility: "public"}, false, srv.Client())
			if cliErr == nil || !strings.Contains(cliErr.Error(), ErrorCodeSecurityOverrideNotAllowed) || calls.Load() != 0 {
				t.Fatalf("CLI SubmitRunDir without RunID expected block, got err=%v posts=%d", cliErr, calls.Load())
			}
		})
	}

	t.Run("unrelated_db_row_same_run_id_not_associated", func(t *testing.T) {
		srv, calls, _, _ := setupSecurityBypassMockSubmit(t)
		tmp := t.TempDir()
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty"))
		dir := buildRealSealedTrialDir(t, tmp, "shared-id")
		mustNoErr(t, os.WriteFile(filepath.Join(tmp, "preparation.json"), []byte(`{"kind":"community_init.v1"}`), 0o600))
		db := openTempWS(t, tmp)
		mustNoErr(t, db.BeginRun(ctx, store.RunRecord{
			RunID: "shared-id", RunPath: "db://runs/shared-id", BundleID: "zh-core", BundleVersion: "3.1.0",
			ModelName: "Completely-Different-Model", PlanSHA256: strings.Repeat("9", 64), BundleSHA256: strings.Repeat("8", 64),
			EngineFamily: "llama-cpp", Backend: "metal", ConfigSnapshotJSON: `{"security_override":true}`,
		}))
		_, err := db.SealRun(ctx, store.RunSealParams{
			RunID: "shared-id", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
			TelemetryIndexed: true, ConfigSnapshotJSON: `{"security_override":true}`,
		})
		mustNoErr(t, err)

		res, err := SubmitRunDir(ctx, dir, ProjectOptions{Visibility: "public"}, false, srv.Client())
		if err != nil || res.Outcome != "created" || calls.Load() != 1 {
			t.Fatalf("unrelated DB row falsely blocked clean run: res=%+v err=%v posts=%d", res, err, calls.Load())
		}
	})
}
