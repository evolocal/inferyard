//go:build !windows

package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	unixShellProfileMarker  = "# Added by InferYard Studio"
	unixFishPathExportHint  = `fish_add_path -p "$HOME/.local/bin"`
	unixShellProbeMaxOutput = 64 * 1024
	unixShellProbeWaitDelay = 500 * time.Millisecond
)

var unixShellProbeTimeout = 3 * time.Second

type unixShellKind string

const (
	unixShellZsh     unixShellKind = "zsh"
	unixShellBash    unixShellKind = "bash"
	unixShellFish    unixShellKind = "fish"
	unixShellSh      unixShellKind = "sh"
	unixShellUnknown unixShellKind = "unknown"
)

type unixShellInfo struct {
	Kind unixShellKind
	Path string
}

func probePlatformShellPath(ctx context.Context, env resolvedCLILinkEnv) string {
	return probeUnixShellPath(ctx, env)
}

func detectUnixShell(env resolvedCLILinkEnv) unixShellInfo {
	var raw string
	if env.shellEnv != nil {
		raw = strings.TrimSpace(env.shellEnv())
	}
	if raw == "" && !env.shellOverridden {
		raw = lookupPasswdShell("/etc/passwd", os.Getuid())
	}
	if raw == "" {
		if env.goos == "darwin" {
			raw = "/bin/zsh"
		} else {
			raw = "/bin/sh"
		}
	}
	return unixShellInfo{
		Kind: classifyUnixShell(raw),
		Path: raw,
	}
}

func classifyUnixShell(shellPath string) unixShellKind {
	trimmed := strings.TrimSpace(shellPath)
	if trimmed == "" {
		return unixShellUnknown
	}
	base := strings.ToLower(strings.TrimPrefix(filepath.Base(trimmed), "-"))
	switch base {
	case "zsh":
		return unixShellZsh
	case "bash":
		return unixShellBash
	case "fish":
		return unixShellFish
	case "sh", "dash", "ash", "ksh":
		return unixShellSh
	default:
		return unixShellUnknown
	}
}

func lookupPasswdShell(passwdPath string, uid int) string {
	f, err := os.Open(passwdPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	wantUID := strconv.Itoa(uid)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 7 {
			continue
		}
		if strings.TrimSpace(fields[2]) == wantUID {
			return strings.TrimSpace(fields[6])
		}
	}
	return ""
}

func unixPathExportHint(kind unixShellKind) string {
	if kind == unixShellFish {
		return unixFishPathExportHint
	}
	return unixDefaultPathExportHint
}

func unixShellCanAutoConfigure(kind unixShellKind, homeDir string) bool {
	switch kind {
	case unixShellZsh, unixShellBash, unixShellFish, unixShellSh:
		return strings.TrimSpace(homeDir) != ""
	default:
		return false
	}
}

func unixShellProfileTarget(env resolvedCLILinkEnv, homeDir string) (unixShellInfo, string, bool) {
	shell := detectUnixShell(env)
	home := strings.TrimSpace(homeDir)
	if home == "" {
		return shell, "", false
	}
	switch shell.Kind {
	case unixShellZsh:
		base := home
		zdotdir := ""
		if v, ok := env.lookupEnv("ZDOTDIR"); ok {
			zdotdir = strings.TrimSpace(v)
		}
		if zdotdir == "" && env.probeShellPath != nil &&
			(regularFileExists(filepath.Join(home, ".zshenv")) || (!env.shellOverridden && regularFileExists("/etc/zshenv"))) {
			zdotdir = strings.TrimSpace(probeUnixZshZdotdir(context.Background(), env, shell.Path, home))
		}
		if zdotdir != "" {
			base = expandPathDir(zdotdir, env.goos, home)
		}
		return shell, filepath.Join(base, ".zshrc"), true
	case unixShellBash:
		if env.goos == "darwin" {
			for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
				cand := filepath.Join(home, name)
				if _, err := os.Lstat(cand); err == nil {
					return shell, cand, true
				}
			}
			return shell, filepath.Join(home, ".bash_profile"), true
		}
		return shell, filepath.Join(home, ".bashrc"), true
	case unixShellFish:
		cfgDir := filepath.Join(home, ".config")
		if xdg, ok := env.lookupEnv("XDG_CONFIG_HOME"); ok && strings.TrimSpace(xdg) != "" {
			cfgDir = expandPathDir(strings.TrimSpace(xdg), env.goos, home)
		}
		return shell, filepath.Join(cfgDir, "fish", "conf.d", "inferyard.fish"), true
	case unixShellSh:
		return shell, filepath.Join(home, ".profile"), true
	default:
		return shell, "", false
	}
}

