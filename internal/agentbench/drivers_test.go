package agentbench

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"inferyard/internal/dimahome"
	"inferyard/internal/proxy"
)

type stubExternalDriver struct {
	id           string
	displayName  string
	overhead     int
	protocolMode proxy.ProtocolMode
	available    bool
	onRun        func(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error)
}

func (s *stubExternalDriver) ID() string             { return s.id }
func (s *stubExternalDriver) DisplayName() string    { return s.displayName }
func (s *stubExternalDriver) BaseOverheadBytes() int { return s.overhead }
func (s *stubExternalDriver) DefaultProtocolMode(_ map[string]string) proxy.ProtocolMode {
	if s.protocolMode != "" {
		return s.protocolMode
	}
	return proxy.ProtocolModeNativeChat
}
func (s *stubExternalDriver) Detect(_ context.Context, _ string) DriverInfo {
	return DriverInfo{
		ID:                s.id,
		DisplayName:       s.displayName,
		Available:         s.available,
		Version:           "1.0.0-stub",
		BaseOverheadBytes: s.overhead,
		External:          true,
	}
}
func (s *stubExternalDriver) Run(ctx context.Context, req DriverRunRequest) (DriverRunOutcome, error) {
	if s.onRun != nil {
		return s.onRun(ctx, req)
	}
	return DriverRunOutcome{ExitCode: 0}, nil
}

func TestDriverRegistryAndDefaultProtocolMode(t *testing.T) {
	t.Cleanup(func() { SetExternalDrivers(nil) })

	if !ValidDriverID("pi-intention-review-probe") || !ValidDriverID("dsh-1.0_beta") || ValidDriverID("") || ValidDriverID("Pi") || ValidDriverID("-bad") || ValidDriverID(strings.Repeat("a", 33)) {
		t.Fatal("ValidDriverID checks failed")
	}
	if !IsBuiltin("dima") || !IsBuiltin("CODEX") || IsBuiltin("pi-intention-review-probe") {
		t.Fatal("IsBuiltin checks failed")
	}

	dima, err := LookupDriver("dima")
	if err != nil || dima.DefaultProtocolMode(nil) != proxy.ProtocolModeNativeChat {
		t.Fatalf("dima default mode: drv=%v err=%v", dima, err)
	}
	if dima.DefaultProtocolMode(map[string]string{"provider_kind": "openai-responses"}) != proxy.ProtocolModeNativeResponses {
		t.Fatal("dima openai-responses protocol mode mismatch")
	}
	codex, err := LookupDriver("codex")
	if err != nil || codex.DefaultProtocolMode(nil) != proxy.ProtocolModeNativeResponses {
		t.Fatalf("codex default mode: drv=%v err=%v", codex, err)
	}

	errs := SetExternalDrivers([]Driver{
		nil,
		&stubExternalDriver{id: "Invalid_ID", displayName: "Bad"},
		&stubExternalDriver{id: "dima", displayName: "Shadow Dima"},
		&stubExternalDriver{id: "zeta", displayName: "Zeta", available: true},
		&stubExternalDriver{id: "alpha", displayName: "Alpha", available: true, protocolMode: proxy.ProtocolModeNativeResponses},
		&stubExternalDriver{id: "alpha", displayName: "Dup Alpha"},
	})
	if len(errs) != 4 {
		t.Fatalf("expected 4 rejection errors (nil, invalid, builtin collision, dup), got %d: %v", len(errs), errs)
	}

	all := ListDrivers()
	gotIDs := make([]string, len(all))
	for i, d := range all {
		gotIDs[i] = d.ID()
	}
	wantIDs := []string{"dima", "codex", "alpha", "zeta"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("ListDrivers IDs = %v, want %v", gotIDs, wantIDs)
	}

	d, err := LookupDriver("DIMA")
	if err != nil || d.DisplayName() != "Dima" {
		t.Fatalf("built-in dima overwritten or missing: drv=%v err=%v", d, err)
	}
	ext, err := LookupDriver("ALPHA")
	if err != nil || ext.DisplayName() != "Alpha" || ext.DefaultProtocolMode(nil) != proxy.ProtocolModeNativeResponses {
		t.Fatalf("LookupDriver(ALPHA) unexpected: drv=%v err=%v", ext, err)
	}
	if _, err := LookupDriver("missing-agent"); err == nil {
		t.Fatal("expected error for unknown driver")
	}

	detected := DetectDrivers(context.Background())
	if len(detected) != 4 || detected[2].ID != "alpha" || !detected[2].External || !detected[2].Available {
		t.Fatalf("DetectDrivers unexpected: %+v", detected)
	}

	if clearErrs := SetExternalDrivers(nil); len(clearErrs) != 0 {
		t.Fatalf("SetExternalDrivers(nil) errs: %v", clearErrs)
	}
	if len(ListDrivers()) != 2 {
		t.Fatalf("expected 2 built-ins after clear, got %d", len(ListDrivers()))
	}
}

