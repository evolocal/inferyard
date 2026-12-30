package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func setRunFloatField(r *RunRecord, slot int, v *float64) {
	switch slot {
	case 0:
		r.PassRate = v
	case 1:
		r.DecodeTPS = v
	case 2:
		r.OutputTPS = v
	case 3:
		r.PrefillTPS = v
	case 4:
		r.LatencyP50MS = v
	default:
		r.LatencyP95MS = v
	}
}

func setSealFloatField(p *RunSealParams, slot int, v *float64) {
	switch slot {
	case 0:
		p.PassRate = v
	case 1:
		p.DecodeTPS = v
	case 2:
		p.OutputTPS = v
	case 3:
		p.PrefillTPS = v
	case 4:
		p.LatencyP50MS = v
	default:
		p.LatencyP95MS = v
	}
}

func TestPropB845_44_SealedImmutabilityAndFiniteFloats(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	nonFiniteVals := []float64{math.NaN(), math.Inf(1), math.Inf(-1)}
	var seq atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		n := seq.Add(1)
		runID := fmt.Sprintf("prop-run-%d", n)
		badID := fmt.Sprintf("prop-bad-%d", n)
		runPath := filepath.Join(ws, "results", runID)
		slot := rapid.IntRange(0, 5).Draw(rt, "float_slot")
		badVal := rapid.SampledFrom(nonFiniteVals).Draw(rt, "non_finite")
		goodVal := rapid.Float64Range(0.0, 5000.0).Draw(rt, "good_float")
		mutStatus := rapid.SampledFrom([]string{"failed", "cancelled", "partial"}).Draw(rt, "mut_status")

		badBegin := RunRecord{
			RunID: badID, RunPath: filepath.Join(ws, "results", badID),
			ModelName: "m", EngineName: "e",
		}
		setRunFloatField(&badBegin, slot, &badVal)
		if err := wdb.BeginRun(ctx, badBegin); err == nil {
			rt.Fatalf("BeginRun accepted non-finite float %v in slot %d", badVal, slot)
		}
		if _, found, err := wdb.GetRun(ctx, badID); err != nil || found {
			rt.Fatalf("rejected BeginRun persisted row: found=%v err=%v", found, err)
		}

		base := RunRecord{
			RunID: runID, RunPath: runPath, ModelName: "Qwen3", EngineName: "llama-cpp",
			StartedAt: "2026-12-26T10:00:00Z",
			EnvSnapshotJSON: `{"cpu_model":"M4"}`, ConfigSnapshotJSON: `{"engine":{"family":"llama-cpp"}}`,
		}
		setRunFloatField(&base, slot, &goodVal)
		if err := wdb.BeginRun(ctx, base); err != nil {
			rt.Fatalf("BeginRun(valid): %v", err)
		}

		badUpsert := base
		setRunFloatField(&badUpsert, slot, &badVal)
		if err := wdb.UpsertRun(ctx, badUpsert); err == nil {
			rt.Fatalf("UpsertRun accepted non-finite float %v in slot %d", badVal, slot)
		}

		badSeal := RunSealParams{
			RunID: runID, Status: "complete", Completeness: "complete", StopReason: "plan_finished",
			FinishedAt: "2026-12-26T10:01:00Z",
			EnvSnapshotJSON: base.EnvSnapshotJSON, ConfigSnapshotJSON: base.ConfigSnapshotJSON,
		}
		setSealFloatField(&badSeal, slot, &badVal)
		if _, err := wdb.SealRun(ctx, badSeal); err == nil {
			rt.Fatalf("SealRun accepted non-finite float %v in slot %d", badVal, slot)
		}
		if mid, found, err := wdb.GetRun(ctx, runID); err != nil || !found || mid.Sealed {
			rt.Fatalf("run unexpectedly sealed after rejected SealRun: found=%v sealed=%v err=%v", found, mid.Sealed, err)
		}

		goodSeal := badSeal
		setSealFloatField(&goodSeal, slot, &goodVal)
		digest, err := wdb.SealRun(ctx, goodSeal)
		if err != nil || !IsValidHexSHA256(digest) {
			rt.Fatalf("SealRun(valid) = (%q, %v)", digest, err)
		}
		sealed, found, err := wdb.GetRun(ctx, runID)
		if err != nil || !found || !sealed.Sealed || sealed.RunDigest != digest {
			rt.Fatalf("GetRun after seal: found=%v sealed=%v digest=%q err=%v", found, sealed.Sealed, sealed.RunDigest, err)
		}

		if err := wdb.BeginRun(ctx, sealed); !errors.Is(err, errRunSealed) {
			rt.Fatalf("BeginRun on sealed = %v, want errRunSealed", err)
		}
		mutRec := sealed
		mutRec.Status = mutStatus
		if err := wdb.UpsertRun(ctx, mutRec); !errors.Is(err, errRunSealed) {
			rt.Fatalf("UpsertRun mutation on sealed = %v, want errRunSealed", err)
		}
		if err := wdb.UpsertRun(ctx, RunRecord{
			RunID: runID + "-collide", RunPath: runPath, Status: "running",
		}); !errors.Is(err, errRunSealed) {
			rt.Fatalf("colliding run_path on sealed = %v, want errRunSealed", err)
		}
		mutSeal := goodSeal
		mutSeal.Status = mutStatus
		if _, err := wdb.SealRun(ctx, mutSeal); !errors.Is(err, errRunSealed) {
			rt.Fatalf("mutating re-SealRun = %v, want errRunSealed", err)
		}
		if d2, err := wdb.SealRun(ctx, goodSeal); err != nil || d2 != digest {
			rt.Fatalf("idempotent re-SealRun = (%q, %v), want %q", d2, err, digest)
		}
	})
}