func probeUnixShellPath(ctx context.Context, env resolvedCLILinkEnv) string {
	shell := detectUnixShell(env)
	if shell.Kind == unixShellUnknown || strings.TrimSpace(shell.Path) == "" {
		return ""
	}
	homeDir, _ := env.homeDir()
	homeDir = strings.TrimSpace(homeDir)
	cmdEnv := buildUnixShellProbeEnv(env, shell.Path, homeDir)
	if ctx == nil {
		ctx = context.Background()
	}

	pathScript := unixShellPathProbeScript(shell.Kind == unixShellFish)
	switch shell.Kind {
	case unixShellZsh:
		return probeUnixShellSentinelWithFallback(ctx, shell.Path, "-lic", "-lc", pathScript, cmdEnv)
	case unixShellBash:
		if env.goos == "darwin" {
			return probeUnixShellSentinelWithFallback(ctx, shell.Path, "-lic", "-ic", pathScript, cmdEnv)
		}
		return probeUnixShellSentinelWithFallback(ctx, shell.Path, "-ic", "-lic", pathScript, cmdEnv)
	case unixShellFish:
		return probeUnixShellSentinelWithFallback(ctx, shell.Path, "-lic", "-lc", pathScript, cmdEnv)
	case unixShellSh:
		pathVal, _, _ := runUnixShellSentinelProbe(ctx, shell.Path, "-lc", pathScript, cmdEnv)
		return pathVal
	default:
		return ""
	}
}

func probeUnixShellSentinelWithFallback(ctx context.Context, shellPath, primaryFlag, fallbackFlag string, buildScript func(startMarker, endMarker string) string, cmdEnv []string) string {
	if val, ok, notFound := runUnixShellSentinelProbe(ctx, shellPath, primaryFlag, buildScript, cmdEnv); ok || notFound {
		return val
	}
	val, _, _ := runUnixShellSentinelProbe(ctx, shellPath, fallbackFlag, buildScript, cmdEnv)
	return val
}

func buildUnixShellProbeEnv(env resolvedCLILinkEnv, shellPath, homeDir string) []string {
	filtered := make([]string, 0, len(os.Environ())+6)
	hasTerm := false
	for _, entry := range os.Environ() {
		key, val, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "HOME", "PATH", "SHELL", "ZDOTDIR", "XDG_CONFIG_HOME", "INFERYARD_PATH_PROBE":
			continue
		case "TERM":
			if strings.TrimSpace(val) != "" {
				hasTerm = true
			}
		}
		filtered = append(filtered, entry)
	}
	if homeDir != "" {
		filtered = append(filtered, "HOME="+homeDir)
	} else if hostHome, ok := os.LookupEnv("HOME"); ok {
		filtered = append(filtered, "HOME="+hostHome)
	}
	if env.pathEnv != nil {
		filtered = append(filtered, "PATH="+env.pathEnv())
	} else if hostPath, ok := os.LookupEnv("PATH"); ok {
		filtered = append(filtered, "PATH="+hostPath)
	}
	if strings.TrimSpace(shellPath) != "" {
		filtered = append(filtered, "SHELL="+shellPath)
	}
	if zdotdir, ok := env.lookupEnv("ZDOTDIR"); ok && strings.TrimSpace(zdotdir) != "" {
		filtered = append(filtered, "ZDOTDIR="+strings.TrimSpace(zdotdir))
	}
	if xdg, ok := env.lookupEnv("XDG_CONFIG_HOME"); ok && strings.TrimSpace(xdg) != "" {
		filtered = append(filtered, "XDG_CONFIG_HOME="+strings.TrimSpace(xdg))
	}
	if !hasTerm {
		filtered = append(filtered, "TERM=dumb")
	}
	filtered = append(filtered, "INFERYARD_PATH_PROBE=1")
	return filtered
}

