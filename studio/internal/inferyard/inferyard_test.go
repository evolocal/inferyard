package inferyard

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/contracts/jsonschema"
)

//go:embed testdata/studio-report.json
var studioReportFixture []byte

//go:embed testdata/agent_interaction_contract.json
var agentInteractionContractFixture []byte

func studioDoc(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func studioPatch(t *testing.T, raw json.RawMessage, path []string, value json.RawMessage) json.RawMessage {
	t.Helper()
	var rewrite func(json.RawMessage, []string) json.RawMessage
	rewrite = func(cur json.RawMessage, p []string) json.RawMessage {
		if len(p) == 0 {
			return value
		}
		if idx, err := strconv.Atoi(p[0]); err == nil {
			var items []json.RawMessage
			if err := json.Unmarshal(cur, &items); err != nil {
				t.Fatal(err)
			}
			items[idx] = rewrite(items[idx], p[1:])
			b, _ := json.Marshal(items)
			return b
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(cur, &obj); err != nil {
			t.Fatal(err)
		}
		if child := rewrite(obj[p[0]], p[1:]); child == nil {
			delete(obj, p[0])
		} else {
			obj[p[0]] = child
		}
		b, _ := json.Marshal(obj)
		return b
	}
	return rewrite(raw, path)
}

func studioFixtureWithSections(t *testing.T) json.RawMessage {
	t.Helper()
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`
	encSVG, _ := json.Marshal(svg)
	raw := studioPatch(t, studioReportFixture, []string{"runs", "0", "dashboard", "throughput"}, json.RawMessage(`{"requests_per_second":0.25,"requests_per_second_reason":null,"output_tokens_per_second":12.5,"output_tokens_per_second_reason":null,"goodput_per_second":0,"goodput_per_second_reason":null,"decode_tokens_per_second":31.9,"decode_tokens_per_second_reason":null}`))
	raw = studioPatch(t, raw, []string{"runs", "0", "dashboard", "output_block_intervals"}, json.RawMessage(`{"interval_count":25,"request_count":3,"min":0,"p50":120.5,"p95":400,"p95_reason":null,"max":900.25,"reason":null}`))
	raw = studioPatch(t, raw, []string{"runs", "0", "context_size"}, json.RawMessage("8192"))
	raw = studioPatch(t, raw, []string{"runs", "0", "profile", "engine", "family"}, json.RawMessage(`"mlx-lm"`))
	raw = studioPatch(t, raw, []string{"runs", "0", "profile", "machine", "gpu"}, json.RawMessage(`"NVIDIA RTX 4090"`))
	svgList, _ := json.Marshal([]map[string]any{{"case_id": "svg-01", "prompt": "p", "status": "ok", "svg": json.RawMessage(encSVG), "bytes": len(svg)}})
	return studioPatch(t, raw, []string{"runs", "0", "svg_outputs"}, svgList)
}

func TestParseStudioReportAndSchemaParity(t *testing.T) {
	rep, err := ParseStudioReport(studioReportFixture)
	if err != nil || len(rep.Runs) != 1 || rep.Runs[0].Source.RunID != "fixture-run" {
		t.Fatalf("ParseStudioReport(fixture) = (%+v, %v)", rep, err)
	}
	withSections := studioFixtureWithSections(t)
	if _, err := ParseStudioReport(withSections); err != nil {
		t.Fatalf("ParseStudioReport(sections) failed: %v", err)
	}

	badInputs := map[string]struct {
		raw  []byte
		want string
	}{
		"dup key":      {bytes.Replace(studioReportFixture, []byte(`"kind":"studio-report.v1"`), []byte(`"kind":"studio-report.v1","kind":"studio-report.v1"`), 1), "duplicate JSON key"},
		"invalid utf8": {bytes.Replace(studioReportFixture, []byte("fixture-model"), append([]byte("bad-"), 0xff, 0xfe), 1), "invalid UTF-8"},
		"trailing":     {append(bytes.Clone(studioReportFixture), []byte(" 42")...), "trailing JSON"},
		"non object":   {[]byte("[]"), "stdout must be one JSON object"},
		"decode pair":  {studioPatch(t, withSections, []string{"runs", "0", "dashboard", "throughput", "decode_tokens_per_second_reason"}, nil), "decode speed and reason"},
		"bad backend":  {studioPatch(t, studioReportFixture, []string{"runs", "0", "profile", "engine", "backend"}, json.RawMessage(`"gpu"`)), "backend"},
		"bad quality":  {studioPatch(t, studioReportFixture, []string{"runs", "0", "dashboard", "quality", "numerator"}, json.RawMessage("2")), "sum of category"},
		"bad latency":  {studioPatch(t, studioReportFixture, []string{"runs", "0", "dashboard", "latency", "min"}, json.RawMessage("5000")), "ordered"},
		"bad mem pair": {studioPatch(t, studioReportFixture, []string{"runs", "0", "dashboard", "sampled_peak_rss_reason"}, json.RawMessage("null")), "resource reason"},
	}
	if !bytes.Contains(badInputs["dup key"].raw, []byte(`"kind":"studio-report.v1","kind"`)) {
		badInputs["dup key"] = struct {
			raw  []byte
			want string
		}{bytes.Replace(studioReportFixture, []byte(`"schema_version": 3,`), []byte(`"schema_version": 3, "schema_version": 3,`), 1), "duplicate JSON key"}
	}
	for name, tc := range badInputs {
		if _, err := ParseStudioReport(tc.raw); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: expected error containing %q, got %v", name, tc.want, err)
		}
	}

	rawSchema, err := os.ReadFile("../../../schemas/studio_report.schema.json")
	if err != nil {
		return
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(rawSchema))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("s.json", doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile("s.json")
	if err != nil {
		t.Fatal(err)
	}
	dash := func(k ...string) []string { return append([]string{"runs", "0", "dashboard"}, k...) }
	probes := []struct {
		name     string
		path     []string
		val      json.RawMessage
		sections bool
	}{
		{"unknown run field", []string{"runs", "0", "extra"}, json.RawMessage("1"), false},
		{"zero context_size", []string{"runs", "0", "context_size"}, json.RawMessage("0"), true},
		{"null context_size", []string{"runs", "0", "context_size"}, json.RawMessage("null"), true},
		{"null family", []string{"runs", "0", "profile", "engine", "family"}, json.RawMessage("null"), true},
		{"null gpu", []string{"runs", "0", "profile", "machine", "gpu"}, json.RawMessage("null"), true},
		{"fractional interval", dash("output_block_intervals", "interval_count"), json.RawMessage("1.5"), true},
		{"null throughput", dash("throughput"), json.RawMessage("null"), false},
		{"empty svg outputs", []string{"runs", "0", "svg_outputs"}, json.RawMessage("[]"), false},
		{"null prompt", []string{"runs", "0", "requests", "0", "prompt"}, json.RawMessage("null"), false},
		{"memory_override true", []string{"runs", "0", "memory_override"}, json.RawMessage("true"), false},
		{"memory_override false", []string{"runs", "0", "memory_override"}, json.RawMessage("false"), false},
		{"memory_override invalid", []string{"runs", "0", "memory_override"}, json.RawMessage(`"yes"`), false},
	}
	for _, p := range probes {
		base := studioReportFixture
		if p.sections {
			base = withSections
		}
		patched := studioPatch(t, base, p.path, p.val)
		sErr := schema.Validate(studioDoc(t, patched))
		parsed, pErr := ParseStudioReport(patched)
		if (sErr == nil) != (pErr == nil) {
			t.Fatalf("schema parity mismatch on %s: schema=%v parser=%v", p.name, sErr, pErr)
		}
		if p.name == "memory_override true" && (pErr != nil || !parsed.Runs[0].MemoryOverride) {
			t.Fatalf("expected memory_override=true preserved, got parsed=%+v err=%v", parsed.Runs[0].MemoryOverride, pErr)
		}
	}

	variant := ModelInspectVariant{
		ID: "q4", Label: "Q4_K_M", Kind: "gguf", Filename: "m.gguf", Path: "m.gguf",
		Bytes: 4 << 30, EstimatedMemBytes: 6 << 30, EstimatedWeightsBytes: 5 << 30, EstimatedKVBytes: 1 << 30, AssumedContextSize: 8192,
	}
	rawVariant, mErr := json.Marshal(variant)
	if mErr != nil {
		t.Fatalf("marshal ModelInspectVariant: %v", mErr)
	}
	var decodedVariant ModelInspectVariant
	if uErr := json.Unmarshal(rawVariant, &decodedVariant); uErr != nil {
		t.Fatalf("unmarshal ModelInspectVariant: %v", uErr)
	}
	if decodedVariant.EstimatedWeightsBytes != 5<<30 || decodedVariant.EstimatedKVBytes != 1<<30 || decodedVariant.AssumedContextSize != 8192 {
		t.Fatalf("ModelInspectVariant memory breakdown mismatch: %+v", decodedVariant)
	}
}

func TestParseAssetScanAndContracts(t *testing.T) {
	validScan := []byte(`{"definition":"asset-scan.v1","models":[{"path":"/m.gguf","name":"M","format":"gguf","size_bytes":1024,"architecture":"qwen3","context_length":32768,"block_count":64,"head_count_kv":8,"head_dim":128,"kv_elements_per_token":131072,"available":true,"reason":null}],"engines":[],"model_requests_sent":0}`)
	scan, err := ParseAssetScan(validScan)
	if err != nil || len(scan.Models) != 1 || *scan.Models[0].BlockCount != 64 {
		t.Fatalf("ParseAssetScan valid failed: (%+v, %v)", scan, err)
	}
	badScan := bytes.Replace(validScan, []byte(`"block_count":64`), []byte(`"block_count":0`), 1)
	if _, err := ParseAssetScan(badScan); err == nil {
		t.Fatal("expected ParseAssetScan to reject block_count=0")
	}
	secScan := []byte(`{"definition":"asset-scan.v1","models":[{"path":"/m.gguf","name":"M","format":"gguf","size_bytes":1024,"architecture":"qwen3","context_length":32768,"available":true,"reason":null,"security":{"verdict":"warn","target":"/m.gguf","model_name":"M","format":"gguf","can_override":true,"findings":[{"code":"untrusted_template","severity":"warn","subject":"tokenizer.chat_template","title":"Untrusted template","message":"Template hash not pinned","details":{"template_sha256":"abc123","nested":{"ok":true},"tags":["a"]}}]}}],"engines":[],"model_requests_sent":0}`)
	parsedSec, err := ParseAssetScan(secScan)
	if err != nil || len(parsedSec.Models) != 1 || parsedSec.Models[0].Security == nil || len(parsedSec.Models[0].Security.Findings) != 1 || parsedSec.Models[0].Security.Findings[0].Details["template_sha256"] != "abc123" {
		t.Fatalf("ParseAssetScan with security report failed: (%+v, %v)", parsedSec, err)
	}

	if CanonicalBundleName("zh-core-v3") != DefaultBundleCore || CanonicalBundleName("zh-smoke-v3") != "zh-smoke" || CanonicalBundleName("zh-core-v2") != "zh-core-v2" {
		t.Fatal("CanonicalBundleName mismatch")
	}
	if args, err := SplitCommand(`inferyard run --name "a b"`); err != nil || len(args) != 3 || args[2] != "a b" {
		t.Fatalf("SplitCommand unexpected: (%v, %v)", args, err)
	}
	if _, err := SplitCommand(`inferyard run; rm -rf /`); err == nil {
		t.Fatal("SplitCommand must reject shell metacharacters")
	}
	if got := ResolveLocalizedText(json.RawMessage(`{"zh":"中文","en":"English"}`), "zh"); got != "中文" {
		t.Fatalf("ResolveLocalizedText got %q", got)
	}
	for range 20 {
		if got := ResolveLocalizedText(json.RawMessage(`{"ja":"日本語","fr":"Français","de":"Deutsch"}`), "es"); got != "Deutsch" {
			t.Fatalf("ResolveLocalizedText fallback not deterministic: got %q, want Deutsch", got)
		}
	}
	if !ValidAgentContextTier(AgentInteractionTier128K) || !ValidAgentContextTier(AgentInteractionTier200K) || !ValidAgentContextTier(AgentInteractionTier256K) || ValidAgentContextTier(65536) {
		t.Fatal("ValidAgentContextTier mismatch")
	}

	extCat := studioPatch(t, studioReportFixture, []string{"runs", "0", "dashboard", "categories", "0", "id"}, json.RawMessage(`"custom_eval_1"`))
	if rep, err := ParseStudioReport(extCat); err != nil || rep.Runs[0].Dashboard.Categories[0].ID != "custom_eval_1" {
		t.Fatalf("ParseStudioReport rejected valid extension category ID: rep=%+v err=%v", rep, err)
	}
	for _, badCat := range []string{`"BAD-CAT"`, `"1cat"`, `""`} {
		badRep := studioPatch(t, studioReportFixture, []string{"runs", "0", "dashboard", "categories", "0", "id"}, json.RawMessage(badCat))
		if _, err := ParseStudioReport(badRep); err == nil {
			t.Fatalf("ParseStudioReport accepted invalid category ID %s", badCat)
		}
	}
}

func TestParseAgentInteractionResultAndSchemaParity(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name     string          `json:"name"`
			Valid    bool            `json:"valid"`
			Document json.RawMessage `json:"document"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(agentInteractionContractFixture, &fixture); err != nil {
		t.Fatalf("unmarshal contract fixture: %v", err)
	}
	if len(fixture.Cases) < 3 {
		t.Fatalf("expected contract cases, got %d", len(fixture.Cases))
	}

	var schema *jsonschema.Schema
	if rawSchema, err := os.ReadFile("../../../schemas/agent_interaction_result.schema.json"); err == nil {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(rawSchema))
		if err != nil {
			t.Fatal(err)
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource("agent_interaction_result.schema.json", doc); err != nil {
			t.Fatal(err)
		}
		schema, err = c.Compile("agent_interaction_result.schema.json")
		if err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range fixture.Cases {
		res, pErr := ParseAgentInteractionResult(tc.Document)
		if (pErr == nil) != tc.Valid {
			t.Fatalf("case %s: ParseAgentInteractionResult err=%v wantValid=%v", tc.Name, pErr, tc.Valid)
		}
		if schema != nil {
			sErr := schema.Validate(studioDoc(t, tc.Document))
			if (sErr == nil) != tc.Valid {
				t.Fatalf("case %s: schema validate err=%v wantValid=%v", tc.Name, sErr, tc.Valid)
			}
			if tc.Valid {
				roundtrip, mErr := json.Marshal(res)
				if mErr != nil {
					t.Fatalf("case %s: marshal roundtrip: %v", tc.Name, mErr)
				}
				if rtErr := schema.Validate(studioDoc(t, roundtrip)); rtErr != nil {
					t.Fatalf("case %s: roundtrip schema failed: %v", tc.Name, rtErr)
				}
			}
		}
	}
}
