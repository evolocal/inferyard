package clientconnect

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const TerminalAuto = "auto"

type TerminalApp struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Path        string `json:"path,omitempty"`
	IsDefault   bool   `json:"is_default,omitempty"`
}

func NormalizeTerminalID(raw string) string {
	id := strings.ToLower(strings.TrimSpace(raw))
	switch id {
	case "", TerminalAuto, "default", "system":
		return ""
	case "terminal.app":
		return "terminal"
	case "con.app":
		return "con"
	case "con beta", "con beta.app", "con-beta", "con_beta":
		return "con-beta"
	case "iterm", "iterm.app", "iterm2":
		return "iterm2"
	case "wt", "wt.exe", "windows_terminal", "windows-terminal":
		return "windows-terminal"
	case "powershell", "pwsh.exe":
		return "pwsh"
	case "cmd.exe":
		return "cmd"
	default:
		return id
	}
}

func DetectInstalledTerminals() []TerminalApp {
	return detectInstalledTerminalsWithDeps(defaultTerminalLaunchDeps())
}

func detectInstalledTerminalsWithDeps(deps terminalLaunchDeps) []TerminalApp {
	goos := cmp.Or(strings.TrimSpace(deps.goos), runtime.GOOS)
	switch goos {
	case "darwin":
		return detectDarwinTerminals(deps)
	case "linux":
		return detectLinuxTerminals(deps)
	case "windows":
		return detectWindowsTerminals(deps)
	default:
		return nil
	}
}

type darwinTerminalSpec struct {
	id          string
	displayName string
	appNames    []string
	cliNames    []string
	bundleCLI   string
	isDefault   bool
}

var darwinTerminalCatalog = []darwinTerminalSpec{
	{id: "terminal", displayName: "Terminal", appNames: []string{"Terminal.app"}, isDefault: true},
	{id: "con", displayName: "Con", appNames: []string{"con.app", "Con.app"}, bundleCLI: "Contents/MacOS/con-cli"},
	{id: "con-beta", displayName: "con Beta", appNames: []string{"con Beta.app", "Con Beta.app"}, bundleCLI: "Contents/MacOS/con-cli"},
	{id: "iterm2", displayName: "iTerm2", appNames: []string{"iTerm.app", "iTerm2.app"}},
	{id: "ghostty", displayName: "Ghostty", appNames: []string{"Ghostty.app"}, cliNames: []string{"ghostty"}},
	{id: "warp", displayName: "Warp", appNames: []string{"Warp.app"}},
	{id: "kitty", displayName: "kitty", appNames: []string{"kitty.app", "Kitty.app"}, cliNames: []string{"kitty"}},
	{id: "alacritty", displayName: "Alacritty", appNames: []string{"Alacritty.app"}, cliNames: []string{"alacritty"}},
	{id: "wezterm", displayName: "WezTerm", appNames: []string{"WezTerm.app"}, cliNames: []string{"wezterm"}, bundleCLI: "Contents/MacOS/wezterm"},
	{id: "rio", displayName: "Rio", appNames: []string{"Rio.app"}, cliNames: []string{"rio"}},
}

func darwinAppBundleDirs(deps terminalLaunchDeps) []string {
	dirs := []string{
		"/Applications",
		"/System/Applications/Utilities",
		"/Applications/Utilities",
		"/System/Applications",
		"/Applications/Setapp",
	}
	if deps.userHomeDir != nil {
		if home, err := deps.userHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			dirs = append([]string{filepath.Join(strings.TrimSpace(home), "Applications")}, dirs...)
		}
	}
	return dirs
}

func joinDarwinPath(base, rel string) string {
	if strings.HasPrefix(base, "/") {
		return path.Join(base, rel)
	}
	return filepath.Join(base, rel)
}

