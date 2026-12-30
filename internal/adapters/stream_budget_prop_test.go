package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
)

type propStreamRT func(*http.Request) (*http.Response, error)

func (f propStreamRT) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type propChunk struct {
	data     []byte
	err      error
	onBefore func()
}

type propChunkBody struct {
	chunks []propChunk
	idx    int
}

func (b *propChunkBody) Read(p []byte) (int, error) {
	if b.idx >= len(b.chunks) {
		return 0, io.EOF
	}
	ch := b.chunks[b.idx]
	b.idx++
	if ch.onBefore != nil {
		ch.onBefore()
	}
	return copy(p, ch.data), ch.err
}

func (b *propChunkBody) Close() error { return nil }

func propResp(status int, ct string, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {ct}}, Body: body}
}

func propJSON(status int, v any) *http.Response {
	raw, _ := json.Marshal(v)
	return propResp(status, "application/json", io.NopCloser(bytes.NewReader(raw)))
}

func propChoiceFrame(t *rapid.T, delta map[string]any, finish string, usage map[string]any) string {
	choice := map[string]any{"index": 0, "delta": delta}
	if finish != "" {
		choice["finish_reason"] = finish
	}
	ev := map[string]any{"choices": []any{choice}}
	if usage != nil {
		ev["usage"] = usage
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return "data: " + string(raw) + "\n\n"
}

func propGenPrism(t *rapid.T, ctx context.Context, resp *http.Response, stream bool, emit EmitFunc) (map[string]any, *ResponseState, error) {
	var tick int64 = 1000
	a, err := NewPrismAdapter("http://127.0.0.1:18080", Options{
		Transport: propStreamRT(func(*http.Request) (*http.Response, error) { return resp, nil }),
		Clock:     func() int64 { tick += 10; return tick },
	})
	if err != nil {
		t.Fatalf("NewPrismAdapter: %v", err)
	}
	defer a.Close()
	body := map[string]any{"model": "demo", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": stream}
	term, gErr := a.Generate(ctx, body, 5*time.Second, emit, nil)
	return term, a.LastState(), gErr
}

func propAssertPreflight(t *rapid.T, err error, wantCode, desc string) {
	var pf *evidence.PreflightError
	if !errors.As(err, &pf) || pf.Code != wantCode {
		t.Fatalf("%s: got err=%v, want PreflightError(%q)", desc, err, wantCode)
	}
}

func TestPropB84501PrismSSEDoneChecksErrorsAndDecoder(t *testing.T) {
	textGen := rapid.StringMatching(`[a-z0-9 ]{1,16}`)
	finishGen := rapid.SampledFrom([]string{"stop", "length"})
	truncUTF8Gen := rapid.SampledFrom([][]byte{{0xe4, 0xb8}, {0xf0, 0x9f, 0x98}, {0xc3}})

	rapid.Check(t, func(t *rapid.T) {
		count, finish := rapid.IntRange(1, 3).Draw(t, "chunks"), finishGen.Draw(t, "finish")
		var wire bytes.Buffer
		var wantContent strings.Builder
		for i := range count {
			txt := textGen.Draw(t, fmt.Sprintf("txt_%d", i))
			wantContent.WriteString(txt)
			fr := ""
			if i == count-1 {
				fr = finish
			}
			wire.WriteString(propChoiceFrame(t, map[string]any{"content": txt}, fr, nil))
		}
		wire.WriteString("data: [DONE]\n\n")
		validWire := append([]byte(nil), wire.Bytes()...)

		mode := rapid.IntRange(0, 5).Draw(t, "mode")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var chunks []propChunk
		var wantErrCat string
		withTail := func(tail []byte) []byte { return append(append([]byte(nil), validWire...), tail...) }
		switch mode {
		case 0:
			extra := []byte(rapid.SampledFrom([]string{"", "data: {\"cut"}).Draw(t, "extra0"))
			chunks, wantErrCat = []propChunk{{data: withTail(extra), err: errors.New("tcp reset")}}, "transport_error"
		case 1:
			tail := []byte("data: {\"partial\":\"" + textGen.Draw(t, "partial"))
			chunks, wantErrCat = []propChunk{{data: withTail(tail), err: rapid.SampledFrom([]error{nil, io.EOF}).Draw(t, "e1")}}, "incomplete_sse_event"
		case 2:
			chunks, wantErrCat = []propChunk{{data: withTail(truncUTF8Gen.Draw(t, "utf8")), err: rapid.SampledFrom([]error{nil, io.EOF}).Draw(t, "e2")}}, "protocol_error"
		case 3:
			extra := fmt.Sprintf("data: {\"extra\":%d}\n\n", rapid.IntRange(1, 99).Draw(t, "extraN"))
			chunks, wantErrCat = []propChunk{{data: withTail([]byte(extra)), err: io.EOF}}, "event_after_done"
		case 4:
			chunks = []propChunk{{data: validWire, onBefore: cancel}}
		case 5:
			cut := rapid.IntRange(1, len(validWire)).Draw(t, "cut")
			chunks = []propChunk{{data: validWire[:cut]}}
			if cut < len(validWire) {
				chunks = append(chunks, propChunk{data: validWire[cut:]})
			}
			chunks = append(chunks, propChunk{err: errors.New("must not read past clean DONE")})
		}

		sawEnd := 0
		term, st, err := propGenPrism(t, ctx, propResp(http.StatusOK, "text/event-stream", &propChunkBody{chunks: chunks}), true, func(kind string, _ map[string]any, _ int64) error {
			if kind == "protocol_end" {
				sawEnd++
			}
			return nil
		})
		if mode == 4 {
			if !errors.Is(err, context.Canceled) || st == nil || st.Done || sawEnd != 0 {
				t.Fatalf("mode 4 expected context.Canceled without Done: term=%+v err=%v st=%+v sawEnd=%d", term, err, st, sawEnd)
			}
			return
		}
		if err != nil {
			t.Fatalf("mode %d unexpected fatal err: %v", mode, err)
		}
		if mode == 5 {
			if term["execution_state"] != "completed" || term["protocol_complete"] != true || st == nil || !st.Done || sawEnd != 1 || term["content"] != wantContent.String() {
				t.Fatalf("mode 5 mismatch: term=%+v done=%v sawEnd=%d want=%q", term, st != nil && st.Done, sawEnd, wantContent.String())
			}
			return
		}
		if term["execution_state"] != "failed" || term["error_category"] != wantErrCat || term["protocol_complete"] != false || st == nil || st.Done || sawEnd != 0 {
			t.Fatalf("mode %d expected failed/%s without Done: term=%+v done=%v sawEnd=%d", mode, wantErrCat, term, st != nil && st.Done, sawEnd)
		}
	})
}

func TestPropB84502PrismDualReasoningDedupAndTypeValidation(t *testing.T) {
	textGen := rapid.StringMatching(`[a-z0-9 ]{1,16}`)
	badValGen := rapid.SampledFrom([]any{123, true, []any{"x"}, map[string]any{"k": "v"}})

	fillReasoning := func(t *rapid.T, dst map[string]any, tag string) string {
		a := textGen.Draw(t, "a_"+tag)
		switch rapid.IntRange(0, 3).Draw(t, "pat_"+tag) {
		case 0:
			b := a
			if rapid.Bool().Draw(t, "diff_"+tag) {
				b = textGen.Draw(t, "b_"+tag)
			}
			dst["reasoning_content"], dst["reasoning"] = a, b
		case 1:
			dst["reasoning_content"], dst["reasoning"] = "", a
		case 2:
			dst["reasoning_content"], dst["reasoning"] = rapid.SampledFrom([]any{nil, ""}).Draw(t, "rc2_"+tag), a
		default:
			dst["reasoning_content"], dst["reasoning"] = a, nil
		}
		return a
	}

	rapid.Check(t, func(t *rapid.T) {
		stream := rapid.Bool().Draw(t, "stream")
		ordResp := func(msg map[string]any) *http.Response {
			msg["role"] = "assistant"
			return propJSON(http.StatusOK, map[string]any{"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": "stop"}}})
		}
		if rapid.Bool().Draw(t, "validCase") {
			var wantR strings.Builder
			ans := textGen.Draw(t, "ans")
			resp := (*http.Response)(nil)
			if stream {
				var wire strings.Builder
				for i := range rapid.IntRange(1, 5).Draw(t, "deltas") {
					delta := map[string]any{}
					wantR.WriteString(fillReasoning(t, delta, strconv.Itoa(i)))
					wire.WriteString(propChoiceFrame(t, delta, "", nil))
				}
				wire.WriteString(propChoiceFrame(t, map[string]any{"content": ans}, "stop", nil) + "data: [DONE]\n\n")
				resp = propResp(http.StatusOK, "text/event-stream", io.NopCloser(strings.NewReader(wire.String())))
			} else {
				msg := map[string]any{"content": ans}
				wantR.WriteString(fillReasoning(t, msg, "ord"))
				resp = ordResp(msg)
			}
			term, _, err := propGenPrism(t, context.Background(), resp, stream, nil)
			if err != nil || term["execution_state"] != "completed" || term["reasoning"] != wantR.String() || term["content"] != ans {
				t.Fatalf("valid stream=%v got term=%+v err=%v, want reasoning=%q content=%q", stream, term, err, wantR.String(), ans)
			}
			return
		}
		badVal := badValGen.Draw(t, "badVal")
		fields := map[string]any{"content": "ok", "reasoning_content": badVal, "reasoning": badVal}
		if k := rapid.IntRange(0, 2).Draw(t, "badKind"); k == 0 {
			fields["reasoning"] = "valid"
		} else if k == 1 {
			fields["reasoning_content"] = "valid"
		}
		resp := ordResp(fields)
		if stream {
			delete(fields, "role")
			resp = propResp(http.StatusOK, "text/event-stream", io.NopCloser(strings.NewReader(propChoiceFrame(t, fields, "stop", nil)+"data: [DONE]\n\n")))
		}
		term, _, err := propGenPrism(t, context.Background(), resp, stream, nil)
		if err != nil || term["execution_state"] != "failed" || term["error_category"] != "invalid_content_type" {
			t.Fatalf("invalid reasoning stream=%v got term=%+v err=%v, want failed/invalid_content_type", stream, term, err)
		}
	})
}

