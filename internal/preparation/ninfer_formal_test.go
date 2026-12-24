package preparation

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func writePrepNInferV3(t *testing.T, path, template string, hasMTP bool) string {
	t.Helper()
	comps := map[string]any{
		"text": map[string]any{
			"config":    map[string]any{"model_type": "qwen3", "max_position_embeddings": int64(16384)},
			"resources": map[string]any{"chat_template.jinja": "r.chat_template"},
		},
	}
	if hasMTP {
		comps["mtp"] = map[string]any{"present": true}
	}
	dir := map[string]any{
		"metadata":   map[string]any{"name": "Qwen-NInfer-Formal"},
		"components": comps,
		"objects": []any{map[string]any{
			"id": "r.chat_template", "kind": "resource", "encoding": "raw_bytes_v1",
			"offset": int64(0), "bytes": int64(len(template)),
		}},
		"files": []any{map[string]any{"path": nil, "payload_bytes": int64(len(template))}},
	}
	rawDir, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	payloadStart := (32 + len(rawDir) + 4095) / 4096 * 4096
	buf := make([]byte, payloadStart+len(template))
	copy(buf, "NINFER\x00")
	buf[7] = 3
	binary.LittleEndian.PutUint64(buf[8:16], uint64(len(rawDir)))
	copy(buf[32:], rawDir)
	copy(buf[payloadStart:], template)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNInferFormalCandidateTemplateAndLaunch(t *testing.T) {
	root := t.TempDir()
	exe := writeBytes(t, filepath.Join(root, "bin", "ninfer-kvmem-server.exe"), []byte("ninfer-binary"), 0o755)
	instFile := writeTestInstallation(t, filepath.Join(root, "bin", "installation.json"), "ninfer", exe, filepath.Join(root, "bin"), nil, "", nil)
	inst, err := engines.ReadInstallation(instFile)
	if err != nil {
		t.Fatalf("ReadInstallation: %v", err)
	}
	tpl := "{% for m in messages %}{{ m.content }}{% endfor %}"
	model := writePrepNInferV3(t, filepath.Join(root, "qwen3.ninfer"), tpl, true)
	displayName, raw, err := candReadModelTemplate(model, "")
	if err != nil || displayName != "Qwen-NInfer-Formal" || string(raw) != tpl {
		t.Fatalf("candReadModelTemplate = (%q, %q, %v)", displayName, raw, err)
	}
	out := filepath.Join(root, "out")
	bctx := &candBatchContext{
		opts:         CreateCandidateOptions{ContextSize: IntPtr(4096), ServedModel: "smollm2-gate"},
		installation: inst, runtime: map[string]any{"installation": inst}, environment: map[string]any{},
		family: "ninfer", system: "Windows", modelInput: model, results: filepath.Join(root, "results"), port: 48857, batchContext: 4096,
	}
	spec, _, err := candResolveTargetLaunch(context.Background(), bctx, out, nil)
	if err != nil {
		t.Fatalf("candResolveTargetLaunch: %v", err)
	}
	if spec.backend != "cuda" || spec.context != 4096 || spec.served != "smollm2-gate" {
		t.Fatalf("unexpected launch spec: %+v", spec)
	}
	wantArgs := []string{
		model, "--max-context", "4096", "--model-id", "smollm2-gate", "--kv-dtype", "int8",
		"--host-cache-mib", "1024", "--spec", "mtp", "--draft-tokens", "4", "--adaptive-mtp",
		"--host", "127.0.0.1", "--port", "48857",
	}
	if !slices.Equal(spec.args, wantArgs) {
		t.Fatalf("ninfer args = %#v, want %#v", spec.args, wantArgs)
	}
	if err := engines.ValidateLocalArguments("ninfer", spec.args, model, 4096, ""); err != nil {
		t.Fatalf("ValidateLocalArguments: %v", err)
	}
	bundlePath := bindTestWriteBundle(t, root)
	bundleRaw, _ := os.ReadFile(bundlePath)
	var bundleDoc map[string]any
	if err := json.Unmarshal(bundleRaw, &bundleDoc); err != nil {
		t.Fatal(err)
	}
	cfg, _, _, err := candBuildLocalConfig(bctx, candBundleTarget{resolvedPath: bundlePath, bundle: bundleDoc, out: out}, spec, displayName, evidence.SHA256Bytes([]byte(tpl)))
	if err != nil {
		t.Fatalf("candBuildLocalConfig: %v", err)
	}
	eng, modelDoc := cfg["engine"].(map[string]any), cfg["model"].(map[string]any)
	if eng["adapter"] != LocalAdapter || eng["family"] != "ninfer" || eng["backend"] != "cuda" ||
		modelDoc["kind"] != "ninfer" || modelDoc["packing"] != "NInfer" {
		t.Fatalf("unexpected ninfer config: engine=%#v model=%#v", eng, modelDoc)
	}
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		t.Fatalf("ValidateRuntimeConfig: %v", err)
	}
}

