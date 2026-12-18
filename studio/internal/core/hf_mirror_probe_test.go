package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func TestEffectiveHFEndpointSettings(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	s := newNoCLIW3aService(t, t.TempDir())

	// 1. Never chosen (unset) without HF_ENDPOINT env defaults to hf-mirror.
	eff := s.Settings().Effective
	if eff.EffectiveHFEndpoint != HFMirrorEndpoint || eff.HFEndpointSource != HFEndpointSourceDefaultMirror || !eff.UseHFMirror {
		t.Fatalf("unset default effective HF endpoint = %q (%q, mirror=%v), want %q (%q)",
			eff.EffectiveHFEndpoint, eff.HFEndpointSource, eff.UseHFMirror, HFMirrorEndpoint, HFEndpointSourceDefaultMirror)
	}

	// 2. Valid HF_ENDPOINT env override still wins while the setting was never chosen.
	t.Setenv("HF_ENDPOINT", "https://custom-mirror.example/hf/")
	eff = s.Settings().Effective
	if eff.EffectiveHFEndpoint != "https://custom-mirror.example/hf" || eff.HFEndpointSource != HFEndpointSourceEnv {
		t.Fatalf("env override effective HF endpoint = %q (%q), want https://custom-mirror.example/hf (%q)",
			eff.EffectiveHFEndpoint, eff.HFEndpointSource, HFEndpointSourceEnv)
	}

	// 3. Invalid HF_ENDPOINT falls back to the mirror default.
	t.Setenv("HF_ENDPOINT", "http://insecure.example")
	eff = s.Settings().Effective
	if eff.EffectiveHFEndpoint != HFMirrorEndpoint || eff.HFEndpointSource != HFEndpointSourceDefaultMirror {
		t.Fatalf("invalid env effective HF endpoint = %q (%q), want mirror default", eff.EffectiveHFEndpoint, eff.HFEndpointSource)
	}

	// 4. Enabling use_hf_mirror takes precedence over HF_ENDPOINT env.
	t.Setenv("HF_ENDPOINT", "https://custom-mirror.example/hf")
	updated, apiErr := s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("true")})
	mustAPI(t, apiErr)
	if !updated.Effective.UseHFMirror ||
		updated.Effective.EffectiveHFEndpoint != HFMirrorEndpoint ||
		updated.Effective.HFEndpointSource != HFEndpointSourceMirrorSetting {
		t.Fatalf("mirror setting effective HF endpoint = %+v", updated.Effective)
	}

	// 5. Explicitly disabling pins the official source, overriding HF_ENDPOINT, and persists.
	updated, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	if updated.Effective.UseHFMirror ||
		updated.Effective.EffectiveHFEndpoint != provisioning.DefaultHFEndpoint ||
		updated.Effective.HFEndpointSource != HFEndpointSourceOfficialSetting {
		t.Fatalf("explicit off effective HF endpoint = %+v", updated.Effective)
	}
	if updated.Settings.UseHFMirror == nil || *updated.Settings.UseHFMirror {
		t.Fatalf("explicit off must persist as a non-nil false, got %+v", updated.Settings.UseHFMirror)
	}
	if persisted := s.Settings(); persisted.Settings.UseHFMirror == nil || *persisted.Settings.UseHFMirror {
		t.Fatalf("explicit off must survive a settings reload, got %+v", persisted.Settings.UseHFMirror)
	}

	// 6. Resetting to null returns to "never chosen" and the mirror default.
	t.Setenv("HF_ENDPOINT", "")
	updated, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("null")})
	mustAPI(t, apiErr)
	if updated.Settings.UseHFMirror != nil ||
		updated.Effective.EffectiveHFEndpoint != HFMirrorEndpoint ||
		updated.Effective.HFEndpointSource != HFEndpointSourceDefaultMirror {
		t.Fatalf("reset to unset = %+v / %+v", updated.Settings.UseHFMirror, updated.Effective)
	}
}

