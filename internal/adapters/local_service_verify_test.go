package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func writeAdapterTempFile(t *testing.T, dir, name, content string) (string, string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := evidence.ResolvePath(p)
	if err != nil {
		t.Fatal(err)
	}
	return resolved, evidence.SHA256Bytes([]byte(content))
}

func localVerifyFixture(t *testing.T) (cfg, runtimeDoc, bindingDoc map[string]any, base platforms.LiveProcessSnapshot) {
	t.Helper()
	dir, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pyPath, pySHA := writeAdapterTempFile(t, dir, "python3", "#!/bin/sh\n")
	modelDir := filepath.Join(dir, "model")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if modelDir, err = evidence.ResolvePath(modelDir); err != nil {
		t.Fatal(err)
	}
	dev, ino, _ := platforms.FileDeviceInode(modelDir)
	args := []string{"-m", "vllm.entrypoints.openai.api_server", "--model", modelDir, "--max-model-len", "4096", "--host", "127.0.0.1", "--port", "8000"}
	argsAny := make([]any, len(args))
	for i, arg := range args {
		argsAny[i] = arg
	}
	const installSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	listenerSource, listenerID := evidence.FormatLocalListenerIdentity("linux", "vllm", "127.0.0.1", 8000, 4242, "linux:tcp:127.0.0.1:8000:pid:4242")
	cfg = map[string]any{
		"endpoint":   map[string]any{"url": "http://127.0.0.1:8000", "server_pid": int64(4242), "process_start_ticks": int64(999000)},
		"engine":     map[string]any{"family": "vllm", "installation_sha256": installSHA, "working_directory": dir, "startup_args": argsAny},
		"model":      map[string]any{"local_path": modelDir},
		"conditions": map[string]any{"context_size": int64(4096)},
	}
	runtimeDoc = map[string]any{"installation": map[string]any{"family": "vllm", "executable": pyPath, "working_directory": dir}}
	bindingDoc = map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "definition": localBindingDefinition, "installation_sha256": installSHA,
		"service": map[string]any{
			"pid": int64(4242), "start_ticks": int64(999000), "origin": "http://127.0.0.1:8000", "address": "127.0.0.1", "port": int64(8000),
			"executable_sha256": pySHA,
			"argv_sha256":       engines.CanonicalArgvSHA256(append([]string{pyPath}, args...)),
			"cwd_sha256":        engines.CanonicalPathSHA256(dir),
			"listener_inode":    nil, "listener_identity": listenerID, "listener_source": listenerSource,
			"model_binding": map[string]any{"engine": "vllm", "path": modelDir, "device": int64(dev), "inode": int64(ino), "source": "verified_startup_directory_identity"},
			"workers":       []any{},
		},
	}
	base = platforms.LiveProcessSnapshot{
		PID: 4242, StartTicks: 999000, Executable: pyPath,
		Argv: append([]string{pyPath}, args...), CWD: dir, SameUser: true,
	}
	return cfg, runtimeDoc, bindingDoc, base
}

func TestVerifyBoundServiceRejectsRootChangeDuringWorkerObservation(t *testing.T) {
	cfg, runtimeDoc, bindingDoc, base := localVerifyFixture(t)
	listener := func(host string, port, rootPID int, _ bool) (int, string, error) {
		return rootPID, fmt.Sprintf("linux:tcp:%s:%d:pid:%d", host, port, rootPID), nil
	}
	verify := func(t *testing.T, mutate func(*platforms.LiveProcessSnapshot)) (map[string]any, error) {
		t.Helper()
		snap := base
		inspectCalls := 0
		svc, err := VerifyBoundService(context.Background(), cfg, runtimeDoc, bindingDoc, nil, BindVerifyOptions{
			PlatformSystem: "Linux",
			InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
				inspectCalls++
				return snap, nil
			},
			VerifyListener: listener,
			ObserveWorkers: func(int) ([]map[string]any, error) {
				mutate(&snap)
				return nil, nil
			},
		})
		if inspectCalls < 2 {
			t.Fatalf("root identity was not re-checked after worker observation (inspect calls=%d)", inspectCalls)
		}
		return svc, err
	}

	if _, err := verify(t, func(*platforms.LiveProcessSnapshot) {}); err != nil {
		t.Fatalf("unchanged root identity must verify: %v", err)
	}
	for _, tc := range []struct {
		name   string
		code   string
		mutate func(*platforms.LiveProcessSnapshot)
	}{
		{name: "cwd", code: "local_engine_service_changed", mutate: func(s *platforms.LiveProcessSnapshot) { s.CWD += "-moved" }},
		{name: "executable", code: "local_engine_service_changed", mutate: func(s *platforms.LiveProcessSnapshot) { s.Executable += "-swapped" }},
		{name: "argv", code: "local_engine_service_changed", mutate: func(s *platforms.LiveProcessSnapshot) {
			s.Argv = append(append([]string(nil), s.Argv...), "--extra")
		}},
		{name: "same-user", code: "local_engine_service_changed", mutate: func(s *platforms.LiveProcessSnapshot) { s.SameUser = false }},
		{name: "pid", code: "local_engine_service_changed", mutate: func(s *platforms.LiveProcessSnapshot) { s.PID++ }},
		{name: "start-ticks", code: "local_engine_pid_reused", mutate: func(s *platforms.LiveProcessSnapshot) { s.StartTicks++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, err := verify(t, tc.mutate)
			var pf *evidence.PreflightError
			if svc != nil || !errors.As(err, &pf) || pf.Code != tc.code {
				t.Fatalf("svc=%#v err=%v, want %s", svc, err, tc.code)
			}
		})
	}
}
