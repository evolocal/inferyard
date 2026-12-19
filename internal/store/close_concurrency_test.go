package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCloseDoesNotStarveConcurrentWriterWhileReaderOpen(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()

	// Seed workspace.db and keep an active read snapshot open on readerDB,
	// modeling another goroutine/process running PRAGMA quick_check or a query.
	readerDB, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("open readerDB: %v", err)
	}
	if err := readerDB.SetMeta(ctx, "seed", "v1"); err != nil {
		_ = readerDB.Close()
		t.Fatalf("seed meta: %v", err)
	}
	readTx, err := readerDB.DB().Reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		_ = readerDB.Close()
		t.Fatalf("begin readTx: %v", err)
	}
	var seed string
	if err := readTx.QueryRowContext(ctx, `SELECT value FROM meta_kv WHERE key = 'seed';`).Scan(&seed); err != nil {
		_ = readTx.Rollback()
		_ = readerDB.Close()
		t.Fatalf("read seed: %v", err)
	}

	// Open a handle that will close while readTx is held, plus a concurrent writer
	// with a tight busy_timeout (300ms) that must NOT be starved by Close().
	closingDB, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, BusyTimeoutMS: 2000})
	if err != nil {
		_ = readTx.Rollback()
		_ = readerDB.Close()
		t.Fatalf("open closingDB: %v", err)
	}
	writerDB, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, BusyTimeoutMS: 300})
	if err != nil {
		_ = closingDB.Close()
		_ = readTx.Rollback()
		_ = readerDB.Close()
		t.Fatalf("open writerDB: %v", err)
	}

	// Write one frame so WAL is non-empty when closingDB.Close() runs.
	if err := closingDB.SetMeta(ctx, "k", "v"); err != nil {
		_ = writerDB.Close()
		_ = closingDB.Close()
		_ = readTx.Rollback()
		_ = readerDB.Close()
		t.Fatalf("closingDB SetMeta: %v", err)
	}

	closeStart := time.Now()
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- closingDB.Close()
	}()

	// Give closingDB.Close() a moment to enter its checkpoint, then perform a write.
	time.Sleep(40 * time.Millisecond)
	writeStart := time.Now()
	writeErr := writerDB.SetMeta(ctx, "concurrent", "ok")
	writeElapsed := time.Since(writeStart)

	closeErr := <-closeDone
	closeElapsed := time.Since(closeStart)

	_ = readTx.Rollback()
	_ = writerDB.Close()
	_ = readerDB.Close()

	if closeErr != nil {
		t.Fatalf("closingDB.Close failed: %v", closeErr)
	}
	if writeErr != nil {
		t.Fatalf("concurrent SetMeta starved during Close (writeElapsed=%v closeElapsed=%v): %v", writeElapsed, closeElapsed, writeErr)
	}
	if closeElapsed > 500*time.Millisecond {
		t.Fatalf("Close blocked for %v while another reader held snapshot", closeElapsed)
	}

	// Verify final handle close still truncates WAL cleanly when no other readers remain.
	walPath := filepath.Join(ws, WorkspaceDBFileName+"-wal")
	if info, statErr := os.Stat(walPath); statErr == nil && info.Size() != 0 {
		t.Fatalf("expected WAL truncated or removed after last handle closed, got size=%d", info.Size())
	}
}