func TestPropB84503PrismUsagePreservationAndAtomicity(t *testing.T) {
	badCounterGen := rapid.SampledFrom([]any{-1, -50, "bad", 1.5, true, []any{1}})

	rapid.Check(t, func(t *rapid.T) {
		p0, c0 := rapid.Int64Range(0, 5000).Draw(t, "p0"), rapid.Int64Range(0, 5000).Draw(t, "c0")
		firstFrame := propChoiceFrame(t, map[string]any{"content": "a"}, "", map[string]any{"prompt_tokens": p0, "completion_tokens": c0})

		if !rapid.Bool().Draw(t, "testAtomic") {
			steps := rapid.IntRange(2, 6).Draw(t, "steps")
			var wire strings.Builder
			wire.WriteString(firstFrame)
			want, expected := [2]int64{p0, c0}, [][2]int64{{p0, c0}}
			keys := [2]string{"prompt_tokens", "completion_tokens"}
			for i := range steps {
				usage, fr := map[string]any{}, ""
				for kIdx, k := range keys {
					if m := rapid.IntRange(0, 2).Draw(t, fmt.Sprintf("m_%d_%d", i, kIdx)); m == 1 {
						usage[k] = nil
					} else if m == 2 {
						want[kIdx] = rapid.Int64Range(0, 5000).Draw(t, fmt.Sprintf("v_%d_%d", i, kIdx))
						usage[k] = want[kIdx]
					}
				}
				if i == steps-1 {
					fr = "stop"
				}
				wire.WriteString(propChoiceFrame(t, map[string]any{}, fr, usage))
				expected = append(expected, want)
			}
			var emitted []map[string]any
			resp := propResp(http.StatusOK, "text/event-stream", io.NopCloser(strings.NewReader(wire.String()+"data: [DONE]\n\n")))
			term, st, err := propGenPrism(t, context.Background(), resp, true, func(kind string, data map[string]any, _ int64) error {
				if kind == "usage" {
					emitted = append(emitted, data)
				}
				return nil
			})
			if err != nil || term["execution_state"] != "completed" || !sameOptInt64(st.PromptTokens, int64Ptr(want[0])) || !sameOptInt64(st.CompletionTokens, int64Ptr(want[1])) || len(emitted) != len(expected) {
				t.Fatalf("usage mismatch: term=%+v st=(%v,%v) want=%v emitted=%d/%d err=%v", term, optInt64(st.PromptTokens), optInt64(st.CompletionTokens), want, len(emitted), len(expected), err)
			}
			for i, w := range expected {
				if emitted[i]["prompt_tokens"] != w[0] || emitted[i]["completion_tokens"] != w[1] {
					t.Fatalf("usage event[%d]=%+v, want %v", i, emitted[i], w)
				}
			}
			return
		}

		c1 := c0 + rapid.Int64Range(1, 500).Draw(t, "cDelta")
		wire := firstFrame + propChoiceFrame(t, map[string]any{}, "stop", map[string]any{"completion_tokens": c1, "prompt_tokens": badCounterGen.Draw(t, "bad")}) + "data: [DONE]\n\n"
		term, st, err := propGenPrism(t, context.Background(), propResp(http.StatusOK, "text/event-stream", io.NopCloser(strings.NewReader(wire))), true, nil)
		if err != nil || term["execution_state"] != "failed" || term["error_category"] != "invalid_usage" {
			t.Fatalf("expected failed/invalid_usage, got term=%+v err=%v", term, err)
		}
		if st == nil || !sameOptInt64(st.PromptTokens, int64Ptr(p0)) || !sameOptInt64(st.CompletionTokens, int64Ptr(c0)) {
			t.Fatalf("partial mutation leaked: got (%v,%v), want (%d,%d)", optInt64(st.PromptTokens), optInt64(st.CompletionTokens), p0, c0)
		}
	})
}

