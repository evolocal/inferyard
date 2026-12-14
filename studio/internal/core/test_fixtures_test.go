package core

import (
	"bytes"
	"context"
	"encoding/json"
	"inferyard/internal/engines"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/inferyard"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustAPI(t *testing.T, err *ApiError) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustMkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		must(t, os.MkdirAll(d, 0o755))
	}
}

func mustWriteFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	must(t, os.WriteFile(path, data, perm))
}

func mustWriteJSON(t *testing.T, path string, v any, perm os.FileMode) {
	t.Helper()
	raw, err := json.Marshal(v)
	must(t, err)
	mustWriteFile(t, path, raw, perm)
}

func mustExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed, stat err=%v", path, err)
	}
}

func waitChan(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal(msg)
	}
}

func argValue(args []string, flag string) string {
	if idx := slices.Index(args, flag); idx >= 0 && idx+1 < len(args) {
		return args[idx+1]
	}
	return ""
}

func isolatedHomeAndBase(t *testing.T) (home, base string) {
	t.Helper()
	var err error
	home, err = filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	base, err = filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	return home, base
}

func newTestService(t *testing.T, opts Options) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if opts.SettingsPath == "" || opts.HostStatePath == "" {
		dir := t.TempDir()
		if opts.SettingsPath == "" {
			opts.SettingsPath = filepath.Join(dir, "settings.json")
		}
		if opts.HostStatePath == "" {
			opts.HostStatePath = filepath.Join(dir, "host.json")
		}
	}
	s, err := New(ctx, opts)
	must(t, err)
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

func configureTestService(s *Service, ws string, installs ...string) {
	s.settingsMu.Lock()
	if ws != "" {
		s.settings.WorkspaceRoot = ptr(ws)
	}
	if installs != nil {
		s.settings.EngineInstallations = installs
	}
	s.settingsMu.Unlock()
}

func cliJSONExec(code int, cmd, status, completeness string, lims []string, details any) CommandOutput {
	if lims == nil {
		lims = []string{}
	}
	raw, _ := json.Marshal(map[string]any{
		"command": cmd, "status": status, "completeness": completeness,
		"run_id": nil, "evidence_dir": nil, "limitations": lims, "details": details,
	})
	return CommandOutput{ExitCode: code, Stdout: raw}
}

func mockEngineCheckExecution(family string, extra map[string]any) *engines.CheckExecution {
	details := map[string]any{
		"definition": "local-engine-check.v2", "eligible": true, "reason": nil, "family": family,
		"declaration_sha256":  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"verification_scope":  "installation_runtime_closure_only",
		"model_requests_sent": 0, "ready_to_run": false,
	}
	for k, v := range extra {
		details[k] = v
	}
	return &engines.CheckExecution{
		ExitCode: 0, Status: "checked", Completeness: "complete", Limitations: []string{}, Details: details,
	}
}

func mockAssetScanExecution(models []inferyard.ScannedModel, engs []inferyard.ScannedEngine) *platforms.AssetScanExecution {
	if models == nil {
		models = []inferyard.ScannedModel{}
	}
	if engs == nil {
		engs = []inferyard.ScannedEngine{}
	}
	raw, _ := json.Marshal(inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition, Models: models, Engines: engs,
	})
	var details map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	_ = dec.Decode(&details)
	return &platforms.AssetScanExecution{
		ExitCode: 0, Status: "scanned", Completeness: "complete", Limitations: []string{}, Details: details,
	}
}

func writeTestInstallation(t *testing.T, dir, family string, extra map[string]any) string {
	t.Helper()
	doc := map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1",
		"family": family, "working_directory": dir,
	}
	for k, v := range extra {
		doc[k] = v
	}
	instPath := filepath.Join(dir, "installation.json")
	mustWriteJSON(t, instPath, doc, 0o600)
	return instPath
}

func setupVenvEngineFixture(t *testing.T, venvDir, family, pkgName, distDir, ver string) (instPath, pyPath, siteDir string) {
	t.Helper()
	binDir, pyName := filepath.Join(venvDir, "bin"), "python"
	siteDir = filepath.Join(venvDir, "lib", "python3.12", "site-packages", distDir)
	if runtime.GOOS == "windows" {
		binDir, pyName = filepath.Join(venvDir, "Scripts"), "python.exe"
		siteDir = filepath.Join(venvDir, "Lib", "site-packages", distDir)
	}
	pyPath = filepath.Join(binDir, pyName)
	mustWriteFile(t, pyPath, []byte("#!/bin/sh\n"), 0o755)
	mustWriteFile(t, filepath.Join(siteDir, "METADATA"), []byte("Name: "+pkgName+"\nVersion: "+ver+"\n"), 0o644)
	instPath = writeTestInstallation(t, venvDir, family, map[string]any{
		"executable": pyPath, "runtime_roots": []string{venvDir}, "environment": map[string]string{},
	})
	return instPath, pyPath, siteDir
}