func TestServiceProbeHFMirror(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	s := newNoCLIW3aService(t, t.TempDir())

	var gotOpts provisioning.HFMirrorProbeOptions
	restore := SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		gotOpts = opts
		return provisioning.HFMirrorProbeResult{
			Endpoint:   opts.Endpoint,
			Status:     provisioning.HFMirrorProbeActive,
			HTTPStatus: 200,
		}
	})
	defer restore()

	rawProxy, _ := json.Marshal("http://127.0.0.1:7890")
	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{
		"use_hf_mirror":  json.RawMessage("true"),
		"download_proxy": rawProxy,
	})
	mustAPI(t, apiErr)

	resp, apiErr := s.ProbeHFMirror(context.Background())
	mustAPI(t, apiErr)
	if gotOpts.Endpoint != HFMirrorEndpoint || gotOpts.Timeout <= 0 {
		t.Fatalf("unexpected probe options: %+v", gotOpts)
	}
	if resp.Status != provisioning.HFMirrorProbeActive ||
		resp.HTTPStatus != 200 ||
		!resp.UseHFMirror ||
		resp.EffectiveHFEndpoint != HFMirrorEndpoint ||
		resp.HFEndpointSource != HFEndpointSourceMirrorSetting ||
		resp.CheckedAt == "" {
		t.Fatalf("unexpected probe response: %+v", resp)
	}

	// With mirror explicitly disabled the official source is pinned, and the manual probe
	// still targets hf-mirror.com so the settings row can report mirror reachability.
	_, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	t.Setenv("HF_ENDPOINT", "https://mirror.corp.example")
	resp, apiErr = s.ProbeHFMirror(context.Background())
	mustAPI(t, apiErr)
	if gotOpts.Endpoint != HFMirrorEndpoint ||
		resp.UseHFMirror ||
		resp.EffectiveHFEndpoint != provisioning.DefaultHFEndpoint ||
		resp.HFEndpointSource != HFEndpointSourceOfficialSetting {
		t.Fatalf("unexpected explicit-off probe: opts=%+v resp=%+v", gotOpts, resp)
	}

	// Resetting the setting to "never chosen" lets HF_ENDPOINT win again.
	_, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("null")})
	mustAPI(t, apiErr)
	resp, apiErr = s.ProbeHFMirror(context.Background())
	mustAPI(t, apiErr)
	if gotOpts.Endpoint != "https://mirror.corp.example" ||
		resp.EffectiveHFEndpoint != "https://mirror.corp.example" ||
		resp.HFEndpointSource != HFEndpointSourceEnv {
		t.Fatalf("unexpected env-override probe: opts=%+v resp=%+v", gotOpts, resp)
	}
}

func TestDownloadResultMirrorBypassedPropagation(t *testing.T) {
	sha := strings.Repeat("a", 64)
	res, ok := parseModelDownloadResult(map[string]any{
		"bytes":  int64(4096),
		"sha256": sha,
	}, t.TempDir())
	if !ok || res.Bytes != 4096 || res.Sha256 != sha {
		t.Fatalf("parseModelDownloadResult failed: ok=%v res=%+v", ok, res)
	}

	s := newNoCLIW3aService(t, t.TempDir())
	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("true")})
	mustAPI(t, apiErr)
	rev := strings.Repeat("b", 40)
	pinnedURL := "https://huggingface.co/org/repo/blob/" + rev + "/tiny.gguf"

	var gotEndpoint string
	restore := SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		gotEndpoint = opts.HFEndpoint
		return map[string]any{
			"bytes":  int64(2048),
			"sha256": sha,
		}, nil
	})
	defer restore()

	task, apiErr := s.CreateModelDownload(CreateDownloadRequest{SourceUrl: pinnedURL, OutName: "direct-mirror-model"}, "")
	mustAPI(t, apiErr)
	done := waitDownloadState(t, s, func(d DownloadTask) bool { return d.TaskId == task.TaskId && d.State == "done" })
	if gotEndpoint != HFMirrorEndpoint {
		t.Fatalf("expected HFEndpoint=%q, got %q", HFMirrorEndpoint, gotEndpoint)
	}
	if done.Result == nil || done.Result.Bytes != 2048 || done.Result.Sha256 != sha {
		t.Fatalf("unexpected DownloadTask.Result: %+v", done.Result)
	}
}

