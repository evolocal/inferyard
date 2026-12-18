package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/store"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
)

type ownerFixture struct {
	mu       sync.Mutex
	ticks    int64
	failure  error
	signals  []os.Signal
	onSignal func(os.Signal)
}

func (f *ownerFixture) read(int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failure != nil {
		return 0, f.failure
	}
	if f.ticks == 0 {
		return 0, os.ErrNotExist
	}
	return f.ticks, nil
}
func (f *ownerFixture) signal(_ int64, sig os.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, sig)
	if f.onSignal != nil {
		f.onSignal(sig)
	}
	return nil
}
func (f *ownerFixture) set(ticks int64, err error) {
	f.mu.Lock()
	f.ticks, f.failure = ticks, err
	f.mu.Unlock()
}
func (f *ownerFixture) sent() []os.Signal {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]os.Signal(nil), f.signals...)
}

func ownerService(t *testing.T, f *ownerFixture) (*Service, string) {
	t.Helper()
	workspace := t.TempDir()
	path := ownerPath(workspace)
	must(t, writeEngineOwner(path, engineOwner{PID: 4242, StartTicks: 123, Endpoint: "http://127.0.0.1:8080", LogFile: "engine.log", Candidate: "candidate-1"}))
	settings := filepath.Join(t.TempDir(), "settings.json")
	mustWriteJSON(t, settings, UserSettings{WorkspaceRoot: &workspace}, 0o600)
	s := newTestService(t, Options{
		SettingsPath: settings, ProcessStartTicks: f.read, SignalProcess: f.signal, OrphanStopTimeout: time.Millisecond,
	})
	return s, path
}

func assertOwnerGone(t *testing.T, path string) {
	t.Helper()
	mustNotExist(t, path)
}

func TestOrphanExplicitStopAndRecheck(t *testing.T) {
	for _, mode := range []string{"term", "kill", "reused-before-stop", "reused-after-term"} {
		t.Run(mode, func(t *testing.T) {
			f := &ownerFixture{ticks: 123}
			f.onSignal = func(sig os.Signal) {
				if mode == "term" || sig == os.Kill {
					f.ticks = 0
				}
				if mode == "reused-after-term" {
					f.ticks = 456
				}
			}
			s, path := ownerService(t, f)
			if s.Engine().State != "orphaned" || s.Engine().Pid != 4242 || len(f.sent()) != 0 {
				t.Fatal(s.Engine(), f.sent())
			}
			if mode == "reused-before-stop" {
				f.set(456, nil)
			}
			if state, e := s.StopOrphanEngine(); e != nil || state.State != "stopping" && state.State != "stopped" {
				t.Fatal(state, e)
			}
			wait(t, func() bool { return s.Engine().State == "stopped" })
			assertOwnerGone(t, path)
			want := map[string][]os.Signal{
				"term": {syscall.SIGTERM}, "kill": {syscall.SIGTERM, os.Kill},
				"reused-before-stop": nil, "reused-after-term": {syscall.SIGTERM},
			}[mode]
			if !reflect.DeepEqual(f.sent(), want) {
				t.Fatal(f.sent(), want)
			}
		})
	}
}