func resolveDarwinTerminalPath(spec darwinTerminalSpec, deps terminalLaunchDeps) (path string, isBundle bool) {
	statFn := deps.stat
	if statFn == nil {
		statFn = os.Stat
	}
	for _, dir := range darwinAppBundleDirs(deps) {
		for _, appName := range spec.appNames {
			cand := joinDarwinPath(dir, appName)
			if info, err := statFn(cand); err == nil && info.IsDir() {
				return cand, true
			}
		}
	}
	lookPath := deps.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	for _, cli := range spec.cliNames {
		if p, err := lookPath(cli); err == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p), false
		}
	}
	return "", false
}

func detectDarwinTerminals(deps terminalLaunchDeps) []TerminalApp {
	out := make([]TerminalApp, 0, len(darwinTerminalCatalog))
	hasDefault := false
	for _, spec := range darwinTerminalCatalog {
		p, _ := resolveDarwinTerminalPath(spec, deps)
		if p == "" {
			continue
		}
		if spec.isDefault {
			hasDefault = true
		}
		out = append(out, TerminalApp{
			ID:          spec.id,
			DisplayName: spec.displayName,
			Path:        p,
			IsDefault:   spec.isDefault,
		})
	}
	if !hasDefault && len(out) > 0 {
		out[0].IsDefault = true
	}
	return out
}

func launchDarwinTerminal(plan LaunchPlan, scriptPath string, deps terminalLaunchDeps) error {
	termID := NormalizeTerminalID(plan.Terminal)
	if termID == "" {
		if err := deps.runCmd("open", []string{scriptPath}, nil, ""); err != nil {
			return fmt.Errorf("clientconnect: open macOS Terminal script: %w", err)
		}
		return nil
	}
	var spec darwinTerminalSpec
	foundSpec := false
	for _, cand := range darwinTerminalCatalog {
		if cand.id == termID {
			spec = cand
			foundSpec = true
			break
		}
	}
	if !foundSpec {
		return fmt.Errorf("clientconnect: unsupported macOS terminal %q", termID)
	}
	termPath, isBundle := resolveDarwinTerminalPath(spec, deps)
	if termPath == "" {
		return fmt.Errorf("clientconnect: terminal %s is not installed", spec.displayName)
	}

	switch spec.id {
	case "terminal", "iterm2":
		if err := deps.runCmd("open", []string{"-a", termPath, scriptPath}, nil, ""); err != nil {
			return fmt.Errorf("clientconnect: launch %s: %w", spec.displayName, err)
		}
		return nil
	case "ghostty", "alacritty", "rio":
		if isBundle {
			if err := deps.runCmd("open", []string{"-na", termPath, "--args", "-e", scriptPath}, nil, ""); err != nil {
				return fmt.Errorf("clientconnect: launch %s: %w", spec.displayName, err)
			}
			return nil
		}
		if err := deps.startCmd(termPath, []string{"-e", scriptPath}, nil, strings.TrimSpace(plan.WorkDir)); err != nil {
			return fmt.Errorf("clientconnect: launch %s: %w", spec.displayName, err)
		}
		return nil
	case "kitty":
		if isBundle {
			if err := deps.runCmd("open", []string{"-na", termPath, "--args", "--", scriptPath}, nil, ""); err != nil {
				return fmt.Errorf("clientconnect: launch %s: %w", spec.displayName, err)
			}
			return nil
		}
		if err := deps.startCmd(termPath, []string{"--", scriptPath}, nil, strings.TrimSpace(plan.WorkDir)); err != nil {
			return fmt.Errorf("clientconnect: launch %s: %w", spec.displayName, err)
		}
		return nil
	case "wezterm":
		if cli := resolveDarwinBundleCLI(spec, termPath, isBundle, deps); cli != "" {
			if err := deps.startCmd(cli, []string{"start", "--", scriptPath}, nil, strings.TrimSpace(plan.WorkDir)); err != nil {
				return fmt.Errorf("clientconnect: launch %s: %w", spec.displayName, err)
			}
			return nil
		}
		if err := deps.runCmd("open", []string{"-na", termPath, "--args", "start", "--", scriptPath}, nil, ""); err != nil {
			return fmt.Errorf("clientconnect: launch %s: %w", spec.displayName, err)
		}
		return nil
	case "con", "con-beta":
		return launchDarwinCon(spec, termPath, isBundle, scriptPath, deps)
	case "warp":
		return launchDarwinWarp(plan, scriptPath, deps)
	default:
		return fmt.Errorf("clientconnect: unsupported macOS terminal %q", termID)
	}
}

