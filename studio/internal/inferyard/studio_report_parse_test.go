package inferyard

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestParseStudioReportRoundTripMatchesEncodingJSON(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><text>A&amp;B "hi" \ / 😀</text></svg>`
	encodedSVG, err := json.Marshal(svg)
	if err != nil {
		t.Fatal(err)
	}
	base := studioDocumentWithSections(t)
	// Add 10 runs (>8 to exercise map dedup path) with rich escaped strings, empty prompt/response, and scientific floats.
	var doc map[string]any
	if err := json.Unmarshal(base, &doc); err != nil {
		t.Fatal(err)
	}
	runs := doc["runs"].([]any)
	baseRunRaw, _ := json.Marshal(runs[0])
	allRuns := make([]json.RawMessage, 10)
	for i := range 10 {
		var r map[string]any
		_ = json.Unmarshal(baseRunRaw, &r)
		r["source"].(map[string]any)["run_id"] = "run-rt-" + strconv.Itoa(i)
		reqs := r["requests"].([]any)
		reqs[0].(map[string]any)["prompt"] = ""
		reqs[0].(map[string]any)["response"] = ""
		reqs[0].(map[string]any)["reference_answer"] = nil
		reqs[1].(map[string]any)["prompt"] = "quote:\" slash:\\/ back:\\ tab:\t nl:\n cr:\r bs:\b ff:\f nul:\x00 emoji:😀 中文"
		reqs[1].(map[string]any)["response"] = "plain utf-8 文本 and del:\x7f"
		reqs[1].(map[string]any)["reference_answer"] = "ref"
		if i == 0 {
			r["svg_outputs"] = []map[string]any{{
				"case_id": "svg-rt-01",
				"prompt":  "p",
				"status":  "ok",
				"svg":     json.RawMessage(encodedSVG),
				"bytes":   len(svg),
			}}
		} else {
			delete(r, "svg_outputs")
		}
		b, _ := json.Marshal(r)
		allRuns[i] = b
	}
	doc["runs"] = allRuns
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	// Wrap with whitespace and inject scientific notation & escaped key.
	raw = append([]byte(" \t\r\n "), raw...)
	raw = append(raw, []byte("\n\t ")...)
	raw = bytes.Replace(raw, []byte(`"run_id":"run-rt-0"`), []byte(`"run_\u0069d":"run-rt-0"`), 1)
	raw = bytes.Replace(raw, []byte(`"requests_per_second":0.25`), []byte(`"requests_per_second":2.5e-1`), 1)

	got, err := ParseStudioReport(raw)
	if err != nil {
		t.Fatalf("ParseStudioReport failed: %v", err)
	}
	var want StudioReport
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseStudioReport != json.Unmarshal:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestParseStudioReportStringEscapesAndSurrogates(t *testing.T) {
	validEscapes := []string{
		`\"\\\/\b\f\n\r\t`,
		`\u003csvg\u003e\u0026\u0000`,
		`\u4e2d\u6587`,
		`\uD83D\uDE00`,         // valid surrogate pair 😀
		`\uD83D`,               // lone high surrogate -> U+FFFD
		`\uDE00`,               // lone low surrogate -> U+FFFD
		`\uD83D\u0041`,         // high surrogate followed by ASCII escape -> U+FFFD + A
		`\uD83D\uD83D\uDE00`,   // high + valid pair -> U+FFFD + 😀
		"raw\x7fdel",           // 0x7f DEL allowed unescaped
	}
	for _, esc := range validEscapes {
		raw := bytes.Replace(studioReportFixture, []byte(`"Fixture Model Q4"`), []byte(`"`+esc+`"`), 1)
		got, err := ParseStudioReport(raw)
		if err != nil {
			t.Fatalf("valid escape %q rejected: %v", esc, err)
		}
		var want StudioReport
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatalf("json.Unmarshal failed on %q: %v", esc, err)
		}
		if got.Runs[0].Profile.Title == nil || *got.Runs[0].Profile.Title != *want.Runs[0].Profile.Title {
			t.Fatalf("escape %q mismatch: got=%q want=%q", esc, *got.Runs[0].Profile.Title, *want.Runs[0].Profile.Title)
		}
	}

	invalidEscapes := []string{
		`\'`,
		`\a`,
		`\x20`,
		`\u123`,
		`\u123G`,
		`\uD800\uZZZZ`,
		"raw\nnewline",
		"raw\ttab",
		"raw\x00nul",
		"raw\x1fctrl",
	}
	for _, bad := range invalidEscapes {
		raw := bytes.Replace(studioReportFixture, []byte(`"Fixture Model Q4"`), []byte(`"`+bad+`"`), 1)
		if _, err := ParseStudioReport(raw); err == nil {
			t.Fatalf("invalid escape %q was accepted", bad)
		}
	}
}

