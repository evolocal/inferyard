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
	unixDefaultPathExportHint = `export PATH="$HOME/.local/bin:$PATH"`
	unixFishPathExportHint    = `fish_add_path -p "$HOME/.local/bin"`
	unixShellProfileMarker    = "# Added by InferYard Studio"
)

type unixLinkKind int

const (
	unixLinkAbsent unixLinkKind = iota
	unixLinkBundled
	unixLinkStale
	unixLinkStandalone
	unixLinkCustom
	unixLinkDir
)

type unixShellKind string

const (
	unixShellZsh     unixShellKind = "zsh"
	unixShellBash    unixShellKind = "bash"
	unixShellFish    unixShellKind = "fish"
	unixShellSh      unixShellKind = "sh"
	unixShellUnknown unixShellKind = "unknown"
)

func readPlatformUserPath() (string, bool, error) { return "", false, nil }
func writePlatformUserPath(string) error          { return nil }

func detectUnixShell(env CLILinkEnv) (unixShellKind, string) {
	raw := ""
	if env.ShellEnv != nil {
		raw = strings.TrimSpace(env.ShellEnv())
	}
	raw = cmp.Or(raw, pickStr(env.GOOS == "darwin", "/bin/zsh", "/bin/sh"))
	base := strings.ToLower(strings.TrimPrefix(filepath.Base(raw), "-"))
	kind := map[string]unixShellKind{"zsh": unixShellZsh, "bash": unixShellBash, "fish": unixShellFish, "sh": unixShellSh, "dash": unixShellSh, "ash": unixShellSh, "ksh": unixShellSh}[base]
	return cmp.Or(kind, unixShellUnknown), raw
}

func unixShellProfileTarget(env CLILinkEnv, homeDir string) (unixShellKind, string, string, bool) {
	kind, shPath := detectUnixShell(env)
	home := strings.TrimSpace(homeDir)
	if home == "" {
		return kind, shPath, "", false
	}
	switch kind {
	case unixShellZsh:
		base := home
		if z, ok := env.lookupEnv("ZDOTDIR"); ok && strings.TrimSpace(z) != "" {
			base = expandPathDir(strings.TrimSpace(z), env.GOOS, home)
		}
		return kind, shPath, filepath.Join(base, ".zshrc"), true
	case unixShellBash:
		if env.GOOS == "darwin" {
			for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
				if cand := filepath.Join(home, name); func() bool { _, err := os.Lstat(cand); return err == nil }() {
					return kind, shPath, cand, true
				}
			}
			return kind, shPath, filepath.Join(home, ".bash_profile"), true
		}
		return kind, shPath, filepath.Join(home, ".bashrc"), true
	case unixShellFish:
		cfgDir := filepath.Join(home, ".config")
		if xdg, ok := env.lookupEnv("XDG_CONFIG_HOME"); ok && strings.TrimSpace(xdg) != "" {
			cfgDir = expandPathDir(strings.TrimSpace(xdg), env.GOOS, home)
		}
		return kind, shPath, filepath.Join(cfgDir, "fish", "conf.d", "inferyard.fish"), true
	case unixShellSh:
		return kind, shPath, filepath.Join(home, ".profile"), true
	default:
		return kind, shPath, "", false
	}
}