func probeUnixZshZdotdir(ctx context.Context, env resolvedCLILinkEnv, shellPath, homeDir string) string {
	if strings.TrimSpace(shellPath) == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdEnv := buildUnixShellProbeEnv(env, shellPath, homeDir)
	return probeUnixShellSentinelWithFallback(ctx, shellPath, "-lic", "-c", func(start, end string) string {
		return fmt.Sprintf("command printf '\\n%%s%%s%%s\\n' '%s' \"${ZDOTDIR:-}\" '%s'", start, end)
	}, cmdEnv)
}

func unixShellPathProbeScript(isFish bool) func(startMarker, endMarker string) string {
	return func(start, end string) string {
		if isFish {
			return fmt.Sprintf("printf '\\n%s%%s%s\\n' (string join : -- $PATH)", start, end)
		}
		return fmt.Sprintf("command printf '\\n%%s%%s%%s\\n' '%s' \"$PATH\" '%s'", start, end)
	}
}

func runUnixShellSentinelProbe(ctx context.Context, shellPath, flag string, buildScript func(startMarker, endMarker string) string, cmdEnv []string) (string, bool, bool) {
	var tokenBytes [8]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		return "", false, false
	}
	token := hex.EncodeToString(tokenBytes[:])
	startMarker := "__INFERYARD_PROBE_BEGIN_" + token + "__"
	endMarker := "__INFERYARD_PROBE_END_" + token + "__"
	script := buildScript(startMarker, endMarker)

	probeCtx, cancel := context.WithTimeout(ctx, unixShellProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, shellPath, flag, script)
	cmd.Env = cmdEnv
	cmd.Stdin = nil
	cmd.Stderr = io.Discard
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &out, n: unixShellProbeMaxOutput}
	// Setsid creates a new session (and matching process group pgid == pid)
	// with no controlling terminal, so interactive shells (-i) never stop on
	// SIGTTOU/SIGTTIN when Studio or tests run under a terminal, while still
	// allowing SIGKILL to -pid to clean up the entire subprocess group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = unixShellProbeWaitDelay

	err := cmd.Run()
	if val, extracted := extractSentinelValue(out.String(), startMarker, endMarker); extracted {
		return val, true, false
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return "", false, true
	}
	return "", false, false
}

func extractSentinelValue(output, startMarker, endMarker string) (string, bool) {
	endIdx := strings.LastIndex(output, endMarker)
	if endIdx < 0 {
		return "", false
	}
	prefix := output[:endIdx]
	startIdx := strings.LastIndex(prefix, startMarker)
	if startIdx < 0 {
		return "", false
	}
	val := prefix[startIdx+len(startMarker):]
	val = strings.TrimRight(val, "\r\n")
	return val, true
}

