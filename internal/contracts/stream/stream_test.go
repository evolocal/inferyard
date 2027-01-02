package stream

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"inferyard/internal/contracts/timing"
)

type testStreamErr struct{ reason string }

func (e *testStreamErr) Error() string { return e.reason }

func TestSSEDecoderStrictMode(t *testing.T) {
	factory := func(r string) error { return &testStreamErr{reason: r} }

	dec := NewSSEDecoder(SSEOptions{
		ValidateUTF8:     true,
		MaxBufferBytes:   256,
		StrictEOF:        true,
		DropEmptyData:    false,
		ErrorFactory:     factory,
		TooLargeReason:   "too_large",
		IncompleteReason: "incomplete",
	})
	ev1, err := dec.Feed([]byte("data: hello \xe4"))
	if err != nil || len(ev1) != 0 {
		t.Fatalf("part1 = (%v, %v)", ev1, err)
	}
	ev2, err := dec.Feed([]byte("\xb8\xad\r\ndata:  spaced\r\n:comment\r\n\r\ndata\r\n\r\ndata:\n\n"))
	if err != nil {
		t.Fatalf("part2 err: %v", err)
	}
	if len(ev2) != 2 || ev2[0].Data != "hello 中\n spaced" || ev2[1].Data != "" {
		t.Fatalf("events = %+v", ev2)
	}
	if tail, err := dec.Finish(); err != nil || len(tail) != 0 {
		t.Fatalf("finish = (%v, %v)", tail, err)
	}

	labStrict := NewSSEDecoder(SSEOptions{
		ValidateUTF8:       true,
		StrictEOF:          true,
		ErrorFactory:       factory,
		InvalidFieldReason: "bad_field",
		AllowedPrefixes:    []string{":"},
		UTF8Reason:         "bad_utf8",
	})
	var se *testStreamErr
	if _, err := labStrict.Feed([]byte("event: msg\n\n")); !errors.As(err, &se) || se.reason != "bad_field" {
		t.Fatalf("expected bad_field for event: in lab strict mode, got %v", err)
	}

	allowEvent := NewSSEDecoder(SSEOptions{
		ValidateUTF8:       true,
		StrictEOF:          true,
		ErrorFactory:       factory,
		InvalidFieldReason: "bad_field",
		AllowedPrefixes:    []string{":", "event:"},
		UTF8Reason:         "bad_utf8",
		IncompleteReason:   "incomplete",
	})
	evs, err := allowEvent.Feed([]byte(":keepalive\nevent: delta\ndata: payload\n\n"))
	if err != nil || len(evs) != 1 || evs[0].Event != "delta" || evs[0].Data != "payload" {
		t.Fatalf("allowEvent = (%+v, %v)", evs, err)
	}
	if _, err := allowEvent.Feed([]byte("event: dangling\n")); err != nil {
		t.Fatalf("dangling event feed: %v", err)
	}
	if _, err := allowEvent.Finish(); !errors.As(err, &se) || se.reason != "incomplete" {
		t.Fatalf("expected incomplete on dangling event:, got %v", err)
	}

	utf8Bad := NewSSEDecoder(SSEOptions{ValidateUTF8: true, StrictEOF: true, ErrorFactory: factory, UTF8Reason: "bad_utf8"})
	if _, err := utf8Bad.Feed([]byte{0xff}); !errors.As(err, &se) || se.reason != "bad_utf8" {
		t.Fatalf("expected bad_utf8, got %v", err)
	}

	utf8Trunc := NewSSEDecoder(SSEOptions{ValidateUTF8: true, StrictEOF: true})
	if _, err := utf8Trunc.Feed([]byte("data: \xe4\xb8")); err != nil {
		t.Fatalf("trunc feed: %v", err)
	}
	if _, err := utf8Trunc.Finish(); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("expected ErrInvalidUTF8, got %v", err)
	}

	capped := NewSSEDecoder(SSEOptions{ValidateUTF8: true, MaxBufferBytes: 12, ErrorFactory: factory, TooLargeReason: "too_large"})
	if _, err := capped.Feed([]byte("data: 123456\n")); !errors.As(err, &se) || se.reason != "too_large" {
		t.Fatalf("expected too_large inside loop, got %v", err)
	}
	cappedTail := NewSSEDecoder(SSEOptions{ValidateUTF8: true, MaxBufferBytes: 8, ErrorFactory: factory, TooLargeReason: "too_large"})
	if _, err := cappedTail.Feed([]byte("data: 12\xe4")); !errors.As(err, &se) || se.reason != "too_large" {
		t.Fatalf("expected too_large with pending utf8, got %v", err)
	}
}

