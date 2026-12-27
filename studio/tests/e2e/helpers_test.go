package e2e

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
	"inferyard/studio/internal/core"
)

const (
	fakeEngineModeMarker = ".inferyard-fake-mode"
	fakeBuildInfo        = "b10743-adfffbe41"
	fakeAnswer           = "假引擎固定应答"
	fakeNCtx             = 4096
	DisplayName          = "Fake E2E Model"
)

type Env struct {
	Workspace, Results, Models, Settings, CLIPath, HostLockDir string
	Options                                                    core.Options
}

type sharedBinary struct {
	once      sync.Once
	dir, path string
	err       error
}

var sharedCLI, sharedInferyardd sharedBinary

func exeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func (b *sharedBinary) build(t *testing.T, workDir, pkg, base string) string {
	t.Helper()
	b.once.Do(func() {
		dir, err := os.MkdirTemp("", "inferyard-e2e-"+base+"-*")
		if err != nil {
			b.err = fmt.Errorf("mkdir temp %s dir: %w", base, err)
			return
		}
		b.dir, b.path = dir, filepath.Join(dir, exeName(base))
		cmd := exec.Command("go", "build", "-o", b.path, pkg)
		cmd.Dir, cmd.Env = workDir, withEnv(os.Environ(), "CGO_ENABLED", "0")
		if out, err := cmd.CombinedOutput(); err != nil {
			b.err = fmt.Errorf("go build %s: %v\n%s", pkg, err, string(out))
		}
	})
	mustOK(t, b.err, "build %s", base)
	return b.path
}

func (b *sharedBinary) cleanup() {
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
	}
}

func TestMain(m *testing.M) {
	args, sidecar := os.Args[1:], fakeModeBesideExecutable()
	switch {
	case sidecar == "dima":
		runFakeDimaDriver(args)
		return
	case os.Getenv("INFERYARD_E2E_ECHO") == "1":
		serveRemoteNodeEchoServer()
		return
	case sidecar == "node" || os.Getenv("INFERYARD_E2E_NODE_FAKE") == "1":
		serveNodeOrStandaloneFake("node", args)
		return
	case sidecar == "standalone" || os.Getenv("INFERYARD_E2E_STANDALONE_FAKE") == "1":
		serveNodeOrStandaloneFake("standalone", args)
		return
	}
	if i := slices.Index(args, "--params-file"); i >= 0 && i+1 < len(args) {
		serveFakeEngine(args[i+1])
		return
	}
	code := m.Run()
	sharedInferyardd.cleanup()
	sharedCLI.cleanup()
	os.Exit(code)
}

func require(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func mustOK(t *testing.T, err error, format string, args ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", fmt.Sprintf(format, args...), err)
	}
}
func mustAPI(t *testing.T, apiErr *core.ApiError, format string, args ...any) {
	t.Helper()
	if apiErr != nil {
		t.Fatalf("%s: %+v", fmt.Sprintf(format, args...), apiErr)
	}
}
func envOr(name, fallback string) string { return cmp.Or(strings.TrimSpace(os.Getenv(name)), fallback) }
func mustJSON(v any) json.RawMessage     { data, _ := json.Marshal(v); return data }
func sha256Of(data []byte) []byte        { sum := sha256.Sum256(data); return sum[:] }
func sha256File(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	mustOK(t, err, "read %s", p)
	return hex.EncodeToString(sha256Of(data))
}
func evalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
		return resolved
	}
	return p
}
func writeFile(t *testing.T, dst string, data []byte, perm os.FileMode) {
	t.Helper()
	mustOK(t, os.MkdirAll(filepath.Dir(dst), 0o755), "mkdir %s", filepath.Dir(dst))
	mustOK(t, os.WriteFile(dst, data, perm), "write %s", dst)
}
func writeJSONFile(t *testing.T, dst string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	mustOK(t, err, "marshal %s", dst)
	writeFile(t, dst, data, 0o600)
}
func writeJSONIndentFile(dst string, v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return raw, os.WriteFile(dst, append(raw, '\n'), 0o600)
}
func copyExecutableFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	mustOK(t, err, "read %s", src)
	writeFile(t, dst, data, 0o755)
}
func stageFakeEngineBinary(t *testing.T, dst, mode string) {
	t.Helper()
	testBin, err := os.Executable()
	mustOK(t, err, "os.Executable")
	copyExecutableFile(t, testBin, dst)
	writeFile(t, filepath.Join(filepath.Dir(dst), fakeEngineModeMarker), []byte(mode+"\n"), 0o600)
}
func allowParallel(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv("INFERYARD_E2E_ROOT")) == "" {
		t.Parallel()
	}
}
func withEnv(environ []string, kv ...string) []string {
	out := append([]string(nil), environ...)
	for i := 0; i+1 < len(kv); i += 2 {
		key, val, replaced := kv[i], kv[i+1], false
		for j, entry := range out {
			if k, _, ok := strings.Cut(entry, "="); ok && (k == key || (runtime.GOOS == "windows" && strings.EqualFold(k, key))) {
				out[j], replaced = key+"="+val, true
			}
		}
		if !replaced {
			out = append(out, key+"="+val)
		}
	}
	return out
}
func (e *Env) CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = withEnv(os.Environ(), "INFERYARD_HOST_LOCK_DIR", e.HostLockDir)
	return cmd
}

