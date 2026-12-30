package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

type propProtoRT func(*http.Request) (*http.Response, error)

func (f propProtoRT) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func propProtoResp(status int, ct string, body io.ReadCloser) *http.Response {
	h := make(http.Header)
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: h, Body: body}
}

func propEscapePromLabel(v string) string {
	var b strings.Builder
	b.Grow(len(v))
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteByte(v[i])
		}
	}
	return b.String()
}

func TestPropB84505PromLoadedGaugeQuoteAwareParsing(t *testing.T) {
	metricGen := rapid.StringMatching(`[a-zA-Z_:][a-zA-Z0-9_:]{2,18}`)
	labelKeyGen := rapid.StringMatching(`[a-zA-Z_][a-zA-Z0-9_]{0,10}`)
	trickyValGen := rapid.StringMatching(`[a-zA-Z0-9 }{,="_\\:-]{0,20}`)

	rapid.Check(t, func(t *rapid.T) {
		gauge := metricGen.Draw(t, "gauge")
		labelCount := rapid.IntRange(0, 3).Draw(t, "labelCount")
		var labelParts []string
		for i := range labelCount {
			k := labelKeyGen.Draw(t, fmt.Sprintf("lk_%d", i))
			v := trickyValGen.Draw(t, fmt.Sprintf("lv_%d", i))
			if i == 0 && rapid.Bool().Draw(t, "forceBrace") {
				v += "}after"
			}
			ws := rapid.SampledFrom([]string{"", " "}).Draw(t, fmt.Sprintf("ws_%d", i))
			labelParts = append(labelParts, fmt.Sprintf(`%s%s=%s"%s"`, k, ws, ws, propEscapePromLabel(v)))
		}
		labelBlock := ""
		if labelCount > 0 || rapid.Bool().Draw(t, "emptyBraces") {
			trailing := ""
			if labelCount > 0 && rapid.Bool().Draw(t, "trailingComma") {
				trailing = ","
			}
			labelBlock = "{" + strings.Join(labelParts, ", ") + trailing + "}"
		}

		valChoice := rapid.SampledFrom([]float64{0, 1, 0.5, 2}).Draw(t, "val")
		valStr := strconv.FormatFloat(valChoice, 'g', -1, 64)
		tsPart := ""
		if rapid.Bool().Draw(t, "withTS") {
			tsPart = " " + strconv.FormatInt(rapid.Int64Range(1000000, 1900000000000).Draw(t, "ts"), 10)
		}
		sep := rapid.SampledFrom([]string{" ", "\t", "  "}).Draw(t, "sep")
		sampleLine := gauge + labelBlock + sep + valStr + tsPart
		prefixOther := gauge + `_extra{model="a}b"} 0`
		doc := strings.Join([]string{"# HELP " + gauge + " loaded", "unrelated_other{broken 0", prefixOther, sampleLine}, "\n") + "\n"

		present, loaded, valid := checkLoadedGaugeMetric(doc, gauge)
		wantLoaded := valChoice == 1.0
		if !present || !valid || loaded != wantLoaded {
			t.Fatalf("checkLoadedGaugeMetric(%q, %q) = (%v,%v,%v), want (true,%v,true)", sampleLine, gauge, present, loaded, valid, wantLoaded)
		}

		if p2, l2, v2 := checkLoadedGaugeMetric("# comment\n"+prefixOther+"\n", gauge); p2 || !l2 || !v2 {
			t.Fatalf("prefix-only doc = (%v,%v,%v), want (false,true,true)", p2, l2, v2)
		}

		var badLine string
		switch rapid.IntRange(0, 4).Draw(t, "badKind") {
		case 0:
			badLine = gauge + labelBlock + " " + rapid.SampledFrom([]string{"NaN", "+Inf", "-Inf", "Inf", "nan"}).Draw(t, "nonFinite")
		case 1:
			badLine = gauge + `{model="unterminated} 0`
		case 2:
			badLine = gauge + labelBlock + " 1 1700000000 extra"
		case 3:
			badLine = gauge + labelBlock + " 1 " + rapid.SampledFrom([]string{"not_a_ts", "NaN", "+Inf"}).Draw(t, "badTS")
		case 4:
			badLine = gauge + `{model=unquoted} 1`
		}
		if bp, bl, bv := checkLoadedGaugeMetric(badLine+"\n", gauge); !bp || bl || bv {
			t.Fatalf("malformed %q = (%v,%v,%v), want (true,false,false)", badLine, bp, bl, bv)
		}

		braceModel := propEscapePromLabel("m}" + trickyValGen.Draw(t, "strataModel"))
		strataDoc := fmt.Sprintf("strata:model_loaded{model=\"%s\"} 0\nllamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n", braceModel)
		_, err := ValidateLocalQueue("strata", "m", &strataDoc, nil)
		var ft *FitTransportError
		if !errors.As(err, &ft) || ft.Reason != "polystrata_model_not_loaded" {
			t.Fatalf("ValidateLocalQueue(strata unloaded %q) = %v, want polystrata_model_not_loaded", strataDoc, err)
		}
	})
}

