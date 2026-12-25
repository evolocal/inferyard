package clientconnect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProbeLocalGateway(t *testing.T) {
	ctx := context.Background()

	// Non-InferYard server (missing running/base_url) must be ignored during auto-scan.
	nonGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	}))
	defer nonGW.Close()
	uNon, _ := url.Parse(nonGW.URL)
	nonPort, _ := strconv.Atoi(uNon.Port())
	if _, err := probeLocalGatewayWithOptions(ctx, "", gatewayProbeOptions{host: "127.0.0.1", startPort: nonPort, endPort: nonPort}); err == nil {
		t.Fatal("auto-scan must ignore non-InferYard /health lacking running+base_url")
	}

	// Studio-like server with /health + /v1/models (deduplicating "current" & marking IsCurrent).
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":        "ok",
				"running":       true,
				"base_url":      srvURL + "/v1",
				"current_model": "current",
				"current_target": map[string]any{
					"model_id":       "qwen3-8b",
					"upstream_model": "qwen3-8b",
					"display_name":   "Qwen3 8B",
					"scope":          "local",
					"is_current":     true,
				},
			})
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data": []map[string]string{
					{"id": "current"},
					{"id": "qwen3-8b"},
					{"id": "gemma-27b"},
					{"id": "qwen3-8b"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	info, err := probeLocalGatewayWithOptions(ctx, "", gatewayProbeOptions{host: "127.0.0.1", startPort: port, endPort: port})
	if err != nil {
		t.Fatalf("auto-scan ProbeLocalGateway: %v", err)
	}
	if !info.Running || info.BaseURL != srvURL+"/v1" || info.CurrentModel != "current" || len(info.Routes) != 2 {
		t.Fatalf("unexpected scanned GatewayInfo: %+v", info)
	}
	if info.Routes[0].ModelID != "qwen3-8b" || !info.Routes[0].IsCurrent || info.Routes[0].DisplayName != "Qwen3 8B" ||
		info.Routes[1].ModelID != "gemma-27b" || info.Routes[1].IsCurrent {
		t.Fatalf("unexpected scanned routes: %+v", info.Routes)
	}

	// Explicit URL without /v1 and with /v1/.
	for _, raw := range []string{srvURL, srvURL + "/v1/"} {
		got, err := ProbeLocalGateway(ctx, raw)
		if err != nil || got.BaseURL != srvURL+"/v1" || len(got.Routes) != 2 {
			t.Fatalf("ProbeLocalGateway(%q): info=%+v err=%v", raw, got, err)
		}
	}

	// Explicit plain OpenAI server (404 on /health, 200 on /v1/models).
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "llama-3.2"}}})
			return
		}
		http.NotFound(w, r)
	}))
	defer plain.Close()
	gotPlain, err := ProbeLocalGateway(ctx, plain.URL)
	if err != nil || !gotPlain.Running || gotPlain.CurrentModel != "llama-3.2" || len(gotPlain.Routes) != 1 || !gotPlain.Routes[0].IsCurrent {
		t.Fatalf("ProbeLocalGateway(plain): info=%+v err=%v", gotPlain, err)
	}

	// Unreachable explicit URL and closed port range return errors.
	plain.Close()
	if _, err := ProbeLocalGateway(ctx, plain.URL); err == nil {
		t.Fatal("expected unreachable explicit URL error")
	}
	uClosed, _ := url.Parse(plain.URL)
	closedPort, _ := strconv.Atoi(uClosed.Port())
	if _, err := probeLocalGatewayWithOptions(ctx, "", gatewayProbeOptions{host: "127.0.0.1", startPort: closedPort, endPort: closedPort}); err == nil {
		t.Fatal("expected auto-scan error on closed port")
	}
}

