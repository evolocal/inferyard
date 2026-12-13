package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func TestRunStdioDirectEOFCancelContextCancelAndErrors(t *testing.T) {
	if err := RunStdioDirect(context.Background(), nil, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error when handler is nil")
	}
	svc := newTestCoreService(t)
	h := NewHandler(svc)
	if err := RunStdioDirect(context.Background(), h, nil, &bytes.Buffer{}); err == nil {
		t.Fatal("expected error when stdin is nil")
	}

	// 1. Stdin EOF cancels still-blocked in-flight tool after drain timeout.
	startedEOF := make(chan struct{})
	cancelledEOF := make(chan struct{})
	h.index["test_direct_block_eof"] = Tool{
		Meta: ToolMeta{Name: "test_direct_block_eof", Description: "blocks", InputSchema: objSchema(nil)},
		Handler: func(ctx context.Context, _ *core.Service, _ json.RawMessage) (any, error) {
			close(startedEOF)
			<-ctx.Done()
			close(cancelledEOF)
			return nil, ctx.Err()
		},
	}

	pr1, pw1, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr1.Close()

	doneEOF := make(chan error, 1)
	go func() {
		doneEOF <- runStdioDirectWithTimeout(context.Background(), h, pr1, &bytes.Buffer{}, 50*time.Millisecond)
	}()
	_, _ = pw1.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"test_direct_block_eof\"}}\n")
	<-startedEOF
	_ = pw1.Close()

	select {
	case <-cancelledEOF:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked request not cancelled after EOF drain")
	}
	if runErr := <-doneEOF; runErr != nil {
		t.Fatalf("EOF drain returned error: %v", runErr)
	}

	// 2. Context cancellation exits cleanly even when stdin remains open.
	pr2, pw2, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr2.Close()
	defer pw2.Close()

	ctx, cancel := context.WithCancel(context.Background())
	doneCancel := make(chan error, 1)
	go func() {
		doneCancel <- RunStdioDirect(ctx, h, pr2, &bytes.Buffer{})
	}()
	cancel()
	select {
	case runErr := <-doneCancel:
		if runErr != nil {
			t.Fatalf("context cancel returned error: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunStdioDirect hung after ctx cancel with open stdin")
	}

	// 3. Oversized stdin line returns -32600 error JSON and errStdinLineTooLarge.
	var bigOut bytes.Buffer
	oversized := strings.Repeat("x", maxRPCBodyBytes+32) + "\n"
	if err := RunStdioDirect(context.Background(), h, strings.NewReader(oversized), &bigOut); !errors.Is(err, errStdinLineTooLarge) {
		t.Fatalf("expected errStdinLineTooLarge, got %v", err)
	}
	if !strings.Contains(bigOut.String(), "-32600") {
		t.Fatalf("expected JSON-RPC -32600 error on oversized line, got %q", bigOut.String())
	}

	// 4. Stdout write error propagates immediately.
	wantErr := errors.New("broken stdout")
	if err := RunStdioDirect(context.Background(), h, strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":9,\"method\":\"ping\"}\n"), failingWriter{err: wantErr}); !errors.Is(err, wantErr) {
		t.Fatalf("expected %v, got %v", wantErr, err)
	}
}