const v5LegacyDDL = `
CREATE TABLE meta_kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE bundles (bundle_sha256 TEXT PRIMARY KEY, bundle_id TEXT NOT NULL, version TEXT NOT NULL DEFAULT '', case_count INTEGER NOT NULL DEFAULT 0, payload_json TEXT NOT NULL, payload_gz BLOB, updated_at TEXT NOT NULL);
CREATE TABLE engines (dir_path TEXT PRIMARY KEY, stat_sig TEXT NOT NULL, family TEXT NOT NULL DEFAULT '', version TEXT NOT NULL DEFAULT '', release_id TEXT NOT NULL DEFAULT '', build_id TEXT NOT NULL DEFAULT '', install_mode TEXT NOT NULL DEFAULT '', source_url TEXT NOT NULL DEFAULT '', installed_at TEXT NOT NULL DEFAULT '', managed INTEGER NOT NULL DEFAULT 0, metadata_json TEXT NOT NULL DEFAULT '{}', updated_at TEXT NOT NULL);
CREATE TABLE engine_files (file_path TEXT PRIMARY KEY, dir_path TEXT NOT NULL, rel_path TEXT NOT NULL DEFAULT '', size_bytes INTEGER NOT NULL DEFAULT 0, mtime_ns INTEGER NOT NULL DEFAULT 0, sha256 TEXT NOT NULL DEFAULT '', executable INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE TABLE models (model_path TEXT PRIMARY KEY, size_bytes INTEGER NOT NULL, mtime_ns INTEGER NOT NULL, cache_version INTEGER NOT NULL DEFAULT 3, format TEXT NOT NULL DEFAULT 'gguf', display_name TEXT NOT NULL DEFAULT '', architecture TEXT NOT NULL DEFAULT '', context_length INTEGER, file_type INTEGER, tensor_count INTEGER, has_tensor_count INTEGER NOT NULL DEFAULT 0, metadata_json TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE runs (run_id TEXT PRIMARY KEY, batch_id TEXT NOT NULL DEFAULT '', run_path TEXT NOT NULL UNIQUE, run_digest TEXT NOT NULL DEFAULT '', bundle_id TEXT NOT NULL DEFAULT '', bundle_version TEXT NOT NULL DEFAULT '', bundle_sha256 TEXT NOT NULL DEFAULT '', model_name TEXT NOT NULL DEFAULT '', model_path TEXT NOT NULL DEFAULT '', served_model TEXT NOT NULL DEFAULT '', engine_name TEXT NOT NULL DEFAULT '', engine_family TEXT NOT NULL DEFAULT '', backend TEXT NOT NULL DEFAULT '', context_size INTEGER NOT NULL DEFAULT 0, reasoning_mode TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'run', relation TEXT NOT NULL DEFAULT '', parent_run_id TEXT NOT NULL DEFAULT '', trial_id TEXT NOT NULL DEFAULT '', plan_sha256 TEXT NOT NULL DEFAULT '', execution_mode TEXT NOT NULL DEFAULT '', diagnostic INTEGER NOT NULL DEFAULT 0, scorer_version TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', completeness TEXT NOT NULL DEFAULT '', stop_reason TEXT NOT NULL DEFAULT '', sealed INTEGER NOT NULL DEFAULT 0, telemetry_indexed INTEGER NOT NULL DEFAULT 0, resumable_by_events INTEGER NOT NULL DEFAULT 0, is_agent_bench INTEGER NOT NULL DEFAULT 0, agent_id TEXT NOT NULL DEFAULT '', agent_metrics_json TEXT NOT NULL DEFAULT '{}', passed_cases INTEGER NOT NULL DEFAULT 0, valid_cases INTEGER NOT NULL DEFAULT 0, total_cases INTEGER NOT NULL DEFAULT 0, pass_rate REAL, decode_tps REAL, output_tps REAL, prefill_tps REAL, latency_p50_ms REAL, latency_p95_ms REAL, peak_memory_bytes INTEGER, peak_gpu_memory_bytes INTEGER, started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '', l05_stats_json TEXT NOT NULL DEFAULT '{}', startup_params_json TEXT NOT NULL DEFAULT '{}', env_snapshot_json TEXT NOT NULL DEFAULT '{}', config_snapshot_json TEXT NOT NULL DEFAULT '{}', limitations_json TEXT NOT NULL DEFAULT '[]', category_scores_json TEXT NOT NULL DEFAULT '{}', plan_trials_json TEXT NOT NULL DEFAULT '[]', summary_json TEXT NOT NULL DEFAULT '{}', source_mtime_ns INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE TABLE run_cases (run_id TEXT NOT NULL, ord INTEGER NOT NULL, case_id TEXT NOT NULL, category TEXT NOT NULL DEFAULT '', response_text TEXT NOT NULL DEFAULT '', reasoning_text TEXT NOT NULL DEFAULT '', score_detail_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, ord));
CREATE TABLE run_telemetry (run_id TEXT NOT NULL, seq INTEGER NOT NULL, recorded_at TEXT NOT NULL, payload_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, seq));
CREATE TABLE reports (report_id TEXT PRIMARY KEY, report_path TEXT NOT NULL UNIQUE, schema_version INTEGER NOT NULL DEFAULT 3, modified_at TEXT NOT NULL, run_count INTEGER NOT NULL DEFAULT 0, summary_json TEXT NOT NULL DEFAULT '{}', payload_gz BLOB, payload_bytes INTEGER NOT NULL DEFAULT 0, source_mtime_ns INTEGER NOT NULL DEFAULT 0, source_size INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE TABLE report_runs (report_id TEXT NOT NULL, ord INTEGER NOT NULL, run_id TEXT NOT NULL, run_path TEXT NOT NULL DEFAULT '', PRIMARY KEY (report_id, ord));
CREATE TABLE sweeps (sweep_id TEXT PRIMARY KEY, schema_version INTEGER NOT NULL DEFAULT 1, node_id TEXT NOT NULL DEFAULT 'local', state TEXT NOT NULL, mode TEXT NOT NULL DEFAULT '', family TEXT NOT NULL DEFAULT '', bundle TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, header_json TEXT NOT NULL);
CREATE TABLE sweep_items (sweep_id TEXT NOT NULL, item_index INTEGER NOT NULL, round INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', item_json TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (sweep_id, item_index));
CREATE TABLE tuning_ledger (source TEXT NOT NULL, run_id TEXT NOT NULL, variant TEXT NOT NULL, recorded_at TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', family TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', verdict TEXT NOT NULL DEFAULT '', entry_json TEXT NOT NULL, PRIMARY KEY (source, run_id, variant));
CREATE TABLE exclusivity_records (kind TEXT NOT NULL, target_id TEXT NOT NULL, status TEXT NOT NULL, details_json TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY (kind, target_id));
CREATE TABLE service_owners (service_id TEXT PRIMARY KEY, is_primary INTEGER NOT NULL DEFAULT 0, owner_json TEXT NOT NULL, updated_at TEXT NOT NULL);
`

