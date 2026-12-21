//go:build !windows

package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	unixShellProfileMarker                                                                          = "# Added by InferYard Studio"
	unixLinkAbsent, unixLinkBundled, unixLinkStale, unixLinkStandalone, unixLinkCustom, unixLinkDir = 0, 1, 2, 3, 4, 5
)

func readPlatformUserPath() (string, bool, error) { return "", false, nil }
func writePlatformUserPath(string) error          { return nil }
func installPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyUnixCLILink(env, false)
}
func takeoverPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyUnixCLILink(env, true)
}

func unixShellProfileTarget(env CLILinkEnv, homeDir string) (kind, shPath, profilePath string, ok bool) {
	if env.ShellEnv != nil {
		shPath = strings.TrimSpace(env.ShellEnv())
	}
	shPath = cmp.Or(shPath, pickStr(env.GOOS == "darwin", "/bin/zsh", "/bin/sh"))
	kind = map[string]string{"zsh": "zsh", "bash": "bash", "fish": "fish", "sh": "sh", "dash": "sh", "ash": "sh", "ksh": "sh"}[strings.ToLower(strings.TrimPrefix(filepath.Base(shPath), "-"))]
	home := strings.TrimSpace(homeDir)
	if home == "" || kind == "" {
		return kind, shPath, "", false
	}
	envDir := func(key, fb string) string {
		if env.EnvLookup != nil {
			if v, ok := env.EnvLookup(key); ok && strings.TrimSpace(v) != "" {
				return expandPathDir(strings.TrimSpace(v), env.GOOS, home)
			}
		}
		return fb
	}
	if kind == "zsh" {
		return kind, shPath, filepath.Join(envDir("ZDOTDIR", home), ".zshrc"), true
	}
	if kind == "fish" {
		return kind, shPath, filepath.Join(envDir("XDG_CONFIG_HOME", filepath.Join(home, ".config")), "fish", "conf.d", "inferyard.fish"), true
	}
	if kind == "bash" {
		for _, n := range pick(env.GOOS != "darwin", []string{".bashrc"}, []string{".bash_profile", ".bash_login", ".profile"}) {
			if env.GOOS != "darwin" || func() bool { _, err := os.Lstat(filepath.Join(home, n)); return err == nil }() {
				return kind, shPath, filepath.Join(home, n), true
			}
		}
		return kind, shPath, filepath.Join(home, ".bash_profile"), true
	}
	return kind, shPath, filepath.Join(home, ".profile"), true
}
func unixPathExportLine(kind, goos, homeDir, linkDir string) (string, error) {
	dirExpr := "$HOME/.local/bin"
	if t := strings.TrimSpace(linkDir); t != "" && !samePathKey(t, filepath.Join(strings.TrimSpace(homeDir), ".local", "bin"), goos, canonicalPathKey) {
		var b strings.Builder
		for _, r := range t {
			if r < 0x20 || r == 0x7f {
				return "", fmt.Errorf("CLI link directory contains unsupported control character")
			}
			if r == '\\' || r == '"' || r == '$' || (r == '`' && kind != "fish") {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		dirExpr = b.String()
	}
	return fmt.Sprintf(pickStr(kind == "fish", `fish_add_path -p "%s"`, `export PATH="%s:$PATH"`), dirExpr), nil
}
func profileHasInferYardPathEntry(content, exportLine string) bool {
	sawMarker := false
	for raw := range strings.SplitSeq(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(raw); t == exportLine || (sawMarker && t != "" && !strings.HasPrefix(t, "#") && strings.Contains(t, ".local/bin")) {
			return true
		} else if t == unixShellProfileMarker || t != "" {
			sawMarker = t == unixShellProfileMarker
		}
	}
	return false
}
func ensureUnixShellProfilePath(env CLILinkEnv, homeDir, linkDir string) (string, bool, error) {
	kind, shPath, profilePath, ok := unixShellProfileTarget(env, homeDir)
	if !ok {
		return "", false, fmt.Errorf("automatic PATH setup is not supported for shell %q", shPath)
	}
	exportLine, err := unixPathExportLine(kind, env.GOOS, homeDir, linkDir)
	if err != nil {
		return profilePath, false, err
	}
	writePath, mode, existing := profilePath, os.FileMode(0o644), []byte(nil)
	if linfo, err := os.Lstat(profilePath); err == nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			if writePath, err = filepath.EvalSymlinks(profilePath); err != nil {
				return profilePath, false, fmt.Errorf("shell profile %s is a dangling symlink: %w", profilePath, err)
			}
			linfo, err = os.Stat(writePath)
		}
		if err != nil || !linfo.Mode().IsRegular() {
			return profilePath, false, fmt.Errorf("shell profile %s is not a regular file", profilePath)
		}
		mode = linfo.Mode().Perm()
		if existing, err = os.ReadFile(writePath); err != nil {
			return profilePath, false, fmt.Errorf("read shell profile %s: %w", profilePath, err)
		}
		if profileHasInferYardPathEntry(string(existing), exportLine) {
			return profilePath, false, nil
		}
		if wf, err := os.OpenFile(writePath, os.O_WRONLY|os.O_APPEND, 0); err != nil {
			return profilePath, false, fmt.Errorf("shell profile %s is not writable: %w", profilePath, err)
		} else {
			_ = wf.Close()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return profilePath, false, err
	}
	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString(unixShellProfileMarker + "\n" + exportLine + "\n")
	if err := os.MkdirAll(filepath.Dir(writePath), 0o755); err != nil {
		return profilePath, false, fmt.Errorf("update shell profile %s: %w", profilePath, err)
	}
	if err := writeFileAtomic(filepath.Dir(writePath), writePath, buf.Bytes(), cmp.Or(mode, os.FileMode(0o644))); err != nil {
		return profilePath, false, fmt.Errorf("update shell profile %s: %w", profilePath, err)
	}
	return profilePath, true, nil
}
func inspectPlatformCLILink(env CLILinkEnv) CLILinkStatus {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}
	}
	homeDir, _ := env.HomeDir()
	homeDir = strings.TrimSpace(homeDir)
	linkDir, linkPath := pickStr(homeDir != "", filepath.Join(homeDir, ".local", "bin"), ""), pickStr(homeDir != "", filepath.Join(homeDir, ".local", "bin", "inferyard"), "")
	shKind, _, prof, profOK := unixShellProfileTarget(env, homeDir)
	shellPath := ""
	if env.ProbeShellPath != nil {
		shellPath = env.ProbeShellPath(context.Background())
	}
	pathLists := []string{shellPath, env.PathEnv()}
	inPATH := linkDir != "" && slices.ContainsFunc(pathLists, func(list string) bool {
		return slices.ContainsFunc(splitPathList(list, env.GOOS), func(raw string) bool {
			return samePathKey(expandPathDir(raw, env.GOOS, homeDir), linkDir, env.GOOS, canonicalPathKey)
		})
	})
	if !inPATH && linkDir != "" && profOK && prof != "" {
		if expLine, err := unixPathExportLine(shKind, env.GOOS, homeDir, linkDir); err == nil {
			if raw, err := os.ReadFile(prof); err == nil {
				inPATH = profileHasInferYardPathEntry(string(raw), expLine)
			}
		}
	}
	kind, linkResolved := classifyUnixCanonicalLink(linkPath, bundledPath, env.GOOS)
	var extra *CLIConflictEntry
	if linkPath != "" && kind >= unixLinkStandalone {
		extra = &CLIConflictEntry{Path: linkPath, ResolvedPath: linkResolved, Kind: pickStr(kind == unixLinkStandalone, "standalone", "custom"), CanTakeover: kind == unixLinkStandalone}
	}
	status := CLILinkStatus{BundledPath: bundledPath, LinkPath: linkPath, InPATH: inPATH}
	activeResolved := scanCLIPathEntries(env, &status, "inferyard", pathLists, func(d string) string { return expandPathDir(d, env.GOOS, homeDir) }, extra, func(cand string) (bool, string, bool) {
		same := linkPath != "" && samePathKey(cand, linkPath, env.GOOS, linkLocationKey)
		return same && kind == unixLinkStale, pickStr(same && kind == unixLinkStandalone, "standalone", ""), same && kind == unixLinkStandalone
	})
	conflictActive := status.ActivePath != "" && !sameCLITarget(activeResolved, bundledPath, env.GOOS) && !(kind == unixLinkStale && linkPath != "" && samePathKey(status.ActivePath, linkPath, env.GOOS, linkLocationKey))
	status.State = pick(conflictActive || kind >= unixLinkStandalone, CLILinkConflict,
		pick(kind == unixLinkStale, CLILinkStaleLink,
			pick(kind == unixLinkBundled, pick(inPATH, CLILinkLinked, CLILinkLinkedNotInPATH),
				pick(status.ActivePath != "" && sameCLITarget(activeResolved, bundledPath, env.GOOS), CLILinkLinked, CLILinkNotInstalled))))
	status.InPATH = status.InPATH || (kind != unixLinkBundled && status.State == CLILinkLinked)
	if !status.InPATH {
		status.PathExportHint, status.CanAutoConfigurePATH = pickStr(shKind == "fish", `fish_add_path -p "$HOME/.local/bin"`, `export PATH="$HOME/.local/bin:$PATH"`), homeDir != "" && shKind != ""
	}
	return status
}
func classifyUnixCanonicalLink(linkPath, bundledPath, goos string) (int, string) {
	linfo, err := os.Lstat(strings.TrimSpace(linkPath))
	if strings.TrimSpace(linkPath) == "" || err != nil {
		return pick(strings.TrimSpace(linkPath) == "" || errors.Is(err, os.ErrNotExist), unixLinkAbsent, unixLinkCustom), ""
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		return pick(linfo.IsDir(), unixLinkDir, pick(sameCLITarget(linkPath, bundledPath, goos), unixLinkBundled, unixLinkStandalone)), cliResolvedPath(linkPath)
	}
	rawTarget, readErr := os.Readlink(linkPath)
	tp := strings.TrimSpace(rawTarget)
	tp = pickStr(tp == "", "", filepath.Clean(pickStr(filepath.IsAbs(tp), tp, filepath.Join(filepath.Dir(linkPath), tp))))
	looksStudio := readErr == nil && isStudioBundledTarget(tp, goos, true)
	st, statErr := os.Stat(linkPath)
	if statErr != nil {
		return pick(errors.Is(statErr, os.ErrNotExist) && looksStudio, unixLinkStale, unixLinkCustom), tp
	}
	resolved := cliResolvedPath(linkPath)
	return pick(st.IsDir(), unixLinkDir, pick(st.Mode()&0o111 != 0 && sameCLITarget(linkPath, bundledPath, goos), unixLinkBundled, pick(isStudioBundledTarget(resolved, goos, false) || looksStudio, unixLinkStale, unixLinkCustom))), resolved
}
func applyUnixCLILink(env CLILinkEnv, takeover bool) (CLILinkStatus, *ApiError) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}, apiErrorWithDetail("cli_unavailable", "bundled inferyard CLI not found")
	}
	homeDir, err := env.HomeDir()
	if homeDir = strings.TrimSpace(homeDir); err != nil || homeDir == "" {
		return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", "cannot determine user home directory")
	}
	linkPath := filepath.Join(homeDir, ".local", "bin", "inferyard")
	kind, _ := classifyUnixCanonicalLink(linkPath, bundledPath, env.GOOS)
	if kind != unixLinkBundled {
		if !((!takeover && (kind == unixLinkAbsent || kind == unixLinkStale)) || (takeover && kind == unixLinkStandalone)) {
			return inspectPlatformCLILink(env), Conflict("cli_link_conflict")
		}
		if !sameCLITarget(linkPath, bundledPath, env.GOOS) {
			if err := atomicReplaceSymlink(bundledPath, linkPath); err != nil {
				return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", err.Error())
			}
		}
	}
	st := inspectPlatformCLILink(env)
	if st.State != CLILinkLinkedNotInPATH || st.InPATH || !st.CanAutoConfigurePATH {
		return st, nil
	}
	profilePath, updated, err := ensureUnixShellProfilePath(env, homeDir, filepath.Dir(linkPath))
	if err != nil {
		return st, pick(kind == unixLinkBundled && !takeover, apiErrorWithDetail("internal_error", err.Error()), (*ApiError)(nil))
	}
	after := inspectPlatformCLILink(env)
	after.PathConfigFile = pickStr(updated && after.State == CLILinkLinked, profilePath, after.PathConfigFile)
	return after, nil
}
func repairPlatformCLILinkIfNeeded(env CLILinkEnv) (bool, CLILinkStatus) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return false, CLILinkStatus{State: CLILinkNotBundled}
	}
	homeDir, err := env.HomeDir()
	linkPath := filepath.Join(strings.TrimSpace(homeDir), ".local", "bin", "inferyard")
	if kind, _ := classifyUnixCanonicalLink(linkPath, bundledPath, env.GOOS); err != nil || strings.TrimSpace(homeDir) == "" || kind != unixLinkStale || sameCLITarget(linkPath, bundledPath, env.GOOS) || atomicReplaceSymlink(bundledPath, linkPath) != nil {
		return false, CLILinkStatus{}
	}
	env.ProbeVersion, env.ProbeShellPath = nil, nil
	return true, inspectPlatformCLILink(env)
}
func atomicReplaceSymlink(target, linkPath string) error {
	linkDir := filepath.Dir(linkPath)
	if linfo, err := os.Lstat(linkPath); err == nil && linfo.IsDir() {
		return fmt.Errorf("link destination is an existing directory: %s", linkPath)
	}
	var suffix [8]byte
	if err := cmp.Or(os.MkdirAll(linkDir, 0o755), func() error { _, e := rand.Read(suffix[:]); return e }()); err != nil {
		return err
	}
	tmpPath := filepath.Join(linkDir, ".inferyard.link."+hex.EncodeToString(suffix[:]))
	if err := os.Symlink(target, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, linkPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