func NewEnv(t *testing.T, cliPath string) *Env {
	t.Helper()
	root := t.TempDir()
	if keep := os.Getenv("INFERYARD_E2E_ROOT"); keep != "" {
		root = keep
		if _, sub, ok := strings.Cut(t.Name(), "/"); ok && sub != "" {
			root = filepath.Join(keep, strings.ReplaceAll(sub, "/", "_"))
		}
		mustOK(t, os.MkdirAll(root, 0o700), "mkdir %s", root)
	}
	root = evalPath(root)
	hostRoot, err := os.MkdirTemp(root, "host-")
	mustOK(t, err, "mkdir host")
	ws, settings := filepath.Join(root, "workspace"), filepath.Join(root, "settings.json")
	return &Env{
		Workspace: ws, Results: filepath.Join(ws, "results"), Models: filepath.Join(ws, "models"),
		Settings: settings, CLIPath: cliPath, HostLockDir: hostRoot,
		Options: core.Options{SettingsPath: settings, HostStatePath: filepath.Join(hostRoot, "host-state.json"), EngineStartTimeout: 30 * time.Second},
	}
}
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require(t, ok, "cannot resolve source path")
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}
func ResolveCLI(t *testing.T) string {
	t.Helper()
	if override := os.Getenv("INFERYARD_E2E_CLI"); override != "" {
		abs, err := filepath.Abs(override)
		mustOK(t, err, "abs CLI path")
		return abs
	}
	return sharedCLI.build(t, repoRoot(t), "./cmd/inferyard", "inferyard")
}
func freePortInt(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	mustOK(t, err, "listen free port")
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
func parseEnvDuration(name string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv(name))); err == nil && d > 0 {
		return d
	}
	return fallback
}

func newTestService(t *testing.T, env *Env, shutdownTimeout time.Duration, forceStop bool) *core.Service {
	t.Helper()
	svc, err := core.New(context.Background(), env.Options)
	mustOK(t, err, "core.New")
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if forceStop {
			_ = svc.ShutdownWithOptions(shutCtx, true)
		} else {
			_ = svc.Shutdown(shutCtx)
		}
	})
	return svc
}
func updateSettings(t *testing.T, svc *core.Service, fields map[string]any) {
	t.Helper()
	patch := make(map[string]json.RawMessage, len(fields))
	for k, v := range fields {
		patch[k] = mustJSON(v)
	}
	_, apiErr := svc.UpdateSettings(patch)
	mustAPI(t, apiErr, "UpdateSettings(%v)", fields)
}
func poll(timeout, interval time.Duration, cond func() bool) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(interval) {
		if cond() {
			return true
		}
	}
	return false
}
func waitUntil(t *testing.T, timeout, interval time.Duration, desc string, cond func() bool) {
	t.Helper()
	require(t, poll(timeout, interval, cond), "timed out after %s: %s", timeout, desc)
}
func waitEngineState(t *testing.T, svc *core.Service, wantState string, timeout time.Duration) {
	t.Helper()
	waitUntil(t, timeout, 100*time.Millisecond, "engine state "+wantState, func() bool {
		st := svc.Engine().State
		require(t, !(wantState == "running" && (st == "failed" || st == "orphaned")), "engine state %s", st)
		return st == wantState
	})
}
func waitManagedServiceState(t *testing.T, svc *core.Service, serviceID, wantState string, timeout time.Duration) core.EngineState {
	t.Helper()
	var found core.EngineState
	waitUntil(t, timeout, 100*time.Millisecond, "service "+serviceID+" state "+wantState, func() bool {
		st, ok := svc.ManagedService(serviceID)
		found = st
		if wantState == "gone" {
			return !ok || st.State == "stopped"
		}
		if wantState == "stopped_all" {
			return (!ok || st.State == "stopped") && len(svc.ManagedServices()) == 0
		}
		require(t, !(ok && st.State == "failed"), "service %s failed: %+v", serviceID, st.Error)
		return ok && st.State == wantState
	})
	return found
}
func assertServiceOwnerInDB(t *testing.T, ctx context.Context, workspace, serviceID string, wantPresent bool, wantSubstr string) {
	t.Helper()
	wdb, err := store.OpenWorkspaceDB(workspace, store.OpenOptions{RootDir: workspace, AllowDeleteFallback: true})
	mustOK(t, err, "OpenWorkspaceDB")
	defer func() { _ = wdb.Close() }()
	row, found, err := wdb.GetServiceOwner(ctx, serviceID)
	mustOK(t, err, "GetServiceOwner(%s)", serviceID)
	if wantPresent {
		require(t, found && (wantSubstr == "" || strings.Contains(row.OwnerJSON, wantSubstr)), "expected owner row %s (substr %q): found=%v raw=%s", serviceID, wantSubstr, found, row.OwnerJSON)
	} else {
		require(t, !found, "expected owner row %s removed from workspace.db, got %+v", serviceID, row)
	}
}