func TestConfigureEngineProcessInheritsHostEnvAndStripsLoaderInjection(t *testing.T) {
	workingDir := t.TempDir()
	for k, v := range map[string]string{
		"HF_ENDPOINT": "https://hf-mirror.com", "TOKENIZERS_PARALLELISM": "false",
		"MODEL_METADATA": `{"homepage":"https://models.example","contact":"ops@example.org"}`,
		"OPENAI_API_KEY": "sk-host-secret", "PGPASSWORD": "pg-secret", "HF_TOKEN": "hf_host_secret",
		"HTTPS_PROXY":           "http://user:pa,ss;1'2@proxy.example.com:8080",
		"DYLD_INSERT_LIBRARIES": "/tmp/evil.dylib", "LD_PRELOAD": "/tmp/evil.so",
		"TMPDIR": "/var/folders/b6/bw1r91nj0qsgngw4gmnhtc940000gn/T/com.apple.testmanagerd",
	} {
		t.Setenv(k, v)
	}
	cmd := exec.Command("/bin/echo")
	must(t, configureEngineProcess(cmd, Startup{
		Local: true, WorkingDirectory: workingDir,
		Environment: map[string]string{"CUDA_VISIBLE_DEVICES": "0", "DYLD_INSERT_LIBRARIES": "/tmp/override.dylib"},
	}))
	for _, want := range []string{
		"HF_ENDPOINT=https://hf-mirror.com", "TOKENIZERS_PARALLELISM=false",
		`MODEL_METADATA={"homepage":"https://models.example","contact":"ops@example.org"}`, "CUDA_VISIBLE_DEVICES=0",
	} {
		if !slices.Contains(cmd.Env, want) {
			t.Fatalf("expected %s in cmd.Env", want)
		}
	}
	if runtime.GOOS != "windows" && !slices.Contains(cmd.Env, "TMPDIR=/tmp") {
		t.Fatalf("expected long TMPDIR clamped to /tmp, got %v", cmd.Env)
	}
	for _, forbidden := range []string{
		"DYLD_INSERT_LIBRARIES=/tmp/evil.dylib", "DYLD_INSERT_LIBRARIES=/tmp/override.dylib",
		"LD_PRELOAD=/tmp/evil.so", "OPENAI_API_KEY=sk-host-secret", "PGPASSWORD=pg-secret",
		"HF_TOKEN=hf_host_secret", "HTTPS_PROXY=http://user:pa,ss;1'2@proxy.example.com:8080",
	} {
		if slices.Contains(cmd.Env, forbidden) {
			t.Fatalf("unexpected blocked/secret variable in cmd.Env: %s", forbidden)
		}
	}
}

func TestConfigureEngineProcessIsolatesLocalVLLMLoopbackIPC(t *testing.T) {
	workingDir := t.TempDir()
	t.Setenv("VLLM_HOST_IP", "")
	t.Setenv("GLOO_SOCKET_IFNAME", "")

	localVLLM := exec.Command("/bin/echo")
	must(t, configureEngineProcess(localVLLM, Startup{Local: true, Family: "vllm", WorkingDirectory: workingDir}))
	if !slices.Contains(localVLLM.Env, "VLLM_HOST_IP=127.0.0.1") {
		t.Fatalf("expected VLLM_HOST_IP=127.0.0.1 for loopback vLLM, got %v", localVLLM.Env)
	}
	if wantIf := map[string]string{"darwin": "lo0", "linux": "lo"}[runtime.GOOS]; wantIf != "" && !slices.Contains(localVLLM.Env, "GLOO_SOCKET_IFNAME="+wantIf) {
		t.Fatalf("expected GLOO_SOCKET_IFNAME=%s, got %v", wantIf, localVLLM.Env)
	}

	customVLLM := exec.Command("/bin/echo")
	must(t, configureEngineProcess(customVLLM, Startup{
		Local: true, Family: "vllm", WorkingDirectory: workingDir,
		Environment: map[string]string{"VLLM_HOST_IP": "127.0.0.2", "GLOO_SOCKET_IFNAME": "custom0"},
	}))
	if !slices.Contains(customVLLM.Env, "VLLM_HOST_IP=127.0.0.2") || !slices.Contains(customVLLM.Env, "GLOO_SOCKET_IFNAME=custom0") {
		t.Fatalf("expected explicit vLLM IPC env preserved, got %v", customVLLM.Env)
	}

	lanVLLM := exec.Command("/bin/echo")
	must(t, configureEngineProcess(lanVLLM, Startup{Local: true, Family: "vllm", LANAccess: true, WorkingDirectory: workingDir}))
	if slices.Contains(lanVLLM.Env, "VLLM_HOST_IP=127.0.0.1") {
		t.Fatalf("did not expect loopback VLLM_HOST_IP forced when LANAccess=true, got %v", lanVLLM.Env)
	}
}