func TestPropG28_V5ToV6CompactionAndRetry(t *testing.T) {
	const v6PageSize = 512
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	baseDir := t.TempDir()
	var iter atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		n := iter.Add(1)
		ws := filepath.Join(baseDir, fmt.Sprintf("ws-%d", n))
		dbPath := filepath.Join(ws, WorkspaceDBFileName)

		runCount := rapid.IntRange(1, 3).Draw(rt, "run_count")
		concurrentPeer := rapid.Bool().Draw(rt, "concurrent_peer")
		metaKey := rapid.StringMatching(`k_[a-z0-9]{2,8}`).Draw(rt, "meta_key")
		metaVal := rapid.StringMatching(`v_[a-z0-9]{2,12}`).Draw(rt, "meta_val")
		bundleVer := rapid.StringMatching(`[0-9]\.[0-9]\.[0-9]`).Draw(rt, "bundle_ver")
		svgTag := rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "svg_tag")
		svgMarkup := "<svg><" + svgTag + "/></svg>"
		bundleSHA := strings.Repeat("b", 64)

		type seedRun struct {
			id      string
			isAgent bool
			sealed  bool
		}
		seeds := make([]seedRun, runCount)
		for i := range runCount {
			seeds[i] = seedRun{
				id:      fmt.Sprintf("r-%d-%d", n, i),
				isAgent: rapid.Bool().Draw(rt, fmt.Sprintf("agent_%d", i)),
				sealed:  rapid.Bool().Draw(rt, fmt.Sprintf("sealed_%d", i)),
			}
		}

		raw, err := Open(dbPath, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
		if err != nil {
			rt.Fatalf("Open raw v5: %v", err)
		}
		if err := raw.WriteTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, v5LegacyDDL); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO meta_kv (key, value, updated_at) VALUES (?, ?, '2026-12-29T00:00:00Z');`, metaKey, metaVal); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO bundles (bundle_sha256, bundle_id, version, payload_json, updated_at) VALUES (?, 'zh-svg', ?, '{}', '2026-12-29T00:00:00Z');`, bundleSHA, bundleVer); err != nil {
				return err
			}
			for i, s := range seeds {
				agentSum := `{"agent_id":"dima","idx":` + fmt.Sprintf("%d", i) + `}`
				if !s.isAgent {
					agentSum = `{"bloated":"` + strings.Repeat("x", 1024) + `"}`
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO runs (run_id, run_path, bundle_id, bundle_sha256, sealed, is_agent_bench, env_snapshot_json, config_snapshot_json, summary_json, updated_at) VALUES (?, ?, 'zh-svg', ?, ?, ?, '{"cpu_model":"M4","noise":"drop"}', '{"engine":{"family":"llama-cpp","unused":"drop"}}', ?, '2026-12-29T00:00:00Z');`,
					s.id, fmt.Sprintf("/tmp/%s", s.id), bundleSHA, boolToInt(s.sealed), boolToInt(s.isAgent), agentSum); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO run_cases (run_id, ord, case_id, category, response_text) VALUES (?, 0, 'svg-01', 'svg', ?), (?, 1, 'math-01', 'math', '42');`, s.id, svgMarkup, s.id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO exclusivity_records (kind, target_id, status, updated_at) VALUES ('run', ?, 'exclusive', '2026-12-29T00:00:00Z');`, s.id); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sweeps (sweep_id, state, created_at, updated_at, header_json) VALUES ('sw-1', 'done', '2026-12-29T00:00:00Z', '2026-12-29T00:00:00Z', '{}');`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sweep_items (sweep_id, item_index, round, status, run_id, item_json, updated_at) VALUES ('sw-1', 0, 1, 'done', ?, '{}', '2026-12-29T00:00:00Z');`, seeds[0].id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO reports (report_id, report_path, modified_at, updated_at) VALUES ('rep-1', '/tmp/rep', '2026-12-29T00:00:00Z', '2026-12-29T00:00:00Z');`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO service_owners (service_id, is_primary, owner_json, updated_at) VALUES ('__primary__', 1, '{"pid":7}', '2026-12-29T00:00:00Z');`); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `PRAGMA user_version = 5;`)
			return err
		}); err != nil {
			_ = raw.Close()
			rt.Fatalf("seed v5: %v", err)
		}
		_ = raw.Close()

		var wdb *WorkspaceDB
		if concurrentPeer {
			peer, err := Open(dbPath, OpenOptions{RootDir: ws, AllowDeleteFallback: true, BusyTimeoutMS: 100})
			if err != nil {
				rt.Fatalf("open peer: %v", err)
			}
			w1, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true, BusyTimeoutMS: 100})
			if err != nil {
				_ = peer.Close()
				rt.Fatalf("concurrent OpenWorkspaceDB: %v", err)
			}
			_ = w1.Close()
			_ = peer.Close()
			wdb, err = OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
			if err != nil {
				rt.Fatalf("exclusive reopen OpenWorkspaceDB: %v", err)
			}
		} else {
			wdb, err = OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
			if err != nil {
				rt.Fatalf("OpenWorkspaceDB v5->v6: %v", err)
			}
		}
		defer func() { _ = wdb.Close() }()

		var pageSize, ver, autoVac int
		var mode string
		if err := wdb.DB().Reader.QueryRowContext(ctx, `SELECT page_size, user_version, auto_vacuum, journal_mode FROM pragma_page_size, pragma_user_version, pragma_auto_vacuum, pragma_journal_mode;`).Scan(&pageSize, &ver, &autoVac, &mode); err != nil {
			rt.Fatalf("read pragmas: %v", err)
		}
		if ver != WorkspaceSchemaVersion || pageSize != v6PageSize || autoVac != 2 || !strings.EqualFold(mode, "wal") {
			rt.Fatalf("post-migration pragmas ver=%d page=%d av=%d mode=%s (concurrentPeer=%v)", ver, pageSize, autoVac, mode, concurrentPeer)
		}
		for _, dropped := range []string{"run_cases", "run_telemetry", "reports", "report_runs", "bundles"} {
			var cnt int
			_ = wdb.DB().Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?;`, dropped).Scan(&cnt)
			if cnt != 0 {
				rt.Fatalf("legacy table %s still exists after v6 migration", dropped)
			}
		}
		if gotMeta, ok, err := wdb.GetMeta(ctx, metaKey); err != nil || !ok || gotMeta != metaVal {
			rt.Fatalf("meta_kv lost: got=(%q,%v,%v) want %q", gotMeta, ok, err, metaVal)
		}
		for _, s := range seeds {
			rec, ok, err := wdb.GetRun(ctx, s.id)
			if err != nil || !ok || rec.Sealed != s.sealed || rec.BundleVersion != bundleVer {
				rt.Fatalf("migrated run %s mismatch: ok=%v sealed=%v ver=%q err=%v", s.id, ok, rec.Sealed, rec.BundleVersion, err)
			}
			if f := reflect.ValueOf(rec).FieldByName("SVGOutputsJSON"); !f.IsValid() || !strings.Contains(f.String(), svgMarkup) {
				rt.Fatalf("migrated run %s missing SVG %q: %q", s.id, svgMarkup, f.String())
			}
			if s.isAgent && !strings.Contains(rec.SummaryJSON, `"agent_id":"dima"`) {
				rt.Fatalf("agent summary lost: %s", rec.SummaryJSON)
			}
			if !s.isAgent && rec.SummaryJSON != "{}" {
				rt.Fatalf("non-agent summary not cleared: %s", rec.SummaryJSON)
			}
		}
		if _, items, ok, err := wdb.GetSweep(ctx, "sw-1"); err != nil || !ok || len(items) != 1 || items[0].RunID != seeds[0].id {
			rt.Fatalf("sweep lost: ok=%v items=%+v err=%v", ok, items, err)
		}
		if owners, err := wdb.ListServiceOwners(ctx); err != nil || len(owners) != 1 || !owners[0].IsPrimary {
			rt.Fatalf("service_owners lost: %+v err=%v", owners, err)
		}
	})
}

