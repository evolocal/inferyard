package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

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