func TestLaunchInTerminalCrossPlatformAndQuoting(t *testing.T) {
	if ShellQuote("") != "''" || ShellQuote("qwen3-8b") != "qwen3-8b" ||
		ShellQuote("a'b") != `'a'\''b'` || ShellQuote("$(id); rm -rf /") != "'$(id); rm -rf /'" {
		t.Fatal("ShellQuote mismatch")
	}

	// Invalid env key rejected before spawning anything.
	if err := launchInTerminalWithDeps(LaunchPlan{Binary: "/bin/echo", Env: map[string]string{"BAD;KEY": "1"}}, terminalLaunchDeps{goos: "darwin"}); err == nil {
		t.Fatal("expected error for invalid env key")
	}

	// Non-interactive: open uses runCmd, direct binary uses startCmd with merged env.
	var ran, started string
	var gotEnv []string
	baseDeps := terminalLaunchDeps{
		goos:    "darwin",
		environ: func() []string { return []string{"PATH=/usr/bin", "INFERYARD_API_KEY=old"} },
		runCmd:  func(n string, a, _ []string, _ string) error { ran = n + " " + strings.Join(a, " "); return nil },
		startCmd: func(n string, _ []string, e []string, d string) error {
			started = n + "@" + d
			gotEnv = e
			return nil
		},
	}
	if err := launchInTerminalWithDeps(LaunchPlan{Binary: "open", Args: []string{"/Applications/Magpie.app"}}, baseDeps); err != nil || ran != "open /Applications/Magpie.app" {
		t.Fatalf("non-interactive open failed: ran=%q err=%v", ran, err)
	}
	if err := launchInTerminalWithDeps(LaunchPlan{Binary: "/usr/local/bin/app", WorkDir: "/w", Env: map[string]string{"INFERYARD_API_KEY": "new"}}, baseDeps); err != nil || started != "/usr/local/bin/app@/w" || !slices.Contains(gotEnv, "INFERYARD_API_KEY=new") {
		t.Fatalf("non-interactive start failed: started=%q env=%v err=%v", started, gotEnv, err)
	}

	// macOS interactive: .command script, 0700 perms, stale cleanup, safe quoting against injection.
	home := t.TempDir()
	tmpDir := filepath.Join(home, ".inferyard", "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(tmpDir, "launch-stale.command")
	_ = os.WriteFile(staleFile, []byte("#!/bin/sh\n"), 0o700)
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)
	_ = os.Chtimes(staleFile, now.Add(-2*time.Hour), now.Add(-2*time.Hour))

	var openedScript string
	darwinDeps := terminalLaunchDeps{
		goos:        "darwin",
		userHomeDir: func() (string, error) { return home, nil },
		now:         func() time.Time { return now },
		runCmd: func(n string, a, _ []string, _ string) error {
			if n != "open" || len(a) != 1 {
				t.Fatalf("unexpected darwin command: %s %v", n, a)
			}
			openedScript = a[0]
			return nil
		},
	}
	evilPlan := LaunchPlan{
		ClientID: "codex", DisplayName: "Codex", Binary: "/opt/homebrew/bin/codex",
		Args:        []string{"-c", `model="a'; $(touch /tmp/pwn)"`},
		Env:         map[string]string{"INFERYARD_API_KEY": "not-needed", "CUSTOM": "x'$(id)"},
		WorkDir:     "/tmp/my project",
		Interactive: true, Model: "qwen3-8b", GatewayURL: "http://127.0.0.1:11435/v1",
	}
	if err := launchInTerminalWithDeps(evilPlan, darwinDeps); err != nil {
		t.Fatalf("darwin launch: %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatal("stale launch-*.command was not cleaned up")
	}
	info, err := os.Stat(openedScript)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o700) || !strings.HasSuffix(openedScript, ".command") {
		t.Fatalf("darwin script metadata unexpected: path=%q info=%+v err=%v", openedScript, info, err)
	}
	body, _ := os.ReadFile(openedScript)
	txt := string(body)
	for _, want := range []string{
		`rm -f -- "$0"`,
		`export PATH=/opt/homebrew/bin:"$PATH"`,
		`export CUSTOM='x'\''$(id)'`,
		`cd -- '/tmp/my project' || exit 1`,
		`exec /opt/homebrew/bin/codex -c 'model="a'\''; $(touch /tmp/pwn)"'`,
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("darwin script missing %q:\n%s", want, txt)
		}
	}

	// Linux interactive: picks first available terminal and errors if none exist.
	var linuxTerm string
	var linuxArgs []string
	linuxDeps := terminalLaunchDeps{
		goos: "linux", userHomeDir: func() (string, error) { return home, nil }, now: func() time.Time { return now },
		lookPath: func(n string) (string, error) {
			if n == "wezterm" {
				return "/usr/bin/wezterm", nil
			}
			return "", errors.New("missing")
		},
		startCmd: func(n string, a, _ []string, _ string) error { linuxTerm, linuxArgs = n, a; return nil },
	}
	if err := launchInTerminalWithDeps(evilPlan, linuxDeps); err != nil {
		t.Fatalf("linux launch: %v", err)
	}
	if linuxTerm != "/usr/bin/wezterm" || len(linuxArgs) != 3 || linuxArgs[0] != "start" || !strings.HasSuffix(linuxArgs[2], ".sh") {
		t.Fatalf("unexpected linux terminal invocation: %s %v", linuxTerm, linuxArgs)
	}
	linuxDeps.lookPath = func(string) (string, error) { return "", errors.New("none") }
	if err := launchInTerminalWithDeps(evilPlan, linuxDeps); err == nil {
		t.Fatal("expected error when no Linux terminal is available")
	}

	// Windows interactive: wt.exe preferred, fallback to cmd.exe /c start "" cmd.exe /k <script>, safe escaping.
	var winBin string
	var winArgs []string
	winDeps := terminalLaunchDeps{
		goos: "windows", userHomeDir: func() (string, error) { return home, nil }, now: func() time.Time { return now },
		lookPath: func(n string) (string, error) {
			if n == "wt.exe" {
				return `C:\Windows\wt.exe`, nil
			}
			return "", errors.New("missing")
		},
		startCmd: func(n string, a, _ []string, _ string) error { winBin, winArgs = n, a; return nil },
	}
	winPlan := LaunchPlan{
		ClientID: "codex", DisplayName: "Codex", Binary: `C:\Tools\codex.exe`,
		Args:        []string{"-c", `model="qwen&calc%PATH%"`},
		Env:         map[string]string{"INFERYARD_API_KEY": "a&b%USER%"},
		Interactive: true, Model: "qwen3-8b",
	}
	if err := launchInTerminalWithDeps(winPlan, winDeps); err != nil {
		t.Fatalf("windows wt launch: %v", err)
	}
	if winBin != `C:\Windows\wt.exe` || len(winArgs) != 3 || winArgs[0] != "cmd.exe" || winArgs[1] != "/k" || !strings.HasSuffix(winArgs[2], ".cmd") {
		t.Fatalf("unexpected windows wt invocation: %s %v", winBin, winArgs)
	}
	winBody, _ := os.ReadFile(winArgs[2])
	winTxt := string(winBody)
	if !strings.Contains(winTxt, `set PATH=C:\Tools;%PATH%`) || !strings.Contains(winTxt, `set INFERYARD_API_KEY=a^&b%%USER%%`) ||
		!strings.Contains(winTxt, `"model=\"qwen^&calc%%PATH%%\""`) {
		t.Fatalf("windows .cmd escaping unexpected:\n%s", winTxt)
	}
	winDeps.lookPath = func(string) (string, error) { return "", errors.New("missing") }
	if err := launchInTerminalWithDeps(winPlan, winDeps); err != nil {
		t.Fatalf("windows cmd fallback: %v", err)
	}
	if winBin != "cmd.exe" || len(winArgs) != 6 || !slices.Equal(winArgs[:5], []string{"/c", "start", "", "cmd.exe", "/k"}) {
		t.Fatalf("unexpected windows cmd fallback: %s %v", winBin, winArgs)
	}
}
