package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
}

func (w blockingWriter) Write(p []byte) (int, error) {
	close(w.started)
	<-w.release
	return len(p), nil
}

func TestStdioBridgeEOFCancelsBlockedInFlightRequest(t *testing.T) {
	svc := newTestCoreService(t)
	endpointPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	srv, err := StartLocalServer(svc, ServerOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("StartLocalServer: %v", err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	started := make(chan struct{})
	cancelled := make(chan struct{})
	srv.handler.index["test_block_until_cancel"] = Tool{
		Meta: ToolMeta{Name: "test_block_until_cancel", Description: "blocks until ctx cancelled", InputSchema: objSchema(nil)},
		Handler: func(ctx context.Context, _ *core.Service, _ json.RawMessage) (any, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	}

	bridge, err := NewStdioBridge(BridgeOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("NewStdioBridge: %v", err)
	}
	bridge.eofDrainTimeout = 80 * time.Millisecond

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- bridge.Serve(context.Background(), pr, &stdout, &stderr)
	}()

	_, _ = pw.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"test_block_until_cancel\"}}\n")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked tool never started")
	}
	_ = pw.Close()

	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight HTTP request was not cancelled after stdin EOF")
	}
	select {
	case serveErr := <-done:
		if serveErr != nil {
			t.Fatalf("Serve returned error: %v", serveErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve hung after stdin EOF")
	}
}

func TestStdioBridgeContextCancelExitsWithOpenStdin(t *testing.T) {
	svc := newTestCoreService(t)
	endpointPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	srv, err := StartLocalServer(svc, ServerOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("StartLocalServer: %v", err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	started := make(chan struct{})
	cancelled := make(chan struct{})
	srv.handler.index["test_block_for_sigterm"] = Tool{
		Meta: ToolMeta{Name: "test_block_for_sigterm", Description: "blocks until ctx cancelled", InputSchema: objSchema(nil)},
		Handler: func(ctx context.Context, _ *core.Service, _ json.RawMessage) (any, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	}

	bridge, err := NewStdioBridge(BridgeOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("NewStdioBridge: %v", err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	defer pw.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- bridge.Serve(ctx, pr, &stdout, &stderr)
	}()

	_, _ = pw.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"test_block_for_sigterm\"}}\n")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked tool never started")
	}
	cancel()

	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight HTTP request was not cancelled on ctx cancel")
	}
	select {
	case serveErr := <-done:
		if serveErr != nil {
			t.Fatalf("Serve returned error: %v", serveErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve hung on open stdin after ctx cancel")
	}
}

func TestStdioBridgeStdoutWriteErrorExitsWithOpenStdin(t *testing.T) {
	svc := newTestCoreService(t)
	endpointPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	srv, err := StartLocalServer(svc, ServerOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("StartLocalServer: %v", err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	bridge, err := NewStdioBridge(BridgeOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("NewStdioBridge: %v", err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	defer pw.Close()

	wantErr := errors.New("broken pipe")
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- bridge.Serve(context.Background(), pr, failingWriter{err: wantErr}, &stderr)
	}()

	// Keep pw open; stdout failure must still terminate Serve and return wantErr.
	_, _ = pw.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n")
	select {
	case gotErr := <-done:
		if !errors.Is(gotErr, wantErr) {
			t.Fatalf("expected %v, got %v", wantErr, gotErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve hung after stdout write error with open stdin")
	}
}

func TestStdioBridgeEOFDoesNotDeadlockOnBlockedStdout(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	svc := newTestCoreService(t)
	endpointPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	srv, err := StartLocalServer(svc, ServerOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("StartLocalServer: %v", err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	bridge, err := NewStdioBridge(BridgeOptions{EndpointPath: endpointPath})
	if err != nil {
		t.Fatalf("NewStdioBridge: %v", err)
	}
	bridge.eofDrainTimeout = 50 * time.Millisecond

	bw := blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	defer close(bw.release)

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()

	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- bridge.Serve(context.Background(), pr, bw, &stderr)
	}()

	_, _ = pw.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n")
	select {
	case <-bw.started:
	case <-time.After(3 * time.Second):
		t.Fatal("stdout.Write never started")
	}
	// Close stdin while stdout.Write is blocked holding writeMu; Serve must return after timeouts.
	_ = pw.Close()

	select {
	case serveErr := <-done:
		if serveErr != nil {
			t.Fatalf("unexpected error: %v", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve deadlocked waiting on writeMu during EOF shutdown")
	}
}