func TestSSEDecoderLenientMode(t *testing.T) {
	dec := NewSSEDecoder(SSEOptions{DropEmptyData: true})
	raw := []byte("event: response.output_text.delta\ndata: \xffraw\n\nevent: empty\ndata:\n\ndata\n\nevent\ndata: tail")
	evs, err := dec.Feed(raw)
	if err != nil {
		t.Fatalf("Feed err: %v", err)
	}
	tail, err := dec.Finish()
	if err != nil {
		t.Fatalf("Finish err: %v", err)
	}
	all := append(evs, tail...)
	if len(all) != 2 {
		t.Fatalf("expected 2 non-empty events, got %+v", all)
	}
	if all[0].Event != "response.output_text.delta" || all[0].Data != "\xffraw" {
		t.Fatalf("event[0] = %+v", all[0])
	}
	if all[1].Event != "" || all[1].Data != "tail" {
		t.Fatalf("event[1] = %+v", all[1])
	}
}

func TestTimingTrackerPoliciesAndFinalize(t *testing.T) {
	proxyClock := NewTimingTracker(1_000_000, TimingPolicy{
		Streaming:            true,
		MarkNonStreaming:     false,
		RequireNonWhitespace: false,
		ToolCallMarksAnswer:  true,
	})
	if proxyClock.ObserveText(ChannelReasoning, "", 1_500_000) {
		t.Fatal("empty text must not qualify")
	}
	if !proxyClock.ObserveText(ChannelReasoning, " ", 2_000_000) {
		t.Fatal("space must qualify when RequireNonWhitespace is false")
	}
	proxyClock.ObserveToolCall(5_000_000)
	proxyClock.MarkEnd(12_000_000)
	proxyClock.MarkEnd(99_000_000)

	comp := int64(11)
	sum := proxyClock.Finalize(50_000_000, &comp)
	if sum.StartNS != 1_000_000 || sum.EndNS != 12_000_000 {
		t.Fatalf("bounds = (%d, %d)", sum.StartNS, sum.EndNS)
	}
	if sum.TTFTMS == nil || *sum.TTFTMS != 1.0 || sum.FirstAnswerMS == nil || *sum.FirstAnswerMS != 4.0 {
		t.Fatalf("ttft/firstAnswer = (%v, %v)", sum.TTFTMS, sum.FirstAnswerMS)
	}
	if sum.GenerationMS == nil || *sum.GenerationMS != 10.0 || sum.TotalMS == nil || *sum.TotalMS != 11.0 {
		t.Fatalf("gen/total = (%v, %v)", sum.GenerationMS, sum.TotalMS)
	}
	if sum.ClientDecodeTPS == nil || math.Abs(*sum.ClientDecodeTPS-1000.0) > 1e-6 {
		t.Fatalf("tps = %v, want 1000", sum.ClientDecodeTPS)
	}

	nonStreamProxy := NewTimingTracker(1_000_000, TimingPolicy{Streaming: true})
	nonStreamProxy.SetStreaming(false)
	nonStreamProxy.ObserveText(ChannelContent, "hello", 2_000_000)
	nonStreamProxy.SetEnd(3_000_000)
	nsSum := nonStreamProxy.Finalize(4_000_000, &comp)
	if nsSum.TTFTMS != nil || nsSum.FirstAnswerMS != nil || nsSum.GenerationMS != nil || nsSum.ClientDecodeTPS != nil {
		t.Fatalf("non-streaming proxy should leave stream timings nil: %+v", nsSum)
	}
	if nsSum.TotalMS == nil || *nsSum.TotalMS != 2.0 {
		t.Fatalf("non-streaming total = %v, want 2.0", nsSum.TotalMS)
	}

	labClock := NewTimingTracker(100, TimingPolicy{
		Streaming:            false,
		MarkNonStreaming:     true,
		RequireNonWhitespace: true,
		ToolCallMarksAnswer:  false,
	})
	if labClock.ObserveText(ChannelContent, "  \t\n ", 200) {
		t.Fatal("whitespace must not qualify when RequireNonWhitespace is true")
	}
	labClock.ObserveToolCall(300)
	if labClock.FirstTokenNS() == nil || *labClock.FirstTokenNS() != 300 || labClock.FirstAnswerNS() != nil {
		t.Fatalf("tool call with ToolCallMarksAnswer=false: token=%v answer=%v", labClock.FirstTokenNS(), labClock.FirstAnswerNS())
	}
	if !labClock.ObserveText(ChannelContent, "ok", 400) {
		t.Fatal("non-whitespace text must qualify")
	}
	if labClock.FirstAnswerNS() == nil || *labClock.FirstAnswerNS() != 400 {
		t.Fatalf("first answer = %v, want 400", labClock.FirstAnswerNS())
	}

	clamped := NewTimingTracker(5_000_000, TimingPolicy{}).Finalize(1_000_000, nil)
	if clamped.EndNS != 5_000_000 || *clamped.TotalMS != 0 {
		t.Fatalf("clamped = %+v", clamped)
	}
}