func propRunLabBudget(t *rapid.T, inTok int, ctxSize int64, maxTok any) (map[string]any, error) {
	id, tplSHA, modelSHA := strings.Repeat("2", 32), strings.Repeat("b", 64), strings.Repeat("a", 64)
	lab, err := NewLabAdapter(KVMemAdapterID, "http://127.0.0.1:18081", Options{
		Transport: propStreamRT(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/lab/v1/identity":
				return propJSON(http.StatusOK, map[string]any{
					"protocol": evidence.LabProtocolVersion, "server_instance_id": id, "engine": KVMemAdapterID, "build_id": "lab-v1.2.3",
					"model": map[string]any{"kind": "gguf", "sha256": modelSHA, "bytes": 1024}, "template_sha256": tplSHA,
					"capabilities": map[string]any{"lifecycle": true, "request_cancel": true, "request_id": true, "token_budget": true, "effective_parameters": true},
				}), nil
			case "/lab/v1/lifecycle":
				return propJSON(http.StatusOK, map[string]any{
					"protocol": evidence.LabProtocolVersion, "server_instance_id": id, "snapshot_seq": 1, "poisoned": false, "active_total": 0,
					"stages": map[string]any{"accepted_waiting": 0, "preparing": 0, "prefilling": 0, "decoding": 0, "output_draining": 0, "releasing": 0}, "requests": []any{},
				}), nil
			case "/lab/v1/token-budget":
				return propJSON(http.StatusOK, map[string]any{
					"protocol": evidence.LabProtocolVersion, "server_instance_id": id, "input_tokens": inTok,
					"context_size": ctxSize, "template_sha256": tplSHA, "template_prompt_sha256": strings.Repeat("c", 64),
				}), nil
			default:
				return propResp(http.StatusNotFound, "", io.NopCloser(strings.NewReader(""))), nil
			}
		}),
	})
	if err != nil {
		t.Fatalf("NewLabAdapter: %v", err)
	}
	defer lab.Close()
	return lab.TokenBudget(context.Background(), map[string]any{
		"engine":     map[string]any{"adapter": KVMemAdapterID, "release": "lab-v1.2.3", "observation_mode": "auto"},
		"model":      map[string]any{"display_name": "m", "kind": "gguf", "sha256": modelSHA, "bytes": int64(1024), "template_sha256": tplSHA},
		"conditions": map[string]any{"context_size": ctxSize, "threads": int64(4), "threads_batch": int64(8), "slots": int64(1), "cache_policy": "disabled"},
		"generation": map[string]any{"max_tokens": maxTok, "reasoning_mode": "off"},
		"execution":  map[string]any{"idle_wait_seconds": 5},
	}, "hello")
}

