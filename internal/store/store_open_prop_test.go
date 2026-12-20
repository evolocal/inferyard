package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestPropQueryJournalModeRestoresBusyTimeout covers INF-696-store-01.
func TestPropQueryJournalModeRestoresBusyTimeout(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, "busy-restore.db")
	db, err := Open(dbPath, OpenOptions{RootDir: ws, BusyTimeoutMS: 2000})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	rapid.Check(t, func(rt *rapid.T) {
		busyMS := rapid.IntRange(500, 10000).Draw(rt, "busy_ms")
		ctxTimeoutMS := rapid.IntRange(50, 400).Draw(rt, "ctx_timeout_ms")

		if _, err := db.Writer.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout = %d;", busyMS)); err != nil {
			rt.Fatalf("seed busy_timeout=%d: %v", busyMS, err)
		}

		// Shorter context deadline forces adjustedTimeout=true inside queryJournalMode.
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ctxTimeoutMS)*time.Millisecond)
		defer cancel()
		mode, err := queryJournalMode(ctx, db.Writer, "PRAGMA journal_mode = WAL;", busyMS)
		if err != nil || !strings.EqualFold(mode, "wal") {
			rt.Fatalf("queryJournalMode(busyMS=%d, ctx=%dms) = (%q, %v), want (wal, nil)", busyMS, ctxTimeoutMS, mode, err)
		}

		var gotTimeout int
		if err := db.Writer.QueryRowContext(context.Background(), "PRAGMA busy_timeout;").Scan(&gotTimeout); err != nil {
			rt.Fatalf("read PRAGMA busy_timeout: %v", err)
		}
		if gotTimeout != busyMS {
			rt.Fatalf("PRAGMA busy_timeout leaked after queryJournalMode: got %d, want %d (ctxTimeoutMS=%d)", gotTimeout, busyMS, ctxTimeoutMS)
		}
	})
}