func resolveDarwinBundleCLI(spec darwinTerminalSpec, termPath string, isBundle bool, deps terminalLaunchDeps) string {
	if !isBundle {
		return termPath
	}
	statFn := deps.stat
	if statFn == nil {
		statFn = os.Stat
	}
	if spec.bundleCLI != "" {
		cand := joinDarwinPath(termPath, spec.bundleCLI)
		if info, err := statFn(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	lookPath := deps.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	for _, cli := range spec.cliNames {
		if p, err := lookPath(cli); err == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p)
		}
	}
	return ""
}

const (
	warpLaunchConfigName = "inferyard-launch.yaml"
	conReadyMaxAttempts  = 25
	conReadyPollInterval = 200 * time.Millisecond
)

func launchDarwinCon(spec darwinTerminalSpec, termPath string, isBundle bool, scriptPath string, deps terminalLaunchDeps) error {
	cli := resolveDarwinBundleCLI(spec, termPath, isBundle, deps)
	if cli == "" {
		return fmt.Errorf("clientconnect: launch %s: con-cli not found in %s", spec.displayName, termPath)
	}
	if err := deps.runCmd("open", []string{"-a", termPath}, nil, ""); err != nil {
		return fmt.Errorf("clientconnect: activate %s: %w", spec.displayName, err)
	}
	runOut := deps.runCmdOut
	if runOut == nil {
		runOut = func(n string, a, e []string, d string) ([]byte, error) { return makeExecCmd(n, a, e, d).Output() }
	}
	sleepFn := deps.sleep
	if sleepFn == nil {
		sleepFn = time.Sleep
	}
	var identifyErr error
	for i := 0; i < conReadyMaxAttempts; i++ {
		if _, identifyErr = runOut(cli, []string{"identify", "--json"}, nil, ""); identifyErr == nil {
			break
		}
		sleepFn(conReadyPollInterval)
	}
	if identifyErr != nil {
		return fmt.Errorf("clientconnect: %s control socket not ready: %w", spec.displayName, identifyErr)
	}
	tabOut, err := runOut(cli, []string{"tabs", "new", "--json"}, nil, "")
	if err != nil {
		return fmt.Errorf("clientconnect: open %s tab: %w", spec.displayName, err)
	}
	var tabResp struct {
		TabIndex int `json:"tab_index"`
	}
	if err := json.Unmarshal(tabOut, &tabResp); err != nil || tabResp.TabIndex <= 0 {
		return fmt.Errorf("clientconnect: parse %s new tab response: %s", spec.displayName, strings.TrimSpace(string(tabOut)))
	}
	tabStr := strconv.Itoa(tabResp.TabIndex)
	if _, err := runOut(cli, []string{"surfaces", "wait-ready", "--tab", tabStr, "--timeout", "6", "--json"}, nil, ""); err != nil {
		_, _ = runOut(cli, []string{"surfaces", "wait-ready", "--tab", tabStr, "--pty-only", "--timeout", "3", "--json"}, nil, "")
	}
	if err := deps.runCmd(cli, []string{"surfaces", "send-text", "--tab", tabStr, "--", ShellQuote(scriptPath)}, nil, ""); err != nil {
		return fmt.Errorf("clientconnect: send launch script to %s: %w", spec.displayName, err)
	}
	if err := deps.runCmd(cli, []string{"surfaces", "send-key", "--tab", tabStr, "enter"}, nil, ""); err != nil {
		return fmt.Errorf("clientconnect: submit launch script in %s: %w", spec.displayName, err)
	}
	return nil
}

