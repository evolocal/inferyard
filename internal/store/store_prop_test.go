package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// TestPropUpsertBundleVerifiesSHAAndPreservesUpdatedAt covers INF-696-store-02.
func TestPropUpsertBundleVerifiesSHAAndPreservesUpdatedAt(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })

	rapid.Check(t, func(rt *rapid.T) {
		bundleID := "bundle-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "bundle_id")
		version := "v" + rapid.StringMatching(`[0-9]{1,3}\.[0-9]{1,3}`).Draw(rt, "version")
		caseCount := rapid.IntRange(1, 200).Draw(rt, "case_count")
		nonce := rapid.StringMatching(`[a-z0-9]{6,16}`).Draw(rt, "nonce")
		payload := []byte(fmt.Sprintf(`{"bundle_id":%q,"version":%q,"nonce":%q,"cases":[]}`, bundleID, version, nonce))
		sum := sha256.Sum256(payload)
		wantSHA := hex.EncodeToString(sum[:])

		// 1. Empty payload is always rejected.
		if _, err := wdb.UpsertBundle(ctx, BundleRecord{
			BundleID:     bundleID,
			BundleSHA256: wantSHA,
			PayloadJSON:  nil,
		}); err == nil {
			rt.Fatalf("UpsertBundle accepted empty PayloadJSON")
		}

		// 2. Invalid hex SHA256 or mismatched SHA256 is always rejected.
		badSHAKind := rapid.IntRange(0, 2).Draw(rt, "bad_sha_kind")
		var badSHA string
		switch badSHAKind {
		case 0:
			badSHA = strings.ToUpper(wantSHA) // uppercase invalid
		case 1:
			badSHA = wantSHA[:63] // wrong length
		default:
			// Valid 64-hex for a different payload
			diffSum := sha256.Sum256(append(append([]byte(nil), payload...), '!'))
			badSHA = hex.EncodeToString(diffSum[:])
		}
		if _, err := wdb.UpsertBundle(ctx, BundleRecord{
			BundleID:     bundleID,
			BundleSHA256: badSHA,
			PayloadJSON:  payload,
		}); err == nil {
			rt.Fatalf("UpsertBundle accepted invalid/mismatched SHA256 %q (want %q)", badSHA, wantSHA)
		}

		// 3. Valid insert (with empty or exact SHA256) returns exact sha256(payload) and roundtrips via GetBundle.
		provideSHA := rapid.Bool().Draw(rt, "provide_sha")
		inSHA := ""
		if provideSHA {
			inSHA = wantSHA
		}
		t1 := "2026-04-01T10:00:00Z"
		t2 := "2026-04-02T12:00:00Z"
		gotSHA, err := wdb.UpsertBundle(ctx, BundleRecord{
			BundleSHA256: inSHA,
			BundleID:     bundleID,
			Version:      version,
			CaseCount:    caseCount,
			PayloadJSON:  payload,
			UpdatedAt:    t1,
		})
		if err != nil || gotSHA != wantSHA {
			rt.Fatalf("UpsertBundle valid = (%q, %v), want (%q, nil)", gotSHA, err, wantSHA)
		}
		got, ok, err := wdb.GetBundle(ctx, wantSHA)
		if err != nil || !ok {
			rt.Fatalf("GetBundle(%s) = (ok=%v, err=%v)", wantSHA, ok, err)
		}
		if !bytes.Equal(got.PayloadJSON, payload) || got.BundleID != bundleID || got.Version != version || got.CaseCount != caseCount || got.UpdatedAt != t1 {
			rt.Fatalf("GetBundle roundtrip mismatch: got=%+v", got)
		}

		// 4. Re-upserting identical populated metadata with later UpdatedAt preserves original UpdatedAt == t1.
		gotSHA2, err := wdb.UpsertBundle(ctx, BundleRecord{
			BundleSHA256: wantSHA,
			BundleID:     bundleID,
			Version:      version,
			CaseCount:    caseCount,
			PayloadJSON:  payload,
			UpdatedAt:    t2,
		})
		if err != nil || gotSHA2 != wantSHA {
			rt.Fatalf("UpsertBundle duplicate = (%q, %v)", gotSHA2, err)
		}
		got2, ok, err := wdb.GetBundle(ctx, wantSHA)
		if err != nil || !ok || got2.UpdatedAt != t1 {
			rt.Fatalf("duplicate UpsertBundle bumped updated_at: got %q, want %q (ok=%v err=%v)", got2.UpdatedAt, t1, ok, err)
		}
	})
}

