package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCLILinkInspectInstallTakeoverAndProfileIdempotency(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix CLI link path test")
	}
	home := t.TempDir()
	bundleDir := filepath.Join(t.TempDir(), "app", "Contents", "MacOS")
	studioBin := filepath.Join(bundleDir, "inferyard-studio")
	bundledCLI := filepath.Join(bundleDir, "inferyard")
	mustWriteFile(t, studioBin, []byte("#!/bin/sh\n"), 0o755)
	mustWriteFile(t, bundledCLI, []byte("#!/bin/sh\necho ok\n"), 0o755)
	conflictDir := filepath.Join(t.TempDir(), "other-bin")
	mustWriteFile(t, filepath.Join(conflictDir, "inferyard"), []byte("#!/bin/sh\n"), 0o755)

	env := CLILinkEnv{
		GOOS: "darwin", ExecutablePath: func() (string, error) { return studioBin, nil },
		HomeDir:  func() (string, error) { return home, nil },
		PathEnv:  func() string { return "/usr/bin" },
		ShellEnv: func() string { return "/bin/zsh" },
	}
	bundledCLIResolved, err := filepath.EvalSymlinks(bundledCLI)
	must(t, err)
	st := inspectPlatformCLILink(env)
	if st.State != CLILinkNotInstalled || st.BundledPath != bundledCLIResolved {
		t.Fatalf("expected not_installed, got %+v", st)
	}

	// Install creates symlink + writes ~/.zshrc idempotently (no duplicate marker on repeat).
	st, apiErr := installPlatformCLILink(env)
	if apiErr != nil || st.State != CLILinkLinked || !st.InPATH {
		t.Fatalf("installPlatformCLILink: %+v err=%+v", st, apiErr)
	}
	zshrc := filepath.Join(home, ".zshrc")
	raw1, err := os.ReadFile(zshrc)
	must(t, err)
	const marker = "# Added by InferYard Studio"
	if !strings.Contains(string(raw1), marker) {
		t.Fatalf("expected shell profile marker in .zshrc: %q", string(raw1))
	}
	_, apiErr = installPlatformCLILink(env)
	if apiErr != nil {
		t.Fatalf("repeat install failed: %+v", apiErr)
	}
	raw2, _ := os.ReadFile(zshrc)
	if strings.Count(string(raw2), marker) != 1 {
		t.Fatalf("expected idempotent profile edit, got %q", string(raw2))
	}

	// Stale symlink repair updates target pointing to an old bundled inferyard path.
	linkPath := filepath.Join(home, ".local", "bin", "inferyard")
	_ = os.Remove(linkPath)
	requireSymlink(t, filepath.Join(t.TempDir(), "InferYard Studio.app", "Contents", "MacOS", "inferyard"), linkPath)
	repaired, st := repairPlatformCLILinkIfNeeded(env)
	if !repaired || st.State != CLILinkLinked {
		t.Fatalf("expected stale symlink repaired, repaired=%v st=%+v", repaired, st)
	}

	// Conflict on PATH triggers takeover path cleanly.
	env.PathEnv = func() string { return conflictDir + string(os.PathListSeparator) + "/usr/bin" }
	if st := inspectPlatformCLILink(env); len(st.Conflicts) == 0 {
		t.Fatalf("expected PATH conflict detected: %+v", st)
	}
}

