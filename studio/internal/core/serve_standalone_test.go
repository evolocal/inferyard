package core

import (
	"context"
	"encoding/json"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/inferyard"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStartStandaloneRejectsSymlinkServeRootAndInstallationExecutableChange(t *testing.T) {
	var calls atomic.Int32
	s, workspace, model, engine := setupStandaloneTestService(t, true, &calls, nil)

	slug := standaloneSlug(model, engine, 8192)
	otherDir := filepath.Join(workspace, "serve", "other-combo")
	mustMkdir(t, otherDir)
	requireSymlink(t, otherDir, filepath.Join(workspace, "serve", slug))
	if _, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: model, Engine: engine, ContextSize: 8192,
	}); apiErr == nil || apiErr.Code != "invalid_input" {
		t.Fatalf("expected invalid_input for symlinked slug dir, got %+v", apiErr)
	}
	_ = os.RemoveAll(filepath.Join(workspace, "serve"))

	requireSymlink(t, t.TempDir(), filepath.Join(workspace, "serve"))
	if _, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: model, Engine: engine, ContextSize: 8192,
	}); apiErr == nil || apiErr.Code != "invalid_input" {
		t.Fatalf("expected invalid_input for symlinked serve dir, got %+v", apiErr)
	}

	instDir := t.TempDir()
	exeSuffix := ""
	if runtime.GOOS == "windows" {
		exeSuffix = ".exe"
	}
	basePython := filepath.Join(instDir, "base-python"+exeSuffix)
	mustWriteFile(t, basePython, []byte("#!/bin/sh\n"), 0o755)
	venvA := filepath.Join(instDir, "venv-a", "bin", "python"+exeSuffix)
	venvB := filepath.Join(instDir, "venv-b", "bin", "python"+exeSuffix)
	for _, link := range []string{venvA, venvB} {
		mustMkdir(t, filepath.Dir(link))
		requireSymlink(t, basePython, link)
	}
	instPath := filepath.Join(instDir, "installation.json")
	writeInst := func(exe string) {
		mustWriteJSON(t, instPath, map[string]any{"executable": exe, "family": "vllm"}, 0o600)
	}
	writeInst(venvA)
	modelDir := filepath.Join(instDir, "hf-model")
	mustMkdir(t, modelDir)
	port := strconv.Itoa(freePort(t))
	planPath := filepath.Join(t.TempDir(), "serve-plan.json")
	mustWriteJSON(t, planPath, inferyard.ServePlan{
		SchemaVersion: 3, Argv: []string{venvA, "--host", "127.0.0.1", "--port", port},
		Environment: map[string]string{}, WorkingDirectory: instDir, Endpoint: "http://127.0.0.1:" + port,
		ModelPath: modelDir, ModelKind: "directory", ContextSize: 8192, Family: "vllm", Adapter: "local_openai_v1", Local: true,
	}, 0o600)
	eng := registryEntry{installation: instPath, family: "vllm"}
	if _, _, _, ok := loadCachedStandalonePlan(planPath, modelDir, eng, 8192); !ok {
		t.Fatalf("expected cached venvA plan to be reusable")
	}
	writeInst(venvB)
	if _, _, _, ok := loadCachedStandalonePlan(planPath, modelDir, eng, 8192); ok {
		t.Fatalf("expected cached plan to invalidate when switching venvA -> venvB symlink")
	}
	writeInst(venvA)
	linkPlan := filepath.Join(t.TempDir(), "serve-plan.json")
	requireSymlink(t, planPath, linkPlan)
	if _, _, _, ok := loadCachedStandalonePlan(linkPlan, modelDir, eng, 8192); ok {
		t.Fatalf("expected symlinked serve-plan.json to be rejected")
	}
}