func setupPolystrataFixture(t *testing.T, dir, dataDir, version string, v0220 bool, sourceURL, archiveSHA string) string {
	t.Helper()
	if v0220 {
		mustWriteFile(t, filepath.Join(dir, "terminal", "setup.py"), []byte("print('ok')\n"), 0o644)
		mustWriteFile(t, filepath.Join(dir, "terminal", "serve", "server.py"), []byte("print('srv')\n"), 0o644)
		mustWriteFile(t, filepath.Join(dir, "engine", "CMakeLists.txt"), []byte("cmake_minimum_required(VERSION 3.20)\n"), 0o644)
		mustWriteFile(t, filepath.Join(dir, "engine", "build-metal", "BUILD-poly.json"), []byte(`{"version":"`+version+`","backend":"metal"}`), 0o644)
	} else {
		mustWriteFile(t, filepath.Join(dir, "setup.py"), []byte("print('ok')\n"), 0o644)
		mustWriteFile(t, filepath.Join(dir, "serve", "server.py"), []byte("print('srv')\n"), 0o644)
		mustWriteFile(t, filepath.Join(dir, "engine-poly", "BUILD.json"), []byte(`{"version":"`+version+`"}`), 0o644)
	}
	mustWriteFile(t, filepath.Join(dir, "runtime-payload.bin"), bytes.Repeat([]byte("r"), 2048), 0o644)
	if sourceURL != "" {
		rec := map[string]any{"schema_version": 1, "definition": "polystrata-runtime.v1", "source": sourceURL}
		if archiveSHA != "" {
			rec["archive_sha256"] = archiveSHA
		}
		mustWriteJSON(t, filepath.Join(dir, ".inferyard-runtime.json"), rec, 0o600)
	}
	return writeTestInstallation(t, dir, "polystrata", map[string]any{"data_dir": dataDir})
}

func setupPolystrataInstallFixture(t *testing.T, dir, dataDir, version string, withReceipt bool) string {
	t.Helper()
	src := ""
	if withReceipt {
		src = "https://example.com/polystrata.tar.gz"
	}
	return setupPolystrataFixture(t, dir, dataDir, version, false, src, "")
}

func setupPolystrataV0220InstallFixture(t *testing.T, dir, dataDir, buildVersion, sourceURL, archiveSHA string) string {
	t.Helper()
	return setupPolystrataFixture(t, dir, dataDir, buildVersion, true, sourceURL, archiveSHA)
}

func writeStrataConfigFixture(t *testing.T, path, name string, args []string) string {
	t.Helper()
	mustWriteJSON(t, path, map[string]any{"exe": "/opt/ps/strata", "args": args, "model_name": name}, 0o600)
	return path
}

