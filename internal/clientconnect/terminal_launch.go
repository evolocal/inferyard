package clientconnect

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const staleLaunchScriptMaxAge = time.Hour

// ShellQuote safely quotes s as a single POSIX shell word using single quotes
// whenever s is empty or contains characters outside the safe unquoted set.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.ContainsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("_@%+=:,./-", r))
	}) {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

type terminalLaunchDeps struct {
	goos        string
	userHomeDir func() (string, error)
	tempDir     func() string
	lookPath    func(string) (string, error)
	now         func() time.Time
	environ     func() []string
	runCmd      func(name string, args []string, env []string, dir string) error
	startCmd    func(name string, args []string, env []string, dir string) error
}

func makeExecCmd(name string, args, env []string, dir string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	if dir != "" {
		cmd.Dir = dir
	}
	return cmd
}

func defaultTerminalLaunchDeps() terminalLaunchDeps {
	return terminalLaunchDeps{
		goos:        runtime.GOOS,
		userHomeDir: os.UserHomeDir,
		tempDir:     os.TempDir,
		lookPath:    exec.LookPath,
		now:         time.Now,
		environ:     os.Environ,
		runCmd: func(n string, a, e []string, d string) error { return makeExecCmd(n, a, e, d).Run() },
		startCmd: func(n string, a, e []string, d string) error {
			cmd := makeExecCmd(n, a, e, d)
			if err := cmd.Start(); err != nil {
				return err
			}
			go func() { _ = cmd.Wait() }()
			return nil
		},
	}
}

// LaunchInTerminal executes plan either directly (for non-interactive desktop apps)
// or inside a newly opened platform terminal window (for interactive CLI clients).
func LaunchInTerminal(plan LaunchPlan) error {
	return launchInTerminalWithDeps(plan, defaultTerminalLaunchDeps())
}

func launchInTerminalWithDeps(plan LaunchPlan, deps terminalLaunchDeps) error {
	binary := strings.TrimSpace(plan.Binary)
	if binary == "" {
		return errors.New("clientconnect: launch plan binary is empty")
	}
	plan.Binary = binary
	for _, k := range slices.Sorted(maps.Keys(plan.Env)) {
		if !envKeyPattern.MatchString(k) {
			return fmt.Errorf("clientconnect: invalid launch env key %q", k)
		}
	}

	goos := cmp.Or(strings.TrimSpace(deps.goos), runtime.GOOS)
	if !plan.Interactive {
		var env []string
		if len(plan.Env) > 0 {
			var base []string
			if deps.environ != nil {
				base = deps.environ()
			}
			env = mergeProcessEnv(base, plan.Env, goos)
		}
		if baseBinaryName(plan.Binary, goos) == "open" {
			return deps.runCmd(plan.Binary, plan.Args, env, strings.TrimSpace(plan.WorkDir))
		}
		return deps.startCmd(plan.Binary, plan.Args, env, strings.TrimSpace(plan.WorkDir))
	}

	nowFn := deps.now
	if nowFn == nil {
		nowFn = time.Now
	}
	dir, err := ensureLaunchScriptDir(deps)
	if err != nil {
		return err
	}

	switch goos {
	case "darwin":
		cleanupStaleLaunchScripts(dir, ".command", nowFn())
		scriptPath, err := writeLaunchScript(dir, ".command", buildPOSIXLaunchScript(plan), 0o700)
		if err != nil {
			return err
		}
		if err := deps.runCmd("open", []string{scriptPath}, nil, ""); err != nil {
			_ = os.Remove(scriptPath)
			return fmt.Errorf("clientconnect: open macOS Terminal script: %w", err)
		}
		return nil

	case "linux":
		cleanupStaleLaunchScripts(dir, ".sh", nowFn())
		scriptPath, err := writeLaunchScript(dir, ".sh", buildPOSIXLaunchScript(plan), 0o700)
		if err != nil {
			return err
		}
		termBin, termArgs, err := resolveLinuxTerminal(deps.lookPath, scriptPath)
		if err != nil {
			_ = os.Remove(scriptPath)
			return err
		}
		if err := deps.startCmd(termBin, termArgs, nil, strings.TrimSpace(plan.WorkDir)); err != nil {
			_ = os.Remove(scriptPath)
			return fmt.Errorf("clientconnect: start Linux terminal %q: %w", termBin, err)
		}
		return nil

	case "windows":
		cleanupStaleLaunchScripts(dir, ".cmd", nowFn())
		scriptPath, err := writeLaunchScript(dir, ".cmd", buildWindowsLaunchScript(plan), 0o600)
		if err != nil {
			return err
		}
		termBin, termArgs := resolveWindowsTerminal(deps.lookPath, scriptPath)
		if err := deps.startCmd(termBin, termArgs, nil, strings.TrimSpace(plan.WorkDir)); err != nil {
			_ = os.Remove(scriptPath)
			return fmt.Errorf("clientconnect: start Windows terminal %q: %w", termBin, err)
		}
		return nil

	default:
		return fmt.Errorf("clientconnect: interactive terminal launch is not supported on %s", goos)
	}
}

func ensureLaunchScriptDir(deps terminalLaunchDeps) (string, error) {
	if deps.userHomeDir != nil {
		if home, err := deps.userHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			dir := filepath.Join(home, ".inferyard", "tmp")
			if err := os.MkdirAll(dir, 0o700); err == nil {
				return dir, nil
			}
		}
	}
	tmpFn := deps.tempDir
	if tmpFn == nil {
		tmpFn = os.TempDir
	}
	dir := tmpFn()
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("clientconnect: unable to determine temp directory for launch script")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("clientconnect: create launch temp directory %q: %w", dir, err)
	}
	return dir, nil
}

