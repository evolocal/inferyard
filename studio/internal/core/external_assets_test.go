package core

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/studio/internal/inferyard"
)

func buildCoreTestGGUF(arch string) []byte {
	var buf bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(2))
	writeStr("general.architecture")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr(arch)
	writeStr("tokenizer.chat_template")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr("{{ prompt }}")
	return buf.Bytes()
}

func TestExternalModelRootsReadOnlyAndSources(t *testing.T) {
	ws := t.TempDir()
	managedModels := filepath.Join(ws, "models")
	if err := os.MkdirAll(managedModels, 0o755); err != nil {
		t.Fatal(err)
	}
	managedGGUF := filepath.Join(managedModels, "managed.gguf")
	if err := os.WriteFile(managedGGUF, buildCoreTestGGUF("llama"), 0o644); err != nil {
		t.Fatal(err)
	}

	ollamaRoot := filepath.Join(t.TempDir(), ".ollama", "models")
	digest := strings.Repeat("d", 64)
	ollamaBlob := filepath.Join(ollamaRoot, "blobs", "sha256-"+digest)
	if err := os.MkdirAll(filepath.Dir(ollamaBlob), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ollamaBlob, buildCoreTestGGUF("qwen3"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(ollamaRoot, "manifests", "registry.ollama.ai", "library", "qwen3", "8b")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	rawManifest, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"layers":        []map[string]any{{"mediaType": "application/vnd.ollama.image.model", "digest": "sha256:" + digest}},
	})
	if err := os.WriteFile(manifestPath, rawManifest, 0o644); err != nil {
		t.Fatal(err)
	}

	lmRoot := filepath.Join(t.TempDir(), ".lmstudio", "models")
	lmGGUF := filepath.Join(lmRoot, "org", "lms-demo.gguf")
	if err := os.MkdirAll(filepath.Dir(lmGGUF), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lmGGUF, buildCoreTestGGUF("qwen3"), 0o644); err != nil {
		t.Fatal(err)
	}

	hfRoot := filepath.Join(t.TempDir(), ".cache", "huggingface", "hub")
	hfSnap := filepath.Join(hfRoot, "models--Qwen--Qwen3-4B", "snapshots", "abcdef0123456789abcdef0123456789abcdef01")
	if err := os.MkdirAll(hfSnap, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"config.json":           `{"model_type":"qwen3","max_position_embeddings":8192}`,
		"tokenizer_config.json": `{"chat_template":"{{ prompt }}"}`,
		"model.safetensors":     "weights",
	} {
		if err := os.WriteFile(filepath.Join(hfSnap, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	svc := newTestService(t, ws)
	for _, r := range []string{ollamaRoot, lmRoot, hfRoot} {
		if _, err := svc.AddExtraModelsRoot(r); err != nil {
			t.Fatalf("AddExtraModelsRoot(%q): %+v", r, err)
		}
	}
	svc.postSetupWG.Wait()

	reg := svc.Registry()
	byName := map[string]ModelAsset{}
	for _, m := range reg.Models {
		byName[m.Name] = m
	}

	mManaged, ok := byName["managed.gguf"]
	if !ok || mManaged.SourceKind != ModelSourceManaged || !mManaged.Deletable {
		t.Fatalf("managed model mismatch: %+v (all=%+v)", mManaged, reg.Models)
	}
	mOllama, ok := byName["qwen3:8b"]
	if !ok || mOllama.SourceKind != ModelSourceOllama || mOllama.Deletable {
		t.Fatalf("ollama model mismatch (must be readable name, ollama source, read-only): %+v", mOllama)
	}
	mLM, ok := byName["lms-demo.gguf"]
	if !ok || mLM.SourceKind != ModelSourceLMStudio || mLM.Deletable {
		t.Fatalf("lmstudio model mismatch (must be read-only): %+v", mLM)
	}
	mHF, ok := byName["Qwen/Qwen3-4B"]
	if !ok || mHF.SourceKind != ModelSourceHuggingFace || mHF.Deletable {
		t.Fatalf("huggingface model mismatch (must be org/repo and read-only): %+v", mHF)
	}

	if _, delErr := svc.InspectDeleteAsset("model", mOllama.Name); delErr == nil {
		t.Fatalf("expected InspectDeleteAsset to reject external Ollama model")
	}
	if delErr := svc.DeleteManagedAsset("model", mLM.Name); delErr == nil {
		t.Fatalf("expected DeleteManagedAsset to reject external LM Studio model")
	}
	if _, statErr := os.Stat(ollamaBlob); statErr != nil {
		t.Fatalf("ollama blob must remain intact: %v", statErr)
	}
}

func TestSuggestLocalModelDirsEnvAndCounts(t *testing.T) {
	ollamaRoot := filepath.Join(t.TempDir(), "custom-ollama")
	digest := strings.Repeat("e", 64)
	if err := os.MkdirAll(filepath.Join(ollamaRoot, "blobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ollamaRoot, "blobs", "sha256-"+digest), buildCoreTestGGUF("qwen3"), 0o644); err != nil {
		t.Fatal(err)
	}
	mPath := filepath.Join(ollamaRoot, "manifests", "registry.ollama.ai", "library", "llama3", "8b")
	if err := os.MkdirAll(filepath.Dir(mPath), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"layers":        []map[string]any{{"mediaType": "application/vnd.ollama.image.model", "digest": "sha256:" + digest}},
	})
	if err := os.WriteFile(mPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("OLLAMA_MODELS", ollamaRoot)
	dirs := SuggestLocalModelDirsWithCounts(context.Background(), nil)
	idx := slices.IndexFunc(dirs, func(d SuggestedModelDir) bool { return sameFileOrPath(d.Path, cleanOrCanonical(ollamaRoot)) })
	if idx < 0 {
		t.Fatalf("expected OLLAMA_MODELS dir in suggestions: %+v", dirs)
	}
	if !dirs[idx].CountKnown || dirs[idx].ModelCount != 1 || dirs[idx].Kind != ModelSourceOllama {
		t.Fatalf("unexpected suggested ollama dir: %+v", dirs[idx])
	}

	after := SuggestLocalModelDirs([]string{ollamaRoot})
	if slices.ContainsFunc(after, func(d SuggestedModelDir) bool { return sameFileOrPath(d.Path, cleanOrCanonical(ollamaRoot)) }) {
		t.Fatalf("mounted OLLAMA_MODELS should not be re-suggested")
	}
}

func TestFilterUnregisteredLocalEnginesAndDetectExternalApps(t *testing.T) {
	tmp := t.TempDir()
	regExe := filepath.Join(tmp, "llama-server-reg")
	unregExe := filepath.Join(tmp, "llama-server-new")
	_ = os.WriteFile(regExe, []byte("bin"), 0o755)
	_ = os.WriteFile(unregExe, []byte("bin"), 0o755)

	instPath := filepath.Join(tmp, "installation.json")
	rawInst, _ := json.Marshal(map[string]any{
		"schema_version": 3,
		"definition":     "local-engine-installation.v1",
		"family":         "llama-cpp",
		"executable":     regExe,
	})
	_ = os.WriteFile(instPath, rawInst, 0o644)

	cands := []inferyard.DetectedEngine{
		{Family: "llama-cpp", Executable: regExe, Label: "registered"},
		{Family: "llama-cpp", Executable: unregExe, Label: "unregistered"},
	}
	registered := []EngineAsset{
		{Name: "llama.cpp", Family: "llama-cpp", Kind: "local_installation", Path: instPath},
	}
	filtered := FilterUnregisteredLocalEngines(cands, registered)
	if len(filtered) != 1 || filtered[0].Executable != unregExe {
		t.Fatalf("expected only unregistered engine, got %+v", filtered)
	}

	ollamaDir := filepath.Join(tmp, "ollama-models")
	_ = os.MkdirAll(ollamaDir, 0o755)
	t.Setenv("OLLAMA_MODELS", ollamaDir)
	disc := &inferyard.ServiceDiscovery{
		Status: "complete",
		Services: []inferyard.DiscoveredService{
			{
				PID:         4242,
				ProcessName: "ollama",
				Endpoints:   []inferyard.DiscoveredEndpoint{{URL: "http://127.0.0.1:11434", Models: []string{"qwen3:8b", "llama3:8b"}}},
			},
		},
	}
	apps := DetectExternalApps(context.Background(), nil, disc)
	idx := slices.IndexFunc(apps, func(a ExternalAppStatus) bool { return a.ID == "ollama" })
	if idx < 0 {
		t.Fatalf("expected ollama in DetectExternalApps: %+v", apps)
	}
	if !apps[idx].Running || apps[idx].Endpoint != "http://127.0.0.1:11434" || len(apps[idx].RunningModels) != 2 || apps[idx].ModelDirMounted {
		t.Fatalf("unexpected ollama external app status: %+v", apps[idx])
	}

	venvBin := filepath.Join(tmp, "shared-venv", "bin")
	_ = os.MkdirAll(venvBin, 0o755)
	pyExe := filepath.Join(venvBin, "python3")
	_ = os.WriteFile(pyExe, []byte("py"), 0o755)
	mlxInst := filepath.Join(tmp, "mlx-installation.json")
	rawMLX, _ := json.Marshal(map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1",
		"family": "mlx-lm", "executable": pyExe,
	})
	_ = os.WriteFile(mlxInst, rawMLX, 0o644)
	venvFiltered := FilterUnregisteredLocalEngines(
		[]inferyard.DetectedEngine{
			{Family: "mlx-lm", Executable: pyExe, Label: "mlx"},
			{Family: "omlx", Executable: pyExe, Label: "omlx"},
		},
		[]EngineAsset{{Name: "mlx-lm", Family: "mlx-lm", Kind: "local_installation", Path: mlxInst}},
	)
	if len(venvFiltered) != 1 || venvFiltered[0].Family != "omlx" {
		t.Fatalf("expected only unregistered omlx from shared venv, got %+v", venvFiltered)
	}

	managedVenvBin := filepath.Join(tmp, "omlx-0.8.5", "venv", "bin")
	_ = os.MkdirAll(managedVenvBin, 0o755)
	managedPy := filepath.Join(managedVenvBin, "python")
	_ = os.WriteFile(managedPy, []byte("py"), 0o755)
	omlxInst := filepath.Join(tmp, "omlx-managed-installation.json")
	rawOMLX, _ := json.Marshal(map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1",
		"family": "omlx", "executable": managedPy,
	})
	_ = os.WriteFile(omlxInst, rawOMLX, 0o644)
	managedFiltered := FilterUnregisteredLocalEngines(
		[]inferyard.DetectedEngine{
			{Family: "omlx", Executable: managedPy, Label: "omlx"},
			{Family: "mlx-lm", Executable: managedPy, Label: "mlx-lm-transitive"},
		},
		[]EngineAsset{{Name: "oMLX", Family: "omlx", Kind: "local_installation", Path: omlxInst, Managed: true}},
	)
	if len(managedFiltered) != 0 {
		t.Fatalf("managed omlx venv must not surface transitive mlx-lm candidate, got %+v", managedFiltered)
	}

	fakePortDisc := &inferyard.ServiceDiscovery{
		Status: "complete",
		Services: []inferyard.DiscoveredService{
			{
				PID:         8888,
				ProcessName: "node",
				Endpoints:   []inferyard.DiscoveredEndpoint{{URL: "http://127.0.0.1:1234", Models: nil}},
			},
		},
	}
	for _, a := range DetectExternalApps(context.Background(), nil, fakePortDisc) {
		if a.ID == "lmstudio" && a.Running {
			t.Fatalf("unrelated node process on :1234 must not be reported as running LM Studio: %+v", a)
		}
	}
}

func TestNestedExternalModelRootReadOnlyProtection(t *testing.T) {
	ws := t.TempDir()
	managedModels := filepath.Join(ws, "models")
	nestedExt := filepath.Join(managedModels, "external-mount")
	if err := os.MkdirAll(nestedExt, 0o755); err != nil {
		t.Fatal(err)
	}
	nestedGGUF := filepath.Join(nestedExt, "nested-ext.gguf")
	if err := os.WriteFile(nestedGGUF, buildCoreTestGGUF("qwen3"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := newTestService(t, ws)
	if _, err := svc.AddExtraModelsRoot(nestedExt); err != nil {
		t.Fatalf("AddExtraModelsRoot: %+v", err)
	}
	svc.postSetupWG.Wait()

	reg := svc.Registry()
	idx := slices.IndexFunc(reg.Models, func(m ModelAsset) bool { return m.Name == "nested-ext.gguf" })
	if idx < 0 {
		t.Fatalf("nested external model not found in registry: %+v", reg.Models)
	}
	if reg.Models[idx].Deletable || reg.Models[idx].SourceKind == ModelSourceManaged {
		t.Fatalf("nested external model must be read-only and non-managed: %+v", reg.Models[idx])
	}
	if _, err := svc.InspectDeleteAsset("model", "nested-ext.gguf"); err == nil {
		t.Fatalf("InspectDeleteAsset must reject nested external mount")
	}
	if err := svc.DeleteManagedAsset("model", "nested-ext.gguf"); err == nil {
		t.Fatalf("DeleteManagedAsset must reject nested external mount")
	}
	if _, err := os.Stat(nestedGGUF); err != nil {
		t.Fatalf("nested external file must remain intact: %v", err)
	}
}