func TestPropB84504TokenBudgetOverflowAndInvalidRejection(t *testing.T) {
	badMaxGen := rapid.SampledFrom([]any{int64(-1), int64(-999), float64(12.5), float32(3.25), math.NaN(), math.Inf(1), math.Inf(-1), float64(1e20), "100", nil, true})
	badCtxGen := rapid.SampledFrom([]any{int64(0), int64(-10), float64(4096.5), math.NaN(), math.Inf(1), float64(1e20), "4096", nil})

	rapid.Check(t, func(t *rapid.T) {
		inTok := rapid.IntRange(2, 64).Draw(t, "inTok")
		tokens := make([]int, inTok)
		ctxSize := rapid.Int64Range(int64(inTok), 100000).Draw(t, "ctxSize")
		caseKind := rapid.IntRange(0, 6).Draw(t, "caseKind")

		checkBudget := func(rec map[string]any, err error, want, desc string) {
			if want == "" {
				if err != nil || rec["input_tokens"] != int64(inTok) {
					t.Fatalf("%s fit failed: rec=%v err=%v", desc, rec, err)
				}
				return
			}
			propAssertPreflight(t, err, want, desc)
		}

		if caseKind == 6 {
			labMaxs := []any{
				rapid.Int64Range(0, ctxSize-int64(inTok)).Draw(t, "labFit"),
				float64(ctxSize + rapid.Int64Range(1, 20000).Draw(t, "labOver")),
				int64(math.MaxInt64) - rapid.Int64Range(0, int64(inTok)-1).Draw(t, "labOvf"),
				rapid.SampledFrom([]any{float64(7.5), int64(-5), "100", float64(1e20)}).Draw(t, "labBad"),
			}
			labWants := []string{"", "context_budget_exceeded", "context_budget_exceeded", "context_budget_invalid"}
			lm := rapid.IntRange(0, 3).Draw(t, "labMode")
			rec, err := propRunLabBudget(t, inTok, ctxSize, labMaxs[lm])
			checkBudget(rec, err, labWants[lm], fmt.Sprintf("lab mode=%d max=%#v", lm, labMaxs[lm]))
			return
		}

		fitMx := rapid.Int64Range(0, ctxSize-int64(inTok)).Draw(t, "fitMax")
		var fitRaw any = fitMx
		if rapid.Bool().Draw(t, "asFloat") {
			fitRaw = float64(fitMx)
		}
		mxList := []any{
			fitRaw,
			float64(ctxSize - int64(inTok) + rapid.Int64Range(1, 50000).Draw(t, "over")),
			int64(math.MaxInt64) - rapid.Int64Range(0, int64(inTok)-1).Draw(t, "ovf"),
			int64(0), badMaxGen.Draw(t, "badMax"), int64(1),
		}
		cxList := []any{ctxSize, ctxSize, ctxSize, rapid.Int64Range(1, int64(inTok)-1).Draw(t, "smallCtx"), ctxSize, badCtxGen.Draw(t, "badCtx")}
		wants := []string{"", "context_budget_exceeded", "context_budget_exceeded", "context_budget_exceeded", "context_budget_invalid", "context_budget_invalid"}
		adapter, err := NewPrismAdapter("http://127.0.0.1:18080", Options{
			Transport: propStreamRT(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/apply-template" {
					return propJSON(http.StatusOK, map[string]any{"prompt": "hello"}), nil
				}
				return propJSON(http.StatusOK, map[string]any{"tokens": tokens}), nil
			}),
		})
		if err != nil {
			t.Fatalf("NewPrismAdapter: %v", err)
		}
		defer adapter.Close()
		rec, err := adapter.TokenBudget(context.Background(), map[string]any{
			"model":      map[string]any{"display_name": "m"},
			"generation": map[string]any{"max_tokens": mxList[caseKind], "reasoning_mode": "off"},
			"conditions": map[string]any{"context_size": cxList[caseKind], "cache_policy": "disabled"},
		}, "hello")
		checkBudget(rec, err, wants[caseKind], fmt.Sprintf("prism case=%d in=%d max=%#v ctx=%#v", caseKind, inTok, mxList[caseKind], cxList[caseKind]))
	})
}