type servePlanCacheMark struct {
	inMemory     bool
	path, sha256 string
	modTime      time.Time
}

func globServePlans(t *testing.T, workspace string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(workspace, "serve", "*", "serve-plan.json"))
	mustOK(t, err, "glob serve-plan.json")
	return matches
}
func markCachedServePlan(t *testing.T, workspace string) servePlanCacheMark {
	t.Helper()
	matches := globServePlans(t, workspace)
	if len(matches) == 0 {
		return servePlanCacheMark{inMemory: true}
	}
	require(t, len(matches) == 1, "expected 0 or 1 serve-plan.json, got %v", matches)
	sentinel := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	mustOK(t, os.Chtimes(matches[0], sentinel, sentinel), "chtimes %s", matches[0])
	info, err := os.Stat(matches[0])
	mustOK(t, err, "stat %s", matches[0])
	return servePlanCacheMark{path: matches[0], modTime: info.ModTime(), sha256: sha256File(t, matches[0])}
}
func assertServePlanReused(t *testing.T, workspace string, mark servePlanCacheMark) {
	t.Helper()
	matches := globServePlans(t, workspace)
	if mark.inMemory {
		require(t, len(matches) == 0, "expected in-memory serve plan reuse, got %v", matches)
		return
	}
	require(t, len(matches) == 1 && matches[0] == mark.path, "expected cached serve-plan.json %s reused, got %v", mark.path, matches)
	info, err := os.Stat(mark.path)
	mustOK(t, err, "stat %s", mark.path)
	require(t, info.ModTime().Equal(mark.modTime) && sha256File(t, mark.path) == mark.sha256, "serve-plan.json %s rewritten", mark.path)
}
func httpGetBody(t *testing.T, rawURL string) (int, []byte) {
	t.Helper()
	resp, err := http.Get(rawURL)
	mustOK(t, err, "GET %s", rawURL)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, body
}
func httpGetJSON(t *testing.T, rawURL string, out any) {
	t.Helper()
	status, body := httpGetBody(t, rawURL)
	require(t, status == http.StatusOK && json.Unmarshal(body, out) == nil, "GET %s unexpected: status=%d body=%s", rawURL, status, string(body))
}
func discoverFakeAssets(t *testing.T, svc *core.Service, matchModel func(core.ModelAsset) bool) (modelName, engineName string) {
	t.Helper()
	waitUntil(t, 30*time.Second, 100*time.Millisecond, "discover fake assets", func() bool {
		reg := svc.Registry()
		for _, m := range reg.Models {
			if m.Available && matchModel(m) {
				modelName = m.Name
			}
		}
		for _, e := range reg.Engines {
			if strings.Contains(e.Path, "fake-llama") || strings.Contains(e.Name, "fake-llama") {
				engineName = e.Name
			}
		}
		return modelName != "" && engineName != ""
	})
	return
}

type schemaV3TOMLParams struct {
	DeviceID, ModelDisplayName, ModelRepo, ModelRev, ModelPath, TemplatePath, TemplateSHA string
	EngineRelease, BinaryPath, BinarySHA, ManifestPath, StartupArgsJSON                   string
	EndpointURL, BundlePath, BundleVersion, OutputRoot, BackgroundLoad                    string
	ServerPID, StartTicks, ContextSize, Threads, MaxTokens, Seed, MinAvailMem             int64
	Temperature, TopP                                                                     float64
	TopK                                                                                  int
	ExtraConditions, ExtraSections                                                        string
}