// TestPropReportRunCountPayloadClearingAndSnapshotReads covers INF-696-store-03.
func TestPropReportRunCountPayloadClearingAndSnapshotReads(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })

	t.Run("run_count_validation_and_payload_clearing", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			repID := "rep-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "rep_id")
			nRuns := rapid.IntRange(0, 6).Draw(rt, "n_runs")
			runIDs := make([]string, nRuns)
			for i := 0; i < nRuns; i++ {
				runIDs[i] = fmt.Sprintf("r-%d", i)
			}

			// Mismatched non-zero RunCount must be rejected.
			badCount := rapid.IntRange(1, 10).Draw(rt, "bad_count")
			if badCount == nRuns {
				badCount = nRuns + 1
			}
			if err := wdb.UpsertReport(ctx, ReportRecord{
				ReportID: repID,
				RunCount: badCount,
				RunIDs:   runIDs,
			}); err == nil {
				rt.Fatalf("UpsertReport accepted mismatched RunCount=%d != len(RunIDs)=%d", badCount, nRuns)
			}

			// Insert with non-empty PayloadJSON (using either RunCount=0 or exact nRuns).
			useZeroCount := rapid.Bool().Draw(rt, "use_zero_count")
			rc := nRuns
			if useZeroCount {
				rc = 0
			}
			payload := []byte(fmt.Sprintf(`{"report_id":%q,"n":%d}`, repID, nRuns))
			forgedBytes := rapid.Int64Range(1, 999999).Draw(rt, "forged_bytes")
			repPath := "/reports/" + repID
			if err := wdb.UpsertReport(ctx, ReportRecord{
				ReportID:     repID,
				ReportPath:   repPath,
				ModifiedAt:   "2026-04-01T10:00:00Z",
				RunCount:     rc,
				RunIDs:       runIDs,
				PayloadJSON:  payload,
				PayloadBytes: forgedBytes,
			}); err != nil {
				rt.Fatalf("UpsertReport initial failed: %v", err)
			}
			got, ok, err := wdb.GetReport(ctx, repID)
			if err != nil || !ok || !bytes.Equal(got.PayloadJSON, payload) || got.PayloadBytes != int64(len(payload)) || got.RunCount != nRuns || len(got.RunIDs) != nRuns {
				rt.Fatalf("GetReport after initial insert mismatch: ok=%v err=%v got=%+v", ok, err, got)
			}

			// Replace with nil/empty PayloadJSON + forged PayloadBytes: must clear payload and set PayloadBytes == 0.
			var emptyPayload []byte
			if rapid.Bool().Draw(rt, "empty_non_nil") {
				emptyPayload = []byte{}
			}
			if err := wdb.UpsertReport(ctx, ReportRecord{
				ReportID:     repID,
				ReportPath:   repPath,
				ModifiedAt:   "2026-04-01T10:01:00Z",
				RunCount:     nRuns,
				RunIDs:       runIDs,
				PayloadJSON:  emptyPayload,
				PayloadBytes: forgedBytes,
			}); err != nil {
				rt.Fatalf("UpsertReport clear payload failed: %v", err)
			}
			cleared, ok, err := wdb.GetReport(ctx, repID)
			if err != nil || !ok || len(cleared.PayloadJSON) != 0 || cleared.PayloadBytes != 0 {
				rt.Fatalf("stale payload not cleared: ok=%v err=%v len=%d bytes=%d", ok, err, len(cleared.PayloadJSON), cleared.PayloadBytes)
			}
			sum, ok, err := wdb.GetReportSummary(ctx, repID)
			if err != nil || !ok || sum.PayloadBytes != 0 || sum.RunCount != len(sum.RunIDs) {
				rt.Fatalf("GetReportSummary mismatch: ok=%v err=%v sum=%+v", ok, err, sum)
			}
			byPath, ok, err := wdb.GetReportByPath(ctx, repPath)
			if err != nil || !ok || len(byPath.PayloadJSON) != 0 || byPath.PayloadBytes != 0 || byPath.RunCount != len(byPath.RunIDs) {
				rt.Fatalf("GetReportByPath mismatch: ok=%v err=%v got=%+v", ok, err, byPath)
			}
		})
	})

	t.Run("concurrent_report_snapshot_reads", func(t *testing.T) {
		snapWS := t.TempDir()
		snapDB, err := OpenWorkspaceDB(snapWS, OpenOptions{RootDir: snapWS})
		if err != nil {
			t.Fatalf("OpenWorkspaceDB: %v", err)
		}
		t.Cleanup(func() { _ = snapDB.Close() })

		const repID = "rep-concurrent"
		const repPath = "/reports/rep-concurrent"
		if err := snapDB.UpsertReport(ctx, ReportRecord{
			ReportID: repID, ReportPath: repPath, ModifiedAt: "2026-04-01T10:00:00Z",
			SummaryJSON: `{"v":0}`, RunIDs: []string{"v0-r0"},
		}); err != nil {
			t.Fatal(err)
		}

		rapid.Check(t, func(rt *rapid.T) {
			versions := rapid.SliceOfN(rapid.IntRange(1, 7), 3, 6).Draw(rt, "version_run_counts")
			stop := make(chan struct{})
			errCh := make(chan error, 8)
			var wg sync.WaitGroup

			checkConsistent := func(src string, rc int, sumJSON string, ids []string) error {
				if rc != len(ids) {
					return fmt.Errorf("%s torn snapshot: RunCount=%d len(RunIDs)=%d summary=%s", src, rc, len(ids), sumJSON)
				}
				var hdr struct {
					V int `json:"v"`
				}
				if err := json.Unmarshal([]byte(sumJSON), &hdr); err != nil {
					return fmt.Errorf("%s bad summary_json %q: %w", src, sumJSON, err)
				}
				wantPrefix := fmt.Sprintf("v%d-", hdr.V)
				for _, id := range ids {
					if !strings.HasPrefix(id, wantPrefix) {
						return fmt.Errorf("%s mixed versions: summary v=%d but run_id=%q", src, hdr.V, id)
					}
				}
				return nil
			}

			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						if r, ok, err := snapDB.GetReport(ctx, repID); err != nil {
							errCh <- err
							return
						} else if ok {
							if err := checkConsistent("GetReport", r.RunCount, r.SummaryJSON, r.RunIDs); err != nil {
								errCh <- err
								return
							}
						}
						if s, ok, err := snapDB.GetReportSummary(ctx, repID); err != nil {
							errCh <- err
							return
						} else if ok {
							if err := checkConsistent("GetReportSummary", s.RunCount, s.SummaryJSON, s.RunIDs); err != nil {
								errCh <- err
								return
							}
						}
						if bp, ok, err := snapDB.GetReportByPath(ctx, repPath); err != nil {
							errCh <- err
							return
						} else if ok {
							if err := checkConsistent("GetReportByPath", bp.RunCount, bp.SummaryJSON, bp.RunIDs); err != nil {
								errCh <- err
								return
							}
						}
						if list, err := snapDB.ListReportSummaries(ctx, Budget{}); err != nil {
							errCh <- err
							return
						} else {
							for _, item := range list {
								if err := checkConsistent("ListReportSummaries", item.RunCount, item.SummaryJSON, item.RunIDs); err != nil {
									errCh <- err
									return
								}
							}
						}
					}
				}
			}()

			for vIdx, cnt := range versions {
				v := vIdx + 1
				ids := make([]string, cnt)
				for j := 0; j < cnt; j++ {
					ids[j] = fmt.Sprintf("v%d-r%d", v, j)
				}
				if err := snapDB.UpsertReport(ctx, ReportRecord{
					ReportID: repID, ReportPath: repPath, ModifiedAt: fmt.Sprintf("2026-04-01T10:%02d:00Z", v),
					SummaryJSON: fmt.Sprintf(`{"v":%d}`, v),
					RunIDs:      ids,
				}); err != nil {
					close(stop)
					wg.Wait()
					rt.Fatalf("UpsertReport v=%d: %v", v, err)
				}
			}
			close(stop)
			wg.Wait()
			close(errCh)
			for err := range errCh {
				rt.Fatalf("snapshot read violation: %v", err)
			}
		})
	})
}