// TestPropSQLiteWALOpenBusyRetryAndDeadlineBound covers INF-CORE-ee762df8-01.
func TestPropSQLiteWALOpenBusyRetryAndDeadlineBound(t *testing.T) {
	t.Parallel()
	base := t.TempDir()

	t.Run("concurrent_fresh_opens_succeed_in_wal", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir, err := os.MkdirTemp(base, "wal-conc-*")
			if err != nil {
				rt.Fatal(err)
			}
			rt.Cleanup(func() { _ = os.RemoveAll(dir) })

			dbPath := filepath.Join(dir, "fresh.db")
			nOpeners := rapid.IntRange(2, 6).Draw(rt, "n_openers")
			effectiveBusy := rapid.IntRange(1500, 3000).Draw(rt, "busy_ms")
			allowFallback := rapid.Bool().Draw(rt, "allow_delete_fallback")
			start := make(chan struct{})
			dbs := make([]*DB, nOpeners)
			errs := make([]error, nOpeners)
			var wg sync.WaitGroup
			for i := 0; i < nOpeners; i++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start
					dbs[idx], errs[idx] = Open(dbPath, OpenOptions{
						RootDir:             dir,
						BusyTimeoutMS:       effectiveBusy,
						AllowDeleteFallback: allowFallback,
					})
				}(i)
			}
			close(start)
			wg.Wait()

			rt.Cleanup(func() {
				for _, d := range dbs {
					if d != nil {
						_ = d.Close()
					}
				}
			})

			for i := 0; i < nOpeners; i++ {
				if errs[i] != nil {
					if errors.Is(errs[i], ErrWALUnsupported) {
						rt.Fatalf("opener %d spuriously returned ErrWALUnsupported: %v", i, errs[i])
					}
					rt.Fatalf("opener %d/%d failed: %v", i, nOpeners, errs[i])
				}
				if dbs[i].JournalMode() != "wal" {
					rt.Fatalf("opener %d JournalMode() = %q, want wal", i, dbs[i].JournalMode())
				}
				var gotBusy int
				if err := dbs[i].Writer.QueryRowContext(context.Background(), "PRAGMA busy_timeout;").Scan(&gotBusy); err != nil || gotBusy != effectiveBusy {
					rt.Fatalf("opener %d busy_timeout = %d (err=%v), want %d", i, gotBusy, err, effectiveBusy)
				}
			}
		})
	})

	t.Run("transient_vs_exhausted_busy_lock_and_cancelled_ctx", func(t *testing.T) {
		ctx := context.Background()
		rapid.Check(t, func(rt *rapid.T) {
			dir, err := os.MkdirTemp(base, "wal-busy-*")
			if err != nil {
				rt.Fatal(err)
			}
			rt.Cleanup(func() { _ = os.RemoveAll(dir) })

			dbPath := filepath.Join(dir, "locked.db")
			raw, err := sql.Open("sqlite", buildSQLiteURI(dbPath, []string{"mode=rwc"}))
			if err != nil {
				rt.Fatalf("sql.Open seed: %v", err)
			}
			raw.SetMaxOpenConns(1)
			rt.Cleanup(func() { _ = raw.Close() })
			if _, err := raw.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY);`); err != nil {
				rt.Fatalf("seed table: %v", err)
			}

			allowFallback := rapid.Bool().Draw(rt, "allow_delete_fallback")
			roll := rapid.IntRange(0, 9).Draw(rt, "scenario_roll")
			switch {
			case roll < 7:
				w, err := sql.Open("sqlite", buildSQLiteURI(dbPath, []string{"mode=rwc", "_busy_timeout=200"}))
				if err != nil {
					rt.Fatal(err)
				}
				w.SetMaxOpenConns(1)
				defer func() { _ = w.Close() }()
				cCtx, cancel := context.WithCancel(ctx)
				cancel()
				_, cfgErr := configureJournalMode(cCtx, w, dbPath, OpenOptions{AllowDeleteFallback: allowFallback}, 200)
				if cfgErr == nil || errors.Is(cfgErr, ErrWALUnsupported) || !errors.Is(cfgErr, context.Canceled) {
					rt.Fatalf("cancelled configureJournalMode got %v, want context.Canceled (never ErrWALUnsupported)", cfgErr)
				}

			case roll < 9:
				busyMS := rapid.IntRange(800, 1500).Draw(rt, "busy_ms_trans")
				holdMS := rapid.IntRange(5, 25).Draw(rt, "hold_ms")
				conn, err := raw.Conn(ctx)
				if err != nil {
					rt.Fatal(err)
				}
				if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE;`); err != nil {
					_ = conn.Close()
					rt.Fatal(err)
				}
				doneRel := make(chan struct{})
				go func() {
					defer close(doneRel)
					time.Sleep(time.Duration(holdMS) * time.Millisecond)
					_, _ = conn.ExecContext(context.Background(), `ROLLBACK;`)
					_ = conn.Close()
				}()

				db, openErr := Open(dbPath, OpenOptions{
					RootDir:             dir,
					BusyTimeoutMS:       busyMS,
					AllowDeleteFallback: allowFallback,
				})
				<-doneRel
				if openErr != nil {
					rt.Fatalf("transient hold=%dms busyMS=%d Open failed: %v", holdMS, busyMS, openErr)
				}
				defer func() { _ = db.Close() }()
				if db.JournalMode() != "wal" {
					rt.Fatalf("transient hold JournalMode = %q, want wal", db.JournalMode())
				}
				var gotBusy int
				if err := db.Writer.QueryRowContext(ctx, "PRAGMA busy_timeout;").Scan(&gotBusy); err != nil || gotBusy != busyMS {
					rt.Fatalf("restored busy_timeout = %d (err=%v), want %d", gotBusy, err, busyMS)
				}

			default:
				busyMS := rapid.IntRange(40, 80).Draw(rt, "busy_ms_exhaust")
				conn, err := raw.Conn(ctx)
				if err != nil {
					rt.Fatal(err)
				}
				if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE;`); err != nil {
					_ = conn.Close()
					rt.Fatal(err)
				}
				start := time.Now()
				db, openErr := Open(dbPath, OpenOptions{
					RootDir:             dir,
					BusyTimeoutMS:       busyMS,
					AllowDeleteFallback: allowFallback,
				})
				elapsed := time.Since(start)
				_, _ = conn.ExecContext(context.Background(), `ROLLBACK;`)
				_ = conn.Close()
				if db != nil {
					_ = db.Close()
				}
				if openErr == nil {
					rt.Fatalf("expected busy error while RESERVED lock held, got nil")
				}
				if errors.Is(openErr, ErrWALUnsupported) {
					rt.Fatalf("busy lock spuriously reported ErrWALUnsupported: %v", openErr)
				}
				if !isSQLiteBusyError(openErr) && !errors.Is(openErr, context.DeadlineExceeded) {
					rt.Fatalf("expected SQLITE_BUSY or DeadlineExceeded, got %v", openErr)
				}
				if elapsed > time.Duration(busyMS+1000)*time.Millisecond {
					rt.Fatalf("Open exceeded bounded deadline: elapsed=%v busyMS=%d", elapsed, busyMS)
				}
			}
		})
	})
}
