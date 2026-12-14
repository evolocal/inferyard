package catalog

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func TestCatalogAddEndToEndAndEndpointOverrides(t *testing.T) {
	modelsDir := makeEmptyModelsDir(t)
	hfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/models/unsloth/Demo-GGUF/revision/main") {
			w.Header().Set("Content-Type", "application/json")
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
			w.Header().Set("Content-Type", "application/json")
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
		ArtifactID:         "model-demo-7b-q4km",
		Quantization:       "Q4_K_M",
		HFEndpoint:         hfSrv.URL,
		ModelScopeEndpoint: msSrv.URL,
	})
	if err != nil {
		t.Fatalf("AddCatalogEntry(auto-probe): %v", err)
	}
	if res.Status != "added" || res.MirrorProbe["status"] != "matched" || res.PreferredSource.Platform != "modelscope" {
		t.Fatalf("unexpected AddCatalogEntry result: %+v", res)
	}

	// Second entry with vllm-metal normalizes engine="vllm" and platform="darwin/arm64".
	_, err = AddCatalogEntry(context.Background(), hfURL, "demo-vllm-mac", modelsDir, CatalogAddOptions{
		ArtifactID:    "model-demo-vllm-mac",
		Engine:        "vllm-metal",
		NoMirrorProbe: true,
		HFEndpoint:    hfSrv.URL,
	})
	if err != nil {
		t.Fatalf("AddCatalogEntry(vllm-metal): %v", err)
	}

	ver, err := VerifyModelsDir(modelsDir)
	if err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir after catalog add failed: err=%v errors=%v", err, ver.Errors)
	}
	cat, _, err := LoadFromDir(modelsDir)
	if err != nil || len(cat.Models) != 2 {
		t.Fatalf("reload catalog: err=%v models=%d", err, len(cat.Models))
	}
	art0 := cat.Models[0].Artifacts[0]
	if art0.Sources.HF == nil || art0.Sources.ModelScope == nil {
		t.Fatalf("expected both hf and modelscope sources, got %+v", art0.Sources)
	}
	art1 := cat.Models[1].Artifacts[0]
	if art1.Platform != "darwin/arm64" || art1.Profiles[0].Engine != "vllm" || !reflect.DeepEqual(art1.Profiles[0].Platforms, map[string][]string{"Darwin": {"metal"}}) {
		t.Fatalf("unexpected vllm-metal normalized artifact: %+v", art1)
	}

	// Duplicate artifact ID rejected without mutating catalog.
	_, err = AddCatalogEntry(context.Background(), hfURL, "demo-7b", modelsDir, CatalogAddOptions{
		ArtifactID: "model-demo-7b-q4km", NoMirrorProbe: true, HFEndpoint: hfSrv.URL,
	})
	var ce *evidence.ContractError
	if !errors.As(err, &ce) || ce.Field != "catalog_add" || !strings.Contains(ce.Reason, "already exists") {
		t.Fatalf("expected ContractError(catalog_add, already exists), got %v", err)
	}

	// Explicit mirror 404 returns CurationPreparationError with failure_cause=not_found.
	_, err = AddCatalogEntry(context.Background(), hfURL, "demo-404", modelsDir, CatalogAddOptions{
		MirrorSourceURL: "https://modelscope.cn/models/other/Missing/resolve/master/Missing.gguf",
		Resolver: func(_ context.Context, req ModelResolveRequest) (map[string]any, error) {
			if strings.Contains(req.URL, "modelscope.cn") {
				return nil, curationResolveErr("resolve", "not_found")
			}
			return sampleHFGGUF(int64(2500000000)), nil
		},
	})
	var pe *CurationPreparationError
	if !errors.As(err, &pe) || pe.Reason != "model_resolve_failed" || pe.Details["failure_cause"] != "not_found" {
		t.Fatalf("expected CurationPreparationError(not_found), got %v", err)
	}

	// Explicit mirror with missing bytes rejected as size_unverified without mutating catalog.
	_, err = AddCatalogEntry(context.Background(), hfURL, "demo-unverified", modelsDir, CatalogAddOptions{
		MirrorSourceURL: "https://modelscope.cn/models/unsloth/Demo-GGUF/resolve/master/Demo-Q4_K_M.gguf",
		Resolver: func(_ context.Context, req ModelResolveRequest) (map[string]any, error) {
			if strings.Contains(req.URL, "modelscope.cn") {
				return sampleMSGGUF(nil), nil
			}
			return sampleHFGGUF(int64(2500000000)), nil
		},
	})
	if !errors.As(err, &ce) || ce.Field != "catalog_add" || !strings.Contains(ce.Reason, "size_unverified") {
		t.Fatalf("expected ContractError(catalog_add, size_unverified), got %v", err)
	}
}