func TestNInferCreateCandidateAndBindOnWindows(t *testing.T) {
	if _, _, err := config.CheckFamilyPlatform("ninfer"); err != nil {
		t.Skipf("ninfer host platform guard: %v", err)
	}
	ctx := context.Background()
	root := t.TempDir()
	exe := writeBytes(t, filepath.Join(root, "bin", testExeName("Windows", "ninfer-kvmem-server")), []byte("ninfer-binary"), 0o755)
	instFile := writeTestInstallation(t, filepath.Join(root, "bin", "installation.json"), "ninfer", exe, filepath.Join(root, "bin"), nil, "", nil)
	model := writePrepNInferV3(t, filepath.Join(root, "qwen3.ninfer"), "{{ messages[0].content }}", true)
	out := filepath.Join(root, "cand")
	if _, err := CreateLocalCandidates(ctx, CreateCandidateOptions{
		Installation: instFile, Model: model, Results: filepath.Join(root, "results"), Bundle: "zh-smoke", Out: out,
		System: "Windows", Arch: "x64", ServedModel: "smollm2-gate", ContextSize: IntPtr(4096),
		EnvSnapshot: func(context.Context) (map[string]any, error) {
			return map[string]any{"platform": "Windows", "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance"}, nil
		},
	}); err != nil {
		t.Fatalf("CreateLocalCandidates(ninfer): %v", err)
	}
	candPath := filepath.Join(out, "candidate.toml")
	cfg, err := config.LoadConfig(candPath)
	if err != nil {
		t.Fatal(err)
	}
	eng, modelDoc := cfg["engine"].(map[string]any), cfg["model"].(map[string]any)
	args, _ := stringSliceFromAny(eng["startup_args"])
	if eng["adapter"] != LocalAdapter || eng["family"] != "ninfer" || eng["backend"] != "cuda" ||
		modelDoc["kind"] != "ninfer" || !slices.Contains(args, "--spec") {
		t.Fatalf("create candidate mismatch: engine=%#v model=%#v args=%#v", eng, modelDoc, args)
	}
	desc, err := config.DescribeCandidateTyped(ctx, candPath, config.DescribeOptions{})
	if err != nil || desc.Family != "ninfer" || desc.Assets.Model.Kind != "ninfer" {
		t.Fatalf("DescribeCandidateTyped = (%+v, %v)", desc, err)
	}

	origTicks, origInspect, origListen, origWorkers := bindStartTicksFn, bindInspectLiveFn, bindVerifyListenerFn, bindObserveWorkersFn
	t.Cleanup(func() {
		bindStartTicksFn, bindInspectLiveFn, bindVerifyListenerFn, bindObserveWorkersFn = origTicks, origInspect, origListen, origWorkers
	})
	exeResolved, err := evidence.ResolvePathStrict(exe)
	if err != nil {
		t.Fatal(err)
	}
	workDir := strVal(eng["working_directory"])
	const fakePID, fakeTicks = 7777, int64(7777)
	bindStartTicksFn = func(int) (int64, error) { return fakeTicks, nil }
	bindObserveWorkersFn = func(int) ([]map[string]any, error) { return nil, nil }
	bindVerifyListenerFn = func(host string, port, pid int, _ bool) (int, string, error) {
		return pid, fmt.Sprintf("tcp://%s:%d/pid:%d", host, port, pid), nil
	}
	bindInspectLiveFn = func(int) (platforms.LiveProcessSnapshot, error) {
		return platforms.LiveProcessSnapshot{
			PID: fakePID, StartTicks: fakeTicks, Executable: exeResolved, CWD: workDir, SameUser: true,
			Argv: append([]string{exeResolved}, args...),
		}, nil
	}
	epMap, _ := asMap(cfg["endpoint"])
	epURL := strVal(epMap["url"])
	boundOut := filepath.Join(root, "bound")
	if _, err := BindLocalService(ctx, BindServiceOptions{CandidatePath: candPath, PID: fakePID, Endpoint: epURL, OutDir: boundOut}); err != nil {
		t.Fatalf("BindLocalService(ninfer): %v", err)
	}
	boundCfg, err := config.LoadConfig(filepath.Join(boundOut, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	ep, _ := asMap(boundCfg["endpoint"])
	bindingPath, bindingSHA := strVal(ep["binding_path"]), strVal(ep["binding_sha256"])
	gotBindingPath, err := evidence.ResolvePathStrict(bindingPath)
	if err != nil {
		t.Fatalf("resolve bound binding_path %q: %v", bindingPath, err)
	}
	wantBindingPath, err := evidence.ResolvePathStrict(filepath.Join(boundOut, "binding.json"))
	if err != nil {
		t.Fatalf("resolve expected binding path: %v", err)
	}
	rawBinding, err := os.ReadFile(gotBindingPath)
	if err != nil {
		t.Fatalf("read bound binding.json: %v", err)
	}
	gotInfo, err := os.Stat(gotBindingPath)
	if err != nil {
		t.Fatalf("stat bound binding.json: %v", err)
	}
	wantInfo, err := os.Stat(wantBindingPath)
	if err != nil {
		t.Fatalf("stat expected binding.json: %v", err)
	}
	pid, pidOK := strictInt(ep["server_pid"])
	ticks, ticksOK := strictInt(ep["process_start_ticks"])
	if strVal(ep["url"]) != epURL || !pidOK || pid != fakePID || !ticksOK || ticks != fakeTicks ||
		!os.SameFile(gotInfo, wantInfo) || len(bindingSHA) != 64 || evidence.SHA256Bytes(rawBinding) != bindingSHA {
		t.Fatalf("bound endpoint mismatch: %#v wantPath=%q gotPath=%q wantSHA=%s", ep, wantBindingPath, gotBindingPath, bindingSHA)
	}
	if _, err := config.DescribeCandidateTyped(ctx, filepath.Join(boundOut, "config.toml"), config.DescribeOptions{}); err != nil {
		t.Fatalf("DescribeCandidateTyped(bound): %v", err)
	}
}