func cleanupStaleLaunchScripts(dir, ext string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "launch-") || !strings.HasSuffix(name, ext) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > staleLaunchScriptMaxAge {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func writeLaunchScript(dir, ext, content string, perm os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, "launch-*"+ext)
	if err != nil {
		return "", fmt.Errorf("clientconnect: create launch script: %w", err)
	}
	path := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(path)
		}
	}()
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("clientconnect: write launch script: %w", err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("clientconnect: chmod launch script: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("clientconnect: close launch script: %w", err)
	}
	ok = true
	return path, nil
}

func buildPOSIXLaunchScript(plan LaunchPlan) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("rm -f -- \"$0\"\n")

	if binDir := parentDirForOS(plan.Binary, "unix"); binDir != "" {
		fmt.Fprintf(&b, "export PATH=%s:\"$PATH\"\n", ShellQuote(binDir))
	}
	for _, k := range slices.Sorted(maps.Keys(plan.Env)) {
		fmt.Fprintf(&b, "export %s=%s\n", k, ShellQuote(plan.Env[k]))
	}
	if wd := strings.TrimSpace(plan.WorkDir); wd != "" {
		fmt.Fprintf(&b, "cd -- %s || exit 1\n", ShellQuote(wd))
	} else {
		b.WriteString("cd -- \"$HOME\" || true\n")
	}
	if banner := formatLaunchBanner(plan); banner != "" {
		fmt.Fprintf(&b, "printf '%%s\\n' %s\n", ShellQuote(banner))
	}

	cmdParts := make([]string, 0, 1+len(plan.Args))
	cmdParts = append(cmdParts, ShellQuote(plan.Binary))
	for _, arg := range plan.Args {
		cmdParts = append(cmdParts, ShellQuote(arg))
	}
	fmt.Fprintf(&b, "exec %s\n", strings.Join(cmdParts, " "))
	return b.String()
}

func buildWindowsLaunchScript(plan LaunchPlan) string {
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("setlocal\r\n")

	if binDir := parentDirForOS(plan.Binary, "windows"); binDir != "" {
		fmt.Fprintf(&b, "set PATH=%s;%%PATH%%\r\n", windowsCmdEscapeValue(binDir))
	}
	for _, k := range slices.Sorted(maps.Keys(plan.Env)) {
		fmt.Fprintf(&b, "set %s=%s\r\n", k, windowsCmdEscapeValue(plan.Env[k]))
	}
	if wd := strings.TrimSpace(plan.WorkDir); wd != "" {
		fmt.Fprintf(&b, "cd /d %s || exit /b 1\r\n", windowsCmdQuoteArg(wd))
	} else {
		b.WriteString("cd /d \"%USERPROFILE%\"\r\n")
	}
	if banner := formatLaunchBanner(plan); banner != "" {
		fmt.Fprintf(&b, "echo %s\r\n", windowsCmdEscapeValue(banner))
	}

	cmdParts := make([]string, 0, 1+len(plan.Args))
	cmdParts = append(cmdParts, windowsCmdQuoteArg(plan.Binary))
	for _, arg := range plan.Args {
		cmdParts = append(cmdParts, windowsCmdQuoteArg(arg))
	}
	fmt.Fprintf(&b, "%s\r\n", strings.Join(cmdParts, " "))
	return b.String()
}

func formatLaunchBanner(plan LaunchPlan) string {
	name := cmp.Or(strings.TrimSpace(plan.DisplayName), strings.TrimSpace(plan.ClientID), "client")
	var details []string
	if m := strings.TrimSpace(plan.Model); m != "" {
		details = append(details, "model="+m)
	}
	if u := strings.TrimSpace(plan.GatewayURL); u != "" {
		details = append(details, "gateway="+u)
	}
	if len(details) == 0 {
		return "InferYard -> " + name
	}
	return fmt.Sprintf("InferYard -> %s (%s)", name, strings.Join(details, ", "))
}