func TestPropG81_WALConcurrentReadWriteNoDeadlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, BusyTimeoutMS: 1})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	if stats := wdb.DB().Writer.Stats(); stats.MaxOpenConnections != 1 {
		t.Fatalf("Writer MaxOpenConnections = %d, want 1", stats.MaxOpenConnections)
	}

	var iter atomic.Int64
	rapid.Check(t, func(rt *rapid.T) {
		n := iter.Add(1)
		writers := rapid.IntRange(2, 4).Draw(rt, "writers")
		readers := rapid.IntRange(2, 3).Draw(rt, "readers")
		ops := rapid.IntRange(2, 5).Draw(rt, "ops")

		iterCtx, iterCancel := context.WithTimeout(ctx, 15*time.Second)
		defer iterCancel()

		start := make(chan struct{})
		errCh := make(chan error, writers*ops+readers*ops)
		var wg sync.WaitGroup

		for w := range writers {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				<-start
				for op := range ops {
					runID := fmt.Sprintf("g81-%d-w%d-%d", n, wid, op)
					if err := wdb.BeginRun(iterCtx, RunRecord{
						RunID: runID, RunPath: filepath.Join(ws, runID), ModelName: "m", EngineName: "e",
					}); err != nil {
						errCh <- fmt.Errorf("BeginRun(%s): %w", runID, err)
						return
					}
					if err := wdb.SetMeta(iterCtx, fmt.Sprintf("k-%d-%d", n, wid), fmt.Sprintf("v-%d", op)); err != nil {
						errCh <- fmt.Errorf("SetMeta: %w", err)
						return
					}
					if op%2 == 0 {
						if _, err := wdb.SealRun(iterCtx, RunSealParams{
							RunID: runID, Status: "complete", Completeness: "complete", StopReason: "plan_finished",
						}); err != nil {
							errCh <- fmt.Errorf("SealRun(%s): %w", runID, err)
							return
						}
					}
				}
			}(w)
		}

		for r := range readers {
			wg.Add(1)
			go func(rid int) {
				defer wg.Done()
				<-start
				for range ops {
					if _, err := wdb.ListRuns(iterCtx, RunListOptions{Limit: 10}); err != nil {
						errCh <- fmt.Errorf("reader %d ListRuns: %w", rid, err)
						return
					}
					if _, _, err := wdb.GetMeta(iterCtx, fmt.Sprintf("k-%d-0", n)); err != nil {
						errCh <- fmt.Errorf("reader %d GetMeta: %w", rid, err)
						return
					}
				}
			}(r)
		}

		close(start)
		wg.Wait()
		close(errCh)
		for e := range errCh {
			rt.Fatal(e)
		}

		for w := range writers {
			lastID := fmt.Sprintf("g81-%d-w%d-%d", n, w, ops-1)
			rec, found, err := wdb.GetRun(iterCtx, lastID)
			if err != nil || !found {
				rt.Fatalf("written run %s missing: found=%v err=%v", lastID, found, err)
			}
			wantSealed := (ops-1)%2 == 0
			if rec.Sealed != wantSealed {
				rt.Fatalf("run %s sealed=%v want %v", lastID, rec.Sealed, wantSealed)
			}
		}
	})
}