func TestPropB84506ToolCallStrictValidationAndAtomicity(t *testing.T) {
	fnNameGen := rapid.StringMatching(`[a-z][a-z0-9_]{1,12}`)
	idGen := rapid.StringMatching(`call_[a-z0-9]{1,8}`)
	argPieceGen := rapid.StringMatching(`[a-z0-9 _:,{}\[\]-]{1,12}`)
	nonStrGen := rapid.SampledFrom([]any{42, true, []any{"a"}, map[string]any{"k": "v"}})

	rapid.Check(t, func(t *rapid.T) {
		nCalls := rapid.IntRange(1, 3).Draw(t, "nCalls")
		want := make([]ToolCall, nCalls)
		perCall := make([][]map[string]any, nCalls)
		for i := range nCalls {
			id := idGen.Draw(t, fmt.Sprintf("id_%d", i))
			name := fnNameGen.Draw(t, fmt.Sprintf("name_%d", i))
			var args strings.Builder
			for p := range rapid.IntRange(1, 3).Draw(t, fmt.Sprintf("parts_%d", i)) {
				piece := argPieceGen.Draw(t, fmt.Sprintf("arg_%d_%d", i, p))
				args.WriteString(piece)
				fnObj := map[string]any{"arguments": piece}
				item := map[string]any{"index": int64(i), "function": fnObj}
				if p == 0 {
					item["id"], item["type"], fnObj["name"] = id, "function", name
				} else {
					if rapid.Bool().Draw(t, fmt.Sprintf("nilID_%d_%d", i, p)) {
						item["id"] = nil
					}
					if rapid.Bool().Draw(t, fmt.Sprintf("nilName_%d_%d", i, p)) {
						fnObj["name"] = nil
					}
				}
				perCall[i] = append(perCall[i], item)
			}
			want[i] = ToolCall{ID: id, Type: "function", Name: name, Arguments: args.String()}
		}

		var acc ToolCallAccumulator
		cursors := make([]int, nCalls)
		for {
			var avail []int
			for i := range nCalls {
				if cursors[i] < len(perCall[i]) {
					avail = append(avail, i)
				}
			}
			if len(avail) == 0 {
				break
			}
			pick := rapid.SampledFrom(avail).Draw(t, "pickCall")
			item := perCall[pick][cursors[pick]]
			cursors[pick]++
			if err := acc.AcceptDelta([]any{item}); err != nil {
				t.Fatalf("valid AcceptDelta failed: %v", err)
			}
		}
		got := acc.Calls()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("accumulated calls = %+v, want %+v", got, want)
		}
		if rt := ParseToolCallMaps(ToolCallsToOpenAIMaps(got)); !reflect.DeepEqual(rt, want) {
			t.Fatalf("ParseToolCallMaps round-trip = %+v, want %+v", rt, want)
		}

		badKind := rapid.IntRange(0, 7).Draw(t, "badKind")
		var badElem any
		switch badKind {
		case 0:
			badElem = map[string]any{"index": int64(10), "id": nonStrGen.Draw(t, "badID"), "function": map[string]any{"name": "ok", "arguments": "{}"}}
		case 1:
			badElem = map[string]any{"index": int64(10), "type": nonStrGen.Draw(t, "badType"), "function": map[string]any{"name": "ok", "arguments": "{}"}}
		case 2:
			badElem = map[string]any{"index": int64(10), "id": "c", "function": map[string]any{"name": nonStrGen.Draw(t, "badName"), "arguments": "{}"}}
		case 3:
			badElem = map[string]any{"index": int64(10), "id": "c", "function": map[string]any{"name": "ok", "arguments": nonStrGen.Draw(t, "badArgs")}}
		case 4:
			badElem = map[string]any{}
		case 5:
			badElem = map[string]any{"index": int64(10), "function": map[string]any{}}
		case 6:
			badElem = map[string]any{"index": int64(-1), "id": "c", "function": map[string]any{"name": "ok", "arguments": "{}"}}
		case 7:
			badElem = rapid.SampledFrom([]any{"not_object", 123, nil}).Draw(t, "badElem")
		}

		goodExtra := map[string]any{"index": int64(9), "id": "call_atomic", "type": "function", "function": map[string]any{"name": "should_not_commit", "arguments": "{}"}}
		badBatch := []any{goodExtra, badElem}
		before := acc.Calls()
		if err := acc.AcceptDelta(badBatch); err == nil {
			t.Fatalf("AcceptDelta accepted malformed batch kind=%d: %#v", badKind, badBatch)
		}
		if after := acc.Calls(); !reflect.DeepEqual(after, before) {
			t.Fatalf("AcceptDelta not atomic: before=%+v after=%+v", before, after)
		}
		if truncated := ParseToolCallMaps(badBatch); truncated != nil {
			t.Fatalf("ParseToolCallMaps silently truncated malformed batch: %+v", truncated)
		}
		if nameless := ParseToolCallMaps([]ToolCall{{ID: "c1", Name: "ok"}, {ID: "c2", Name: "  "}}); nameless != nil {
			t.Fatalf("ParseToolCallMaps accepted nameless []ToolCall entry: %+v", nameless)
		}

		prismCase := rapid.IntRange(0, 3).Draw(t, "prismCase")
		stream := rapid.Bool().Draw(t, "prismStream")
		var tcList []any
		wantCat := "invalid_delta"
		switch prismCase {
		case 0:
			tcList = []any{
				map[string]any{"index": 0, "id": "c1", "type": "function", "function": map[string]any{"name": fnNameGen.Draw(t, "pn"), "arguments": "{}"}},
				map[string]any{"index": 1, "id": "c2", "type": "function", "function": map[string]any{"name": "", "arguments": "{}"}},
			}
		case 1:
			tcList = []any{map[string]any{"index": 0, "id": "c1", "type": "function", "function": map[string]any{"name": "   ", "arguments": ""}}}
			wantCat = "empty_tool_calls"
		case 2:
			tcList = []any{map[string]any{"index": 0, "id": "c1", "type": "function", "function": map[string]any{"name": "read", "arguments": nonStrGen.Draw(t, "pBadArg")}}}
		case 3:
			tcList = []any{map[string]any{}}
		}
		var resp *http.Response
		if stream {
			raw, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": tcList}, "finish_reason": "tool_calls"}}})
			resp = propProtoResp(http.StatusOK, "text/event-stream", io.NopCloser(strings.NewReader("data: "+string(raw)+"\n\ndata: [DONE]\n\n")))
		} else {
			raw, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": nil, "tool_calls": tcList}, "finish_reason": "tool_calls"}},
			})
			resp = propProtoResp(http.StatusOK, "application/json", io.NopCloser(bytes.NewReader(raw)))
		}
		var tick int64 = 1000
		adapter, err := NewPrismAdapter("http://127.0.0.1:18082", Options{
			Transport: propProtoRT(func(*http.Request) (*http.Response, error) { return resp, nil }),
			Clock:     func() int64 { tick += 10; return tick },
		})
		if err != nil {
			t.Fatalf("NewPrismAdapter: %v", err)
		}
		defer adapter.Close()
		reqBody := map[string]any{
			"model":    "m",
			"messages": []any{map[string]any{"role": "user", "content": "run"}},
			"tools":    []any{map[string]any{"type": "function", "function": map[string]any{"name": "read"}}},
			"stream":   stream,
		}
		term, err := adapter.Generate(context.Background(), reqBody, 5*time.Second, nil, nil)
		if err != nil || term["execution_state"] != "failed" || term["error_category"] != wantCat {
			t.Fatalf("prism tool case %d (stream=%v) got term=%+v err=%v, want failed/%s", prismCase, stream, term, err, wantCat)
		}
	})
}