type linuxTerminalSpec struct {
	name string
	args func(scriptPath string) []string
}

var linuxTerminalCandidates = []linuxTerminalSpec{
	{name: "x-terminal-emulator", args: func(s string) []string { return []string{"-e", s} }},
	{name: "gnome-terminal", args: func(s string) []string { return []string{"--", s} }},
	{name: "konsole", args: func(s string) []string { return []string{"-e", s} }},
	{name: "kitty", args: func(s string) []string { return []string{"--", s} }},
	{name: "alacritty", args: func(s string) []string { return []string{"-e", s} }},
	{name: "wezterm", args: func(s string) []string { return []string{"start", "--", s} }},
	{name: "xterm", args: func(s string) []string { return []string{"-e", s} }},
}

func resolveLinuxTerminal(lookPath func(string) (string, error), scriptPath string) (string, []string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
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

func resolveWindowsTerminal(lookPath func(string) (string, error), scriptPath string) (string, []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if p, err := lookPath("wt.exe"); err == nil && strings.TrimSpace(p) != "" {
		return strings.TrimSpace(p), []string{"cmd.exe", "/k", scriptPath}
	}
	cmdBin := "cmd.exe"
	if p, err := lookPath("cmd.exe"); err == nil && strings.TrimSpace(p) != "" {
		cmdBin = strings.TrimSpace(p)
	}
	return cmdBin, []string{"/c", "start", "", "cmd.exe", "/k", scriptPath}
}

func parentDirForOS(bin, goos string) string {
	b := strings.TrimSpace(bin)
	if goos == "windows" {
		idx := strings.LastIndexAny(b, `\/`)
		if idx <= 0 {
			return ""
		}
		if idx == 2 && len(b) >= 3 && b[1] == ':' {
			return b[:3]
		}
		return b[:idx]
	}
	idx := strings.LastIndexByte(b, '/')
	if idx < 0 {
		return ""
	}
	if idx == 0 {
		return "/"
	}
	return b[:idx]
}

func baseBinaryName(bin, goos string) string {
	b := strings.TrimSpace(bin)
	if goos == "windows" {
		if idx := strings.LastIndexAny(b, `\/`); idx >= 0 {
			b = b[idx+1:]
		}
		return strings.ToLower(b)
	}
	if idx := strings.LastIndexByte(b, '/'); idx >= 0 {
		b = b[idx+1:]
	}
	return b
}

func mergeProcessEnv(base []string, overrides map[string]string, goos string) []string {
	out := slices.Clone(base)
	for _, k := range slices.Sorted(maps.Keys(overrides)) {
		entry := k + "=" + overrides[k]
		idx := slices.IndexFunc(out, func(cur string) bool {
			curKey, _, ok := strings.Cut(cur, "=")
			if !ok {
				return false
			}
			if goos == "windows" {
				return strings.EqualFold(curKey, k)
			}
			return curKey == k
		})
		if idx >= 0 {
			out[idx] = entry
		} else {
			out = append(out, entry)
		}
	}
	return out
}

func stripLineBreaks(s string) string {
	return strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s)
}

func windowsCmdEscapeValue(s string) string {
	s = stripLineBreaks(s)
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; ch {
		case '%':
			b.WriteString("%%")
		case '^', '&', '|', '<', '>', '(', ')':
			b.WriteByte('^')
			b.WriteByte(ch)
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func windowsCmdQuoteArg(s string) string {
	s = stripLineBreaks(s)
	var q strings.Builder
	q.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; ch {
		case '\\':
			slashes++
		case '"':
			q.WriteString(strings.Repeat(`\`, slashes*2+1))
			q.WriteByte('"')
			slashes = 0
		default:
			if slashes > 0 {
				q.WriteString(strings.Repeat(`\`, slashes))
				slashes = 0
			}
			q.WriteByte(ch)
		}
	}
	if slashes > 0 {
		q.WriteString(strings.Repeat(`\`, slashes*2))
	}
	q.WriteByte('"')

	// Escape cmd.exe percent expansion everywhere and metacharacters whenever cmd.exe's
	// quote toggle is outside quotes (which happens after embedded \" sequences).
	quoted := q.String()
	var out strings.Builder
	out.Grow(len(quoted) + 8)
	inQuotes := false
	for i := 0; i < len(quoted); i++ {
		switch ch := quoted[i]; ch {
		case '"':
			inQuotes = !inQuotes
			out.WriteByte(ch)
		case '%':
			out.WriteString("%%")
		case '^', '&', '|', '<', '>', '(', ')':
			if !inQuotes {
				out.WriteByte('^')
			}
			out.WriteByte(ch)
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}