func TestPropB85102LocalRequestBodyUniformReasoningEffort(t *testing.T) {
	familyGen := rapid.SampledFrom([]string{"splash", "strata"})
	legacyTagGen := rapid.SampledFrom([]string{"qwen4-35b-a3b", "Qwen4-35B-A3B", "QWEN4-35B-A3B"})
	slugGen := rapid.StringMatching(`[A-Za-z0-9._-]{1,16}`)

	rapid.Check(t, func(t *rapid.T) {
		family, mode := familyGen.Draw(t, "family"), rapid.SampledFrom([]string{"on", "off"}).Draw(t, "mode")
		served, display, localPath := slugGen.Draw(t, "served"), slugGen.Draw(t, "display"), "/models/"+slugGen.Draw(t, "path")+".gguf"
		if rapid.Bool().Draw(t, "injectLegacy") {
			tag := legacyTagGen.Draw(t, "legacyTag")
			switch rapid.IntRange(0, 2).Draw(t, "slot") {
			case 0:
				served += "-" + tag
			case 1:
				display = tag + "-" + display
			case 2:
				localPath = "/models/" + tag + "/" + slugGen.Draw(t, "file") + ".gguf"
			}
		}
		body := LocalRequestBody(map[string]any{
			"engine":     map[string]any{"family": family, "served_model": served},
			"model":      map[string]any{"display_name": display, "local_path": localPath},
			"generation": map[string]any{"temperature": 0.0, "max_tokens": int64(128), "reasoning_mode": mode},
			"conditions": map[string]any{"cache_policy": "disabled"},
		}, "hello", rapid.Bool().Draw(t, "stream"))
		want := "none"
		if mode == "on" {
			want = "medium"
		}
		if body["reasoning_effort"] != want {
			t.Fatalf("family=%s served=%q display=%q path=%q mode=%s: got %v, want %q", family, served, display, localPath, mode, body["reasoning_effort"], want)
		}
		if _, hasKwargs := body["chat_template_kwargs"]; hasKwargs {
			t.Fatalf("unexpected chat_template_kwargs for %s", family)
		}
	})
}

