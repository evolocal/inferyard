package clientconnect

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name string
	dir  bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return 0o755 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.dir }
func (f fakeFileInfo) Sys() any           { return nil }

func TestNormalizeTerminalID(t *testing.T) {
	cases := map[string]string{
		"":                 "",
		"  auto ":          "",
		"default":          "",
		"SYSTEM":           "",
		"Terminal.app":     "terminal",
		"con.app":          "con",
		"con Beta":         "con-beta",
		"con Beta.app":     "con-beta",
		"iTerm":            "iterm2",
		"iTerm.app":        "iterm2",
		"Ghostty":          "ghostty",
		"WT.exe":           "windows-terminal",
		"windows_terminal": "windows-terminal",
		"PowerShell":       "pwsh",
		"cmd.exe":          "cmd",
	}
	for in, want := range cases {
		if got := NormalizeTerminalID(in); got != want {
			t.Fatalf("NormalizeTerminalID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDetectAndLaunchDarwinTerminals(t *testing.T) {
	home := t.TempDir()
	userApps := filepath.Join(home, "Applications")
	bundles := map[string]bool{
		"/System/Applications/Utilities/Terminal.app":       true,
		"/Applications/con Beta.app":                        true,
		"/Applications/con Beta.app/Contents/MacOS/con-cli": false,
		"/Applications/iTerm.app":                           true,
		filepath.Join(userApps, "Ghostty.app"):              true,
		"/Applications/Warp.app":                            true,
		"/Applications/WezTerm.app":                         true,
		"/Applications/WezTerm.app/Contents/MacOS/wezterm":  false,
		"/Applications/kitty.app":                           true,
		"/Applications/Alacritty.app":                       true,
	}
	var ranName string
	var ranArgs []string
	var ranHistory []string
	var startName string
	var startArgs []string
	deps := terminalLaunchDeps{
		goos:        "darwin",
		userHomeDir: func() (string, error) { return home, nil },
		sleep:       func(time.Duration) {},
		stat: func(p string) (os.FileInfo, error) {
			if isDir, ok := bundles[p]; ok {
				return fakeFileInfo{name: filepath.Base(p), dir: isDir}, nil
			}
			return nil, os.ErrNotExist
		},
		lookPath: func(string) (string, error) { return "", errors.New("not on path") },
		runCmd: func(n string, a, _ []string, _ string) error {
			ranName, ranArgs = n, slices.Clone(a)
			ranHistory = append(ranHistory, n+" "+strings.Join(a, " "))
			return nil
		},
		runCmdOut: func(n string, a, _ []string, _ string) ([]byte, error) {
			ranHistory = append(ranHistory, n+" "+strings.Join(a, " "))
			if len(a) >= 2 && a[0] == "tabs" && a[1] == "new" {
				return []byte(`{"tab_index":2}`), nil
			}
			return []byte(`{"status":"ready"}`), nil
		},
		startCmd: func(n string, a, _ []string, _ string) error { startName, startArgs = n, slices.Clone(a); return nil },
	}

	got := detectInstalledTerminalsWithDeps(deps)
	wantIDs := []string{"terminal", "con-beta", "iterm2", "ghostty", "warp", "kitty", "alacritty", "wezterm"}
	gotIDs := make([]string, 0, len(got))
	for _, app := range got {
		gotIDs = append(gotIDs, app.ID)
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("detected darwin terminals = %v, want %v", gotIDs, wantIDs)
	}
	if !got[0].IsDefault || got[1].IsDefault {
		t.Fatalf("unexpected default flags: %+v", got)
	}

	basePlan := LaunchPlan{
		ClientID: "dima", DisplayName: "Dima", Binary: "/opt/homebrew/bin/dima",
		WorkDir: "/tmp/proj", Interactive: true,
	}

	p := basePlan
	ranHistory = nil
	p.Terminal = "con-beta"
	if err := launchInTerminalWithDeps(p, deps); err != nil {
		t.Fatalf("launch con-beta: %v", err)
	}
	if len(ranHistory) != 6 ||
		!strings.HasPrefix(ranHistory[0], "open -a /Applications/con Beta.app") ||
		!strings.Contains(ranHistory[1], "con-cli identify --json") ||
		!strings.Contains(ranHistory[2], "con-cli tabs new --json") ||
		!strings.Contains(ranHistory[3], "con-cli surfaces wait-ready --tab 2") ||
		!strings.Contains(ranHistory[4], "con-cli surfaces send-text --tab 2 -- ") ||
		!strings.HasSuffix(ranHistory[5], "con-cli surfaces send-key --tab 2 enter") {
		t.Fatalf("con-beta invocation sequence unexpected: %v", ranHistory)
	}

	p.Terminal = "iterm2"
	if err := launchInTerminalWithDeps(p, deps); err != nil {
		t.Fatalf("launch iterm2: %v", err)
	}
	if ranName != "open" || len(ranArgs) != 3 || ranArgs[0] != "-a" || ranArgs[1] != "/Applications/iTerm.app" || !strings.HasSuffix(ranArgs[2], ".command") {
		t.Fatalf("iterm2 invocation = %s %v", ranName, ranArgs)
	}

	p.Terminal = "ghostty"
	if err := launchInTerminalWithDeps(p, deps); err != nil {
		t.Fatalf("launch ghostty: %v", err)
	}
	if ranName != "open" || len(ranArgs) != 5 || ranArgs[0] != "-na" || ranArgs[1] != filepath.Join(userApps, "Ghostty.app") || ranArgs[2] != "--args" || ranArgs[3] != "-e" {
		t.Fatalf("ghostty invocation = %s %v", ranName, ranArgs)
	}

	p.Terminal = "kitty"
	if err := launchInTerminalWithDeps(p, deps); err != nil {
		t.Fatalf("launch kitty: %v", err)
	}
	if ranName != "open" || len(ranArgs) != 5 || ranArgs[0] != "-na" || ranArgs[1] != "/Applications/kitty.app" || ranArgs[3] != "--" {
		t.Fatalf("kitty invocation = %s %v", ranName, ranArgs)
	}

	p.Terminal = "wezterm"
	if err := launchInTerminalWithDeps(p, deps); err != nil {
		t.Fatalf("launch wezterm: %v", err)
	}
	if startName != "/Applications/WezTerm.app/Contents/MacOS/wezterm" || len(startArgs) != 3 || startArgs[0] != "start" || startArgs[1] != "--" {
		t.Fatalf("wezterm invocation = %s %v", startName, startArgs)
	}

	p.Terminal = "warp"
	if err := launchInTerminalWithDeps(p, deps); err != nil {
		t.Fatalf("launch warp: %v", err)
	}
	if ranName != "open" || !slices.Equal(ranArgs, []string{"warp://launch/" + warpLaunchConfigName}) {
		t.Fatalf("warp invocation = %s %v", ranName, ranArgs)
	}
	warpCfg, err := os.ReadFile(filepath.Join(home, ".warp", "launch_configurations", warpLaunchConfigName))
	if err != nil {
		t.Fatalf("read warp launch config: %v", err)
	}
	if !strings.Contains(string(warpCfg), `cwd: "/tmp/proj"`) || !strings.Contains(string(warpCfg), "exec: ") {
		t.Fatalf("unexpected warp launch config:\n%s", string(warpCfg))
	}

	p.Terminal = "rio"
	if err := launchInTerminalWithDeps(p, deps); err == nil {
		t.Fatal("expected error for uninstalled darwin terminal rio")
	}
	p.Terminal = "unknown-term"
	if err := launchInTerminalWithDeps(p, deps); err == nil {
		t.Fatal("expected error for unsupported darwin terminal")
	}
}

func TestDetectAndLaunchLinuxAndWindowsTerminals(t *testing.T) {
	home := t.TempDir()
	var gotBin string
	var gotArgs []string
	linuxDeps := terminalLaunchDeps{
		goos:        "linux",
		userHomeDir: func() (string, error) { return home, nil },
		lookPath: func(name string) (string, error) {
			if name == "ghostty" || name == "kitty" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("missing")
		},
		startCmd: func(n string, a, _ []string, _ string) error { gotBin, gotArgs = n, slices.Clone(a); return nil },
	}
	linuxTerms := detectInstalledTerminalsWithDeps(linuxDeps)
	if len(linuxTerms) != 2 || linuxTerms[0].ID != "kitty" || !linuxTerms[0].IsDefault || linuxTerms[1].ID != "ghostty" {
		t.Fatalf("unexpected linux terminals: %+v", linuxTerms)
	}
	plan := LaunchPlan{ClientID: "codex", Binary: "/usr/bin/codex", Interactive: true, Terminal: "ghostty"}
	if err := launchInTerminalWithDeps(plan, linuxDeps); err != nil {
		t.Fatalf("launch linux ghostty: %v", err)
	}
	if gotBin != "/usr/bin/ghostty" || len(gotArgs) != 2 || gotArgs[0] != "-e" {
		t.Fatalf("linux ghostty invocation = %s %v", gotBin, gotArgs)
	}
	plan.Terminal = "alacritty"
	if err := launchInTerminalWithDeps(plan, linuxDeps); err == nil {
		t.Fatal("expected error for uninstalled linux terminal")
	}

	winDeps := terminalLaunchDeps{
		goos:        "windows",
		userHomeDir: func() (string, error) { return home, nil },
		lookPath: func(name string) (string, error) {
			switch name {
			case "wt.exe":
				return `C:\Windows\wt.exe`, nil
			case "pwsh.exe":
				return `C:\Program Files\PowerShell\7\pwsh.exe`, nil
			case "cmd.exe":
				return `C:\Windows\System32\cmd.exe`, nil
			default:
				return "", errors.New("missing")
			}
		},
		startCmd: func(n string, a, _ []string, _ string) error { gotBin, gotArgs = n, slices.Clone(a); return nil },
	}
	winTerms := detectInstalledTerminalsWithDeps(winDeps)
	if len(winTerms) != 3 || winTerms[0].ID != "windows-terminal" || winTerms[1].ID != "pwsh" || winTerms[2].ID != "cmd" {
		t.Fatalf("unexpected windows terminals: %+v", winTerms)
	}
	winPlan := LaunchPlan{ClientID: "codex", Binary: `C:\Tools\codex.exe`, Interactive: true, Terminal: "pwsh"}
	if err := launchInTerminalWithDeps(winPlan, winDeps); err != nil {
		t.Fatalf("launch windows pwsh: %v", err)
	}
	if gotBin != `C:\Windows\System32\cmd.exe` || len(gotArgs) < 7 || gotArgs[3] != `C:\Program Files\PowerShell\7\pwsh.exe` {
		t.Fatalf("windows pwsh invocation = %s %v", gotBin, gotArgs)
	}
}