func TestStartNodeDownloadPassesHFEndpointForModel(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	ctx := context.Background()
	hub := newMockRemoteHub()
	peer := newMockNodePeer("node-a", "linux/amd64")
	peer.responses[remote.MethodNodeDownloadStart] = map[string]any{
		"task_id": "dl-1", "kind": "model", "title": "tiny", "state": "queued",
	}
	hub.peers[peer.info.NodeID] = peer
	svc, _ := newNodeTestService(t, hub)

	modelReq := NodeDownloadStartRequest{
		Kind:      "model",
		Title:     "tiny",
		SourceURL: "https://huggingface.co/org/repo/blob/" + strings.Repeat("a", 40) + "/tiny.gguf",
	}

	// 1. With the setting never chosen, model downloads pass the default hf-mirror endpoint.
	_, apiErr := svc.StartNodeDownload(ctx, "node-a", modelReq)
	mustAPI(t, apiErr)
	calls := peer.methodCalls(remote.MethodNodeDownloadStart)
	if len(calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(calls))
	}
	var p1 map[string]any
	must(t, json.Unmarshal(calls[0].Params, &p1))
	if p1["hf_endpoint"] != HFMirrorEndpoint {
		t.Fatalf("expected hf_endpoint=%q by default, got %+v", HFMirrorEndpoint, p1)
	}

	// 1b. Explicitly disabling pins the official endpoint for remote model downloads.
	_, apiErr = svc.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	_, apiErr = svc.StartNodeDownload(ctx, "node-a", modelReq)
	mustAPI(t, apiErr)
	calls = peer.methodCalls(remote.MethodNodeDownloadStart)
	var p1b map[string]any
	must(t, json.Unmarshal(calls[len(calls)-1].Params, &p1b))
	if p1b["hf_endpoint"] != provisioning.DefaultHFEndpoint {
		t.Fatalf("expected hf_endpoint=%q when explicitly disabled, got %+v", provisioning.DefaultHFEndpoint, p1b)
	}

	// 2. With use_hf_mirror=true, model downloads pass hf_endpoint=https://hf-mirror.com.
	_, apiErr = svc.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("true")})
	mustAPI(t, apiErr)
	_, apiErr = svc.StartNodeDownload(ctx, "node-a", modelReq)
	mustAPI(t, apiErr)
	calls = peer.methodCalls(remote.MethodNodeDownloadStart)
	var p2 map[string]any
	must(t, json.Unmarshal(calls[len(calls)-1].Params, &p2))
	if p2["hf_endpoint"] != HFMirrorEndpoint {
		t.Fatalf("expected hf_endpoint=%q for remote model download, got %+v", HFMirrorEndpoint, p2)
	}

	// 3. Engine downloads do not pass hf_endpoint.
	peer.responses[remote.MethodNodeDownloadStart] = map[string]any{
		"task_id": "dl-2", "kind": "engine", "title": "llama.cpp", "state": "queued",
	}
	_, apiErr = svc.StartNodeDownload(ctx, "node-a", NodeDownloadStartRequest{
		Kind:      "engine",
		Title:     "llama.cpp",
		SourceURL: "https://github.com/ggml-org/llama.cpp/releases/download/b1/llama.tar.gz",
	})
	mustAPI(t, apiErr)
	calls = peer.methodCalls(remote.MethodNodeDownloadStart)
	var p3 map[string]any
	must(t, json.Unmarshal(calls[len(calls)-1].Params, &p3))
	if _, exists := p3["hf_endpoint"]; exists {
		t.Fatalf("expected hf_endpoint omitted for remote engine download, got %+v", p3)
	}
}

func TestPolystrataProvisionEnvHFMirrorAndDisableXet(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	t.Setenv("HF_HUB_DISABLE_XET", "")
	s := newNoCLIW3aService(t, t.TempDir())

	// 1. Never chosen (unset) pins the default hf-mirror endpoint for the child process.
	if env := s.polystrataProvisionEnv(""); env == nil ||
		env["HF_ENDPOINT"] != HFMirrorEndpoint || env["HF_HUB_DISABLE_XET"] != "1" {
		t.Fatalf("expected default mirror env, got %+v", env)
	}

	// 2. Enabling use_hf_mirror overrides HF_ENDPOINT env and disables Xet by default.
	t.Setenv("HF_ENDPOINT", "https://custom-mirror.example")
	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("true")})
	mustAPI(t, apiErr)
	env := s.polystrataProvisionEnv("")
	if env["HF_ENDPOINT"] != HFMirrorEndpoint || env["HF_HUB_DISABLE_XET"] != "1" {
		t.Fatalf("expected mirror HF_ENDPOINT=%q and HF_HUB_DISABLE_XET=1, got endpoint=%q xet=%q",
			HFMirrorEndpoint, env["HF_ENDPOINT"], env["HF_HUB_DISABLE_XET"])
	}

	// 3. Explicit user HF_HUB_DISABLE_XET is preserved.
	t.Setenv("HF_HUB_DISABLE_XET", "0")
	env = s.polystrataProvisionEnv("")
	if env["HF_HUB_DISABLE_XET"] != "0" {
		t.Fatalf("expected explicit HF_HUB_DISABLE_XET=0 preserved, got %q", env["HF_HUB_DISABLE_XET"])
	}

	// 4. Explicitly disabling pins the official endpoint and leaves Xet alone.
	_, apiErr = s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	t.Setenv("HF_HUB_DISABLE_XET", "")
	env = s.polystrataProvisionEnv("")
	if env == nil || env["HF_ENDPOINT"] != provisioning.DefaultHFEndpoint {
		t.Fatalf("expected pinned official HF_ENDPOINT, got %+v", env)
	}
	if v, ok := env["HF_HUB_DISABLE_XET"]; ok && v == "1" {
		t.Fatalf("official endpoint must not force HF_HUB_DISABLE_XET=1, got %+v", env)
	}
}