func formatSchemaV3TOML(p schemaV3TOMLParams) string {
	return fmt.Sprintf("schema_version = 3\n[device]\nid = %q\nclient_position = \"same_host_native\"\n"+
		"[model]\ndisplay_name = %q\nrepo = %q\nrevision = %q\npacking = \"Q4_K_M\"\nlocal_path = %q\ntemplate_path = %q\ntemplate_sha256 = %q\n"+
		"[engine]\nadapter = \"prism_llama_server_v1\"\nrelease = %q\nbackend = \"cpu\"\nbinary_path = %q\nbinary_sha256 = %q\nruntime_library_manifest = %q\nstartup_args = %s\n"+
		"[endpoint]\nurl = %q\nserver_pid = %d\nprocess_start_ticks = %d\n[bundle]\npath = %q\nversion = %q\n"+
		"[conditions]\ncontext_size = %d\nthreads = %d\nthreads_batch = %d\nslots = 1\ncache_policy = \"disabled\"\nac_online = true\nprofile = \"balanced\"\ngovernor = \"powersave\"\nepp = \"balance_performance\"\nmodel_loaded = true\nbackground_load = %q\n%s"+
		"[generation]\ntemperature = %v\ntop_p = %v\ntop_k = %d\nmin_p = 0.0\npresence_penalty = 0.0\nrepeat_penalty = 1.0\nseed = %d\nseed_support = \"supported\"\nreasoning_mode = \"off\"\nmax_tokens = %d\nstop = []\n"+
		"%s[output]\nroot = %q\nmin_available_memory_bytes = %d\nmin_disk_bytes = 5368709120\n",
		p.DeviceID, p.ModelDisplayName, p.ModelRepo, p.ModelRev, p.ModelPath, p.TemplatePath, p.TemplateSHA,
		p.EngineRelease, p.BinaryPath, p.BinarySHA, p.ManifestPath, p.StartupArgsJSON,
		p.EndpointURL, p.ServerPID, p.StartTicks, p.BundlePath, p.BundleVersion,
		p.ContextSize, p.Threads, p.Threads, p.BackgroundLoad, p.ExtraConditions,
		p.Temperature, p.TopP, p.TopK, p.Seed, p.MaxTokens, p.ExtraSections, p.OutputRoot, p.MinAvailMem)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

type FakeAssets struct {
	Dir, Model, Template, Params, Manifest, ModelSHA256, TemplateSHA256 string
}
type fakeParams struct {
	DisplayName  string         `json:"display_name"`
	ModelPath    string         `json:"model_path"`
	TemplatePath string         `json:"template_path"`
	NCtx         int            `json:"n_ctx"`
	Generation   map[string]any `json:"generation"`
}

func DefaultGeneration() map[string]any {
	return map[string]any{"seed": 42, "temperature": 0.7, "top_k": 20, "top_p": 0.8, "min_p": 0.0, "presence_penalty": 0.0, "repeat_penalty": 1.0, "max_tokens": 128}
}
func StartupArgs(modelPath, paramsPath, port string) []string {
	return []string{"-m", modelPath, "--host", "127.0.0.1", "--port", port, "-ngl", "0", "-t", "4", "-tb", "4", "--reasoning", "off", "--no-webui", "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0", "--params-file", paramsPath}
}
func writeFakeAssets(t *testing.T) *FakeAssets {
	t.Helper()
	dir := evalPath(t.TempDir())
	a := &FakeAssets{Dir: dir, Model: filepath.Join(dir, "fake-model.gguf"), Template: filepath.Join(dir, "chat-template.jinja"), Params: filepath.Join(dir, "fake-engine-params.json"), Manifest: filepath.Join(dir, "engine-sha256.json")}
	writeFile(t, a.Model, fakeGGUF(), 0o600)
	writeFile(t, a.Template, []byte("{{ messages }}"), 0o600)
	writeJSONFile(t, a.Params, fakeParams{DisplayName: DisplayName, ModelPath: a.Model, TemplatePath: a.Template, NCtx: fakeNCtx, Generation: DefaultGeneration()})
	a.ModelSHA256, a.TemplateSHA256 = sha256File(t, a.Model), sha256File(t, a.Template)
	return a
}

type fakeServerOpts struct {
	host, port, modelPath, alias, tmplFile string
	nCtx                                   int64
}

func parseFakeServerOpts(args []string, defaultPort string, defaultCtx int64) fakeServerOpts {
	o := fakeServerOpts{host: "127.0.0.1", port: defaultPort, nCtx: defaultCtx}
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--host":
			o.host, i = args[i+1], i+1
		case "--port":
			o.port, i = args[i+1], i+1
		case "-m", "--model":
			o.modelPath, i = args[i+1], i+1
		case "--alias", "--served-model-name":
			o.alias, i = args[i+1], i+1
		case "-c", "--ctx-size", "--context-length", "--max-model-len":
			o.nCtx, _ = strconv.ParseInt(args[i+1], 10, 64)
			i++
		case "--chat-template-file":
			o.tmplFile, i = args[i+1], i+1
		}
	}
	return o
}
func fakeModeBesideExecutable() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(exe), fakeEngineModeMarker))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

type fakeEngineSpec struct {
	host, port, alias, modelPath, chatTemplate, buildInfo string
	nCtx                                                  int64
	nodeMode                                              bool
	params                                                map[string]any
}
type fakeEngineServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	params   map[string]any
	calls    []string
	requests []map[string]any
}

