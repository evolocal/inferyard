package extensions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const propExtManifestHelperEnv = "INFERYARD_PROP_EXT_MANIFEST_HELPER"

func TestExtPropManifestHelper(_ *testing.T) {
	rawResp := os.Getenv(propExtManifestHelperEnv)
	if rawResp == "" {
		return
	}
	defer os.Exit(0)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		os.Exit(2)
	}
	var req struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(line, &req)
	out := strings.ReplaceAll(rawResp, "__REQ_ID__", strconv.FormatInt(req.ID, 10))
	_, _ = fmt.Fprintln(os.Stdout, out)
}

func propNewPipeRPCClient(t *testing.T, handler func(reqID int64) (string, bool)) (*RPCClient, func()) {
	t.Helper()
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		t.Fatalf("stdout pipe: %v", err)
	}
	waitDone := make(chan struct{})
	close(waitDone)
	doneSrv := make(chan struct{})
	go func() {
		defer close(doneSrv)
		defer func() {
			_ = stdinR.Close()
			_ = stdoutW.Close()
		}()
		br := bufio.NewReader(stdinR)
		for {
			line, rErr := br.ReadBytes('\n')
			if rErr != nil {
				return
			}
			var req struct {
				ID int64 `json:"id"`
			}
			if uErr := json.Unmarshal(line, &req); uErr != nil {
				return
			}
			respLine, sendNL := handler(req.ID)
			if sendNL {
				_, _ = io.WriteString(stdoutW, respLine+"\n")
			} else {
				_, _ = io.WriteString(stdoutW, respLine)
				return
			}
		}
	}()
	c := &RPCClient{
		spawnCtx:  context.Background(),
		stdin:     stdinW,
		stdout:    stdoutR,
		reader:    bufio.NewReaderSize(stdoutR, rpcReadBufSize),
		stderr:    &rpcStderrBuffer{max: rpcMaxStderrBytes},
		waitDone:  waitDone,
		closed:    make(chan struct{}),
		stopWatch: func() bool { return true },
	}
	cleanup := func() {
		_ = c.Close()
		<-doneSrv
	}
	return c, cleanup
}

func TestPropRPCClientJSONRPC2ResponseContract(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ws := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(rt, "ws"))
		kind := rapid.SampledFrom([]string{
			"valid_obj",
			"valid_null_result",
			"valid_scalar",
			"valid_error",
			"neither",
			"both_obj_and_err",
			"both_null_result_and_err",
			"result_and_null_err",
			"both_null",
			"only_null_err",
			"non_object_err",
			"bad_version",
			"bad_id",
			"truncated_eof",
		}).Draw(rt, "kind")

		code := rapid.IntRange(-32700, -32000).Draw(rt, "errCode")
		msg := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,24}`).Draw(rt, "errMsg")
		valStr := rapid.StringMatching(`[a-zA-Z0-9_-]{1,20}`).Draw(rt, "valStr")
		msgJSON, _ := json.Marshal(msg)
		valJSON, _ := json.Marshal(valStr)

		client, cleanup := propNewPipeRPCClient(t, func(reqID int64) (string, bool) {
			switch kind {
			case "valid_obj":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"v":%s}}`, reqID, valJSON), true
			case "valid_null_result":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%snull%s}`, reqID, ws, ws), true
			case "valid_scalar":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, reqID, valJSON), true
			case "valid_error":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":%d,"message":%s}}`, reqID, code, msgJSON), true
			case "neither":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d}`, reqID), true
			case "both_obj_and_err":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"v":%s},"error":{"code":%d,"message":%s}}`, reqID, valJSON, code, msgJSON), true
			case "both_null_result_and_err":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":null,"error":{"code":%d,"message":%s}}`, reqID, code, msgJSON), true
			case "result_and_null_err":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"v":%s},"error":%snull%s}`, reqID, valJSON, ws, ws), true
			case "both_null":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":null,"error":%snull%s}`, reqID, ws, ws), true
			case "only_null_err":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":%snull%s}`, reqID, ws, ws), true
			case "non_object_err":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":"boom"}`, reqID), true
			case "bad_version":
				return fmt.Sprintf(`{"jsonrpc":"1.0","id":%d,"result":{"v":%s}}`, reqID, valJSON), true
			case "bad_id":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"v":%s}}`, reqID+1, valJSON), true
			default:
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"v":%s}}`, reqID, valJSON), false
			}
		})
		defer cleanup()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		switch kind {
		case "valid_obj":
			var out struct {
				V string `json:"v"`
			}
			if err := client.Call(ctx, "ping", nil, &out); err != nil {
				rt.Fatalf("valid_obj failed: %v", err)
			}
			if out.V != valStr {
				rt.Fatalf("valid_obj got %q, want %q", out.V, valStr)
			}
		case "valid_null_result":
			var out map[string]any
			if err := client.Call(ctx, "ping", nil, &out); err != nil {
				rt.Fatalf("valid_null_result failed: %v", err)
			}
			if out != nil {
				rt.Fatalf("valid_null_result expected nil map, got %v", out)
			}
		case "valid_scalar":
			var out string
			if err := client.Call(ctx, "ping", nil, &out); err != nil {
				rt.Fatalf("valid_scalar failed: %v", err)
			}
			if out != valStr {
				rt.Fatalf("valid_scalar got %q, want %q", out, valStr)
			}
		case "valid_error":
			err := client.Call(ctx, "ping", nil, nil)
			var rpcErr *RPCError
			if !errors.As(err, &rpcErr) {
				rt.Fatalf("valid_error expected *RPCError, got %T: %v", err, err)
			}
			if rpcErr.Code != code || rpcErr.Message != msg {
				rt.Fatalf("valid_error got (%d,%q), want (%d,%q)", rpcErr.Code, rpcErr.Message, code, msg)
			}
			if err2 := client.Call(ctx, "ping", nil, nil); !errors.As(err2, &rpcErr) {
				rt.Fatalf("client must stay usable after valid RPCError, got %v", err2)
			}
		default:
			var out any
			if err := client.Call(ctx, "ping", nil, &out); err == nil {
				rt.Fatalf("%s must fail JSON-RPC 2.0 validation, got nil (out=%v)", kind, out)
			}
			if err2 := client.Call(ctx, "ping", nil, nil); err2 == nil {
				rt.Fatalf("%s protocol error must close client, but second call succeeded", kind)
			}
		}
	})
}