func TestPropB85103CheckGPUOffloadSupportsHIPAndROCm(t *testing.T) {
	gpuGen := rapid.SampledFrom([]string{"cuda", "metal", "hip", "rocm"})
	nonGPUGen := rapid.SampledFrom([]string{"cpu", "opencl", "vulkan", "sycl"})
	badStrGen := rapid.StringMatching(`[a-z]{1,8}`).Filter(func(s string) bool { return s != "auto" && s != "all" })
	strPtr := func(s string) *string { return &s }

	rapid.Check(t, func(t *rapid.T) {
		backend := gpuGen.Draw(t, "gpuBackend")
		validLayer := rapid.OneOf(rapid.SampledFrom([]string{"auto", "all"}), rapid.Map(rapid.IntRange(1, 9999), strconv.Itoa)).Draw(t, "validLayer")
		if err := CheckGPUOffload(backend, strPtr(validLayer)); err != nil {
			t.Fatalf("CheckGPUOffload(%q, %q) = %v, want nil", backend, validLayer, err)
		}
		invalidLayer := rapid.SampledFrom([]*string{
			nil, strPtr("0"), strPtr(strconv.Itoa(rapid.IntRange(-9999, -1).Draw(t, "negLayer"))), strPtr(badStrGen.Draw(t, "badStr")),
		}).Draw(t, "invalidLayer")
		propAssertPreflight(t, CheckGPUOffload(backend, invalidLayer), backend+"_offload_not_requested", fmt.Sprintf("gpu=%s layer=%v", backend, invalidLayer))

		nonGPU := nonGPUGen.Draw(t, "otherBackend")
		if err := CheckGPUOffload(nonGPU, strPtr("0")); err != nil {
			t.Fatalf("CheckGPUOffload(%q, \"0\") = %v, want nil", nonGPU, err)
		}
		badNonGPU := rapid.SampledFrom([]*string{nil, strPtr("auto"), strPtr("all"), strPtr(validLayer)}).Draw(t, "badNonGPU")
		propAssertPreflight(t, CheckGPUOffload(nonGPU, badNonGPU), "required_startup_option_unverified", fmt.Sprintf("nonGPU=%s layer=%v", nonGPU, badNonGPU))
	})
}
