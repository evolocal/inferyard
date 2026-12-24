package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"inferyard/internal/adapters"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

func TestNInferLocalFormalRunAndVerifyWithMockServer(t *testing.T) {
	ctx := context.Background()
	workDir, err := evidence.ResolvePath(t.TempDir())
	mustNoErr(t, err)
	served := "smollm2-gate"
	exePath, exeSHA := writeTempRegularFile(t, workDir, "ninfer-kvmem-server.exe", "ninfer-binary")
	modelPath, _ := writeTempRegularFile(t, workDir, "qwen3.ninfer", "NINFER\x00mock")
	tmplPath, tmplSHA := writeTempRegularFile(t, workDir, "chat.jinja", "{{ messages[0].content }}\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(M{"status": "ok", "version": "0.19.ninfer1"})
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(M{"object": "list", "data": []any{M{"id": served, "object": "model"}}})
		case "/metrics":
			_, _ = w.Write([]byte("llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n"))
		case "/v1/chat/completions":
			var body M
			_ = json.NewDecoder(r.Body).Decode(&body)
			writeDefaultChat(w, body, "2米", 8, 2)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	parsed, err := url.Parse(srv.URL)
	mustNoErr(t, err)
	portInt, err := strconv.Atoi(parsed.Port())
	mustNoErr(t, err)

	installationDecl := M{
		"schema_version": int64(3), "definition": config.LocalInstallationDefinition, "family": "ninfer",
		"executable": exePath, "working_directory": workDir, "runtime_roots": []any{workDir}, "environment": M{},
	}
	runtimeDoc := M{
		"schema_version": int64(3), "definition": config.LocalRuntimeDefinition, "installation": installationDecl, "python": nil,
		"roots":                []any{M{"path": exePath, "entries": []any{M{"path": filepath.Base(exePath), "sha256": exeSHA, "size": int64(len("ninfer-binary")), "symlink": nil}}}},
		"unresolved_libraries": []any{},
	}
	runtimeRaw, err := canonicaljson.MarshalCompact(runtimeDoc)
	mustNoErr(t, err)
	runtimeSHA := evidence.SHA256Bytes(runtimeRaw)
	runtimePath := filepath.Join(workDir, "installation.json")
	mustNoErr(t, os.WriteFile(runtimePath, runtimeRaw, 0o644))

	startupArgs := []string{
		modelPath, "--max-context", "4096", "--model-id", served, "--kv-dtype", "int8",
		"--host-cache-mib", "1024", "--spec", "mtp", "--draft-tokens", "4", "--adaptive-mtp",
		"--host", parsed.Hostname(), "--port", parsed.Port(),
	}
	const fakePID, fakeTicks = 55501, int64(555001)
	listenerSrc, listenerID := evidence.FormatLocalListenerIdentity(platforms.PlatformName(), "ninfer", parsed.Hostname(), portInt, fakePID, fmt.Sprintf("tcp://%s:%d/pid:%d", parsed.Hostname(), portInt, fakePID))
	dev, ino, okDev := platforms.FileDeviceInode(modelPath)
	assertT(t, okDev, "FileDeviceInode(%s) failed", modelPath)
	svcDoc := M{
		"pid": int64(fakePID), "start_ticks": fakeTicks, "origin": srv.URL, "address": parsed.Hostname(), "port": int64(portInt),
		"executable_sha256": exeSHA, "argv_sha256": engines.CanonicalArgvSHA256(append([]string{exePath}, startupArgs...)),
		"cwd_sha256": engines.CanonicalPathSHA256(workDir), "listener_inode": nil,
		"listener_identity": listenerID, "listener_source": listenerSrc,
		"model_binding": M{"engine": "ninfer", "path": modelPath, "device": int64(dev), "inode": int64(ino), "source": "verified_startup_file_identity"},
		"workers":       []any{},
	}
	bindingDoc := M{"schema_version": int64(3), "definition": "local-engine-binding.v1", "installation_sha256": runtimeSHA, "service": svcDoc}
	bindPath := filepath.Join(workDir, "binding.json")
	bindSHA, _ := writeJSONFile(t, bindPath, bindingDoc)

	bundlePath := filepath.Join(workDir, "bundle.json")
	_, _ = writeJSONFile(t, bundlePath, M{
		"schema_version": int64(3), "bundle_id": "ninfer-local-v3", "version": "3.1.0", "language": "zh-CN",
		"task_protocol": "quality", "license_note": "synthetic", "answer_policy": testAnswerPolicy,
		"cases": []any{mathCase("math-01", "计算1+1米", 2, "2米")},
	})
	cfgDoc := baseTrialSections(filepath.Join(workDir, "runs"), bundlePath, "3.1.0", 0, 64, true)
	cfgDoc["definition"] = evidence.LocalConfigDefinition
	cfgDoc["device"] = M{"id": "LOCAL-NINFER-1", "client_position": "same_host_native"}
	cfgDoc["safety"] = M{"interval_seconds": float64(5), "check_environment": false}
	cfgDoc["endpoint"] = M{"url": srv.URL, "server_pid": int64(fakePID), "process_start_ticks": fakeTicks, "binding_path": bindPath, "binding_sha256": bindSHA}
	cfgDoc["model"] = M{
		"kind": "ninfer", "display_name": served, "repo": "local/ninfer", "revision": "v1", "packing": "NInfer",
		"local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA,
	}
	cfgDoc["engine"] = M{
		"adapter": adapters.LocalOpenAIAdapterID, "family": "ninfer", "served_model": served, "backend": "cuda",
		"installation_path": runtimePath, "installation_sha256": runtimeSHA, "working_directory": workDir,
		"environment": M{}, "startup_args": stringSliceToAny(startupArgs),
	}
	cfgPath := filepath.Join(workDir, "cfg.json")
	_, _ = writeJSONFile(t, cfgPath, cfgDoc)

	runtimeFileID, err := config.HashFileCached(ctx, runtimePath, runtimeSHA)
	mustNoErr(t, err)
	templateFileID, err := config.HashFileCached(ctx, tmplPath, tmplSHA)
	mustNoErr(t, err)
	bindingFileID, err := config.HashFileCached(ctx, bindPath, bindSHA)
	mustNoErr(t, err)
	files := []config.FileIdentity{runtimeFileID, templateFileID, bindingFileID}
	envSnap := M{"platform": platforms.PlatformName(), "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "mem_available_bytes": int64(8 << 30)}
	envAdm := EnvironmentAdmission(asMap(cfgDoc["conditions"]), envSnap, false, nil)
	localEngine := M{"runtime": runtimeDoc, "binding": bindingDoc}
	lockDir := filepath.Join(workDir, "locks")
	mustNoErr(t, os.MkdirAll(lockDir, 0o700))
	fakeTicksFn := func(int) (int64, error) { return fakeTicks, nil }
	res := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath: cfgPath, LockPath: filepath.Join(lockDir, hostlock.LockFileName), StatePath: filepath.Join(lockDir, hostlock.StateFileName),
		PreflightFn: func(context.Context, M, PreflightOptions) (PreflightResult, error) {
			return PreflightResult{
				Identity: M{
					"origin": srv.URL, "process": svcDoc, "environment": envSnap, "verification": "verified",
					"environment_admission": envAdm, "device_preflight": M{"hardware": M{"disk_free_bytes": int64(20 << 30)}},
					"local_engine": localEngine,
				},
				Process: svcDoc, Environment: envSnap, EnvironmentAdmission: envAdm, LocalEngine: localEngine,
				Files: files, Origin: srv.URL, Address: parsed.Hostname(), Port: portInt,
				DiskFreeBytes: int64(20 << 30), ProcessStartTicksFn: fakeTicksFn,
			}, nil
		},
		AdapterFactory: func(_ M, opts adapters.Options) (adapters.Adapter, error) {
			opts.BindingVerifier = func(context.Context, M) (M, error) { return compactCopyMap(svcDoc), nil }
			opts.StartTicks = fakeTicksFn
			return adapters.NewLocalEngineAdapter(opts.Origin, opts)
		},
		SamplerFactory: mockMemorySampler, EnvironmentFn: func(context.Context) (M, error) { return envSnap, nil },
		ProcessStartTicksFn: fakeTicksFn,
	})
	assertT(t, res.ExitCode == 0 && res.Status == "finished" && res.EvidenceDir != nil, "ninfer local run failed: %+v", res)
	td := verifyRunDir(t, *res.EvidenceDir, true)
	assertT(t, td.Summary["completeness"] == "complete" && td.Summary["stop_reason"] == "plan_finished", "unexpected summary: %#v", td.Summary)
	obs, err := td.Evidence.Observation("startup_parameters", "pre_idle", "")
	assertT(t, err == nil && obs != nil && asString(obs["family"]) == "ninfer", "startup_parameters: %#v err=%v", obs, err)
}
