package localnode

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/logging"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServeConnLogsMalformedIPCJSON(t *testing.T) {
	var logs lockedBuffer
	logger, closer, err := logging.New(logging.Config{
		Component: "localnode",
		Level:     slog.LevelDebug,
		Format:    logging.FormatJSON,
		Writer:    &logs,
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	defer closer.Close()

	stateDir := testStateDir(t)
	daemon, err := Start(Config{StateDir: stateDir, Logger: logger})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = daemon.Close() }()

	// Connect raw socket and send malformed JSON.
	conn, err := dialRawSocket(daemon.SocketPath())
	if err != nil {
		t.Fatalf("dial raw socket: %v", err)
	}
	if _, err := conn.Write([]byte("{not valid json\n")); err != nil {
		_ = conn.Close()
		t.Fatalf("write malformed json: %v", err)
	}
	_ = conn.Close()

	// Wait briefly for serveConn to process and log decode failure.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), `"msg":"localnode_ipc_decode_failed"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	out := logs.String()
	if !strings.Contains(out, `"msg":"localnode_ipc_decode_failed"`) || !strings.Contains(out, `"conn_id":`) {
		t.Fatalf("expected localnode_ipc_decode_failed log with conn_id, got:\n%s", out)
	}

	// Daemon must remain healthy for subsequent valid RPC calls.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err := Dial(ctx, daemon.SocketPath())
	if err != nil {
		t.Fatalf("Dial after malformed request: %v", err)
	}
	defer func() { _ = client.Close() }()
	if _, err := client.Ping(ctx); err != nil {
		t.Fatalf("Ping after malformed request: %v", err)
	}
}

func dialRawSocket(sockPath string) (net.Conn, error) {
	if strings.HasPrefix(sockPath, "tcp://") {
		return net.DialTimeout("tcp", strings.TrimPrefix(sockPath, "tcp://"), time.Second)
	}
	return net.DialTimeout("unix", sockPath, time.Second)
}