func (f *fakeEngineServer) CallsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}
func (f *fakeEngineServer) RequestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func newFakeEngineHandler(spec fakeEngineSpec) (*fakeEngineServer, http.Handler) {
	spec.buildInfo = cmp.Or(spec.buildInfo, fakeBuildInfo)
	fe := &fakeEngineServer{params: maps.Clone(spec.params)}
	if fe.params == nil {
		fe.params = map[string]any{}
	}
	prism, mux := spec.nodeMode, http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if prism {
			writeJSON(w, map[string]any{"status": "ok"})
		} else {
			w.WriteHeader(http.StatusOK)
		}
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = fmt.Fprint(w, "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n")
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"data": []map[string]any{{"id": spec.alias, "object": "model"}}})
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		props := map[string]any{"model_path": spec.modelPath, "default_generation_settings": map[string]any{"n_ctx": spec.nCtx}}
		if spec.chatTemplate != "" {
			props["build_info"], props["total_slots"], props["chat_template"] = spec.buildInfo, 1, spec.chatTemplate
		}
		writeJSON(w, props)
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		fe.mu.Lock()
		cp := maps.Clone(fe.params)
		fe.mu.Unlock()
		slot := map[string]any{"id": 0, "is_processing": false, "params": cp}
		if prism {
			slot["n_ctx"] = spec.nCtx
		}
		writeJSON(w, []map[string]any{slot})
	})
	mux.HandleFunc("/apply-template", func(w http.ResponseWriter, r *http.Request) {
		rendered, _ := renderMessages(readBodyMap(r)["messages"])
		writeJSON(w, map[string]any{"prompt": rendered})
	})
	mux.HandleFunc("/tokenize", func(w http.ResponseWriter, r *http.Request) {
		content, _ := readBodyMap(r)["content"].(string)
		n := max(1, len(content)/4)
		toks := make([]int, n)
		for i := range toks {
			toks[i] = i
		}
		writeJSON(w, map[string]any{"tokens": toks})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		body := readBodyMap(r)
		rawMsgs, _ := body["messages"].([]any)
		rendered, _ := renderMessages(body["messages"])
		stream := body["stream"] == true
		promptN := max(1, len(rendered))
		if len(rendered) > 1000 {
			promptN = max(100, len(rendered)/4)
		}
		cachedN := 0
		if len(rawMsgs) > 1 && promptN > 10 {
			cachedN = int(float64(promptN) * 0.85)
		}
		uncachedN := max(1, promptN-cachedN)
		timings := map[string]any{
			"cache_n": cachedN, "prompt_n": uncachedN, "prompt_ms": 120.0,
			"predicted_n": 32, "predicted_ms": 500.0,
			"prompt_per_second": 2500.0, "predicted_per_second": 64.0,
		}
		if !prism {
			usage := map[string]any{
				"prompt_tokens":         promptN,
				"completion_tokens":     len(fakeAnswer),
				"prompt_tokens_details": map[string]any{"cached_tokens": cachedN},
			}
			if stream {
				writeStreamDone(w, map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": fakeAnswer}}}},
					map[string]any{"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": usage, "timings": timings})
			} else {
				writeJSON(w, map[string]any{"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": fakeAnswer}, "finish_reason": "stop"}}, "usage": usage, "timings": timings})
			}
			return
		}
		fe.mu.Lock()
		fe.requests = append(fe.requests, body)
		maps.Copy(fe.params, body)
		fe.mu.Unlock()
		outText := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><circle cx="50" cy="50" r="40"/></svg>`
		compN, finish := len(outText), "stop"
		choice := map[string]any{"index": 0, "finish_reason": finish, "message": map[string]any{"role": "assistant", "content": outText}}
		if stream {
			delete(choice, "message")
			choice["delta"] = map[string]any{"content": outText}
		}
		resp := map[string]any{
			"choices": []map[string]any{choice},
			"usage": map[string]any{
				"prompt_tokens":         promptN,
				"completion_tokens":     compN,
				"prompt_tokens_details": map[string]any{"cached_tokens": cachedN},
			},
			"timings": timings,
		}
		if stream {
			writeStreamDone(w, resp)
		} else {
			writeJSON(w, resp)
		}
	})
	return fe, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fe.mu.Lock()
		fe.calls = append(fe.calls, r.URL.Path)
		fe.mu.Unlock()
		mux.ServeHTTP(w, r)
	})
}

func newFakeAgentEngine(t *testing.T, modelPath string, nCtx int) *fakeEngineServer {
	t.Helper()
	fe, h := newFakeEngineHandler(fakeEngineSpec{modelPath: modelPath, alias: "synthetic-agent-model", buildInfo: evidence.PrismBuild, nCtx: int64(nCtx), nodeMode: true})
	fe.srv = httptest.NewServer(h)
	t.Cleanup(fe.srv.Close)
	return fe
}

func stageFakeDimaBinary(t *testing.T, dir string) string {
	t.Helper()
	dst := filepath.Join(dir, exeName("dima"))
	stageFakeEngineBinary(t, dst, "dima")
	return dst
}

func runFakeDimaDriver(args []string) {
	if slices.Contains(args, "--version") {
		fmt.Println("dima 0.4.2-e2e")
		return
	}
	if !slices.Contains(args, "exec") {
		return
	}
	cfgPath := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--model-config" {
			cfgPath = args[i+1]
		}
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake dima: read config: %v\n", err)
		os.Exit(1)
	}
	var cfg struct {
		DefaultModel struct {
			ModelID string `json:"modelId"`
		} `json:"defaultModel"`
		Providers []struct {
			BaseURL string `json:"baseUrl"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(rawCfg, &cfg); err != nil || len(cfg.Providers) == 0 {
		fmt.Fprintf(os.Stderr, "fake dima: invalid config\n")
		os.Exit(1)
	}
	promptBytes, _ := io.ReadAll(io.LimitReader(os.Stdin, 4*1024*1024))
	prompt := cmp.Or(strings.TrimSpace(string(promptBytes)), "Inspect repository and summarize.")
	endpoint := strings.TrimRight(cfg.Providers[0].BaseURL, "/") + "/chat/completions"
	token := os.Getenv("INFERYARD_PROXY_TOKEN")

	doTurn := func(messages []map[string]any) string {
		payload := map[string]any{
			"model":    cmp.Or(cfg.DefaultModel.ModelID, "synthetic-agent-model"),
			"stream":   false,
			"messages": messages,
		}
		body, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			fmt.Fprintf(os.Stderr, "fake dima: build req: %v\n", err)
			os.Exit(1)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fake dima: post %s: %v\n", endpoint, err)
			os.Exit(1)
		}
		defer resp.Body.Close()
		respBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			fmt.Fprintf(os.Stderr, "fake dima: status %d: %s\n", resp.StatusCode, string(respBytes))
			os.Exit(1)
		}
		var parsed struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		_ = json.Unmarshal(respBytes, &parsed)
		if len(parsed.Choices) > 0 && parsed.Choices[0].Message.Content != "" {
			return parsed.Choices[0].Message.Content
		}
		return "acknowledged"
	}

	msgs := []map[string]any{{"role": "user", "content": prompt}}
	reply1 := doTurn(msgs)
	msgs = append(msgs,
		map[string]any{"role": "assistant", "content": reply1},
		map[string]any{"role": "user", "content": "Verify the changes and summarize."},
	)
	_ = doTurn(msgs)
	fmt.Println(`{"type":"done","session_id":"e2e-dima-sess-1"}`)
}
func serveFakeEngineSpec(spec fakeEngineSpec) {
	_, h := newFakeEngineHandler(spec)
	if err := http.ListenAndServe(spec.host+":"+spec.port, h); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func serveFakeEngine(paramsPath string) {
	raw, err := os.ReadFile(paramsPath)
	var p fakeParams
	if err != nil || json.Unmarshal(raw, &p) != nil {
		os.Exit(2)
	}
	tmpl, err := os.ReadFile(p.TemplatePath)
	if err != nil {
		os.Exit(2)
	}
	o := parseFakeServerOpts(os.Args[1:], "8080", int64(p.NCtx))
	serveFakeEngineSpec(fakeEngineSpec{host: o.host, port: o.port, alias: p.DisplayName, modelPath: p.ModelPath, chatTemplate: string(tmpl), nCtx: int64(p.NCtx), params: p.Generation})
}
func serveNodeOrStandaloneFake(mode string, args []string) {
	if slices.Contains(args, "--version") {
		if mode == "node" {
			fmt.Println("prism-b10743-adfffbe")
		} else {
			fmt.Println("version: 10743 (adfffbe41)")
		}
		os.Exit(0)
	}
	if mode == "node" {
		o := parseFakeServerOpts(args, "8080", 4096)
		if o.alias == "" && o.modelPath != "" {
			o.alias = strings.TrimSuffix(filepath.Base(o.modelPath), filepath.Ext(o.modelPath))
		}
		tmpl := "{{ messages }}"
		if o.tmplFile != "" {
			if raw, err := os.ReadFile(o.tmplFile); err == nil {
				tmpl = string(raw)
			}
		}
		serveFakeEngineSpec(fakeEngineSpec{host: o.host, port: o.port, alias: o.alias, modelPath: o.modelPath, chatTemplate: tmpl, nCtx: o.nCtx, nodeMode: true, params: DefaultGeneration()})
		return
	}
	o := parseFakeServerOpts(args, "", 0)
	if o.alias == "" && o.modelPath != "" {
		o.alias = filepath.Base(o.modelPath)
	}
	if o.port == "" || o.modelPath == "" || o.nCtx <= 0 {
		os.Exit(2)
	}
	serveFakeEngineSpec(fakeEngineSpec{host: o.host, port: o.port, alias: o.alias, modelPath: o.modelPath, nCtx: o.nCtx})
}

func renderMessages(raw any) (all, first string) {
	msgs, _ := raw.([]any)
	var b strings.Builder
	for i, m := range msgs {
		if mm, ok := m.(map[string]any); ok {
			c, _ := mm["content"].(string)
			if i == 0 {
				first = c
			}
			b.WriteString(c + "\n")
		}
	}
	return b.String(), first
}
func readBodyMap(r *http.Request) map[string]any {
	defer r.Body.Close()
	body := map[string]any{}
	if data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)); err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &body)
	}
	return body
}
func writeJSON(w http.ResponseWriter, v any) {
	if data, err := json.Marshal(v); err == nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	} else {
		w.WriteHeader(http.StatusInternalServerError)
	}
}
func writeStreamDone(w http.ResponseWriter, chunks ...any) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	for _, c := range chunks {
		if data, err := json.Marshal(c); err == nil {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		}
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if fl != nil {
		fl.Flush()
	}
}

