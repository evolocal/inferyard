package extensions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

const (
	// MaxRPCFrameBytes is the hard per-line response size limit (4 MiB) to prevent OOM.
	MaxRPCFrameBytes  = 4 << 20
	rpcReadBufSize    = 64 << 10
	rpcMaxStderrBytes = 64 << 10
)

var rpcErrFrameTooLarge = errors.New("rpc response frame exceeds 4 MiB limit")

// RPCError represents a JSON-RPC 2.0 error object returned by an extension subprocess.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

// RPCSpawnOptions configures launching a JSON-RPC 2.0 NDJSON extension subprocess.
type RPCSpawnOptions struct {
	Command string
	Args    []string
	Dir     string
	Env     map[string]string
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// RPCClient communicates with an isolated child process using NDJSON JSON-RPC 2.0 over stdio.
type RPCClient struct {
	spawnCtx         context.Context
	cmd              *exec.Cmd
	pgid             int
	stdin, stdout    *os.File
	reader           *bufio.Reader
	stderr           *rpcStderrBuffer
	waitDone, closed chan struct{}
	stopWatch        func() bool
	callMu           sync.Mutex
	nextID           int64
	closeOnce        sync.Once
}

// SpawnRPCClient validates credentials, sanitizes env, isolates the process group, and starts the child.
func SpawnRPCClient(ctx context.Context, opts RPCSpawnOptions) (*RPCClient, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Command) == "" {
		return nil, errors.New("rpc command is required")
	}
	if err := supervisor.ValidateCommandCredentials(opts.Command, opts.Args); err != nil {
		return nil, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("rpc create stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, fmt.Errorf("rpc create stdout pipe: %w", err)
	}
	stderrBuf := &rpcStderrBuffer{max: rpcMaxStderrBytes}
	cmd := exec.Command(opts.Command, opts.Args...)
	cmd.Dir, cmd.WaitDelay = opts.Dir, 3*time.Second
	cmd.Env = supervisor.SanitizeProcessEnv(supervisor.EnvOptions{Overrides: opts.Env})
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinR, stdoutW, stderrBuf
	proctree.ConfigureGroup(cmd)
	proctree.ApplyNoWindow(cmd)
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{stdinR, stdinW, stdoutR, stdoutW} {
			_ = f.Close()
		}
		return nil, fmt.Errorf("rpc start %q: %w", opts.Command, err)
	}
	_ = stdinR.Close()
	_ = stdoutW.Close()

	c := &RPCClient{
		spawnCtx: ctx, cmd: cmd, pgid: cmd.Process.Pid, stdin: stdinW, stdout: stdoutR,
		reader: bufio.NewReaderSize(stdoutR, rpcReadBufSize), stderr: stderrBuf,
		waitDone: make(chan struct{}), closed: make(chan struct{}),
	}
	go func() { _ = cmd.Wait(); close(c.waitDone) }()
	watchReady := make(chan struct{})
	c.stopWatch = context.AfterFunc(ctx, func() { <-watchReady; _ = c.Close() })
	close(watchReady)
	if err := ctx.Err(); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// Call executes a serialized JSON-RPC 2.0 round-trip; timeouts and protocol/frame errors close the client.
func (c *RPCClient) Call(ctx context.Context, method string, params any, result any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(method) == "" {
		return errors.New("rpc method is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.callMu.Lock()
	defer c.callMu.Unlock()
	select {
	case <-c.closed:
		return errors.New("rpc client closed")
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	c.nextID++
	reqID := c.nextID
	payload, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: reqID, Method: method, Params: params})
	if err != nil {
		return fmt.Errorf("rpc marshal request %q: %w", method, err)
	}
	payload = append(payload, '\n')

	stopCancel := context.AfterFunc(ctx, func() { _ = c.Close() })
	if _, err := c.stdin.Write(payload); err != nil {
		_ = stopCancel()
		return c.rpcAbortErr(ctx, "write", method, err)
	}
	line, err := rpcReadLineBounded(c.reader, MaxRPCFrameBytes)
	stopped := stopCancel()
	if err != nil {
		return c.rpcAbortErr(ctx, "read", method, err)
	}
	if !stopped {
		_ = c.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}

	var resp rpcResponse
	if err := json.Unmarshal(bytes.TrimRight(line, "\r\n"), &resp); err != nil {
		_ = c.Close()
		return fmt.Errorf("rpc decode response %q: %w", method, err)
	}
	if resp.JSONRPC != "2.0" || resp.ID == nil || *resp.ID != reqID {
		_ = c.Close()
		return fmt.Errorf("rpc response id mismatch for %q: version=%q want=%d", method, resp.JSONRPC, reqID)
	}
	hasResult := len(bytes.TrimSpace(resp.Result)) > 0
	trimmedErr := bytes.TrimSpace(resp.Error)
	hasError := len(trimmedErr) > 0
	if hasResult == hasError {
		_ = c.Close()
		return fmt.Errorf("rpc invalid response for %q: must contain exactly one of result or error", method)
	}
	if hasError {
		if bytes.Equal(trimmedErr, []byte("null")) {
			_ = c.Close()
			return fmt.Errorf("rpc invalid error object for %q: null error", method)
		}
		var rpcErr RPCError
		if err := json.Unmarshal(trimmedErr, &rpcErr); err != nil {
			_ = c.Close()
			return fmt.Errorf("rpc decode error %q: %w", method, err)
		}
		return &rpcErr
	}
	if result != nil {
		if err := json.Unmarshal(resp.Result, result); err != nil {
			return fmt.Errorf("rpc decode result %q: %w", method, err)
		}
	}
	return nil
}

func (c *RPCClient) rpcAbortErr(ctx context.Context, op, method string, err error) error {
	_ = c.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if c.spawnCtx.Err() != nil {
		return c.spawnCtx.Err()
	}
	return fmt.Errorf("rpc %s %q: %w", op, method, err)
}

// Stderr returns the bounded diagnostic stderr captured from the subprocess.
func (c *RPCClient) Stderr() string {
	if c == nil || c.stderr == nil {
		return ""
	}
	return c.stderr.String()
}

// Close terminates the subprocess tree, closes pipes, and waits for process exit.
func (c *RPCClient) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		close(c.closed)
		c.stopWatch()
		_ = c.stdin.Close()
		_ = c.stdout.Close()
		select {
		case <-c.waitDone:
			if runtime.GOOS != "windows" {
				proctree.TerminateGroup(c.cmd, c.pgid)
			}
		default:
			proctree.TerminateGroup(c.cmd, c.pgid)
			<-c.waitDone
		}
	})
	return nil
}

func rpcReadLineBounded(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(line)+len(frag) > maxBytes {
			return nil, rpcErrFrameTooLarge
		}
		line = append(line, frag...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if errors.Is(err, io.EOF) && len(line) > 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
}

type rpcStderrBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *rpcStderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max <= 0 || len(p) == 0 {
		return len(p), nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return len(p), nil
	}
	if over := len(b.buf) + len(p) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *rpcStderrBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
