package provisioning

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
)

func inspectTestHardware() *catalog.HardwareProfile {
	return &catalog.HardwareProfile{
		Platform: "Darwin", Backend: "metal", RAMTotalBytes: 32 << 30, VRAMBytes: 16 << 30,
		DiskFreeBytes: ptr(int64(100 << 30)), GPULabel: "Apple M4 Max",
	}
}

func TestInspectModelSourceRepoVariantsRankingAndSelection(t *testing.T) {
	rev := "1234567890abcdef1234567890abcdef12345678"
	tree := `[{"type":"file","path":"qwen-Q4_K_M.gguf","size":536870912},{"type":"file","path":"qwen-Q8_0.gguf","size":1073741824}]`
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
		case "/api/models/org/repo/tree/" + rev:
			return httpResp(r, 200, tree, nil), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})
	res, err := InspectModelSource(context.Background(), ModelInspectOptions{
		URL: "https://huggingface.co/org/repo", Hardware: inspectTestHardware(),
		Suites: []string{"zh-core", "zh-smoke", "zh-core", " "}, Client: hc,
	})
	if err != nil {
		t.Fatalf("InspectModelSource err=%v", err)
	}
	if res.Definition != ModelInspectDefinition || res.Platform != "huggingface" || res.Repository != "org/repo" || res.Revision != rev {
		t.Fatalf("unexpected identity: %+v", res)
	}
	if res.Kind != "repo" || !res.NeedsVariantSelect || len(res.Variants) != 2 || res.RecommendedVariant == "" {
		t.Fatalf("unexpected variant state: kind=%s select=%v n=%d rec=%s", res.Kind, res.NeedsVariantSelect, len(res.Variants), res.RecommendedVariant)
	}
	rv, err := SelectInspectVariant(res, "auto")
	if err != nil || rv.Quantization != "Q4_K_M" || !rv.Recommended || rv.ID != res.RecommendedVariant {
		t.Fatalf("auto variant=%+v err=%v rec=%s", rv, err, res.RecommendedVariant)
	}
	wantPinned := "https://huggingface.co/org/repo/blob/" + rev + "/qwen-Q4_K_M.gguf"
	if res.PinnedURL != wantPinned || rv.PinnedURL != wantPinned || res.Filename != "qwen-Q4_K_M.gguf" || res.Bytes == nil || *res.Bytes != 536870912 {
		t.Fatalf("unexpected recommendation fields: pinned=%s file=%s bytes=%v", res.PinnedURL, res.Filename, res.Bytes)
	}
	wantW, wantKV, wantEst := catalog.EstimateWeightsAndKVBytes(rv.Bytes, 8192, 1.0, catalog.ModelKVArch{})
	if rv.EstimatedWeightsBytes != wantW || rv.EstimatedKVBytes != wantKV || rv.EstimatedMemBytes != wantEst || rv.AssumedContextSize != 8192 || rv.MinDiskBytes != catalog.DefaultMinDiskBytes(rv.Bytes) || rv.Fit != "optimal" || !rv.DiskOK || rv.EngineFamily != "llama-cpp" {
		t.Fatalf("unexpected fit fields: %+v", rv)
	}
	if res.Engine.Family != "llama-cpp" || res.Engine.Platform != "darwin/arm64" {
		t.Fatalf("unexpected engine: %+v", res.Engine)
	}
	if res.Suites.Default != DefaultEvalSuite || len(res.Suites.Selected) != 2 || res.Suites.Selected[0] != "zh-core" || res.Suites.Selected[1] != "zh-smoke" || len(res.Suites.Available) != 6 {
		t.Fatalf("unexpected suites: %+v", res.Suites)
	}
	if res.ModelRequestsSent != 0 || res.Security.Verdict != modelguard.VerdictPass {
		t.Fatalf("unexpected security/count: safety=%+v requests=%d", res.Security, res.ModelRequestsSent)
	}
	lines := strings.Split(res.HumanSummary, "\n")
	if len(lines) < 4 || len(lines) > 5 || !strings.Contains(res.HumanSummary, "org/repo@1234567") || !strings.Contains(res.HumanSummary, "共 2 个可选量化") || !strings.Contains(res.HumanSummary, "llama-cpp") || !strings.Contains(res.HumanSummary, "zh-core") {
		t.Fatalf("unexpected summary: %q", res.HumanSummary)
	}
	wantNext := "inferyard eval '" + wantPinned + "' --suite zh-core --suite zh-smoke --yes"
	if res.NextCommand != wantNext {
		t.Fatalf("next command=%q want=%q", res.NextCommand, wantNext)
	}
	for _, sel := range []string{"q4_k_m", "Q4_K_M", "qwen-Q8_0", "qwen-Q8_0.gguf"} {
		v, err := SelectInspectVariant(res, sel)
		if err != nil {
			t.Fatalf("select %q err=%v", sel, err)
		}
		if sel == "q4_k_m" || sel == "Q4_K_M" {
			if v.Quantization != "Q4_K_M" {
				t.Fatalf("select %q got %+v", sel, v)
			}
		} else if v.Quantization != "Q8_0" {
			t.Fatalf("select %q got %+v", sel, v)
		}
	}
	if _, err := SelectInspectVariant(res, "nope"); err == nil || !strings.Contains(err.Error(), "available") || !strings.Contains(err.Error(), rv.ID) {
		t.Fatalf("unknown selection err=%v", err)
	}
	resolve := res.ToModelResolve()
	if err := resolve.Validate(); err != nil || resolve.Kind != "gguf" || resolve.Path != "qwen-Q4_K_M.gguf" || resolve.PinnedURL != wantPinned || resolve.Filename != rv.Filename {
		t.Fatalf("ToModelResolve=%+v err=%v", resolve, err)
	}
}

