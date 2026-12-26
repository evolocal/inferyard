package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
)

const (
	testHFRev = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testMSRev = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func mockJSONResponse(status int, body any, hdrs map[string]string) *http.Response {
	raw, _ := json.Marshal(body)
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	for k, v := range hdrs {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(raw))}
}

func makeEmptyModelsDir(t *testing.T) string {
	t.Helper()
	modelsDir := filepath.Join(t.TempDir(), "models")
	if err := os.MkdirAll(filepath.Join(modelsDir, "evidence"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(modelsDir, "catalog.json"), map[string]any{
		"schema_version": 1, "definition": "model-catalog.v1", "models": []any{},
	})
	return modelsDir
}

func TestBuildResolveHTTPClientHFMirrorProxyBypass(t *testing.T) {
	const proxyOrigin = "http://127.0.0.1:7890"
	probeReq, _ := http.NewRequest(http.MethodGet, "https://hf-mirror.com/api/models/org/repo", nil)

	for _, mirrorBase := range []string{"https://hf-mirror.com", "https://mirror.corp.example:8443/hf"} {
		client, err := buildResolveHTTPClient(ModelResolveRequest{ProxyOrigin: proxyOrigin}, "huggingface", mirrorBase)
		if err != nil {
			t.Fatalf("buildResolveHTTPClient(%q): %v", mirrorBase, err)
		}
		if tr, ok := client.Transport.(*http.Transport); !ok || tr == nil || tr.Proxy != nil {
			t.Fatalf("expected Proxy == nil for HF mirror %q, got %#v", mirrorBase, client.Transport)
		}
	}
	for _, tc := range []struct{ plat, base string }{
		{"huggingface", "https://huggingface.co"},
		{"huggingface", "https://hf.co"},
		{"modelscope", "https://modelscope.cn"},
	} {
		client, err := buildResolveHTTPClient(ModelResolveRequest{ProxyOrigin: proxyOrigin}, tc.plat, tc.base)
		if err != nil {
			t.Fatalf("buildResolveHTTPClient(%s, %s): %v", tc.plat, tc.base, err)
		}
		tr, _ := client.Transport.(*http.Transport)
		if tr == nil || tr.Proxy == nil {
			t.Fatalf("expected proxy Transport for %s %s", tc.plat, tc.base)
		}
		if got, err := tr.Proxy(probeReq); err != nil || got == nil || got.String() != proxyOrigin {
			t.Fatalf("%s proxy = %v (err=%v), want %s", tc.base, got, err, proxyOrigin)
		}
	}
	var pe *CurationPreparationError
	if _, err := buildResolveHTTPClient(ModelResolveRequest{ProxyOrigin: "http://user:pass@127.0.0.1:7890"}, "huggingface", "https://hf-mirror.com"); !errors.As(err, &pe) || pe.Reason != "invalid_proxy_origin" {
		t.Fatalf("expected invalid_proxy_origin, got %v", err)
	}
}

func TestCurationMirrorURLAndDirectoryProbe(t *testing.T) {
	if got := BuildModelScopeMirrorURL(map[string]any{"platform": "huggingface", "repository": "unsloth/Demo-GGUF", "path": "Q4/Demo.gguf"}); got != "https://modelscope.cn/models/unsloth/Demo-GGUF/resolve/master/Q4/Demo.gguf" {
		t.Fatalf("file mirror url = %q", got)
	}
	if got := BuildModelScopeMirrorURL(map[string]any{"platform": "huggingface", "repository": "mlx/Demo", "kind": "directory"}); got != "https://modelscope.cn/models/mlx/Demo" {
		t.Fatalf("dir mirror url = %q", got)
	}
	if got := BuildModelScopeMirrorURL(map[string]any{"platform": "huggingface", "repository": "unsloth/Demo-GGUF", "path": "Q4/Demo.gguf"}, "https://ms-mirror.example/"); got != "https://ms-mirror.example/models/unsloth/Demo-GGUF/resolve/master/Q4/Demo.gguf" {
		t.Fatalf("override file mirror url = %q", got)
	}
	if got := BuildModelScopeMirrorURL(map[string]any{"platform": "huggingface", "repository": "mlx/Demo", "kind": "directory"}, "http://127.0.0.1:9999/ms"); got != "http://127.0.0.1:9999/ms/models/mlx/Demo" {
		t.Fatalf("override dir mirror url = %q", got)
	}

	hfFiles := []any{
		map[string]any{"type": "file", "path": "config.json", "size": 120},
		map[string]any{"type": "file", "path": "tokenizer.model", "size": 5000},
		map[string]any{"type": "file", "path": "__init__.py", "size": 0},
		map[string]any{"type": "file", "path": "model-00001.safetensors", "size": 10000},
	}
	msFiles := []any{
		map[string]any{"Type": "blob", "Path": "config.json", "Size": 120, "Revision": testMSRev},
		map[string]any{"Type": "blob", "Path": "tokenizer.model", "Size": 5000, "Revision": testMSRev},
		map[string]any{"Type": "blob", "Path": "__init__.py", "Size": 0, "Revision": testMSRev},
		map[string]any{"Type": "blob", "Path": "model-00001.safetensors", "Size": 10000, "Revision": testMSRev},
	}
	hfPaginated, ms503, sawMSAuth := false, false, false
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		u := req.URL.String()
		if req.URL.Host == "modelscope.cn" && req.Header.Get("Authorization") != "" {
			sawMSAuth = true
		}
		switch {
		case req.URL.Host == "huggingface.co" && strings.Contains(u, "/revision/"):
			return mockJSONResponse(200, map[string]any{"sha": testHFRev}, nil), nil
		case req.URL.Host == "huggingface.co" && strings.Contains(u, "/tree/"):
			var h map[string]string
			if hfPaginated {
				h = map[string]string{"Link": `<https://huggingface.co/next>; rel="next"`}
			}
			return mockJSONResponse(200, hfFiles, h), nil
		case req.URL.Host == "modelscope.cn" && strings.Contains(u, "Revision=master"):
			return mockJSONResponse(200, map[string]any{"Code": 200, "Success": true, "Data": map[string]any{"Files": msFiles}}, nil), nil
		case req.URL.Host == "modelscope.cn" && strings.Contains(u, "Revision="+testMSRev):
			if ms503 {
				return mockJSONResponse(503, map[string]any{"error": "unavailable"}, nil), nil
			}
			return mockJSONResponse(200, map[string]any{"Code": 200, "Success": true, "Data": map[string]any{"Files": msFiles}}, nil), nil
		default:
			return mockJSONResponse(404, map[string]any{}, nil), nil
		}
	})}

	t.Setenv("TEST_HF_TOK", "hf_secret_token")
	hfOK, err := ResolveModelURL(context.Background(), ModelResolveRequest{
		URL: "https://huggingface.co/org/repo", Kind: "directory", TokenEnv: "TEST_HF_TOK", HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("ResolveModelURL(hf dir): %v", err)
	}
	if assets, _ := hfOK["directory_assets"].(map[string]int64); assets["__init__.py"] != 0 || len(assets) != 4 {
		t.Fatalf("unexpected directory_assets: %#v", hfOK["directory_assets"])
	}
	mirror, rep, err := ProbeModelScopeMirror(context.Background(), hfOK, MirrorProbeOptions{HTTPClient: client})
	if err != nil || mirror == nil || rep["status"] != "matched" || sawMSAuth {
		t.Fatalf("probe matched failed: mirror=%v rep=%#v err=%v sawMSAuth=%v", mirror, rep, err, sawMSAuth)
	}

	hfPaginated = true
	hfPaged, err := ResolveModelURL(context.Background(), ModelResolveRequest{URL: "https://huggingface.co/org/repo", Kind: "directory", HTTPClient: client})
	if err != nil || hfPaged["directory_assets"] != nil {
		t.Fatalf("paginated tree should clear directory_assets: %#v err=%v", hfPaged["directory_assets"], err)
	}
	if _, rep, err := ProbeModelScopeMirror(context.Background(), hfPaged, MirrorProbeOptions{HTTPClient: client}); err != nil || rep["status"] != "assets_unverified" {
		t.Fatalf("expected assets_unverified, got %#v err=%v", rep, err)
	}

	hfPaginated, ms503 = false, true
	if _, rep, err := ProbeModelScopeMirror(context.Background(), hfOK, MirrorProbeOptions{HTTPClient: client}); err != nil || rep["status"] != "probe_failed" {
		t.Fatalf("expected probe_failed on 503, got %#v err=%v", rep, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ResolveModelURL(ctx, ModelResolveRequest{URL: "https://huggingface.co/org/repo", Kind: "directory", HTTPClient: client}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestCatalogAddEndToEnd(t *testing.T) {
	modelsDir := makeEmptyModelsDir(t)
	hfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/revision/main") {
			_, _ = w.Write([]byte(`{"sha":"` + testHFRev + `"}`))
			return
		}
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/resolve/"+testHFRev+"/Demo-Q4_K_M.gguf") {
			w.Header().Set("Content-Length", "2500000000")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer hfSrv.Close()
	msSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/repo/files") {
			_, _ = w.Write([]byte(`{"Code":200,"Success":true,"Data":{"Files":[{"Path":"Demo-Q4_K_M.gguf","Revision":"` + testMSRev + `"}]}}`))
			return
		}
		if r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/repo") {
			w.Header().Set("Content-Length", "2500000000")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer msSrv.Close()

	hfURL := "https://huggingface.co/unsloth/Demo-GGUF/blob/main/Demo-Q4_K_M.gguf"
	res, err := AddCatalogEntry(context.Background(), hfURL, "demo-7b", modelsDir, CatalogAddOptions{
		ArtifactID: "model-demo-7b-q4km", Quantization: "Q4_K_M", HFEndpoint: hfSrv.URL, ModelScopeEndpoint: msSrv.URL,
	})
	if err != nil || res.Status != "added" || res.MirrorProbe["status"] != "matched" || res.PreferredSource.Platform != "modelscope" {
		t.Fatalf("AddCatalogEntry(auto-probe): res=%+v err=%v", res, err)
	}
	if !strings.HasPrefix(res.PreferredSource.DownloadURL, msSrv.URL+"/api/v1/models/") {
		t.Fatalf("PreferredSource.DownloadURL bypassed ModelScopeEndpoint: got %q, want prefix %q", res.PreferredSource.DownloadURL, msSrv.URL)
	}
	if checked := asString(res.MirrorProbe["checked_url"]); !strings.HasPrefix(checked, msSrv.URL+"/models/") {
		t.Fatalf("MirrorProbe.checked_url bypassed ModelScopeEndpoint: got %q, want prefix %q", checked, msSrv.URL)
	}
	if _, err := AddCatalogEntry(context.Background(), hfURL, "demo-vllm-mac", modelsDir, CatalogAddOptions{
		ArtifactID: "model-demo-vllm-mac", Engine: "vllm-metal", NoMirrorProbe: true, HFEndpoint: hfSrv.URL,
	}); err != nil {
		t.Fatalf("AddCatalogEntry(vllm-metal): %v", err)
	}
	if ver, err := VerifyModelsDir(modelsDir); err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir after add: err=%v errors=%v", err, ver.Errors)
	}
	cat, _, err := LoadFromDir(modelsDir)
	if err != nil || len(cat.Models) != 2 {
		t.Fatalf("reload catalog: err=%v len=%d", err, len(cat.Models))
	}
	art1 := cat.Models[1].Artifacts[0]
	if art1.Platform != "darwin/arm64" || art1.Profiles[0].Engine != "vllm" || !reflect.DeepEqual(art1.Profiles[0].Platforms, map[string][]string{"Darwin": {"metal"}}) {
		t.Fatalf("unexpected vllm-metal artifact: %+v", art1)
	}
	var ce *evidence.ContractError
	if _, err := AddCatalogEntry(context.Background(), hfURL, "demo-7b", modelsDir, CatalogAddOptions{
		ArtifactID: "model-demo-7b-q4km", NoMirrorProbe: true, HFEndpoint: hfSrv.URL,
	}); !errors.As(err, &ce) || !strings.Contains(ce.Reason, "already exists") {
		t.Fatalf("expected duplicate ContractError, got %v", err)
	}
	var pe *CurationPreparationError
	if _, err := AddCatalogEntry(context.Background(), hfURL, "demo-404", modelsDir, CatalogAddOptions{
		MirrorSourceURL: "https://modelscope.cn/models/other/Missing/resolve/master/Missing.gguf",
		Resolver: func(_ context.Context, req ModelResolveRequest) (map[string]any, error) {
			if strings.Contains(req.URL, "modelscope.cn") {
				return nil, curationResolveErr("resolve", "not_found")
			}
			return map[string]any{"platform": "huggingface", "repository": "unsloth/Demo-GGUF", "revision": testHFRev, "path": "Demo-Q4_K_M.gguf", "bytes": int64(2500000000)}, nil
		},
	}); !errors.As(err, &pe) || pe.Details["failure_cause"] != "not_found" {
		t.Fatalf("expected CurationPreparationError(not_found), got %v", err)
	}
}

func TestPlanPendingMatrixCases(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	planSchema, err := schemas.Compile("matrix_plan")
	if err != nil {
		t.Fatalf("compile matrix_plan schema: %v", err)
	}
	winRTX := map[string]any{
		"platform": "Windows", "memory": map[string]any{"total_bytes": 64 * GiB}, "storage": map[string]any{"models_disk_free_bytes": 500 * GiB},
		"gpu": map[string]any{"devices": []any{map[string]any{"vendor": "nvidia", "name": "RTX 5090", "memory_total_bytes": 32 * GiB, "compute_capability": "12.0"}}},
	}
	zeroDisk := map[string]any{
		"platform": "Windows", "memory_total_bytes": 64 * GiB, "models_disk_free_bytes": 10 * GiB,
		"gpu": map[string]any{"devices": []any{map[string]any{"vendor": "nvidia", "name": "RTX 5090", "memory_total_bytes": 32 * GiB}}},
	}
	budget40G := int64(40 * GiB)
	got := PlanPendingMatrix(cat, evMap, winRTX, "win-5090", map[string]any{
		"engines": []any{map[string]any{"name": "llama-server", "path": "C:/engines/llama-server.exe", "family": "llama-cpp"}},
	}, MatrixPlanOptions{Suite: "zh-smoke", RunID: "plan-01", ExpectedVersion: "0.0.49", DiskBudgetBytes: &budget40G, MaxModels: 4})
	if got.MatrixPlan.Node != "win-5090" || got.PlannedDownloadBytes > budget40G || len(got.MatrixPlan.Groups) > 4 {
		t.Fatalf("unexpected plan: groups=%d bytes=%d", len(got.MatrixPlan.Groups), got.PlannedDownloadBytes)
	}
	if len(got.MatrixPlan.Groups) > 0 {
		norm, err := normalizeJSONValue(got.MatrixPlan)
		if err != nil || planSchema.Validate(norm) != nil {
			t.Fatalf("matrix_plan schema invalid: err=%v", err)
		}
	}
	if empty := PlanPendingMatrix(cat, evMap, zeroDisk, "tight", nil, MatrixPlanOptions{RunID: "plan-zero"}); len(empty.MatrixPlan.Groups) != 0 {
		t.Fatalf("expected 0 groups with tight disk budget, got %d", len(empty.MatrixPlan.Groups))
	}
}