func fakeGGUF() []byte                    { return fakeGGUFNamed(DisplayName, fakeNCtx) }
func fakeGGUFWithContext(n uint32) []byte { return fakeGGUFNamed(DisplayName, n) }
func fakeGGUFNamed(displayName string, ctxLen uint32) []byte {
	var buf bytes.Buffer
	w32 := func(v uint32) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	w64 := func(v uint64) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	wStr := func(s string) { w64(uint64(len(s))); buf.WriteString(s) }
	buf.WriteString("GGUF")
	w32(3)
	w64(1)
	kvs := [][2]any{
		{"general.name", displayName}, {"general.architecture", "llama"}, {"general.file_type", uint32(0)},
		{"llama.context_length", ctxLen}, {"llama.block_count", uint32(1)}, {"llama.attention.head_count", uint32(1)},
		{"llama.attention.head_count_kv", uint32(1)}, {"llama.attention.key_length", uint32(64)}, {"tokenizer.chat_template", "{{ messages }}"},
	}
	w64(uint64(len(kvs)))
	for _, kv := range kvs {
		wStr(kv[0].(string))
		if s, ok := kv[1].(string); ok {
			w32(8)
			wStr(s)
		} else {
			w32(4)
			w32(kv[1].(uint32))
		}
	}
	return buf.Bytes()
}