func TestJSONNumbersReasoningAndUsage(t *testing.T) {
	obj, ok := DecodeJSONObject([]byte(`{"a": 42}`))
	if !ok {
		t.Fatal("DecodeJSONObject valid failed")
	}
	if _, ok := DecodeJSONObject([]byte(`{"a": 1} {"b": 2}`)); ok {
		t.Fatal("DecodeJSONObject must reject trailing tokens")
	}
	if !IsValidJSONObject(`  {"k":1} `) || IsValidJSONObject(`[1,2]`) || IsValidJSONObject(`{"k":1} x`) {
		t.Fatal("IsValidJSONObject mismatch")
	}
	if n, ok := AsNonNegIntStrict(obj["a"]); !ok || n != 42 {
		t.Fatalf("AsNonNegIntStrict json.Number = (%d, %v)", n, ok)
	}
	if _, ok := AsNonNegIntStrict(float64(3)); ok {
		t.Fatal("AsNonNegIntStrict must reject float64")
	}
	if n, ok := AsNonNegInt(float64(3)); !ok || n != 3 {
		t.Fatalf("AsNonNegInt float64 = (%d, %v)", n, ok)
	}
	if _, ok := AsNonNegInt(float64(3.5)); ok {
		t.Fatal("AsNonNegInt must reject fractional float64")
	}
	if _, ok := AsNonNegInt(math.Ldexp(1, 63)); ok {
		t.Fatal("AsNonNegInt must reject 2^63 float64 overflow")
	}
	if _, ok := AsNonNegIntStrict(json.Number("1e2")); ok {
		t.Fatal("AsNonNegIntStrict must reject scientific notation")
	}
	if f, ok := AsNonNegFloat(json.Number("12.5")); !ok || f != 12.5 {
		t.Fatalf("AsNonNegFloat = (%v, %v)", f, ok)
	}
	if _, ok := AsNonNegFloat(-0.1); ok {
		t.Fatal("AsNonNegFloat must reject negative")
	}

	txt, present, err := ExtractReasoning(map[string]any{"reasoning_content": "rc", "reasoning": "r"}, ReasoningOptions{IncludeReasoningContent: true, StrictTypes: true})
	if err != nil || !present || txt != "rc" {
		t.Fatalf("prefer rc: (%q, %v, %v)", txt, present, err)
	}
	txt, present, err = ExtractReasoning(map[string]any{"reasoning_content": "", "reasoning": "r"}, ReasoningOptions{IncludeReasoningContent: true, StrictTypes: true})
	if err != nil || !present || txt != "r" {
		t.Fatalf("fallback to r: (%q, %v, %v)", txt, present, err)
	}
	txt, present, err = ExtractReasoning(map[string]any{"reasoning_content": ""}, ReasoningOptions{IncludeReasoningContent: true, StrictTypes: true})
	if err != nil || !present || txt != "" {
		t.Fatalf("empty rc alone: (%q, %v, %v)", txt, present, err)
	}
	if _, _, err := ExtractReasoning(map[string]any{"reasoning_content": "ok", "reasoning": 123}, ReasoningOptions{IncludeReasoningContent: true, StrictTypes: true}); !errors.Is(err, ErrInvalidReasoningType) {
		t.Fatalf("expected ErrInvalidReasoningType, got %v", err)
	}
	txt, present, err = ExtractReasoning(map[string]any{"reasoning_content": 123, "reasoning": "r"}, ReasoningOptions{IncludeReasoningContent: false, StrictTypes: true})
	if err != nil || !present || txt != "r" {
		t.Fatalf("lab ignores reasoning_content: (%q, %v, %v)", txt, present, err)
	}
	txt, present, err = ExtractReasoning(map[string]any{"reasoning_content": 123, "reasoning": "r"}, ReasoningOptions{IncludeReasoningContent: true, StrictTypes: false})
	if err != nil || !present || txt != "r" {
		t.Fatalf("lenient skips invalid rc: (%q, %v, %v)", txt, present, err)
	}

	usage := ExtractUsageLenient(map[string]any{
		"input_tokens":          json.Number("100"),
		"output_tokens":         json.Number("25"),
		"input_tokens_details":  map[string]any{"cached_tokens": json.Number("60")},
		"output_tokens_details": map[string]any{"reasoning_tokens": json.Number("7")},
	})
	if usage.PromptTokens == nil || *usage.PromptTokens != 100 || usage.CompletionTokens == nil || *usage.CompletionTokens != 25 ||
		usage.CachedTokens == nil || *usage.CachedTokens != 60 || usage.ReasoningTokens == nil || *usage.ReasoningTokens != 7 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestToolCallAccumulatorStrictAndLenient(t *testing.T) {
	var strictAcc ToolCallAccumulator
	if err := strictAcc.AcceptDelta([]any{
		map[string]any{"index": float64(0), "id": "c1", "function": map[string]any{"name": "f", "arguments": "{}"}},
	}); err == nil {
		t.Fatal("strict AcceptDelta must reject float64 index")
	}
	if err := strictAcc.AcceptDelta([]any{
		map[string]any{"index": json.Number("1"), "id": "c2", "function": map[string]any{"name": "b", "arguments": "{\"x\":"}},
		map[string]any{"index": json.Number("0"), "function": map[string]any{"name": "a", "arguments": "{}"}},
	}); err != nil {
		t.Fatalf("strict chunk 1: %v", err)
	}
	if err := strictAcc.AcceptDelta([]any{
		map[string]any{"index": 1, "function": map[string]any{"arguments": "1}"}},
	}); err != nil {
		t.Fatalf("strict chunk 2: %v", err)
	}
	calls, err := strictAcc.CallsStrict()
	if err != nil || len(calls) != 2 {
		t.Fatalf("CallsStrict = (%+v, %v)", calls, err)
	}
	if calls[0].ID != "call_1" || calls[0].Name != "a" || calls[1].ID != "c2" || calls[1].Arguments != `{"x":1}` {
		t.Fatalf("calls = %+v", calls)
	}

	var lenientAcc ToolCallAccumulator
	lenientAcc.AcceptDeltaLenient([]any{
		"ignored",
		map[string]any{"index": float64(2), "function": map[string]any{"arguments": `{"k":1}`}},
		map[string]any{"index": 0, "id": "id0", "function": map[string]any{"name": "read", "arguments": `{}`}},
	})
	raw := lenientAcc.RawCalls()
	if len(raw) != 2 || raw[0].ID != "id0" || raw[0].Name != "read" || raw[1].ID != "" || raw[1].Name != "" || raw[1].Arguments != `{"k":1}` {
		t.Fatalf("RawCalls = %+v", raw)
	}
	filtered := lenientAcc.Calls()
	if len(filtered) != 1 || filtered[0].Name != "read" {
		t.Fatalf("Calls = %+v", filtered)
	}
}

func TestTimingsExtraction(t *testing.T) {
	direct := ExtractEngineTimings(map[string]any{
		"timings": map[string]any{
			"cache_n":              json.Number("10"),
			"prompt_n":             json.Number("20"),
			"predicted_n":          json.Number("5"),
			"prompt_ms":            json.Number("12.5"),
			"predicted_ms":         json.Number("50.0"),
			"prompt_per_second":    json.Number("1600"),
			"predicted_per_second": json.Number("100"),
			"draft_n":              json.Number("3"),
		},
	})
	if direct == nil || direct.Definition != timing.ServerDefinition || !direct.Speculative || *direct.CacheN != 10 || *direct.PredictedPerSecond != 100 {
		t.Fatalf("direct = %+v", direct)
	}
	cloned := direct.Clone()
	*cloned.CacheN = 99
	if *direct.CacheN != 10 {
		t.Fatal("Clone must deep-copy pointer fields")
	}

	omlxUsage := map[string]any{
		"prompt_tokens":                json.Number("4000"),
		"completion_tokens":            json.Number("50"),
		"prompt_tokens_details":        map[string]any{"cached_tokens": json.Number("3200")},
		"prompt_eval_duration":         json.Number("0.2"),
		"generation_duration":          json.Number("0.5"),
		"prompt_tokens_per_second":     json.Number("4000"),
		"generation_tokens_per_second": json.Number("100"),
	}
	omlxET := ExtractEngineTimings(map[string]any{"usage": omlxUsage})
	if omlxET == nil || omlxET.Definition != timing.OMLXDefinition || *omlxET.CacheN != 3200 || *omlxET.PromptN != 800 || *omlxET.PromptMS != 200.0 || *omlxET.PredictedMS != 500.0 {
		t.Fatalf("omlxET = %+v", omlxET)
	}
	omlxRaw := ExtractRawTimings(map[string]any{"usage": omlxUsage})
	if omlxRaw == nil || omlxRaw["cache_n"] != int64(3200) || omlxRaw["prompt_n"] != int64(800) || omlxRaw["predicted_ms"] != 500.0 {
		t.Fatalf("omlxRaw = %+v", omlxRaw)
	}

	badOMLX := map[string]any{
		"prompt_tokens":       float64(10),
		"completion_tokens":   5,
		"generation_duration": 0.1,
	}
	if got := ExtractOMLXRawTimings(badOMLX); got != nil {
		t.Fatalf("ExtractOMLXRawTimings must strictly reject float64 prompt_tokens, got %+v", got)
	}
	if got := ExtractEngineTimings(map[string]any{"usage": map[string]any{"prompt_tokens": 10}}); got != nil {
		t.Fatalf("non-oMLX usage must return nil timings, got %+v", got)
	}
	if got := ExtractEngineTimings(map[string]any{"timings": map[string]any{"definition": "x"}}); got != nil {
		t.Fatalf("empty timings must return nil, got %+v", got)
	}
	if strings.TrimSpace(direct.Definition) == "" {
		t.Fatal("expected non-empty definition")
	}
}