func TestServiceOwnersDBMigrationOrphanCleanupAndActiveLogProtection(t *testing.T) {
	ws := t.TempDir()
	mustWriteJSON(t, filepath.Join(ws, "preparation.json"), map[string]any{"kind": "community_init.v1"}, 0o600)

	// 1. Seed legacy engine-owner.json + .lock (dead) and engine-owners/svc-legacy.json + .lock (alive standalone).
	legacyMain := ownerPath(ws)
	must(t, writeEngineOwner(legacyMain, engineOwner{
		PID: 99100, StartTicks: 10, Endpoint: "http://127.0.0.1:48891", LogFile: "engine-dead.log", Candidate: "cand-dead",
	}))
	mustWriteFile(t, legacyMain+".lock", []byte(""), 0o600)

	legacySvcPath := serviceOwnerPath(ws, "svc-legacy")
	must(t, writeEngineOwner(legacySvcPath, engineOwner{
		ServiceID: "svc-legacy", PID: 4242, StartTicks: 777, Origin: EngineOriginStandalone,
		Family: "llama-cpp", Engine: "llama-cpp", Model: "/models/qwen.gguf", ModelName: "qwen.gguf",
		Port: 48892, Endpoint: "http://127.0.0.1:48892", LogFile: "engine-legacy-live.log", Candidate: "cand-live",
	}))
	mustWriteFile(t, legacySvcPath+".lock", []byte(""), 0o600)
	mustWriteFile(t, filepath.Join(ws, "logs", "engine-legacy-live.log"), []byte("live"), 0o600)
	mustWriteFile(t, filepath.Join(ws, "logs", "engine-db-live.log"), []byte("db-live"), 0o600)
	mustWriteFile(t, filepath.Join(ws, "logs", "engine-old.log"), []byte("old"), 0o600)

	// Seed an additional live service owner directly in workspace.db service_owners (not in memory yet).
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	must(t, err)
	dbOwnerRaw, err := json.Marshal(engineOwner{
		ServiceID: "svc-db-only", PID: 5252, StartTicks: 888, Origin: EngineOriginStandalone,
		Family: "llama-cpp", Engine: "llama-cpp", Model: "/models/other.gguf", ModelName: "other.gguf",
		Port: 48893, Endpoint: "http://127.0.0.1:48893", LogFile: "engine-db-live.log", Candidate: "cand-db",
	})
	must(t, err)
	must(t, wdb.UpsertServiceOwner(context.Background(), store.ServiceOwnerRow{
		ServiceID: "svc-db-only", IsPrimary: false, OwnerJSON: string(dbOwnerRaw),
	}))
	must(t, wdb.Close())

	f := &ownerFixture{}
	ticksMap := map[int64]int64{4242: 777, 5252: 888}
	settings := filepath.Join(t.TempDir(), "settings.json")
	mustWriteJSON(t, settings, UserSettings{WorkspaceRoot: &ws}, 0o600)
	s := newTestService(t, Options{
		SettingsPath: settings,
		ProcessStartTicks: func(pid int64) (int64, error) {
			if tk, ok := ticksMap[pid]; ok {
				return tk, nil
			}
			return 0, os.ErrNotExist
		},
		SignalProcess:     f.signal,
		OrphanStopTimeout: time.Millisecond,
	})

	// Dead legacy main owner and its .lock must be removed cleanly without writing back.
	assertOwnerGone(t, legacyMain)
	assertOwnerGone(t, legacyMain+".lock")
	// Live legacy standalone service must be adopted AND migrated into workspace.db (legacy file + .lock deleted).
	assertOwnerGone(t, legacySvcPath)
	assertOwnerGone(t, legacySvcPath+".lock")
	if st, ok := s.ManagedService("svc-legacy"); !ok || !st.Adopted || st.Pid != 4242 {
		t.Fatalf("expected svc-legacy adopted from legacy file, got %+v ok=%v", st, ok)
	}
	assertServiceOwnerPresentInDB(t, ws, "svc-legacy")
	assertServiceOwnerPresentInDB(t, ws, "svc-db-only")

	// CleanWorkspaceArtifacts must protect logs for BOTH adopted/DB live owners while deleting stale engine-old.log.
	if _, apiErr := s.CleanWorkspaceArtifacts(); apiErr != nil {
		t.Fatalf("CleanWorkspaceArtifacts failed: %+v", apiErr)
	}
	for _, keep := range []string{"engine-legacy-live.log", "engine-db-live.log"} {
		if _, statErr := os.Stat(filepath.Join(ws, "logs", keep)); statErr != nil {
			t.Fatalf("expected active engine log %s preserved after cleanup: %v", keep, statErr)
		}
	}
	if _, statErr := os.Stat(filepath.Join(ws, "logs", "engine-old.log")); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale engine-old.log removed, err=%v", statErr)
	}
}
