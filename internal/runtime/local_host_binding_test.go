package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

func TestStaticPreflightLocalEngineAndAdmitLocalHost(t *testing.T) {
	if _, _, err := config.CheckFamilyPlatform("llama-cpp"); err != nil {
		t.Skipf("platform does not support local llama-cpp: %v", err)
	}
	workDir, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exePath, exeSHA := writeTempRegularFile(t, workDir, "llama-server", "#!/bin/sh\necho local\n")
	modelPath, _ := writeTempRegularFile(t, workDir, "model.gguf", "gguf-local")
	tmplPath, tmplSHA := writeTempRegularFile(t, workDir, "chat.jinja", "{{ prompt }}")

	decl := map[string]any{
		"schema_version":    int64(3),
		"definition":        "local-engine-installation.v1",
		"family":            "llama-cpp",
		"executable":        exePath,
		"working_directory": workDir,
		"environment":       map[string]any{},
	}
	runtimeDoc, _, err := config.FreezeInstallation(context.Background(), decl)
	if err != nil {
		t.Fatalf("FreezeInstallation: %v", err)
	}
	instBytes, err := canonicaljson.MarshalCompact(runtimeDoc)
	if err != nil {
		t.Fatal(err)
	}
	instPath := filepath.Join(workDir, "installation.json")
	if err := os.WriteFile(instPath, instBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	instSHA := evidence.SHA256Bytes(instBytes)

	startupArgs := []string{"-m", modelPath, "-c", "4096", "--host", "127.0.0.1", "--port", "8080"}
	sys := platforms.PlatformName()
	listenerSrc, listenerID := formatLocalListenerIdentity(sys, "llama-cpp", "127.0.0.1", 8080, 5050, "tcp://127.0.0.1:8080/pid:5050")
	dev, ino, _ := platforms.FileDeviceInode(modelPath)
	workerRows := []map[string]any{{
		"pid": int64(5051), "parent_pid": int64(5050), "start_ticks": int64(888001),
		"executable_sha256": strings.Repeat("c", 64),
		"argv_sha256":       strings.Repeat("d", 64),
		"cwd_sha256":        strings.Repeat("e", 64),
	}}
	bindingDoc := map[string]any{
		"schema_version":      int64(3),
		"definition":          "local-engine-binding.v1",
		"installation_sha256": instSHA,
		"service": map[string]any{
			"pid": int64(5050), "start_ticks": int64(888000),
			"origin": "http://127.0.0.1:8080", "address": "127.0.0.1", "port": int64(8080),
			"executable_sha256": exeSHA,
			"argv_sha256":       engines.CanonicalArgvSHA256(append([]string{exePath}, startupArgs...)),
			"cwd_sha256":        engines.CanonicalPathSHA256(workDir),
			"listener_inode":    nil, "listener_identity": listenerID, "listener_source": listenerSrc,
			"model_binding": map[string]any{
				"engine": "llama-cpp", "path": modelPath,
				"device": int64(dev), "inode": int64(ino), "source": "verified_startup_file_identity",
			},
			"workers": []any{workerRows[0]},
		},
	}
	bindBytes, err := canonicaljson.MarshalCompact(bindingDoc)
	if err != nil {
		t.Fatal(err)
	}
	bindPath := filepath.Join(workDir, "binding.json")
	if err := os.WriteFile(bindPath, bindBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	bindSHA := evidence.SHA256Bytes(bindBytes)

	startupAny := make([]any, len(startupArgs))
	for i, a := range startupArgs {
		startupAny[i] = a
	}
	cfg := map[string]any{
		"schema_version": int64(3),
		"definition":     evidence.LocalConfigDefinition,
		"endpoint": map[string]any{
			"url": "http://127.0.0.1:8080", "server_pid": int64(5050), "process_start_ticks": int64(888000),
			"binding_path": bindPath, "binding_sha256": bindSHA,
		},
		"engine": map[string]any{
			"adapter": evidence.LocalAdapter, "family": "llama-cpp", "backend": "cpu",
			"installation_path": instPath, "installation_sha256": instSHA,
			"working_directory": workDir, "environment": map[string]any{},
			"startup_args": startupAny,
		},
		"model": map[string]any{
			"kind": "gguf", "local_path": modelPath,
			"template_path": tmplPath, "template_sha256": tmplSHA,
		},
		"generation": map[string]any{"max_tokens": int64(64), "temperature": 0.0},
		"conditions": map[string]any{
			"context_size": int64(4096), "allow_unknown_environment": true,
			"ac_online": true, "profile": "performance", "governor": "performance", "epp": "performance",
		},
		"output":     map[string]any{"root": filepath.Join(workDir, "out"), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
	}
	bundleDoc := map[string]any{"schema_version": int64(3), "bundle_id": "unit", "version": "v1"}
	opts := PreflightOptions{
		Bundle: bundleDoc,
		InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: 5050, StartTicks: 888000, Executable: exePath,
				Argv: append([]string{exePath}, startupArgs...), CWD: workDir, SameUser: true,
			}, nil
		},
		VerifyListener: func(host string, port, rootPID int, _ bool) (int, string, error) {
			return rootPID, fmt.Sprintf("tcp://%s:%d/pid:%d", host, port, rootPID), nil
		},
		ObserveWorkers: func(int) ([]map[string]any, error) { return workerRows, nil },
		EnvironmentFn: func(context.Context, map[string]any) (map[string]any, error) {
			return map[string]any{
				"platform": sys, "ac_online": true, "profile": "performance",
				"governor": "performance", "epp": "performance",
				"mem_available_bytes": int64(4 * 1024 * 1024),
			}, nil
		},
		DiskFreeFn: func(string) (int64, error) { return 4 * 1024 * 1024, nil },
	}

	res, err := StaticPreflight(context.Background(), cfg, opts)
	if err != nil {
		t.Fatalf("local StaticPreflight failed (%s/%s): %v", runtime.GOOS, runtime.GOARCH, err)
	}
	if res.LocalEngine == nil {
		t.Fatal("expected LocalEngine payload populated")
	}

	badWorkers := opts
	badWorkers.ObserveWorkers = func(int) ([]map[string]any, error) { return []map[string]any{}, nil }
	_, err = StaticPreflight(context.Background(), cfg, badWorkers)
	assertPreflightCode(t, err, "local_engine_bound_service_changed")

	// AdmitLocalHost persists local_service to host-state.json via hostlock.Lock.
	lockDir := t.TempDir()
	lock, err := hostlock.Acquire(filepath.Join(lockDir, hostlock.LockFileName), filepath.Join(lockDir, hostlock.StateFileName))
	if err != nil {
		t.Fatalf("hostlock.Acquire: %v", err)
	}
	defer lock.Release()

	if err := AdmitLocalHost(lock, cfg, res); err != nil {
		t.Fatalf("AdmitLocalHost: %v", err)
	}
	persisted, err := hostlock.ReadStateFile(filepath.Join(lockDir, hostlock.StateFileName))
	if err != nil || persisted == nil || persisted.LocalService == nil {
		t.Fatalf("expected persisted local_service, got %+v err=%v", persisted, err)
	}
	if persisted.LocalService.Service.PID != 5050 || len(persisted.LocalService.Service.Workers) != 1 {
		t.Fatalf("unexpected persisted local_service: %+v", persisted.LocalService)
	}

	// RequireGone fails while worker is alive, passes when gone.
	err = RequireGone(persisted.LocalService.Service, func(pid int) (int64, error) {
		if pid == 5051 {
			return 888001, nil
		}
		return 0, os.ErrNotExist
	})
	assertPreflightCode(t, err, "previous_local_process_still_alive")
	if err := RequireGone(persisted.LocalService.Service, func(int) (int64, error) {
		return 0, os.ErrNotExist
	}); err != nil {
		t.Fatalf("RequireGone expected nil when processes exited, got %v", err)
	}
}

func TestVerifyBoundServiceLinuxVLLMListenerIdentityRoundTrip(t *testing.T) {
	workDir, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pyPath, pySHA := writeTempRegularFile(t, workDir, "python3", "#!/bin/sh\necho vllm\n")
	modelDir := filepath.Join(workDir, "qwen3-dir")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	modelDir, err = evidence.ResolvePath(modelDir)
	if err != nil {
		t.Fatal(err)
	}
	dev, ino, _ := platforms.FileDeviceInode(modelDir)

	startupArgs := []string{
		"-m", "vllm.entrypoints.openai.api_server",
		"--model", modelDir, "--max-model-len", "4096",
		"--host", "127.0.0.1", "--port", "8000",
	}
	startupAny := make([]any, len(startupArgs))
	for i, a := range startupArgs {
		startupAny[i] = a
	}
	rawListener := "linux:tcp:127.0.0.1:8000:pid:4242"
	// Binding side passes runtime.GOOS ("linux"); runtime preflight passes PlatformName ("Linux").
	bindSrc, bindID := evidence.FormatLocalListenerIdentity("linux", "vllm", "127.0.0.1", 8000, 4242, rawListener)
	if bindSrc != "psutil:TCP:LISTEN:pid" || bindID != rawListener {
		t.Fatalf("linux vllm bind listener = (%q, %q), want psutil %q", bindSrc, bindID, rawListener)
	}
	instSHA := strings.Repeat("a", 64)
	runtimeDoc := map[string]any{
		"installation": map[string]any{
			"family":            "vllm",
			"executable":        pyPath,
			"working_directory": workDir,
		},
	}
	bindingDoc := map[string]any{
		"schema_version":      int64(evidence.SchemaVersion),
		"definition":          "local-engine-binding.v1",
		"installation_sha256": instSHA,
		"service": map[string]any{
			"pid": int64(4242), "start_ticks": int64(999000),
			"origin": "http://127.0.0.1:8000", "address": "127.0.0.1", "port": int64(8000),
			"executable_sha256": pySHA,
			"argv_sha256":       engines.CanonicalArgvSHA256(append([]string{pyPath}, startupArgs...)),
			"cwd_sha256":        engines.CanonicalPathSHA256(workDir),
			"listener_inode":    nil, "listener_identity": bindID, "listener_source": bindSrc,
			"model_binding": map[string]any{
				"engine": "vllm", "path": modelDir,
				"device": int64(dev), "inode": int64(ino), "source": "verified_startup_directory_identity",
			},
			"workers": []any{},
		},
	}
	cfg := map[string]any{
		"endpoint": map[string]any{
			"url": "http://127.0.0.1:8000", "server_pid": int64(4242), "process_start_ticks": int64(999000),
		},
		"engine": map[string]any{
			"family": "vllm", "installation_sha256": instSHA,
			"working_directory": workDir, "startup_args": startupAny,
		},
		"model":      map[string]any{"local_path": modelDir},
		"conditions": map[string]any{"context_size": int64(4096)},
	}
	opts := PreflightOptions{
		PlatformSystem: "Linux",
		InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: 4242, StartTicks: 999000, Executable: pyPath,
				Argv: append([]string{pyPath}, startupArgs...), CWD: workDir, SameUser: true,
			}, nil
		},
		VerifyListener: func(host string, port, rootPID int, _ bool) (int, string, error) {
			return rootPID, fmt.Sprintf("linux:tcp:%s:%d:pid:%d", host, port, rootPID), nil
		},
		ObserveWorkers: func(int) ([]map[string]any, error) { return nil, nil },
	}

	svcDoc, err := VerifyBoundService(context.Background(), cfg, runtimeDoc, bindingDoc, nil, "Linux", opts)
	if err != nil {
		t.Fatalf("VerifyBoundService Linux vllm round-trip failed: %v", err)
	}
	if svcDoc["listener_source"] != "psutil:TCP:LISTEN:pid" || svcDoc["listener_identity"] != rawListener {
		t.Fatalf("Linux vllm serviceDoc listener = (%v, %v), want psutil %q",
			svcDoc["listener_source"], svcDoc["listener_identity"], rawListener)
	}

	// Darwin ("darwin" / "Darwin") vllm keeps macOS lsof identity.
	darSrc, darID := evidence.FormatLocalListenerIdentity("Darwin", "vllm", "127.0.0.1", 8000, 4242, rawListener)
	if darSrc != "lsof:TCP:LISTEN:pid" || darID != "macos:tcp:127.0.0.1:8000:pid:4242" {
		t.Fatalf("Darwin vllm listener = (%q, %q), want lsof macos", darSrc, darID)
	}
}