func TestChatSQLiteFallbackThinkSplitterAndMagpieOnboarding(t *testing.T) {
	// Legacy chat-sessions.json fallback loads when studio.db has 0 sessions.
	ws := initTestWorkspace(t)
	settingsDir := t.TempDir()
	settingsPath := filepath.Join(settingsDir, "settings.json")
	mustWriteFile(t, settingsPath, []byte(`{"workspace_root": `+`"`+filepath.ToSlash(ws)+`"`+`}`), 0o600)
	legacyRaw, _ := json.Marshal(map[string]any{
		"sessions": []ChatSession{{ID: "legacy-chat-1", TargetID: "svc-1", Title: "Old Chat", UpdatedAt: time.Now().UTC()}},
	})
	mustWriteFile(t, filepath.Join(settingsDir, "chat-sessions.json"), legacyRaw, 0o600)

	s := newTestService(t, ws, func(o *Options) { o.SettingsPath = settingsPath })
	snap := s.ChatSnapshot()
	if len(snap.Sessions) != 1 || snap.Sessions[0].ID != "legacy-chat-1" {
		t.Fatalf("expected legacy chat fallback, got %+v", snap.Sessions)
	}
	created := s.CreateChatSession("svc-2", ChatParams{Temperature: 0.3})
	if created.ID == "" || !s.DeleteChatSession(created.ID) {
		t.Fatalf("create/delete chat session failed: %+v", created)
	}

	// <think> tag splitter separates reasoning and answer across chunk boundaries.
	var sp thinkTagSplitter
	var think, ans strings.Builder
	for _, chunk := range []string{"<thi", "nk>step 1</th", "ink>Hello"} {
		th, ct := sp.Feed(chunk)
		think.WriteString(th)
		ans.WriteString(ct)
	}
	th, ct := sp.Flush()
	think.WriteString(th)
	ans.WriteString(ct)
	if think.String() != "step 1" || ans.String() != "Hello" {
		t.Fatalf("thinkTagSplitter mismatch: think=%q ans=%q", think.String(), ans.String())
	}

	// Magpie deep link, CLI command, and probe deps.
	link := MagpieImportDeepLink("http://127.0.0.1:11435/v1")
	if !strings.HasPrefix(link, "magpie://import?") || !strings.Contains(MagpieCLICommand("http://127.0.0.1:11435/v1"), "magpie import") {
		t.Fatalf("unexpected Magpie link/cmd: %q", link)
	}
	magpieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"magpie","version":"1.2.3"}`))
	}))
	defer magpieSrv.Close()
	cfgDir := t.TempDir()
	mustWriteFile(t, filepath.Join(cfgDir, "magpie", "settings.json"), []byte(`{"port":3425}`), 0o600)
	mustWriteFile(t, filepath.Join(cfgDir, "magpie", "providers.json"), []byte(`[{"id":"inferyard","off":false,"chat":"http://127.0.0.1:11435/v1","models":["current"]}]`), 0o600)
	ms := detectMagpieWithDeps(t.Context(), magpieProbeDeps{
		goos: "darwin", getenv: func(k string) string {
			if k == "XDG_CONFIG_HOME" {
				return cfgDir
			}
			return ""
		},
		readFile: os.ReadFile, stat: os.Stat, lookPath: func(string) (string, error) { return "/usr/local/bin/magpie", nil },
		httpClient: magpieSrv.Client(), helloURL: func(int) string { return magpieSrv.URL },
		gatewayBaseURL: "http://127.0.0.1:11435/v1", gatewayRunning: true,
	})
	if !ms.Installed || !ms.Running || !ms.ProviderConfigured || !ms.ProviderURLMatches || ms.Version != "1.2.3" {
		t.Fatalf("unexpected MagpieStatus: %+v", ms)
	}

	// Starter recommendation parsing + fallback + WizardExecute invalid command rejection.
	fb := StaticFallbackStarterRecommendation()
	if fb.ModelID == "" || fb.Engine == "" {
		t.Fatalf("invalid static fallback starter: %+v", fb)
	}
	if _, apiErr := s.WizardExecute(t.Context(), WizardRequest{Command: "not-a-valid-command"}); apiErr == nil {
		t.Fatal("expected invalid wizard command rejected")
	}
}

func TestCoreConcurrentAccessRaceSafety(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	var guard NodeRuntimeGuard
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 20 {
				s.Bus.Publish("race.evt", map[string]any{"worker": id, "iter": j})
				_ = s.Registry()
				_ = s.ManagedServices()
				_ = s.ChatSnapshot()
				gen := guard.Switch(LocalNodeID)
				guard.CommitSnapshot(LocalNodeID, gen, NodeRuntimeSlice{NodeID: LocalNodeID}, uint64(j+1))
			}
		}(i)
	}
	wg.Wait()
}