func launchDarwinWarp(plan LaunchPlan, scriptPath string, deps terminalLaunchDeps) error {
	if deps.userHomeDir == nil {
		return fmt.Errorf("clientconnect: launch Warp: unable to determine home directory")
	}
	home, err := deps.userHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return fmt.Errorf("clientconnect: launch Warp: unable to determine home directory")
	}
	home = strings.TrimSpace(home)
	cfgDir := filepath.Join(home, ".warp", "launch_configurations")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return fmt.Errorf("clientconnect: create Warp launch_configurations directory: %w", err)
	}
	cwd := cmp.Or(strings.TrimSpace(plan.WorkDir), home)
	title := cmp.Or(strings.TrimSpace(plan.DisplayName), strings.TrimSpace(plan.ClientID), "InferYard")
	cfgPath := filepath.Join(cfgDir, warpLaunchConfigName)
	content := buildWarpLaunchConfig(title, cwd, scriptPath)
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		return fmt.Errorf("clientconnect: write Warp launch configuration: %w", err)
	}
	if err := deps.runCmd("open", []string{"warp://launch/" + warpLaunchConfigName}, nil, ""); err != nil {
		return fmt.Errorf("clientconnect: launch Warp: %w", err)
	}
	return nil
}

func buildWarpLaunchConfig(title, cwd, scriptPath string) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", strconv.Quote("InferYard "+stripLineBreaks(title)))
	b.WriteString("windows:\n")
	b.WriteString("  - tabs:\n")
	fmt.Fprintf(&b, "      - title: %s\n", strconv.Quote(stripLineBreaks(title)))
	b.WriteString("        layout:\n")
	fmt.Fprintf(&b, "          cwd: %s\n", strconv.Quote(stripLineBreaks(cwd)))
	b.WriteString("          commands:\n")
	fmt.Fprintf(&b, "            - exec: %s\n", strconv.Quote(ShellQuote(scriptPath)))
	return b.String()
}

type linuxTerminalSpec struct {
	id          string
	displayName string
	name        string
	args        func(scriptPath string) []string
}

var linuxTerminalCandidates = []linuxTerminalSpec{
	{id: "x-terminal-emulator", displayName: "System Terminal", name: "x-terminal-emulator", args: func(s string) []string { return []string{"-e", s} }},
	{id: "gnome-terminal", displayName: "GNOME Terminal", name: "gnome-terminal", args: func(s string) []string { return []string{"--", s} }},
	{id: "konsole", displayName: "Konsole", name: "konsole", args: func(s string) []string { return []string{"-e", s} }},
	{id: "kitty", displayName: "kitty", name: "kitty", args: func(s string) []string { return []string{"--", s} }},
	{id: "alacritty", displayName: "Alacritty", name: "alacritty", args: func(s string) []string { return []string{"-e", s} }},
	{id: "wezterm", displayName: "WezTerm", name: "wezterm", args: func(s string) []string { return []string{"start", "--", s} }},
	{id: "ghostty", displayName: "Ghostty", name: "ghostty", args: func(s string) []string { return []string{"-e", s} }},
	{id: "xfce4-terminal", displayName: "XFCE Terminal", name: "xfce4-terminal", args: func(s string) []string { return []string{"-x", s} }},
	{id: "xterm", displayName: "XTerm", name: "xterm", args: func(s string) []string { return []string{"-e", s} }},
}

func detectLinuxTerminals(deps terminalLaunchDeps) []TerminalApp {
	lookPath := deps.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	out := make([]TerminalApp, 0, len(linuxTerminalCandidates))
	for _, cand := range linuxTerminalCandidates {
		if p, err := lookPath(cand.name); err == nil && strings.TrimSpace(p) != "" {
			out = append(out, TerminalApp{
				ID:          cand.id,
				DisplayName: cand.displayName,
				Path:        strings.TrimSpace(p),
				IsDefault:   len(out) == 0,
			})
		}
	}
	return out
}