// TestPropSweepReadsObserveConsistentSnapshot covers INF-696-store-07.
func TestPropSweepReadsObserveConsistentSnapshot(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })

	const sweepID = "sw-snap-prop"
	if err := wdb.SaveSweep(ctx, SweepRow{
		SweepID: sweepID, SchemaVersion: 1, NodeID: "local", State: "running",
		CreatedAt: "2026-04-01T10:00:00Z", HeaderJSON: `{"version":0,"count":1}`,
	}, []SweepItemRow{
		{SweepID: sweepID, ItemIndex: 0, Status: "done", ItemJSON: `{"version":0}`},
	}); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		itemCounts := rapid.SliceOfN(rapid.IntRange(1, 8), 3, 6).Draw(rt, "version_item_counts")
		stop := make(chan struct{})
		errCh := make(chan error, 8)
		var wg sync.WaitGroup

		verifySnap := func(src string, hdr SweepRow, items []SweepItemRow) error {
			var h struct {
				Version int `json:"version"`
				Count   int `json:"count"`
			}
			if err := json.Unmarshal([]byte(hdr.HeaderJSON), &h); err != nil {
				return fmt.Errorf("%s bad header_json %q: %w", src, hdr.HeaderJSON, err)
			}
			if len(items) != h.Count {
				return fmt.Errorf("%s torn sweep snapshot: header version=%d expects %d items, got %d", src, h.Version, h.Count, len(items))
			}
			for _, it := range items {
				var itemDoc struct {
					Version int `json:"version"`
				}
				if err := json.Unmarshal([]byte(it.ItemJSON), &itemDoc); err != nil {
					return fmt.Errorf("%s bad item_json %q: %w", src, it.ItemJSON, err)
				}
				if itemDoc.Version != h.Version {
					return fmt.Errorf("%s mixed sweep versions: header v=%d item[%d] v=%d", src, h.Version, it.ItemIndex, itemDoc.Version)
				}
			}
			return nil
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if hdr, items, ok, err := wdb.GetSweep(ctx, sweepID); err != nil {
						errCh <- err
						return
					} else if ok {
						if err := verifySnap("GetSweep", hdr, items); err != nil {
							errCh <- err
							return
						}
					}
					if list, err := wdb.ListSweeps(ctx, Budget{}); err != nil {
						errCh <- err
						return
					} else {
						for _, sw := range list {
							if err := verifySnap("ListSweeps", sw.Header, sw.Items); err != nil {
								errCh <- err
								return
							}
						}
					}
				}
			}
		}()

		for idx, cnt := range itemCounts {
			v := idx + 1
			items := make([]SweepItemRow, cnt)
			for i := 0; i < cnt; i++ {
				items[i] = SweepItemRow{
					SweepID:   sweepID,
					ItemIndex: i,
					Round:     v,
					Status:    "done",
					ItemJSON:  fmt.Sprintf(`{"version":%d}`, v),
				}
			}
			if err := wdb.SaveSweep(ctx, SweepRow{
				SweepID:       sweepID,
				SchemaVersion: 1,
				NodeID:        "local",
				State:         "running",
				CreatedAt:     "2026-04-01T10:00:00Z",
				HeaderJSON:    fmt.Sprintf(`{"version":%d,"count":%d}`, v, cnt),
			}, items); err != nil {
				close(stop)
				wg.Wait()
				rt.Fatalf("SaveSweep v=%d: %v", v, err)
			}
		}
		close(stop)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			rt.Fatalf("sweep snapshot violation: %v", err)
		}
	})
}