func TestMLXVLMMonitorSleepHelper(t *testing.T) {
	if os.Getenv("INFERYARD_CORE_MLXVLM_SLEEP_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
}

func writeTestMLXVenvCore(t *testing.T, venvDir, mlxVLMVer string) string {
	t.Helper()
	pyRel := filepath.Join("bin", "python")
	site := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	if runtime.GOOS == "windows" {
		pyRel = filepath.Join("Scripts", "python.exe")
		site = filepath.Join(venvDir, "Lib", "site-packages")
	}
	py := filepath.Join(venvDir, pyRel)
	mustWriteFile(t, py, []byte("#!/bin/sh\n"), 0o755)
	mustWriteFile(t, filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	mustWriteFile(t, filepath.Join(site, "mlx_lm", "__init__.py"), []byte(""), 0o644)
	mustWriteFile(t, filepath.Join(site, "mlx_lm", "models", "qwen3.py"), []byte(""), 0o644)
	if mlxVLMVer != "" {
		mustWriteFile(t, filepath.Join(site, "mlx_vlm", "__init__.py"), []byte(""), 0o644)
		mustWriteFile(t, filepath.Join(site, "mlx_vlm-"+mlxVLMVer+".dist-info", "METADATA"),
			[]byte("Metadata-Version: 2.1\nName: mlx-vlm\nVersion: "+mlxVLMVer+"\n"), 0o644)
	}
	return py
}

func TestDefaultServedModelAndCachedPlanInvalidationForMLXVLM(t *testing.T) {
	modelPath := "/models/Qwen4-27B-MLX-4bit"
	if got := defaultServedModelForFamily("mlx-lm", modelPath, []string{"-m", "mlx_vlm.server", "--model", modelPath}); got != modelPath {
		t.Fatalf("defaultServedModelForFamily(mlx_vlm.server) = %q, want %q", got, modelPath)
	}
	if got := defaultServedModelForFamily("mlx-lm", modelPath, []string{"-m", "mlx_lm.server", "--model", modelPath}); got != "default_model" {
		t.Fatalf("defaultServedModelForFamily(mlx_lm.server) = %q, want default_model", got)
	}

	tmp := t.TempDir()
	instDir := filepath.Join(tmp, "inst-mlx")
	venvDir := filepath.Join(instDir, "venv")
	py := writeTestMLXVenvCore(t, venvDir, "")
	instPath := filepath.Join(instDir, "installation.json")
	mustWriteJSON(t, instPath, map[string]any{"executable": py, "family": "mlx-lm"}, 0o600)

	qwen4Dir := filepath.Join(tmp, "Qwen4-27B-MLX")
	mustWriteJSON(t, filepath.Join(qwen4Dir, "config.json"), map[string]any{"model_type": "qwen4_moe"}, 0o644)
	qwen3Dir := filepath.Join(tmp, "Qwen3-4B-MLX")
	mustWriteJSON(t, filepath.Join(qwen3Dir, "config.json"), map[string]any{"model_type": "qwen3"}, 0o644)

	port := strconv.Itoa(freePort(t))
	eng := registryEntry{installation: instPath, family: "mlx-lm"}
	planPath := filepath.Join(tmp, "serve", "serve-plan.json")

	writePlan := func(mDir, mod string) {
		mustWriteJSON(t, planPath, inferyard.ServePlan{
			SchemaVersion: 3, Argv: []string{py, "-m", mod, "--model", mDir, "--host", "127.0.0.1", "--port", port},
			Environment: map[string]string{}, WorkingDirectory: instDir, Endpoint: "http://127.0.0.1:" + port,
			ModelPath: mDir, ModelKind: "directory", ContextSize: 8192, Family: "mlx-lm", Adapter: "local_openai_v1", Local: true,
		}, 0o600)
	}

	// 1. qwen3 cached as mlx_lm.server stays valid.
	writePlan(qwen3Dir, "mlx_lm.server")
	if _, _, _, ok := loadCachedStandalonePlan(planPath, qwen3Dir, eng, 8192); !ok {
		t.Fatalf("expected qwen3 mlx_lm.server cached plan to remain valid")
	}

	// 2. qwen4_moe cached as mlx_lm.server without mlx-vlm in venv is invalidated (needs mlx-vlm).
	writePlan(qwen4Dir, "mlx_lm.server")
	if _, _, _, ok := loadCachedStandalonePlan(planPath, qwen4Dir, eng, 8192); ok {
		t.Fatalf("expected stale mlx_lm.server cache for qwen4_moe to invalidate when mlx-vlm missing")
	}

	// 3. After upgrading venv with mlx-vlm 0.8.4, old mlx_lm.server cache invalidates, while mlx_vlm.server cache is valid.
	writeTestMLXVenvCore(t, venvDir, "0.8.4")
	if _, _, _, ok := loadCachedStandalonePlan(planPath, qwen4Dir, eng, 8192); ok {
		t.Fatalf("expected stale mlx_lm.server cache to invalidate after venv upgraded with mlx-vlm")
	}
	writePlan(qwen4Dir, "mlx_vlm.server")
	st, _, _, ok := loadCachedStandalonePlan(planPath, qwen4Dir, eng, 8192)
	if !ok || st.ServedModel != qwen4Dir {
		t.Fatalf("expected mlx_vlm.server cache valid with ServedModel=%q, got ok=%v st=%+v", qwen4Dir, ok, st)
	}

	// 4. Cached mlx_vlm.server plan for qwen3 (supported by mlx_lm) invalidates back to mlx_lm.server.
	writePlan(qwen3Dir, "mlx_vlm.server")
	if _, _, _, ok := loadCachedStandalonePlan(planPath, qwen3Dir, eng, 8192); ok {
		t.Fatalf("expected mismatched mlx_vlm.server cache for qwen3 to invalidate")
	}

	// 5. Cached mlx_vlm.server plan invalidates when model requires tiktoken and venv lacks it,
	// and validates again once tiktoken is installed in the venv.
	mustWriteFile(t, filepath.Join(qwen4Dir, "tiktoken.model"), []byte("rank 0\n"), 0o644)
	writePlan(qwen4Dir, "mlx_vlm.server")
	if _, _, _, ok := loadCachedStandalonePlan(planPath, qwen4Dir, eng, 8192); ok {
		t.Fatalf("expected cached mlx_vlm.server plan to invalidate when tiktoken is missing")
	}
	tikDist := filepath.Join(venvDir, "lib", "python3.12", "site-packages", "tiktoken-0.9.0.dist-info", "METADATA")
	mustWriteFile(t, tikDist, []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o644)
	if _, _, _, ok := loadCachedStandalonePlan(planPath, qwen4Dir, eng, 8192); !ok {
		t.Fatalf("expected cached mlx_vlm.server plan valid after tiktoken is installed")
	}
}

func TestMLXVLMHealthProbeAndMonitorLifecycle(t *testing.T) {
	// Unit-test checkMLXVLMHealthContext across loading, ready, and preload_failures variants.
	var payload atomic.Value
	payload.Store(`{"status":"healthy","model_ready":false,"preload_in_progress":true,"preload_failures":[]}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload.Load().(string)))
	}))
	defer srv.Close()

	client := srv.Client()
	res := probeEngineHealthContext(context.Background(), client, srv.URL, true, "mlx-lm", true)
	if res.ready || res.fatalErr != "" {
		t.Fatalf("loading state should be not-ready without error, got %+v", res)
	}

	payload.Store(`{"status":"healthy","model_ready":true,"preload_in_progress":false,"preload_failures":[],"loaded_model":"/models/Qwen4-Loaded"}`)
	res = probeEngineHealthContext(context.Background(), client, srv.URL, true, "mlx-lm", true)
	if !res.ready || res.fatalErr != "" || res.loadedModel != "/models/Qwen4-Loaded" {
		t.Fatalf("ready state unexpected: %+v", res)
	}

	for _, failBody := range []string{
		`{"status":"healthy","model_ready":false,"preload_in_progress":false,"preload_failures":["KeyError: qwen4_moe"]}`,
		`{"status":"healthy","model_ready":false,"preload_in_progress":false,"preload_failures":{"/models/q4":"OOM loading weights"}}`,
		`{"status":"healthy","model_ready":false,"preload_in_progress":false,"preload_failures":[{"model":"/models/q4","error":"bad shard"}]}`,
	} {
		payload.Store(failBody)
		res = probeEngineHealthContext(context.Background(), client, srv.URL, true, "mlx-lm", true)
		if res.ready || res.fatalErr == "" {
			t.Fatalf("expected preload failure for %s, got %+v", failBody, res)
		}
	}

	// End-to-end monitorEngine: loading -> ready syncs ServedModel.
	ws := t.TempDir()
	s := engineService(t, ws)
	var polls atomic.Int32
	srvReady := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		n := polls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n < 3 {
			_, _ = w.Write([]byte(`{"status":"healthy","model_ready":false,"preload_in_progress":true,"preload_failures":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"healthy","model_ready":true,"preload_in_progress":false,"preload_failures":[],"loaded_model":"/models/Qwen4-Synced"}`))
	}))
	defer srvReady.Close()

	startHelperEntry := func(endpoint, svcID, servedModel string) *engineEntry {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMLXVLMMonitorSleepHelper$", "--", "-m", "mlx_vlm.server", "--model", "/models/Qwen4-Init")
		cmd.Env = append(os.Environ(), "INFERYARD_CORE_MLXVLM_SLEEP_HELPER=1")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper: %v", err)
		}
		logPath := filepath.Join(ws, "logs", svcID+".log")
		mustWriteFile(t, logPath, []byte("mlx_vlm boot\n"), 0o600)
		lf, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		ticks, _ := proctree.StartTicks(int64(cmd.Process.Pid))
		owner := engineOwner{
			ServiceID: svcID, PID: int64(cmd.Process.Pid), StartTicks: ticks, Local: false,
			Origin: EngineOriginStandalone, Family: "mlx-lm", Model: "/models/Qwen4-Init",
			ServedModel: servedModel, Endpoint: endpoint, LogFile: filepath.Base(logPath), Candidate: svcID,
		}
		oPath := serviceOwnerPath(ws, svcID)
		if err := writeEngineOwner(oPath, owner); err != nil {
			t.Fatal(err)
		}
		return &engineEntry{
			ownerPath: oPath, owner: owner, family: "mlx-lm", cmd: cmd, logFile: lf,
			stop: make(chan struct{}), detach: make(chan struct{}), done: make(chan struct{}),
			state: EngineState{
				ServiceID: svcID, State: "starting", Local: false, Origin: EngineOriginStandalone,
				Family: "mlx-lm", Model: "/models/Qwen4-Init", ServedModel: servedModel,
				Pid: int64(cmd.Process.Pid), StartTicks: ticks, Endpoint: endpoint, LogPath: logPath, Candidate: svcID,
			},
		}
	}

	entryOK := startHelperEntry(srvReady.URL, "svc-vlm-ok", "")
	go s.monitorEngine(entryOK, srvReady.URL)
	wait(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return entryOK.state.State == "running"
	})
	s.mu.Lock()
	gotServed := entryOK.state.ServedModel
	s.mu.Unlock()
	if gotServed != "/models/Qwen4-Synced" {
		t.Fatalf("monitorEngine did not sync ServedModel from loaded_model: got %q", gotServed)
	}
	if polls.Load() < 3 {
		t.Fatalf("expected monitorEngine to wait through loading polls, got %d polls", polls.Load())
	}
	s.mu.Lock()
	s.stopEngineLocked(entryOK)
	s.mu.Unlock()
	<-entryOK.done

	// End-to-end monitorEngine: preload_failures fails fast instead of hanging until timeout.
	srvFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "healthy", "model_ready": false, "preload_in_progress": false,
			"preload_failures": []string{"ValueError: unsupported arch qwen4_moe"},
		})
	}))
	defer srvFail.Close()

	entryFail := startHelperEntry(srvFail.URL, "svc-vlm-fail", "/models/Qwen4-Init")
	go s.monitorEngine(entryFail, srvFail.URL)
	select {
	case <-entryFail.done:
	case <-time.After(5 * time.Second):
		t.Fatal("monitorEngine did not fail fast on preload_failures")
	}
	s.mu.Lock()
	failState := entryFail.state
	s.mu.Unlock()
	if failState.State != "failed" || failState.Error == nil || failState.Error.Code != "engine_model_preload_failed" ||
		!strings.Contains(failState.Error.Message, "unsupported arch qwen4_moe") {
		t.Fatalf("unexpected preload failure state: %+v err=%+v", failState.State, failState.Error)
	}

	// Adoption: prepareAdoptedStandaloneService respects mlx_vlm.server loading vs ready + ServedModel sync.
	adoptOwner := engineOwner{
		ServiceID: "svc-adopt-vlm", PID: 99999, StartTicks: 1, Local: true,
		Origin: EngineOriginStandalone, Family: "mlx-lm", Model: "/models/Qwen4-Init",
		ServedModel: "/models/Qwen4-Init", Endpoint: srvReady.URL, LogFile: "adopt.log", Candidate: "adopt",
	}
	polls.Store(0)
	adoptedLoading := prepareAdoptedStandaloneService(ws, serviceOwnerPath(ws, "svc-adopt-vlm"), adoptOwner, false)
	if adoptedLoading.state.State != "starting" {
		t.Fatalf("adopted loading mlx_vlm.server state = %q, want starting", adoptedLoading.state.State)
	}
	polls.Store(3)
	adoptedReady := prepareAdoptedStandaloneService(ws, serviceOwnerPath(ws, "svc-adopt-vlm"), adoptOwner, false)
	if adoptedReady.state.State != "running" || adoptedReady.state.ServedModel != "/models/Qwen4-Synced" {
		t.Fatalf("adopted ready mlx_vlm.server state=%q served=%q, want running / /models/Qwen4-Synced",
			adoptedReady.state.State, adoptedReady.state.ServedModel)
	}
}