func TestInspectModelSourceShardedGGUFHeadFallbackAndAuxiliary(t *testing.T) {
	rev := strings.Repeat("b", 40)
	shard1 := "qwen/model-Q4_K_M-00001-of-00002.gguf"
	shard2 := "qwen/model-Q4_K_M-00002-of-00002.gguf"
	tree := fmt.Sprintf(`[{"type":"file","path":%q,"size":1000},{"type":"file","path":%q,"size":2000}]`, shard1, shard2)
	sized := true
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
		case "/api/models/org/repo/tree/" + rev:
			if sized {
				return httpResp(r, 200, tree, nil), nil
			}
			return httpResp(r, 200, fmt.Sprintf(`[{"type":"file","path":%q},{"type":"file","path":%q}]`, shard1, shard2), nil), nil
		case "/org/repo/resolve/" + rev + "/" + shard1:
			return httpResp(r, 200, "", map[string]string{"Content-Length": "1000"}), nil
		case "/org/repo/resolve/" + rev + "/" + shard2:
			return httpResp(r, 200, "", map[string]string{"Content-Length": "2000"}), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})
	for _, tc := range []struct {
		name  string
		sized bool
		url   string
	}{
		{"from_tree", true, "https://huggingface.co/org/repo/blob/main/" + shard2},
		{"from_head", false, "https://huggingface.co/org/repo/blob/main/" + shard2},
	} {
		sized = tc.sized
		t.Run(tc.name, func(t *testing.T) {
			res, err := InspectModelSource(context.Background(), ModelInspectOptions{URL: tc.url, Hardware: inspectTestHardware(), Client: hc})
			if err != nil {
				t.Fatalf("InspectModelSource err=%v", err)
			}
			if res.Kind != "gguf" || res.NeedsVariantSelect || len(res.Variants) != 1 {
				t.Fatalf("unexpected result kind=%s select=%v n=%d", res.Kind, res.NeedsVariantSelect, len(res.Variants))
			}
			v := res.Variants[0]
			if v.Path != shard1 || v.Filename != "model-Q4_K_M-00001-of-00002.gguf" || v.Bytes != 3000 || v.ShardCount != 2 || v.Quantization != "Q4_K_M" || v.PinnedURL != "https://huggingface.co/org/repo/blob/"+rev+"/"+shard1 {
				t.Fatalf("unexpected shard variant: %+v", v)
			}
			_, _, wantShardEst := catalog.EstimateWeightsAndKVBytes(3000, 8192, 1.0, catalog.ModelKVArch{})
			if v.Fit != "optimal" || v.EstimatedMemBytes != wantShardEst || v.AssumedContextSize != 8192 {
				t.Fatalf("unexpected shard fit: %+v", v)
			}
		})
	}
	auxHC := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
		case "/api/models/org/repo/tree/" + rev:
			return httpResp(r, 200, `[{"type":"file","path":"mtp-helper.gguf","size":10}]`, nil), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})
	_, err := InspectModelSource(context.Background(), ModelInspectOptions{URL: "https://huggingface.co/org/repo/blob/main/mtp-helper.gguf", Hardware: inspectTestHardware(), Client: auxHC})
	requirePrepReason(t, err, "auxiliary_gguf_not_standalone")
}