func writeMutatedStudioReport(t *testing.T, dir string, mutate func(doc, run map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile("../inferyard/testdata/studio-report.json")
	must(t, err)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	must(t, dec.Decode(&doc))
	run := doc["runs"].([]any)[0].(map[string]any)
	mutate(doc, run)
	mustWriteJSON(t, filepath.Join(dir, "studio.json"), doc, 0o600)
}

type standaloneEnvConfig struct {
	engineSubdir  string
	modelSizes    map[string]int64
	supportsServe bool
	prepareCalls  *atomic.Int32
	totalCLICalls *atomic.Int32
	hwSnapshot    json.RawMessage
	seedDirect    bool
	startTimeout  time.Duration
}

func setupStandaloneServiceEnv(t *testing.T, cfg standaloneEnvConfig) (*Service, string, string, string) {
	t.Helper()
	t.Setenv("ENGINE_HELPER", "1")
	ws := t.TempDir()
	modelsDir, enginesDir := filepath.Join(ws, "models"), filepath.Join(ws, "engines")
	mustMkdir(t, modelsDir, enginesDir)
	engineBin := writeFakeEngineHelper(t, filepath.Join(enginesDir, cfg.engineSubdir))
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	mustWriteJSON(t, settingsPath, UserSettings{WorkspaceRoot: &ws}, 0o600)

	ctxLen, arch := int64(32768), "llama"
	scannedModels := make([]inferyard.ScannedModel, 0, len(cfg.modelSizes))
	for name, sz := range cfg.modelSizes {
		modelFile := filepath.Join(modelsDir, name)
		mustWriteFile(t, modelFile, []byte("GGUF"), 0o600)
		szCopy := sz
		scannedModels = append(scannedModels, inferyard.ScannedModel{
			Path: modelFile, Name: name, Format: "gguf", SizeBytes: &szCopy, Architecture: &arch, ContextLength: &ctxLen, Available: true,
		})
	}
	scanPayload := inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition, Models: scannedModels,
		Engines: []inferyard.ScannedEngine{{Path: engineBin, ModifiedNs: time.Now().UnixNano()}},
	}
	scanDetails, _ := json.Marshal(scanPayload)
	t.Cleanup(SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return mockAssetScanExecution(scannedModels, scanPayload.Engines), nil
	}))

	if len(cfg.hwSnapshot) > 0 {
		var doc map[string]any
		dec := json.NewDecoder(bytes.NewReader(cfg.hwSnapshot))
		dec.UseNumber()
		_ = dec.Decode(&doc)
		restoreDevice := SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
			return &platforms.DeviceCheckExecution{
				ExitCode: 0, Status: "inspected", Completeness: "complete",
				Details: map[string]any{
					"kind": platforms.PreflightKind, "hardware": doc["hardware"],
					"models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
				},
			}, nil
		})
		t.Cleanup(restoreDevice)
	}
	t.Cleanup(SetTestPrepareServePlan(func(_ context.Context, opts preparation.ServePrepareOptions) (map[string]any, error) {
		if cfg.prepareCalls != nil {
			cfg.prepareCalls.Add(1)
		}
		port := preparation.DefaultServePort
		if opts.Port != nil {
			port = *opts.Port
		}
		portArg := strconv.Itoa(port)
		plan := inferyard.ServePlan{
			SchemaVersion: 3, Argv: []string{engineBin, "--host", "127.0.0.1", "--port", portArg},
			Environment: map[string]string{}, WorkingDirectory: filepath.Dir(engineBin),
			Endpoint: "http://127.0.0.1:" + portArg, ModelPath: opts.ModelPath, ModelKind: "gguf",
			ContextSize: int64(opts.ContextSize), Family: "llama-cpp", Adapter: "prism_llama_server_v1", Local: false,
		}
		rawPlan, _ := json.Marshal(plan)
		planPath := filepath.Join(opts.OutDir, "serve-plan.json")
		mustWriteFile(t, planPath, rawPlan, 0o600)
		return map[string]any{"plan_path": planPath}, nil
	}))
	s, err := New(context.Background(), Options{
		SettingsPath: settingsPath, EngineStartTimeout: cfg.startTimeout,
	})
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.ShutdownWithOptions(ctx, true)
	})
	if cfg.seedDirect {
		s.setRegistryRoots(func(w string) []string { return []string{filepath.Join(w, "engines")} })
		s.mu.Lock()
		s.assets.Snapshot, s.assets.Parsed = scanDetails, &scanPayload
		s.mu.Unlock()
	} else {
		wait(t, func() bool {
			reg := s.Registry()
			return !reg.Refreshing && len(reg.Models) == len(cfg.modelSizes) && len(reg.Engines) == 1
		})
	}
	if len(cfg.hwSnapshot) > 0 {
		s.mu.Lock()
		s.device.Snapshot = cfg.hwSnapshot
		s.mu.Unlock()
	}
	reg := s.Registry()
	if len(reg.Engines) == 0 || (len(cfg.modelSizes) > 0 && len(reg.Models) == 0) {
		t.Fatalf("expected seeded model and engine in registry, got %+v", reg)
	}
	modelName := ""
	if len(reg.Models) > 0 {
		modelName = reg.Models[0].Name
	}
	return s, ws, modelName, reg.Engines[0].Name
}

func setupStandaloneTestService(t *testing.T, supportsServe bool, prepareCalls, totalCLICalls *atomic.Int32) (*Service, string, string, string) {
	t.Helper()
	return setupStandaloneServiceEnv(t, standaloneEnvConfig{
		engineSubdir: "llama-test", modelSizes: map[string]int64{"tiny.gguf": 4},
		supportsServe: supportsServe, prepareCalls: prepareCalls, totalCLICalls: totalCLICalls,
		seedDirect: true, startTimeout: 3 * time.Second,
	})
}

func setupMultiServiceTestEnv(t *testing.T, modelSizes map[string]int64, hwSnapshot json.RawMessage) (*Service, string, string) {
	t.Helper()
	s, ws, _, engine := setupStandaloneServiceEnv(t, standaloneEnvConfig{
		engineSubdir: "llama-multi", modelSizes: modelSizes, supportsServe: true,
		hwSnapshot: hwSnapshot, startTimeout: 5 * time.Second,
	})
	return s, ws, engine
}

func waitManagedServiceState(t *testing.T, s *Service, serviceID, want string) EngineState {
	t.Helper()
	var last EngineState
	var lastOK bool
	wait(t, func() bool {
		last, lastOK = s.ManagedService(serviceID)
		return lastOK && last.State == want
	})
	return last
}

func waitDownloadState(t *testing.T, s *Service, match func(DownloadTask) bool) DownloadTask {
	t.Helper()
	var found DownloadTask
	wait(t, func() bool {
		for _, d := range s.Downloads() {
			if match(d) {
				found = d
				return true
			}
		}
		return false
	})
	return found
}

func withHubVersion(t *testing.T, ver string) {
	t.Helper()
	prev := Version
	Version = ver
	t.Cleanup(func() { Version = prev })
}

func newMockReleaseAPIServer(t *testing.T, routes map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for substr, body := range routes {
			if strings.Contains(r.URL.Path, substr) {
				_ = json.NewEncoder(w).Encode(body)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}