func TestPropManifestHandshakeRequiresMatchingNonEmptyID(t *testing.T) {
	baseTmp := t.TempDir()

	rapid.Check(t, func(rt *rapid.T) {
		slug := rapid.StringMatching(`[a-z][a-z0-9_-]{1,10}`).Draw(rt, "slug")
		evalID := "ext:" + slug
		tunerID := "tuner-" + slug
		targetKind := rapid.SampledFrom([]string{"eval", "tuner"}).Draw(rt, "targetKind")
		expectedID := evalID
		if targetKind == "tuner" {
			expectedID = tunerID
		}

		outcome := rapid.SampledFrom([]string{
			"match_exact", "match_padded", "empty_id", "blank_id", "missing_id",
			"non_string_id", "wrong_id", "null_result", "error_null_alongside_result",
		}).Draw(rt, "outcome")

		var respPayload string
		wantOK := false
		switch outcome {
		case "match_exact":
			idJSON, _ := json.Marshal(expectedID)
			respPayload = fmt.Sprintf(`{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"id":%s}}`, idJSON)
			wantOK = true
		case "match_padded":
			idJSON, _ := json.Marshal("  " + expectedID + "  ")
			respPayload = fmt.Sprintf(`{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"id":%s}}`, idJSON)
			wantOK = true
		case "empty_id":
			respPayload = `{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"id":""}}`
		case "blank_id":
			respPayload = `{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"id":"   "}}`
		case "missing_id":
			respPayload = `{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"name":"demo"}}`
		case "non_string_id":
			respPayload = `{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"id":123}}`
		case "wrong_id":
			wrongJSON, _ := json.Marshal(expectedID + "-other")
			respPayload = fmt.Sprintf(`{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"id":%s}}`, wrongJSON)
		case "null_result":
			respPayload = `{"jsonrpc":"2.0","id":__REQ_ID__,"result":null}`
		case "error_null_alongside_result":
			idJSON, _ := json.Marshal(expectedID)
			respPayload = fmt.Sprintf(`{"jsonrpc":"2.0","id":__REQ_ID__,"result":{"id":%s},"error":null}`, idJSON)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		helperCmd := os.Args[0]
		helperArgs := []string{"-test.run=^TestExtPropManifestHelper$"}
		helperPayload := respPayload
		if runtime.GOOS != "windows" {
			helperCmd = "/bin/sh"
			helperArgs = []string{"-c", `IFS= read -r _ && printf '%s\n' "$INFERYARD_PROP_EXT_MANIFEST_HELPER"`}
			helperPayload = strings.ReplaceAll(respPayload, "__REQ_ID__", "1")
		}

		var err error
		if targetKind == "eval" {
			ext, newErr := NewEvalExtension(baseTmp, &EvalManifest{
				SchemaVersion:    EvalManifestSchemaVersion,
				ID:               evalID,
				Version:          "1.0.0",
				DisplayName:      "Prop Eval",
				PredictsWorkload: "Property test eval handshake workload",
				Command:          helperCmd,
				Args:             helperArgs,
				Env:              map[string]string{propExtManifestHelperEnv: helperPayload},
			})
			if newErr != nil {
				rt.Fatalf("NewEvalExtension: %v", newErr)
			}
			err = checkEvalHandshake(ctx, ext)
		} else {
			ext, newErr := NewTunerExtension(baseTmp, &TunerManifest{
				SchemaVersion: TunerManifestSchemaVersion,
				ID:            tunerID,
				SourceID:      "ext_" + strings.ReplaceAll(slug, "-", "_"),
				Version:       "1.0.0",
				DisplayName:   "Prop Tuner",
				Engines:       []string{"llama-cpp"},
				Command:       helperCmd,
				Args:          helperArgs,
				Env:           map[string]string{propExtManifestHelperEnv: helperPayload},
			})
			if newErr != nil {
				rt.Fatalf("NewTunerExtension: %v", newErr)
			}
			err = ext.Check(ctx)
		}

		if wantOK && err != nil {
			rt.Fatalf("%s handshake(%s) unexpected error: %v", targetKind, outcome, err)
		}
		if !wantOK && err == nil {
			rt.Fatalf("%s handshake(%s) expected error, got nil", targetKind, outcome)
		}
	})
}