func unixPathExportLine(kind unixShellKind, goos, homeDir, linkDir string) (string, error) {
	dirExpr := "$HOME/.local/bin"
	if trimmed := strings.TrimSpace(linkDir); trimmed != "" && !sameCanonicalPath(trimmed, filepath.Join(strings.TrimSpace(homeDir), ".local", "bin"), goos) {
		var b strings.Builder
		b.Grow(len(trimmed))
		for _, r := range trimmed {
			if r < 0x20 || r == 0x7f {
				return "", fmt.Errorf("CLI link directory contains unsupported control character")
			}
			if r == '\\' || r == '"' || r == '$' || (r == '`' && kind != unixShellFish) {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		dirExpr = b.String()
	}
	return fmt.Sprintf(pickStr(kind == unixShellFish, `fish_add_path -p "%s"`, `export PATH="%s:$PATH"`), dirExpr), nil
}

func profileHasInferYardPathEntry(content, exportLine string) bool {
	sawMarker := false
	for raw := range strings.SplitSeq(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(raw)
		if t == exportLine {
			return true
		}
		if t == unixShellProfileMarker {
			sawMarker = true
			continue
		}
		if sawMarker && t != "" {
			if !strings.HasPrefix(t, "#") && strings.Contains(t, ".local/bin") {
				return true
			}
			sawMarker = false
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
	writePath, mode, exists := profilePath, os.FileMode(0o644), false
	if linfo, err := os.Lstat(profilePath); err == nil {
		exists = true
		if linfo.Mode()&os.ModeSymlink != 0 {
			resolved, evalErr := filepath.EvalSymlinks(profilePath)
			if evalErr != nil {
				return profilePath, false, fmt.Errorf("shell profile %s is a dangling symlink: %w", profilePath, evalErr)
			}
			st, statErr := os.Stat(resolved)
			if statErr != nil || st.IsDir() || !st.Mode().IsRegular() {
				return profilePath, false, fmt.Errorf("shell profile %s target is invalid", profilePath)
			}
			writePath, mode = resolved, st.Mode().Perm()
		} else if linfo.IsDir() || !linfo.Mode().IsRegular() {
			return profilePath, false, fmt.Errorf("shell profile %s is not a regular file", profilePath)
		} else {
			mode = linfo.Mode().Perm()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return profilePath, false, err
	}
	var existing []byte
	if exists {
		if existing, err = os.ReadFile(writePath); err != nil {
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
	if err := os.MkdirAll(filepath.Dir(writePath), 0o755); err != nil {
		return profilePath, false, err
	}
	var buf bytes.Buffer
	buf.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString(unixShellProfileMarker + "\n" + exportLine + "\n")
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
	var linkDir, linkPath string
	if homeDir != "" {
		linkDir = filepath.Join(homeDir, ".local", "bin")
		linkPath = filepath.Join(linkDir, "inferyard")
	}
	shKind, _ := detectUnixShell(env)
	var shellPath string
	if env.ProbeShellPath != nil {
		shellPath = env.ProbeShellPath(context.Background())
	}
	pathEnv := mergeUnixPathLists(env.GOOS, homeDir, shellPath, env.PathEnv())
	inPATH := linkDir != "" && slices.ContainsFunc(splitPathList(pathEnv, env.GOOS), func(raw string) bool {
		return sameCanonicalPath(expandPathDir(raw, env.GOOS, homeDir), linkDir, env.GOOS)
	})
	if !inPATH && linkDir != "" {
		if k, _, prof, ok := unixShellProfileTarget(env, homeDir); ok && prof != "" {
			if expLine, err := unixPathExportLine(k, env.GOOS, homeDir, linkDir); err == nil {
				if raw, err := os.ReadFile(prof); err == nil {
					inPATH = profileHasInferYardPathEntry(string(raw), expLine)
				}
			}
		}
	}
	kind, linkResolved := classifyUnixCanonicalLink(linkPath, bundledPath, env.GOOS)
	status := CLILinkStatus{BundledPath: bundledPath, LinkPath: linkPath, InPATH: inPATH}

	var activeResolved string
	seenEntries, seenConflicts := map[string]bool{}, map[string]bool{}
	addConflict := func(entry CLIConflictEntry) {
		if k := linkLocationKey(entry.Path, env.GOOS); k != "" && !seenConflicts[k] {
			seenConflicts[k], status.Conflicts = true, append(status.Conflicts, entry)
		}
	}
	for _, rawDir := range splitPathList(pathEnv, env.GOOS) {
		cand := filepath.Clean(filepath.Join(expandPathDir(rawDir, env.GOOS, homeDir), "inferyard"))
		ek := linkLocationKey(cand, env.GOOS)
		if ek == "" || seenEntries[ek] {
			continue
		}
		seenEntries[ek] = true
		if st, err := os.Stat(cand); err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 {
			continue
		}
		resolved := evalSymlinksBestEffort(cand)
		if status.ActivePath == "" {
			status.ActivePath, activeResolved = cand, resolved
		}
		if sameCLITarget(cand, bundledPath, env.GOOS) {
			continue
		}
		isCanon := linkPath != "" && sameLinkLocation(cand, linkPath, env.GOOS)
		if isCanon && kind == unixLinkStale {
			continue
		}
		ck := "custom"
		if isCanon && kind == unixLinkStandalone {
			ck = "standalone"
		} else if isStudioBundledTarget(resolved, env.GOOS) {
			ck = "other_studio"
		}
		addConflict(CLIConflictEntry{Path: cand, ResolvedPath: resolved, Kind: ck, CanTakeover: isCanon && kind == unixLinkStandalone})
	}
	if linkPath != "" && (kind == unixLinkStandalone || kind == unixLinkCustom || kind == unixLinkDir) {
		addConflict(CLIConflictEntry{Path: linkPath, ResolvedPath: linkResolved, Kind: pickStr(kind == unixLinkStandalone, "standalone", "custom"), CanTakeover: kind == unixLinkStandalone})
	}
	shadowed := status.ActivePath != "" && !sameCLITarget(activeResolved, bundledPath, env.GOOS) && !(kind == unixLinkStale && linkPath != "" && sameLinkLocation(status.ActivePath, linkPath, env.GOOS))
	switch {
	case shadowed || kind == unixLinkStandalone || kind == unixLinkCustom || kind == unixLinkDir:
		status.State = CLILinkConflict
	case kind == unixLinkStale:
		status.State = CLILinkStaleLink
	case kind == unixLinkBundled:
		status.State = CLILinkState(pickStr(status.InPATH, string(CLILinkLinked), string(CLILinkLinkedNotInPATH)))
	case status.ActivePath != "" && sameCLITarget(activeResolved, bundledPath, env.GOOS):
		status.InPATH, status.State = true, CLILinkLinked
	default:
		status.State = CLILinkNotInstalled
	}
	if !status.InPATH {
		status.PathExportHint = pickStr(shKind == unixShellFish, unixFishPathExportHint, unixDefaultPathExportHint)
		status.CanAutoConfigurePATH = homeDir != "" && shKind != unixShellUnknown
	}
	if status.ActivePath != "" && !sameCLITarget(activeResolved, bundledPath, env.GOOS) && env.ProbeVersion != nil {
		status.ActiveVersion = env.ProbeVersion(context.Background(), status.ActivePath)
	}
	return status
}

func resolveLinkTarget(rawTarget, linkDir string) string {
	trimmed := strings.TrimSpace(rawTarget)
	if trimmed == "" {
		return ""
	}
	if !filepath.IsAbs(trimmed) && strings.TrimSpace(linkDir) != "" {
		return filepath.Clean(filepath.Join(linkDir, trimmed))
	}
	return filepath.Clean(trimmed)
}

func looksLikeStudioCLITarget(rawTarget, linkDir string) bool {
	targetPath := resolveLinkTarget(rawTarget, linkDir)
	if targetPath == "" || !strings.EqualFold(filepath.Base(targetPath), "inferyard") {
		return false
	}
	lower := strings.ToLower(filepath.ToSlash(targetPath))
	return strings.HasSuffix(lower, "/inferyard studio.app/contents/macos/inferyard") || lower == "inferyard studio.app/contents/macos/inferyard" ||
		strings.HasSuffix(lower, "/inferyard studio.app/contents/resources/bin/inferyard") || lower == "inferyard studio.app/contents/resources/bin/inferyard" ||
		strings.Contains(lower, "/inferyard-studio-v") || strings.HasPrefix(lower, "inferyard-studio-v") ||
		regularFileExists(filepath.Join(filepath.Dir(targetPath), "inferyard-studio"))
}

func classifyUnixCanonicalLink(linkPath, bundledPath, goos string) (unixLinkKind, string) {
	if strings.TrimSpace(linkPath) == "" {
		return unixLinkAbsent, ""
	}
	linfo, err := os.Lstat(linkPath)
	if err != nil {
		return pick(errors.Is(err, os.ErrNotExist), unixLinkAbsent, unixLinkCustom), ""
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		resolved := evalSymlinksBestEffort(linkPath)
		if linfo.IsDir() {
			return unixLinkDir, resolved
		}
		return pick(sameCLITarget(linkPath, bundledPath, goos), unixLinkBundled, unixLinkStandalone), resolved
	}
	rawTarget, readErr := os.Readlink(linkPath)
	resolvedTarget := resolveLinkTarget(rawTarget, filepath.Dir(linkPath))
	st, statErr := os.Stat(linkPath)
	if statErr != nil {
		isStale := errors.Is(statErr, os.ErrNotExist) && readErr == nil && looksLikeStudioCLITarget(rawTarget, filepath.Dir(linkPath))
		return pick(isStale, unixLinkStale, unixLinkCustom), resolvedTarget
	}
	resolved := evalSymlinksBestEffort(linkPath)
	switch {
	case st.IsDir():
		return unixLinkDir, resolved
	case st.Mode()&0o111 != 0 && sameCLITarget(linkPath, bundledPath, goos):
		return unixLinkBundled, resolved
	case isStudioBundledTarget(resolved, goos) || (readErr == nil && looksLikeStudioCLITarget(rawTarget, filepath.Dir(linkPath))):
		return unixLinkStale, resolved
	default:
		return unixLinkCustom, resolved
	}
}

func finalizeUnixInstallPATH(env CLILinkEnv, homeDir, linkDir string, strictErr bool) (CLILinkStatus, *ApiError) {
	st := inspectPlatformCLILink(env)
	if st.State != CLILinkLinkedNotInPATH || st.InPATH || !st.CanAutoConfigurePATH {
		return st, nil
	}
	profilePath, updated, err := ensureUnixShellProfilePath(env, homeDir, linkDir)
	if err != nil {
		if strictErr {
			return st, apiErrorWithDetail("internal_error", err.Error())
		}
		return st, nil
	}
	after := inspectPlatformCLILink(env)
	if updated && after.State == CLILinkLinked {
		after.PathConfigFile = profilePath
	}
	return after, nil
}

func applyUnixCLILink(env CLILinkEnv, takeover bool) (CLILinkStatus, *ApiError) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return CLILinkStatus{State: CLILinkNotBundled}, apiErrorWithDetail("cli_unavailable", "bundled inferyard CLI not found")
	}
	homeDir, err := env.HomeDir()
	homeDir = strings.TrimSpace(homeDir)
	if err != nil || homeDir == "" {
		return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", "cannot determine user home directory")
	}
	linkPath := filepath.Join(homeDir, ".local", "bin", "inferyard")
	kind, _ := classifyUnixCanonicalLink(linkPath, bundledPath, env.GOOS)
	if kind == unixLinkBundled {
		return finalizeUnixInstallPATH(env, homeDir, filepath.Dir(linkPath), !takeover)
	}
	allowReplace := (!takeover && (kind == unixLinkAbsent || kind == unixLinkStale)) || (takeover && kind == unixLinkStandalone)
	if !allowReplace {
		return inspectPlatformCLILink(env), Conflict("cli_link_conflict")
	}
	if !sameCLITarget(linkPath, bundledPath, env.GOOS) {
		if err := atomicReplaceSymlink(bundledPath, linkPath); err != nil {
			return inspectPlatformCLILink(env), apiErrorWithDetail("internal_error", err.Error())
		}
	}
	return finalizeUnixInstallPATH(env, homeDir, filepath.Dir(linkPath), false)
}

func installPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyUnixCLILink(env, false)
}
func takeoverPlatformCLILink(env CLILinkEnv) (CLILinkStatus, *ApiError) {
	return applyUnixCLILink(env, true)
}

func repairPlatformCLILinkIfNeeded(env CLILinkEnv) (bool, CLILinkStatus) {
	bundledPath := findBundledCLI(env)
	if bundledPath == "" {
		return false, CLILinkStatus{State: CLILinkNotBundled}
	}
	homeDir, err := env.HomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return false, CLILinkStatus{}
	}
	linkPath := filepath.Join(strings.TrimSpace(homeDir), ".local", "bin", "inferyard")
	kind, _ := classifyUnixCanonicalLink(linkPath, bundledPath, env.GOOS)
	if kind != unixLinkStale || sameCLITarget(linkPath, bundledPath, env.GOOS) || atomicReplaceSymlink(bundledPath, linkPath) != nil {
		return false, CLILinkStatus{}
	}
	env.ProbeVersion, env.ProbeShellPath = nil, nil
	return true, inspectPlatformCLILink(env)
}

func atomicReplaceSymlink(target, linkPath string) error {
	if stT, errT := os.Stat(target); errT == nil {
		if stL, errL := os.Stat(linkPath); errL == nil && os.SameFile(stT, stL) {
			return nil
		}
	}
	linkDir := filepath.Dir(linkPath)
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		return err
	}
	if linfo, err := os.Lstat(linkPath); err == nil && linfo.IsDir() {
		return fmt.Errorf("link destination is an existing directory: %s", linkPath)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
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