func TestParseStudioReportDuplicateKeysAllLevels(t *testing.T) {
	base := studioDocumentWithSections(t)
	cases := map[string]struct {
		target      string
		replacement string
	}{
		"root kind":        {`"kind":"studio-report.v1"`, `"kind":"studio-report.v1","kind":"studio-report.v1"`},
		"run model":        {`"model":"fixture-model"`, `"model":"fixture-model","model":"fixture-model"`},
		"escaped run_id":   {`"run_id":"fixture-run"`, `"run_id":"fixture-run","run_\u0069d":"fixture-run"`},
		"facets label":     {`"bundle_label":"zh-core · 1.0"`, `"bundle_label":"zh-core · 1.0","bundle_label":"zh-core · 1.0"`},
		"profile title":    {`"title":"Fixture Model Q4"`, `"title":"Fixture Model Q4","title":"Fixture Model Q4"`},
		"engine adapter":   {`"adapter":"prism_llama_server_v1"`, `"adapter":"prism_llama_server_v1","adapter":"prism_llama_server_v1"`},
		"machine cpu":      {`"cpu":"Fixture CPU"`, `"cpu":"Fixture CPU","cpu":"Fixture CPU"`},
		"machine gpu":      {`"gpu":"NVIDIA GeForce RTX 4090"`, `"gpu":"NVIDIA GeForce RTX 4090","gpu":"NVIDIA GeForce RTX 4090"`},
		"summary stop":     {`"stop_reason":"plan_finished"`, `"stop_reason":"plan_finished","stop_reason":"plan_finished"`},
		"counts numerator": {`"numerator":2,`, `"numerator":2,"numerator":2,`},
		"quality complete": {`"complete":false`, `"complete":false,"complete":false`},
		"category id":      {`"id":"math"`, `"id":"math","id":"math"`},
		"latency max":      {`"max":1204`, `"max":1204,"max":1204`},
		"throughput rps":   {`"requests_per_second":0.25`, `"requests_per_second":0.25,"requests_per_second":0.25`},
		"throughput dec":   {`"decode_tokens_per_second":31.9`, `"decode_tokens_per_second":31.9,"decode_tokens_per_second":31.9`},
		"intervals count":  {`"interval_count":25`, `"interval_count":25,"interval_count":25`},
		"request case_id":  {`"case_id":"null-case"`, `"case_id":"null-case","case_id":"null-case"`},
		"svg status":       {`"status":"ok"`, `"status":"ok","status":"ok"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if !bytes.Contains(base, []byte(tc.target)) {
				t.Fatalf("base fixture missing target %q", tc.target)
			}
			raw := bytes.Replace(base, []byte(tc.target), []byte(tc.replacement), 1)
			_, err := ParseStudioReport(raw)
			if err == nil || !strings.Contains(err.Error(), "duplicate JSON key") {
				t.Fatalf("expected duplicate JSON key error, got %v", err)
			}
		})
	}
}

func TestParseStudioReportNumberAndTypeEdgeCases(t *testing.T) {
	// Exact float64 parity against encoding/json + strictShape.
	floatLiterals := []string{
		"0", "-0", "-0.0", "0.25", "120.5", "900.25", "1e2", "1.5e-2",
		"0.0000000000000001", "99999999999999.9", "0.0000000999999999999999",
		"123456789012345.6789", "0.00000000000000000000000", "1e-25", "1e-400", "1e20",
		"999999999999999", "6442450944",
	}
	for _, lit := range floatLiterals {
		s := studioJSONScanner{data: []byte(lit)}
		got, err := s.readFloat64()
		if err != nil {
			t.Fatalf("readFloat64(%q) unexpected err: %v", lit, err)
		}
		if s.pos != len(lit) {
			t.Fatalf("readFloat64(%q) did not consume full input: pos=%d", lit, s.pos)
		}
		var want float64
		if err := json.Unmarshal([]byte(lit), &want); err != nil {
			t.Fatalf("json.Unmarshal(%q) failed: %v", lit, err)
		}
		if math.Float64bits(got) != math.Float64bits(want) {
			t.Fatalf("readFloat64(%q) bits mismatch: got=%v (%x) want=%v (%x)", lit, got, math.Float64bits(got), want, math.Float64bits(want))
		}
	}

	invalidFloats := []string{"", "-", "-1", "-0.0001", "01", "-01", ".5", "1.", "1e", "1e+", "1e-", "+1", "1e309", "NaN", "Infinity", `"1"`}
	for _, lit := range invalidFloats {
		s := studioJSONScanner{data: []byte(lit)}
		if v, err := s.readFloat64(); err == nil && s.pos == len(lit) {
			t.Fatalf("readFloat64(%q) unexpectedly accepted: %v", lit, v)
		}
		if strictShape(json.RawMessage(lit), reflect.TypeOf(float64(0)), strictFlags{}) {
			t.Fatalf("strictShape unexpectedly accepted invalid float %q", lit)
		}
	}

	// Int64 edge cases.
	for _, tc := range []struct {
		lit  string
		pos  bool
		want int64
		ok   bool
	}{
		{"0", false, 0, true},
		{"-0", false, 0, true},
		{"0", true, 0, false},
		{"-0", true, 0, false},
		{"1", true, 1, true},
		{"9223372036854775807", false, math.MaxInt64, true},
		{"9223372036854775808", false, 0, false},
		{"-1", false, 0, false},
		{"01", false, 0, false},
		{"-01", false, 0, false},
		{"+1", false, 0, false},
		{"1.0", false, 0, false},
		{"1.5", false, 0, false},
		{"1e2", false, 0, false},
		{"-0.0", false, 0, false},
		{"-0e0", false, 0, false},
	} {
		s := studioJSONScanner{data: []byte(tc.lit)}
		got, err := s.readInt64(tc.pos)
		ok := err == nil && s.pos == len(tc.lit)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("readInt64(%q, pos=%v) = (%d, ok=%v), want (%d, ok=%v)", tc.lit, tc.pos, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseStudioReportStrictContractEdgeCases(t *testing.T) {
	base := studioDocumentWithSections(t)

	// Empty strings allowed on request prompt/response/reference_answer, null rejected on prompt.
	t.Run("request empty and nullable string rules", func(t *testing.T) {
		raw := studioPatch(t, studioReportFixture, []string{"runs", "0", "requests", "0", "prompt"}, json.RawMessage(`""`))
		raw = studioPatch(t, raw, []string{"runs", "0", "requests", "0", "response"}, json.RawMessage(`""`))
		raw = studioPatch(t, raw, []string{"runs", "0", "requests", "0", "reference_answer"}, json.RawMessage(`null`))
		rep, err := ParseStudioReport(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		r0 := rep.Runs[0].Requests[0]
		if r0.Prompt == nil || *r0.Prompt != "" || r0.Response == nil || *r0.Response != "" || r0.ReferenceAnswer != nil {
			t.Fatalf("unexpected request fields: %+v", r0)
		}
		badNullPrompt := studioPatch(t, studioReportFixture, []string{"runs", "0", "requests", "0", "prompt"}, json.RawMessage(`null`))
		if _, err := ParseStudioReport(badNullPrompt); err == nil {
			t.Fatal("null prompt was accepted")
		}
	})

	// Empty categories and requests slices produce non-nil empty slices.
	t.Run("empty categories and requests", func(t *testing.T) {
		raw := studioPatch(t, studioReportFixture, []string{"runs", "0", "requests"}, json.RawMessage(`[]`))
		raw = studioPatch(t, raw, []string{"runs", "0", "dashboard", "categories"}, json.RawMessage(`[]`))
		raw = studioPatch(t, raw, []string{"runs", "0", "dashboard", "quality"}, json.RawMessage(`{"numerator":0,"denominator":0,"excluded":0,"complete":true,"reason":null}`))
		raw = studioPatch(t, raw, []string{"runs", "0", "dashboard", "latency"}, json.RawMessage(`{"sample_count":0,"excluded":0,"min":null,"p50":null,"p95":null,"max":null}`))
		rep, err := ParseStudioReport(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rep.Runs[0].Requests == nil || rep.Runs[0].Dashboard.Categories == nil {
			t.Fatal("expected non-nil empty slices for []")
		}
	})

	// Decode tokens per second pair rule.
	t.Run("decode_tokens_per_second pair rule", func(t *testing.T) {
		bothOmitted := studioPatch(t, base, []string{"runs", "0", "dashboard", "throughput"}, json.RawMessage(
			`{"requests_per_second":1,"requests_per_second_reason":null,"output_tokens_per_second":2,"output_tokens_per_second_reason":null,"goodput_per_second":1,"goodput_per_second_reason":null}`,
		))
		if _, err := ParseStudioReport(bothOmitted); err != nil {
			t.Fatalf("both omitted should pass, got: %v", err)
		}
		onlyValNull := studioPatch(t, base, []string{"runs", "0", "dashboard", "throughput"}, json.RawMessage(
			`{"requests_per_second":1,"requests_per_second_reason":null,"output_tokens_per_second":2,"output_tokens_per_second_reason":null,"goodput_per_second":1,"goodput_per_second_reason":null,"decode_tokens_per_second":null}`,
		))
		if _, err := ParseStudioReport(onlyValNull); err == nil || !strings.Contains(err.Error(), "decode speed and reason must appear together") {
			t.Fatalf("expected pair rule error, got: %v", err)
		}
		onlyReasonNull := studioPatch(t, base, []string{"runs", "0", "dashboard", "throughput"}, json.RawMessage(
			`{"requests_per_second":1,"requests_per_second_reason":null,"output_tokens_per_second":2,"output_tokens_per_second_reason":null,"goodput_per_second":1,"goodput_per_second_reason":null,"decode_tokens_per_second_reason":null}`,
		))
		if _, err := ParseStudioReport(onlyReasonNull); err == nil || !strings.Contains(err.Error(), "decode speed and reason must appear together") {
			t.Fatalf("expected pair rule error, got: %v", err)
		}
	})

	// Root & syntax errors.
	for name, raw := range map[string]struct {
		data    []byte
		wantErr string
	}{
		"empty":          {[]byte("   "), "stdout must be one JSON object"},
		"array root":     {[]byte("[]"), "stdout must be one JSON object"},
		"null root":      {[]byte("null"), "stdout must be one JSON object"},
		"trailing comma": {bytes.Replace(studioReportFixture, []byte(`"path": "/synthetic/run"`), []byte(`"path": "/synthetic/run",`), 1), "invalid studio report"},
		"array trailing": {bytes.Replace(studioReportFixture, []byte(`"latency_ms": 1204}`), []byte(`"latency_ms": 1204},`), 1), "invalid studio report"},
		"missing colon":  {bytes.Replace(studioReportFixture, []byte(`"kind":`), []byte(`"kind"`), 1), "invalid studio report"},
		"truncated":      {studioReportFixture[:len(studioReportFixture)/2], "invalid studio report"},
		"null counts":    {studioPatch(t, studioReportFixture, []string{"runs", "0", "summary", "completion_rate", "numerator"}, json.RawMessage("null")), "invalid studio report"},
		"null intervals": {studioPatch(t, base, []string{"runs", "0", "dashboard", "output_block_intervals"}, json.RawMessage("null")), "invalid studio report"},
		"empty runs":     {studioPatch(t, studioReportFixture, []string{"runs"}, json.RawMessage("[]")), "invalid studio report"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseStudioReport(raw.data)
			if err == nil || !strings.Contains(err.Error(), raw.wantErr) {
				t.Fatalf("expected error containing %q, got %v", raw.wantErr, err)
			}
		})
	}
}

func TestIsStudioIdentifierMatchesRegex(t *testing.T) {
	re := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	samples := []string{
		"", "a", "Z", "0", "9", "_", "-", ".", ":", "a_b.c:d-1",
		strings.Repeat("a", 128), strings.Repeat("a", 129),
		"a b", "a/b", "中文", "a\x00b", "1" + strings.Repeat("-_.:", 31),
	}
	for _, s := range samples {
		if got, want := isStudioIdentifier(s), re.MatchString(s); got != want {
			t.Fatalf("isStudioIdentifier(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestStrictJSONStructFieldCacheConcurrent(t *testing.T) {
	raw := []byte(`{"schema_version":3,"kind":"studio-report.v1","runs":[]}`)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				var rep StudioReport
				_ = decodeStrictShape(raw, &rep)
			}
		}()
	}
	wg.Wait()
	if fields := cachedStructFields(reflect.TypeOf(StudioReport{})); len(fields) != 3 {
		t.Fatalf("expected 3 cached fields for StudioReport, got %d", len(fields))
	}
}