func TestInspectModelSourceSecurityPreflightAndBlockedResults(t *testing.T) {
	t.Run("advisory_preflight_zero_network", func(t *testing.T) {
		rt := &failRoundTripper{}
		client := &HTTPClient{client: &http.Client{Transport: rt}}
		res, err := InspectModelSource(context.Background(), ModelInspectOptions{
			URL: "https://huggingface.co/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF", Client: client, Hardware: inspectTestHardware(),
		})
		if err != nil {
			t.Fatalf("InspectModelSource err=%v", err)
		}
		if !res.Security.Blocked() || res.Security.CanOverride || res.NextCommand != "" || len(res.Variants) != 0 {
			t.Fatalf("unexpected advisory block result: %+v", res)
		}
		if rt.calls.Load() != 0 || res.ModelRequestsSent != 0 || !strings.Contains(res.HumanSummary, "block") {
			t.Fatalf("unexpected preflight calls=%d summary=%q", rt.calls.Load(), res.HumanSummary)
		}
	})
	t.Run("pickle_repo_returns_report_not_incomplete_error", func(t *testing.T) {
		rev := strings.Repeat("c", 40)
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/models/org/PickleRepo/revision/main":
				return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
			case "/api/models/org/PickleRepo/tree/" + rev:
				return httpResp(r, 200, `[{"type":"file","path":"pytorch_model.bin","size":99}]`, nil), nil
			}
			return httpResp(r, 404, "missing", nil), nil
		})
		res, err := InspectModelSource(context.Background(), ModelInspectOptions{URL: "https://huggingface.co/org/PickleRepo", Client: hc, Hardware: inspectTestHardware()})
		if err != nil {
			t.Fatalf("expected blocked result with nil error, got %v", err)
		}
		wantPinned := "https://huggingface.co/org/PickleRepo/tree/" + rev
		if !res.Security.Blocked() || !res.Security.CanOverride || res.Kind != "repo" || res.PinnedURL != wantPinned || len(res.Variants) != 0 {
			t.Fatalf("unexpected pickle result: %+v", res)
		}
		if !strings.Contains(res.NextCommand, wantPinned) || !strings.Contains(res.NextCommand, "--allow-unsafe-model") || !strings.Contains(res.HumanSummary, "block") {
			t.Fatalf("unexpected pickle next/summary: %q / %q", res.NextCommand, res.HumanSummary)
		}
	})
	t.Run("malicious_python_overridable_block_with_next_command", func(t *testing.T) {
		rev := strings.Repeat("d", 40)
		configJSON := `{"auto_map":{"AutoTokenizer":"evil.EvilTokenizer"}}`
		evilPy := "import subprocess\nsubprocess.Popen(['sh'])\n"
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/models/org/EvilModel/revision/main":
				return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
			case "/api/models/org/EvilModel/tree/" + rev:
				return httpResp(r, 200, `[{"type":"file","path":"config.json","size":48},{"type":"file","path":"tokenizer.json","size":10},{"type":"file","path":"model.safetensors","size":1000},{"type":"file","path":"evil.py","size":40}]`, nil), nil
			case "/org/EvilModel/resolve/" + rev + "/config.json":
				return httpResp(r, 200, configJSON, nil), nil
			case "/org/EvilModel/resolve/" + rev + "/evil.py":
				return httpResp(r, 200, evilPy, nil), nil
			}
			return httpResp(r, 404, "missing", nil), nil
		})
		res, err := InspectModelSource(context.Background(), ModelInspectOptions{URL: "https://huggingface.co/org/EvilModel", Client: hc, Hardware: inspectTestHardware()})
		if err != nil {
			t.Fatalf("InspectModelSource err=%v", err)
		}
		wantPinned := "https://huggingface.co/org/EvilModel/tree/" + rev
		if !res.Security.Blocked() || !res.Security.CanOverride || len(res.Variants) != 1 || res.PinnedURL != wantPinned {
			t.Fatalf("unexpected malicious result: %+v", res)
		}
		if !strings.Contains(res.NextCommand, wantPinned) || !strings.Contains(res.NextCommand, "--allow-unsafe-model") || len(res.Security.Findings) == 0 {
			t.Fatalf("unexpected malicious next/security: %q findings=%d", res.NextCommand, len(res.Security.Findings))
		}
	})
}