func TestFakeGGUFFitsTight8GBAppleSiliconAt64K(t *testing.T) {
	modelPath := filepath.Join(t.TempDir(), "fake-262k.gguf")
	writeFile(t, modelPath, append(fakeGGUFWithContext(262144), make([]byte, 4096)...), 0o600)
	models, err := platforms.DiscoverModels(context.Background(), nil, modelPath)
	mustOK(t, err, "DiscoverModels")
	require(t, len(models) == 1 && models[0]["status"] == "available" && models[0]["block_count"] == int64(1) && models[0]["head_count_kv"] == int64(1) && models[0]["head_dim"] == int64(64), "unexpected fake GGUF: %+v", models)
	tightHW := map[string]any{
		"platform": "Darwin", "apple_silicon": true, "logical_cpus": int64(8), "memory_total_bytes": int64(8 * platforms.GIB),
		"memory_available_bytes": int64(164 * platforms.GIB / 100), "disk_free_bytes": int64(100 * platforms.GIB),
		"gpu": map[string]any{"devices": []any{map[string]any{"name": "Apple M2", "metal_supported": true}}},
	}
	require(t, platforms.RecommendWithContext(tightHW, models, false, 65536)["status"] == "recommended", "expected 64K preflight recommended on 1.64 GiB 8 GB M2")
}

const windowsFakeServerCS = `using System;using System.IO;using System.Net;using System.Net.Sockets;using System.Text;
class S{static string E(string s){return s.Replace("\\","\\\\").Replace("\"","\\\"");}
static void Main(string[] a){if(Array.IndexOf(a,"--version")>=0){Console.WriteLine("version: 10743 (adfffbe41)");Environment.Exit(0);}
string host="127.0.0.1",model="",alias="";int port=0;long nctx=0;
for(int i=0;i+1<a.Length;i++){if(a[i]=="--host")host=a[++i];else if(a[i]=="--port")int.TryParse(a[++i],out port);else if(a[i]=="-m"||a[i]=="--model")model=a[++i];else if(a[i]=="--alias")alias=a[++i];else if(a[i]=="-c"||a[i]=="--ctx-size")long.TryParse(a[++i],out nctx);}
if(alias==""&&model!="")alias=Path.GetFileName(model);if(port<=0||model==""||nctx<=0)Environment.Exit(2);
var l=new TcpListener(IPAddress.Parse(host),port);l.Start();
for(;;){try{using(var c=l.AcceptTcpClient())using(var ns=c.GetStream())using(var r=new StreamReader(ns,Encoding.ASCII)){
string line=r.ReadLine();if(line==null)continue;string[] p=line.Split(' ');string path=p.Length>1?p[1]:"/";int q=path.IndexOf('?');if(q>=0)path=path.Substring(0,q);int cl=0;while((line=r.ReadLine())!=null&&line.Length>0){if(line.StartsWith("Content-Length:",StringComparison.OrdinalIgnoreCase))int.TryParse(line.Substring(15).Trim(),out cl);}if(cl>0){char[] buf=new char[Math.Min(cl,65536)];for(int rem=cl;rem>0;){int n=r.Read(buf,0,Math.Min(rem,buf.Length));if(n<=0)break;rem-=n;}}
string st="200 OK",body="{}";if(path=="/health")body="{\"status\":\"ok\"}";else if(path=="/v1/models")body="{\"data\":[{\"id\":\""+E(alias)+"\",\"object\":\"model\"}]}";else if(path=="/props")body="{\"model_path\":\""+E(model)+"\",\"default_generation_settings\":{\"n_ctx\":"+nctx+"}}";else if(path=="/v1/chat/completions")body="{\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"\\u5047\\u5f15\\u64ce\\u56fa\\u5b9a\\u5e94\\u7b54\"},\"finish_reason\":\"stop\"}]}";else if(path=="/v1/responses"){st="404 Not Found";body="{\"error\":{\"message\":\"not found\"}}";}
byte[] b=Encoding.UTF8.GetBytes(body),h=Encoding.ASCII.GetBytes("HTTP/1.1 "+st+"\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: "+b.Length+"\r\n\r\n");
ns.Write(h,0,h.Length);ns.Write(b,0,b.Length);}}catch{}}}}`