func escapeDoubleQuotedShellArg(value string, escapeBacktick bool) (string, error) {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("CLI link directory contains unsupported control character")
		}
		switch r {
		case '\\', '"', '$':
			b.WriteByte('\\')
		case '`':
			if escapeBacktick {
				b.WriteByte('\\')
			}
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

func unixPathExportLine(kind unixShellKind, goos, homeDir, linkDir string) (string, error) {
	dirExpr := "$HOME/.local/bin"
	canonicalLocalBin := filepath.Join(strings.TrimSpace(homeDir), ".local", "bin")
	if trimmed := strings.TrimSpace(linkDir); trimmed != "" && !sameCanonicalPath(trimmed, canonicalLocalBin, goos) {
		escaped, err := escapeDoubleQuotedShellArg(trimmed, kind != unixShellFish)
		if err != nil {
			return "", err
		}
		dirExpr = escaped
	}
	if kind == unixShellFish {
		return fmt.Sprintf(`fish_add_path -p "%s"`, dirExpr), nil
	}
	return fmt.Sprintf(`export PATH="%s:$PATH"`, dirExpr), nil
}

func ensureUnixShellProfilePath(env resolvedCLILinkEnv, homeDir, linkDir string) (string, bool, error) {
	shell, profilePath, supported := unixShellProfileTarget(env, homeDir)
	if !supported {
		return "", false, fmt.Errorf("automatic PATH setup is not supported for shell %q", shell.Path)
	}
	exportLine, err := unixPathExportLine(shell.Kind, env.goos, homeDir, linkDir)
	if err != nil {
		return profilePath, false, err
	}

	writePath, mode, exists, err := resolveWritableProfileTarget(profilePath)
	if err != nil {
		return profilePath, false, err
	}

	var existing []byte
	if exists {
		existing, err = os.ReadFile(writePath)
		if err != nil {
			return profilePath, false, fmt.Errorf("read shell profile %s: %w", profilePath, err)
		}
		if profileHasInferYardPathEntry(string(existing), exportLine) {
			return profilePath, false, nil
		}
		wf, openErr := os.OpenFile(writePath, os.O_WRONLY|os.O_APPEND, 0)
		if openErr != nil {
			return profilePath, false, fmt.Errorf("shell profile %s is not writable: %w", profilePath, openErr)
		}
		_ = wf.Close()
	}

	parentDir := filepath.Dir(writePath)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return profilePath, false, fmt.Errorf("create shell profile directory %s: %w", parentDir, err)
	}

	updatedBytes := appendUnixShellProfileBlock(existing, exportLine)
	if err := atomicWriteProfileFile(writePath, updatedBytes, mode); err != nil {
		return profilePath, false, fmt.Errorf("update shell profile %s: %w", profilePath, err)
	}
	return profilePath, true, nil
}

func resolveWritableProfileTarget(profilePath string) (string, os.FileMode, bool, error) {
	linfo, err := os.Lstat(profilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return profilePath, 0o644, false, nil
		}
		return "", 0, false, fmt.Errorf("inspect shell profile %s: %w", profilePath, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		resolved, evalErr := filepath.EvalSymlinks(profilePath)
		if evalErr != nil {
			return "", 0, false, fmt.Errorf("shell profile %s is a dangling symlink: %w", profilePath, evalErr)
		}
		st, statErr := os.Stat(resolved)
		if statErr != nil {
			return "", 0, false, fmt.Errorf("inspect shell profile target %s: %w", resolved, statErr)
		}
		if st.IsDir() {
			return "", 0, false, fmt.Errorf("shell profile %s points to a directory: %s", profilePath, resolved)
		}
		if !st.Mode().IsRegular() {
			return "", 0, false, fmt.Errorf("shell profile %s points to a non-regular file: %s", profilePath, resolved)
		}
		return resolved, st.Mode().Perm(), true, nil
	}
	if linfo.IsDir() {
		return "", 0, false, fmt.Errorf("shell profile %s is a directory", profilePath)
	}
	if !linfo.Mode().IsRegular() {
		return "", 0, false, fmt.Errorf("shell profile %s is not a regular file", profilePath)
	}
	return profilePath, linfo.Mode().Perm(), true, nil
}

func profileHasInferYardPathEntry(content, exportLine string) bool {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	sawMarker := false
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == exportLine {
			return true
		}
		if trimmed == unixShellProfileMarker {
			sawMarker = true
			continue
		}
		if sawMarker {
			if trimmed == "" {
				continue
			}
			if !strings.HasPrefix(trimmed, "#") && strings.Contains(trimmed, ".local/bin") {
				return true
			}
			sawMarker = false
		}
	}
	return false
}

func appendUnixShellProfileBlock(existing []byte, exportLine string) []byte {
	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString(unixShellProfileMarker)
	buf.WriteByte('\n')
	buf.WriteString(exportLine)
	buf.WriteByte('\n')
	return buf.Bytes()
}

func atomicWriteProfileFile(targetPath string, content []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o644
	}
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".inferyard-profile-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