func TestRunUsesExternalDriverOptionsAndDefaultProtocolMode(t *testing.T) {
	t.Cleanup(func() { SetExternalDrivers(nil) })

	var seenOpts map[string]string
	stub := &stubExternalDriver{
		id:           "pi-stub",
		displayName:  "Pi Stub",
		overhead:     4096,
		protocolMode: proxy.ProtocolModeNativeResponses,
		available:    true,
		onRun: func(_ context.Context, req DriverRunRequest) (DriverRunOutcome, error) {
			seenOpts = req.DriverOptions
			return DriverRunOutcome{ExitCode: 0}, nil
		},
	}
	if errs := SetExternalDrivers([]Driver{stub}); len(errs) != 0 {
		t.Fatalf("SetExternalDrivers: %v", errs)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	runDir := filepath.Join(t.TempDir(), "ext-run")
	res, err := Run(context.Background(), RunOptions{
		RunDir:                    runDir,
		UpstreamBaseURL:           upstream.URL + "/v1",
		ServedModel:               "demo",
		AgentID:                   "pi-stub",
		DriverOptions:             map[string]string{"mode": "fast"},
		DimaProviderKind:          "openai-responses",
		ContextTier:               Tier128K,
		Timeout:                   15 * time.Second,
		TargetStartOverrideTokens: 512,
	})
	if err != nil {
		t.Fatalf("Run with external driver: %v", err)
	}
	if seenOpts["mode"] != "fast" || seenOpts["provider_kind"] != "openai-responses" {
		t.Fatalf("unexpected DriverOptions passed to driver: %+v", seenOpts)
	}
	if res.Agent == nil || res.Agent.ID != "pi-stub" || res.Agent.ProtocolMode != proxy.ProtocolModeNativeResponses {
		t.Fatalf("unexpected agent info/protocol mode: %+v", res.Agent)
	}
}

func TestNormalizeVersionUTF8RuneBoundaries(t *testing.T) {
	cjk28 := "模型推理引擎版本信息校验测试数据二十二个汉字字符完整展示"
	if got := normalizeVersion(cjk28); !utf8.ValidString(got) || got != cjk28 {
		t.Fatalf("normalizeVersion(cjk28) = %q (valid=%v), want %q", got, utf8.ValidString(got), cjk28)
	}

	cjk80 := strings.Repeat("汉", 80)
	if got := normalizeVersion(cjk80); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 64 {
		t.Fatalf("normalizeVersion(cjk80) valid=%v runes=%d, want valid=true runes=64", utf8.ValidString(got), utf8.RuneCountInString(got))
	}

	emoji70 := strings.Repeat("🚀", 70)
	if got := normalizeVersion(emoji70); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 64 {
		t.Fatalf("normalizeVersion(emoji70) valid=%v runes=%d, want valid=true runes=64", utf8.ValidString(got), utf8.RuneCountInString(got))
	}

	ascii80 := strings.Repeat("a", 80)
	if got := normalizeVersion("\n  " + ascii80 + "\nsecond"); len(got) != 64 || got != strings.Repeat("a", 64) {
		t.Fatalf("normalizeVersion(ascii80) = %q (len=%d), want 64 'a's", got, len(got))
	}
	if got := normalizeVersion(" \n\t\n "); got != "unknown" {
		t.Fatalf("normalizeVersion(blank) = %q, want unknown", got)
	}
}

func TestBuildCodexExecArgsFeatureDetection(t *testing.T) {
	fullHelp := `Options:
      --strict-config
      --web-search <MODE>
      --no-read-memories
      --no-subagents
      --ephemeral
      --ignore-rules
`
	wantFull := []string{
		"exec", "--json", "--strict-config", "--web-search", "disabled",
		"--no-read-memories", "--no-subagents", "--ephemeral", "--ignore-rules",
		"--color", "never", "--sandbox", "workspace-write", "--cd", "/ws", "-o", "/out.txt", "-",
	}
	if got := buildCodexExecArgs(fullHelp, "/ws", "/out.txt"); !slices.Equal(got, wantFull) {
		t.Fatalf("full help args = %v, want %v", got, wantFull)
	}
	if got := buildCodexExecArgs("", "/ws", "/out.txt"); !slices.Equal(got, wantFull) {
		t.Fatalf("empty help fallback args = %v, want %v", got, wantFull)
	}

	olderHelp := `Options:
      --ephemeral
      --strict-config-legacy
      --color <COLOR>
`
	wantOlder := []string{
		"exec", "--json", "--ephemeral",
		"--color", "never", "--sandbox", "workspace-write", "--cd", "/ws", "-o", "/out.txt", "-",
	}
	if got := buildCodexExecArgs(olderHelp, "/ws", "/out.txt"); !slices.Equal(got, wantOlder) {
		t.Fatalf("older help args = %v, want %v", got, wantOlder)
	}
}

func assertNoDeletedDimaOrphans(t *testing.T) {
	t.Helper()
	orphans, err := dimahome.FindDeletedHomeOrphans()
	if err != nil {
		t.Fatalf("scan deleted-home dima orphans: %v", err)
	}
	if len(orphans) > 0 {
		t.Fatalf("detected deleted-home orphan dima daemons: %+v", orphans)
	}
}

func TestResolveBinaryFromCommonDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("common install dir layout test is POSIX-only")
	}
	home := t.TempDir()
	node24 := filepath.Join(home, ".local", "share", "mise", "installs", "node", "24.22.1", "bin")
	node20 := filepath.Join(home, ".local", "share", "mise", "installs", "node", "20.11.0", "bin")
	for _, dir := range []string{node24, node20} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	oldBin := filepath.Join(node20, "pi-intention-review-probe")
	newBin := filepath.Join(node24, "pi-intention-review-probe")
	for _, p := range []string{oldBin, newBin} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho stub\n"), 0o755); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/nonexistent")
	got, err := resolveBinary("pi-intention-review-probe", "")
	if err != nil {
		t.Fatalf("resolveBinary via mise fallback: %v", err)
	}
	if got != newBin {
		t.Fatalf("resolveBinary = %q, want latest mise version %q", got, newBin)
	}

	nonExec := filepath.Join(home, ".local", "bin", "pi-intention-review-probe")
	if err := os.MkdirAll(filepath.Dir(nonExec), 0o755); err != nil {
		t.Fatalf("mkdir local bin: %v", err)
	}
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\necho stub\n"), 0o644); err != nil {
		t.Fatalf("write non-exec: %v", err)
	}
	if got, err = resolveBinary("pi-intention-review-probe", ""); err != nil {
		t.Fatalf("resolveBinary after non-exec candidate: %v", err)
	}
	if got != newBin {
		t.Fatalf("resolveBinary skipped non-exec %q but returned %q, want mise %q", nonExec, got, newBin)
	}

	t.Setenv("HOME", t.TempDir())
	if _, err = resolveBinary("pi-intention-review-probe", ""); err == nil {
		t.Fatal("expected resolveBinary to fail with empty common dirs")
	}
}