type windowsCommunityProfile struct {
	Profile                string            `json:"profile"`
	Platform               string            `json:"platform"`
	Architecture           string            `json:"architecture"`
	Mode                   string            `json:"mode"`
	EngineRelease          string            `json:"engine_release"`
	Archives               json.RawMessage   `json:"archives"`
	EngineBinary           string            `json:"engine_binary"`
	RuntimeLibraryManifest string            `json:"runtime_library_manifest"`
	Libraries              map[string]string `json:"libraries"`
	Members                []struct {
		Role  string `json:"role"`
		Path  string `json:"path"`
		Bytes int64  `json:"bytes"`
	} `json:"members"`
}

func loadWindowsCommunityProfile(t *testing.T) (windowsCommunityProfile, []byte) {
	t.Helper()
	rawProfile, err := os.ReadFile(filepath.Join(repoRoot(t), "internal", "embedded", "data", "community", "profile", "prism-b10743-adfffbe-win-cpu-x64.json"))
	mustOK(t, err, "read Windows community profile")
	var profile windowsCommunityProfile
	mustOK(t, json.Unmarshal(rawProfile, &profile), "parse Windows community profile")
	require(t, profile.Profile != "" && profile.EngineRelease != "" && profile.EngineBinary != "" && profile.RuntimeLibraryManifest != "", "incomplete Windows community profile: %+v", profile)
	return profile, rawProfile
}

func setupWindowsCommunityFake(t *testing.T, workspace string) {
	t.Helper()
	profile, rawProfile := loadWindowsCommunityProfile(t)
	root := filepath.Join(workspace, "engines", "fake-llama")
	writeJSONFile(t, filepath.Join(root, filepath.FromSlash(profile.RuntimeLibraryManifest)), profile.Libraries)
	var exeBytes int64
	for _, m := range profile.Members {
		require(t, m.Role != "" && m.Path != "", "empty member: %+v", m)
		if rel := m.Role + "/" + m.Path; filepath.ToSlash(rel) == filepath.ToSlash(profile.EngineBinary) {
			exeBytes = m.Bytes
		} else {
			dst := filepath.Join(root, filepath.FromSlash(rel))
			writeFile(t, dst, nil, 0o600)
			mustOK(t, os.Truncate(dst, m.Bytes), "truncate %s", dst)
		}
	}
	require(t, exeBytes > 0, "profile %q missing engine binary %q", profile.Profile, profile.EngineBinary)
	csc, srcPath, exePath := filepath.Join(os.Getenv("SystemRoot"), "Microsoft.NET", "Framework64", "v4.0.30319", "csc.exe"), filepath.Join(t.TempDir(), "fake_server.cs"), filepath.Join(root, filepath.FromSlash(profile.EngineBinary))
	writeFile(t, srcPath, []byte(windowsFakeServerCS), 0o600)
	mustOK(t, os.MkdirAll(filepath.Dir(exePath), 0o755), "mkdir %s", filepath.Dir(exePath))
	if out, err := exec.Command(csc, "/nologo", "/optimize+", "/target:exe", "/out:"+exePath, srcPath).CombinedOutput(); err != nil {
		t.Fatalf("compile Windows fake server failed: %v\n%s", err, string(out))
	}
	info, err := os.Stat(exePath)
	require(t, err == nil && info.Size() <= exeBytes, "compiled fake exe size mismatch: err=%v info=%v max=%d", err, info, exeBytes)
	mustOK(t, os.Truncate(exePath, exeBytes), "pad fake llama-server.exe")
	writeJSONFile(t, filepath.Join(root, "runtime-receipt.json"), map[string]any{
		"kind": "community_runtime_receipt.v1", "schema_version": 3, "profile": profile.Profile, "profile_sha256": hex.EncodeToString(sha256Of(rawProfile)),
		"platform": profile.Platform, "architecture": profile.Architecture, "mode": profile.Mode, "engine_release": profile.EngineRelease,
		"archives": profile.Archives, "engine_binary": profile.EngineBinary, "runtime_library_manifest": profile.RuntimeLibraryManifest,
		"engine_sha256": profile.Libraries["llama-server.exe"], "libraries": profile.Libraries, "model_requests_sent": 0, "ready_to_run": false,
		"version": map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": "ok", "stderr": ""},
	})
}