func TestPropG65VerifyBoundServiceRechecksRootAfterWorkerObservation(t *testing.T) {
	dir, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pyContent := []byte("#!/bin/sh\n")
	pyPath := filepath.Join(dir, "python3")
	if err := os.WriteFile(pyPath, pyContent, 0o755); err != nil {
		t.Fatal(err)
	}
	if pyPath, err = evidence.ResolvePath(pyPath); err != nil {
		t.Fatal(err)
	}
	pySHA := evidence.SHA256Bytes(pyContent)
	modelDir := filepath.Join(dir, "model")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if modelDir, err = evidence.ResolvePath(modelDir); err != nil {
		t.Fatal(err)
	}
	dev, ino, _ := platforms.FileDeviceInode(modelDir)
	const installSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const workerSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	suffixGen := rapid.StringMatching(`[a-z0-9]{1,8}`)

	rapid.Check(t, func(t *rapid.T) {
		pid := rapid.IntRange(1000, 90000).Draw(t, "pid")
		startTicks := rapid.Int64Range(10000, 99999999).Draw(t, "startTicks")
		port := rapid.IntRange(1024, 65000).Draw(t, "port")
		ctxSize := rapid.SampledFrom([]int64{2048, 4096, 8192, 16384}).Draw(t, "ctxSize")
		workerCount := rapid.IntRange(0, 3).Draw(t, "workerCount")

		args := []string{"-m", "vllm.entrypoints.openai.api_server", "--model", modelDir, "--max-model-len", strconv.FormatInt(ctxSize, 10), "--host", "127.0.0.1", "--port", strconv.Itoa(port)}
		argsAny := make([]any, len(args))
		for i, a := range args {
			argsAny[i] = a
		}
		origin := fmt.Sprintf("http://127.0.0.1:%d", port)
		listenerSource, listenerID := evidence.FormatLocalListenerIdentity("linux", "vllm", "127.0.0.1", port, pid, fmt.Sprintf("linux:tcp:127.0.0.1:%d:pid:%d", port, pid))

		workers := make([]map[string]any, workerCount)
		workersAny := make([]any, workerCount)
		curWPID := int64(pid)
		for i := range workerCount {
			curWPID += rapid.Int64Range(1, 50).Draw(t, fmt.Sprintf("wpidStep_%d", i))
			w := map[string]any{
				"pid": curWPID, "parent_pid": int64(pid), "start_ticks": startTicks + int64(i+1),
				"executable_sha256": workerSHA, "argv_sha256": workerSHA, "cwd_sha256": workerSHA,
			}
			workers[i], workersAny[i] = w, w
		}

		cfg := map[string]any{
			"endpoint":   map[string]any{"url": origin, "server_pid": int64(pid), "process_start_ticks": startTicks},
			"engine":     map[string]any{"family": "vllm", "installation_sha256": installSHA, "working_directory": dir, "startup_args": argsAny},
			"model":      map[string]any{"local_path": modelDir},
			"conditions": map[string]any{"context_size": ctxSize},
		}
		runtimeDoc := map[string]any{"installation": map[string]any{"family": "vllm", "executable": pyPath, "working_directory": dir}}
		bindingDoc := map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "definition": localBindingDefinition, "installation_sha256": installSHA,
			"service": map[string]any{
				"pid": int64(pid), "start_ticks": startTicks, "origin": origin, "address": "127.0.0.1", "port": int64(port),
				"executable_sha256": pySHA, "argv_sha256": engines.CanonicalArgvSHA256(append([]string{pyPath}, args...)), "cwd_sha256": engines.CanonicalPathSHA256(dir),
				"listener_inode": nil, "listener_identity": listenerID, "listener_source": listenerSource,
				"model_binding": map[string]any{"engine": "vllm", "path": modelDir, "device": int64(dev), "inode": int64(ino), "source": "verified_startup_directory_identity"},
				"workers":       workersAny,
			},
		}
		baseSnap := platforms.LiveProcessSnapshot{PID: pid, StartTicks: startTicks, Executable: pyPath, Argv: append([]string{pyPath}, args...), CWD: dir, SameUser: true}
		listener := func(host string, p, rootPID int, _ bool) (int, string, error) {
			return rootPID, fmt.Sprintf("linux:tcp:%s:%d:pid:%d", host, p, rootPID), nil
		}

		var order []string
		svc, err := VerifyBoundService(context.Background(), cfg, runtimeDoc, bindingDoc, nil, BindVerifyOptions{
			PlatformSystem: "Linux",
			InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
				order = append(order, "inspect")
				return baseSnap, nil
			},
			VerifyListener: listener,
			ObserveWorkers: func(int) ([]map[string]any, error) {
				order = append(order, "workers")
				return workers, nil
			},
		})
		if err != nil || svc == nil || !reflect.DeepEqual(order, []string{"inspect", "workers", "inspect"}) {
			t.Fatalf("unchanged root failed: svc=%v err=%v order=%v", svc, err, order)
		}

		mutSnap := baseSnap
		mutSnap.Argv = append([]string(nil), baseSnap.Argv...)
		mutKind := rapid.IntRange(0, 6).Draw(t, "mutKind")
		var inspectErrAfter error
		wantCode := "local_engine_service_changed"
		mutate := func() {
			switch mutKind {
			case 0:
				mutSnap.StartTicks += rapid.Int64Range(1, 10000).Draw(t, "tickDelta")
				wantCode = "local_engine_pid_reused"
			case 1:
				mutSnap.CWD += "-" + suffixGen.Draw(t, "cwdSuf")
			case 2:
				mutSnap.Executable += "-" + suffixGen.Draw(t, "exeSuf")
			case 3:
				mutSnap.Argv = append(mutSnap.Argv, "--"+suffixGen.Draw(t, "argSuf"))
			case 4:
				mutSnap.SameUser = false
			case 5:
				mutSnap.PID += rapid.IntRange(1, 500).Draw(t, "pidDelta")
			case 6:
				inspectErrAfter = errors.New("process vanished")
				wantCode = "local_engine_service_unavailable"
			}
		}

		inspectCalls := 0
		var mutOrder []string
		mutSvc, mutErr := VerifyBoundService(context.Background(), cfg, runtimeDoc, bindingDoc, nil, BindVerifyOptions{
			PlatformSystem: "Linux",
			InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
				inspectCalls++
				mutOrder = append(mutOrder, "inspect")
				if inspectCalls >= 2 && inspectErrAfter != nil {
					return platforms.LiveProcessSnapshot{}, inspectErrAfter
				}
				return mutSnap, nil
			},
			VerifyListener: listener,
			ObserveWorkers: func(int) ([]map[string]any, error) {
				mutOrder = append(mutOrder, "workers")
				mutate()
				return workers, nil
			},
		})
		var pf *evidence.PreflightError
		if mutSvc != nil || !errors.As(mutErr, &pf) || pf.Code != wantCode {
			t.Fatalf("mutKind %d: svc=%#v err=%v order=%v, want PreflightError(%q)", mutKind, mutSvc, mutErr, mutOrder, wantCode)
		}
	})
}