func TestStudioPolystrataModelAcquireReachesChildWithMirrorEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake venv wrapper")
	}
	origPATH := os.Getenv("PATH")
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required for fake setup.py")
	}
	t.Setenv("HF_ENDPOINT", "https://inherited-parent.example")
	t.Setenv("HF_HUB_DISABLE_XET", "")

	tmp := t.TempDir()
	s := newNoCLIW3aService(t, tmp)
	t.Setenv("PATH", origPATH)
	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("true")})
	mustAPI(t, apiErr)

	instRoot := filepath.Join(tmp, "ps-inst")
	dataDir := filepath.Join(tmp, "ps-data")
	envOut := filepath.Join(tmp, "child-env.json")
	for _, dir := range []string{
		filepath.Join(instRoot, ".venv", "bin"),
		filepath.Join(instRoot, "terminal"),
		filepath.Join(instRoot, "engine", "build-metal"),
		dataDir,
	} {
		must(t, os.MkdirAll(dir, 0o755))
	}
	venvPy := filepath.Join(instRoot, ".venv", "bin", "python")
	must(t, os.WriteFile(venvPy, []byte("#!/bin/sh\nexec \""+py+"\" \"$@\"\n"), 0o755))
	setupPy := `import json, os, sys
from pathlib import Path
args = sys.argv[1:]
Path(` + fmt.Sprintf("%q", envOut) + `).write_text(json.dumps({
    "hf_endpoint": os.environ.get("HF_ENDPOINT", ""),
    "disable_xet": os.environ.get("HF_HUB_DISABLE_XET", ""),
    "strata_source": os.environ.get("STRATA_SOURCE", ""),
}), encoding="utf-8")
data_dir = Path(args[args.index("--data-dir") + 1])
root = Path(__file__).resolve().parent.parent
exe = root / "engine" / "build-metal" / "strata"
exe.write_text("#!/bin/sh\nexit 0\n")
exe.chmod(0o755)
pack = data_dir / "packs" / "q2_0"
pack.mkdir(parents=True, exist_ok=True)
cfg = root / "terminal" / "strata-q2_0.json"
cfg.write_text(json.dumps({"exe": str(exe), "cwd": str(root / "engine"), "args": ["--pack", str(pack), "--max-context", "8192"], "model_name": "qwen-q2_0"}))
print(json.dumps({"schema_version": 1, "event": "done", "run_config": str(cfg)}), flush=True)
`
	must(t, os.WriteFile(filepath.Join(instRoot, "terminal", "setup.py"), []byte(setupPy), 0o644))
	must(t, os.WriteFile(filepath.Join(instRoot, "terminal", "server.py"), []byte("# fake server\n"), 0o644))
	instFile := filepath.Join(instRoot, "installation.json")
	instRaw, _ := json.Marshal(map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "polystrata",
		"executable":        venvPy,
		"working_directory": filepath.Join(instRoot, "terminal"),
		"runtime_roots":     []string{instRoot, dataDir},
		"environment":       map[string]string{},
	})
	must(t, os.WriteFile(instFile, instRaw, 0o600))

	lin := [2]string{"Linux", "x64"}
	opts := polystrataModelAcquireOptions(&PolystrataModelRequest{
		Installation: instFile, Family: "qwen", Model: "Q2_0", Backend: "cuda", ModelSource: "huggingface",
	}, dataDir, "", s.polystrataProvisionEnv(""), provisioning.NewProgressEmitter(nil, nil))
	opts.PlatformInfo = &lin
	opts.DiskFreeFn = func(string) (int64, error) { return 500 * 1024 * 1024 * 1024, nil }

	if _, err := provisioning.AcquirePolystrataModel(context.Background(), opts); err != nil {
		if prepErr, ok := err.(*provisioning.PreparationError); ok {
			t.Fatalf("AcquirePolystrataModel failed: %v (details=%+v)", err, prepErr.Details)
		}
		t.Fatalf("AcquirePolystrataModel failed: %v", err)
	}
	raw, err := os.ReadFile(envOut)
	must(t, err)
	var got map[string]string
	must(t, json.Unmarshal(raw, &got))
	if got["hf_endpoint"] != HFMirrorEndpoint || got["disable_xet"] != "1" || got["strata_source"] != "huggingface" {
		t.Fatalf("child setup.py received unexpected env: %+v", got)
	}
}