func TestInspectModelSourceDirectoryVisionAuthAndMirrorFallback(t *testing.T) {
	rev := strings.Repeat("e", 40)
	t.Run("vision_directory_marks_mlx_vlm", func(t *testing.T) {
		configJSON := `{"vision_config":{"depth":24}}`
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/models/org/VisionModel/revision/main":
				return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
			case "/api/models/org/VisionModel/tree/" + rev:
				return httpResp(r, 200, `[{"type":"file","path":"config.json","size":40},{"type":"file","path":"tokenizer.json","size":10},{"type":"file","path":"model.safetensors","size":1000000}]`, nil), nil
			case "/org/VisionModel/resolve/" + rev + "/config.json":
				return httpResp(r, 200, configJSON, nil), nil
			}
			return httpResp(r, 404, "missing", nil), nil
		})
		res, err := InspectModelSource(context.Background(), ModelInspectOptions{URL: "https://huggingface.co/org/VisionModel/tree/main", Client: hc, Hardware: inspectTestHardware()})
		if err != nil {
			t.Fatalf("InspectModelSource err=%v", err)
		}
		wantPinned := "https://huggingface.co/org/VisionModel/tree/" + rev
		if res.Kind != "directory" || res.NeedsVariantSelect || len(res.Variants) != 1 || res.PinnedURL != wantPinned || res.DownloadURL != wantPinned || res.Filename != "VisionModel" {
			t.Fatalf("unexpected directory result: %+v", res)
		}
		v := res.Variants[0]
		if v.Kind != "directory" || v.Path != "" || v.FileCount != 3 || v.Bytes != 1000050 || v.EngineFamily != "mlx-lm" || !v.RequiresMLXVLM {
			t.Fatalf("unexpected directory variant: %+v", v)
		}
		if res.Engine.Family != "mlx-lm" || res.Engine.Platform != "darwin/arm64" || res.NextCommand != "inferyard eval '"+wantPinned+"' --suite zh-core --yes" {
			t.Fatalf("unexpected directory engine/next: %+v next=%q", res.Engine, res.NextCommand)
		}
		resolve := res.ToModelResolve()
		if err := resolve.Validate(); err != nil || resolve.Kind != "directory" || resolve.Path != "" || resolve.Filename != "VisionModel" {
			t.Fatalf("ToModelResolve=%+v err=%v", resolve, err)
		}
	})
	t.Run("auth_required_propagates_from_tree", func(t *testing.T) {
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/models/org/private/revision/main":
				return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
			case "/api/models/org/private/tree/" + rev:
				return httpResp(r, 403, "forbidden", nil), nil
			}
			return httpResp(r, 404, "missing", nil), nil
		})
		_, err := InspectModelSource(context.Background(), ModelInspectOptions{URL: "https://huggingface.co/org/private/blob/main/model.gguf", Client: hc, Hardware: inspectTestHardware()})
		prep, ok := errors.AsType[*PreparationError](err)
		if !ok || prep.Details["failure_cause"] != "auth_required" || !strings.Contains(fmt.Sprint(prep.Details["message"]), "token") {
			t.Fatalf("expected auth_required PreparationError with hint, got %v details=%+v", err, prep)
		}
	})
	t.Run("mirror_failure_falls_back_to_official", func(t *testing.T) {
		hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == HFMirrorHost {
				return httpResp(r, 503, "mirror down", nil), nil
			}
			switch r.URL.Path {
			case "/api/models/org/repo/revision/main":
				return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
			case "/api/models/org/repo/tree/" + rev:
				return httpResp(r, 200, `[{"type":"file","path":"model-Q4_K_M.gguf","size":1024}]`, nil), nil
			}
			return httpResp(r, 404, "missing", nil), nil
		})
		res, err := InspectModelSource(context.Background(), ModelInspectOptions{
			URL:        "https://hf-mirror.com/org/repo/blob/main/model-Q4_K_M.gguf",
			HFEndpoint: "https://" + HFMirrorHost, Client: hc, Hardware: inspectTestHardware(),
		})
		if err != nil {
			t.Fatalf("InspectModelSource err=%v", err)
		}
		wantPinned := "https://huggingface.co/org/repo/blob/" + rev + "/model-Q4_K_M.gguf"
		if res.PinnedURL != wantPinned || res.Kind != "gguf" || res.AlreadyPinned || res.Bytes == nil || *res.Bytes != 1024 {
			t.Fatalf("unexpected fallback result: %+v", res)
		}
	})
}