func resolveLinuxTerminal(lookPath func(string) (string, error), terminalID, scriptPath string) (string, []string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	want := NormalizeTerminalID(terminalID)
	if want != "" {
		for _, cand := range linuxTerminalCandidates {
			if cand.id != want {
				continue
			}
			if p, err := lookPath(cand.name); err == nil && strings.TrimSpace(p) != "" {
				return strings.TrimSpace(p), cand.args(scriptPath), nil
			}
			return "", nil, fmt.Errorf("clientconnect: Linux terminal %s (%s) is not installed", cand.displayName, cand.name)
		}
		return "", nil, fmt.Errorf("clientconnect: unsupported Linux terminal %q", want)
	}
	tried := make([]string, 0, len(linuxTerminalCandidates))
	for _, cand := range linuxTerminalCandidates {
		tried = append(tried, cand.name)
		if p, err := lookPath(cand.name); err == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p), cand.args(scriptPath), nil
		}
	}
	return "", nil, fmt.Errorf("clientconnect: no supported Linux terminal emulator found on PATH (tried: %s)", strings.Join(tried, ", "))
}

type windowsTerminalSpec struct {
	id          string
	displayName string
	binary      string
}

var windowsTerminalCatalog = []windowsTerminalSpec{
	{id: "windows-terminal", displayName: "Windows Terminal", binary: "wt.exe"},
	{id: "pwsh", displayName: "PowerShell 7", binary: "pwsh.exe"},
	{id: "cmd", displayName: "Command Prompt", binary: "cmd.exe"},
}

func detectWindowsTerminals(deps terminalLaunchDeps) []TerminalApp {
	lookPath := deps.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	out := make([]TerminalApp, 0, len(windowsTerminalCatalog))
	for _, spec := range windowsTerminalCatalog {
		if p, err := lookPath(spec.binary); err == nil && strings.TrimSpace(p) != "" {
			out = append(out, TerminalApp{
				ID:          spec.id,
				DisplayName: spec.displayName,
				Path:        strings.TrimSpace(p),
				IsDefault:   len(out) == 0,
			})
		}
	}
	if len(out) == 0 {
		out = append(out, TerminalApp{ID: "cmd", DisplayName: "Command Prompt", Path: "cmd.exe", IsDefault: true})
	}
	return out
}

func resolveWindowsTerminal(lookPath func(string) (string, error), terminalID, scriptPath string) (string, []string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	want := NormalizeTerminalID(terminalID)
	cmdBin := "cmd.exe"
	if p, err := lookPath("cmd.exe"); err == nil && strings.TrimSpace(p) != "" {
		cmdBin = strings.TrimSpace(p)
	}
	switch want {
	case "":
		if p, err := lookPath("wt.exe"); err == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p), []string{"cmd.exe", "/k", scriptPath}, nil
		}
		return cmdBin, []string{"/c", "start", "", "cmd.exe", "/k", scriptPath}, nil
	case "windows-terminal":
		if p, err := lookPath("wt.exe"); err == nil && strings.TrimSpace(p) != "" {
			return strings.TrimSpace(p), []string{"cmd.exe", "/k", scriptPath}, nil
		}
		return "", nil, fmt.Errorf("clientconnect: Windows Terminal (wt.exe) is not installed")
	case "pwsh":
		p, err := lookPath("pwsh.exe")
		if err != nil || strings.TrimSpace(p) == "" {
			return "", nil, fmt.Errorf("clientconnect: PowerShell 7 (pwsh.exe) is not installed")
		}
		psEscaped := strings.ReplaceAll(stripLineBreaks(scriptPath), "'", "''")
		return cmdBin, []string{"/c", "start", "", strings.TrimSpace(p), "-NoExit", "-Command", "& '" + psEscaped + "'"}, nil
	case "cmd":
		return cmdBin, []string{"/c", "start", "", "cmd.exe", "/k", scriptPath}, nil
	default:
		return "", nil, fmt.Errorf("clientconnect: unsupported Windows terminal %q", want)
	}
}
