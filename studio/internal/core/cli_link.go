package core

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type CLILinkState string

const CLILinkNotBundled, CLILinkLinked, CLILinkLinkedNotInPATH, CLILinkNotInstalled, CLILinkStaleLink, CLILinkConflict CLILinkState = "not_bundled", "linked", "linked_not_in_path", "not_installed", "stale_link", "conflict"

type (
	CLIConflictEntry struct {
		Path         string `json:"path"`
		ResolvedPath string `json:"resolved_path,omitempty"`
		Kind         string `json:"kind"`
		CanTakeover  bool   `json:"can_takeover"`
	}
	CLILinkStatus struct {
		State                CLILinkState       `json:"state"`
		BundledPath          string             `json:"bundled_path,omitempty"`
		LinkPath             string             `json:"link_path,omitempty"`
		ActivePath           string             `json:"active_path,omitempty"`
		ActiveVersion        string             `json:"active_version,omitempty"`
		InPATH               bool               `json:"in_path"`
		CanAutoConfigurePATH bool               `json:"can_auto_configure_path,omitempty"`
		PathConfigFile       string             `json:"path_config_file,omitempty"`
		Conflicts            []CLIConflictEntry `json:"conflicts,omitempty"`
		PathExportHint       string             `json:"path_export_hint,omitempty"`
	}
	CLILinkEnv struct {
		GOOS                            string
		ExecutablePath, HomeDir         func() (string, error)
		PathEnv, LocalAppData, ShellEnv func() string
		ProbeVersion                    func(ctx context.Context, binPath string) string
		ReadUserPath                    func() (string, bool, error)
		WriteUserPath                   func(string) error
		EnvLookup                       func(string) (string, bool)
		ProbeShellPath                  func(context.Context) string
	}
)

var (
	cliLinkEnvMu   sync.RWMutex
	cliLinkEnvTest *CLILinkEnv
)

func SetTestCLILinkEnv(env *CLILinkEnv) func() {
	cliLinkEnvMu.Lock()
	prev := cliLinkEnvTest
	cliLinkEnvTest = cloneValPtr(env)
	cliLinkEnvMu.Unlock()
	return func() { cliLinkEnvMu.Lock(); cliLinkEnvTest = prev; cliLinkEnvMu.Unlock() }
}
func currentCLILinkEnv() CLILinkEnv {
	cliLinkEnvMu.RLock()
	ov := cliLinkEnvTest
	cliLinkEnvMu.RUnlock()
	env := CLILinkEnv{
		GOOS: runtime.GOOS, ExecutablePath: os.Executable, HomeDir: os.UserHomeDir,
		PathEnv: func() string { return os.Getenv("PATH") }, LocalAppData: func() string { return os.Getenv("LOCALAPPDATA") },
		ProbeVersion: probeExternalCLIVersion, ReadUserPath: readPlatformUserPath, WriteUserPath: writePlatformUserPath,
		ShellEnv: func() string { return os.Getenv("SHELL") }, EnvLookup: os.LookupEnv,
	}
	if ov == nil {
		return env
	}
	env.GOOS, env.ProbeShellPath = cmp.Or(strings.TrimSpace(ov.GOOS), env.GOOS), ov.ProbeShellPath
	env.ExecutablePath, env.PathEnv, env.LocalAppData = pick(ov.ExecutablePath != nil, ov.ExecutablePath, env.ExecutablePath), pick(ov.PathEnv != nil, ov.PathEnv, env.PathEnv), pick(ov.LocalAppData != nil, ov.LocalAppData, env.LocalAppData)
	env.ProbeVersion, env.ReadUserPath, env.WriteUserPath = pick(ov.ProbeVersion != nil, ov.ProbeVersion, env.ProbeVersion), pick(ov.ReadUserPath != nil, ov.ReadUserPath, env.ReadUserPath), pick(ov.WriteUserPath != nil, ov.WriteUserPath, env.WriteUserPath)
	env.HomeDir, env.EnvLookup = pick(ov.HomeDir != nil, ov.HomeDir, env.HomeDir), pick(ov.EnvLookup != nil, ov.EnvLookup, pick(ov.HomeDir != nil, func(string) (string, bool) { return "", false }, env.EnvLookup))
	env.ShellEnv = pick(ov.ShellEnv != nil, ov.ShellEnv, pick(ov.HomeDir != nil || ov.PathEnv != nil, func() string { return "" }, env.ShellEnv))
	return env
}
func (s *Service) CLILinkStatus() CLILinkStatus { return inspectPlatformCLILink(currentCLILinkEnv()) }
func (s *Service) InstallCLILink() (CLILinkStatus, *ApiError) {
	return s.runCLILinkAction(installPlatformCLILink)
}
func (s *Service) TakeoverStandaloneCLI() (CLILinkStatus, *ApiError) {
	return s.runCLILinkAction(takeoverPlatformCLILink)
}
func (s *Service) StartBackgroundCLILinkRepair() {
	if s != nil {
		s.goPostSetup(func(context.Context) { s.RepairCLILinkIfNeeded() })
	}
}
func (s *Service) RepairCLILinkIfNeeded() bool {
	repaired, st := repairPlatformCLILinkIfNeeded(currentCLILinkEnv())
	if repaired && s != nil && s.Bus != nil {
		_ = s.Bus.Publish("cli_link.updated", st)
	}
	return repaired
}
func (s *Service) runCLILinkAction(fn func(CLILinkEnv) (CLILinkStatus, *ApiError)) (CLILinkStatus, *ApiError) {
	st, err := fn(currentCLILinkEnv())
	if err == nil && s != nil && s.Bus != nil {
		_ = s.Bus.Publish("cli_link.updated", st)
	}
	return st, err
}
func regularFileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}
func cliResolvedPath(p string) string {
	t := strings.TrimSpace(p)
	return pickStr(t == "" || filepath.Clean(t) == ".", "", cleanOrCanonical(t))
}
func findBundledCLI(env CLILinkEnv) string {
	exePath, err := env.ExecutablePath()
	resolvedExe := cliResolvedPath(exePath)
	if err != nil || resolvedExe == "" {
		return ""
	}
	dir := filepath.Dir(resolvedExe)
	for _, cand := range pick(env.GOOS == "windows", []string{filepath.Join(dir, "bin", "inferyard.exe"), filepath.Join(dir, "inferyard.exe")}, []string{filepath.Join(dir, "inferyard")}) {
		if st, err := os.Stat(cand); err == nil && st.Mode().IsRegular() && (env.GOOS == "windows" || st.Mode()&0o111 != 0) {
			if r := cliResolvedPath(cand); r != "" && !samePathKey(r, resolvedExe, env.GOOS, canonicalPathKey) {
				return r
			}
		}
	}
	return ""
}
func isStudioBundledTarget(resolvedPath, goos string, includeVersioned bool) bool {
	clean := strings.TrimSpace(resolvedPath)
	if clean == "" {
		return false
	}
	lower, base, dir := strings.ToLower(strings.ReplaceAll(clean, "\\", "/")), strings.ToLower(filepath.Base(clean)), filepath.Dir(clean)
	if goos == "windows" {
		parent := filepath.Dir(dir)
		return base == "inferyard.exe" && (regularFileExists(filepath.Join(dir, "inferyard-studio.exe")) || (strings.EqualFold(filepath.Base(dir), "bin") && parent != "" && parent != dir && regularFileExists(filepath.Join(parent, "inferyard-studio.exe"))))
	}
	return base == "inferyard" && (regularFileExists(filepath.Join(dir, "inferyard-studio")) ||
		((goos == "darwin" || includeVersioned) && (strings.HasSuffix("/"+lower, "/inferyard studio.app/contents/macos/inferyard") || strings.HasSuffix("/"+lower, "/inferyard studio.app/contents/resources/bin/inferyard"))) ||
		(includeVersioned && (strings.Contains(lower, "/inferyard-studio-v") || strings.HasPrefix(lower, "inferyard-studio-v"))))
}
func canonicalPathKey(p, goos string) string {
	r := cliResolvedPath(p)
	if r == "" || goos == "windows" {
		return pickStr(r == "", "", strings.ToLower(normalizeWindowsPathEntry(r)))
	}
	r = pickStr(len(r) > 1, strings.TrimRight(r, "/"), r)
	return pickStr(goos == "darwin", strings.ToLower(r), r)
}
func linkLocationKey(p, goos string) string {
	t := strings.TrimSpace(p)
	dk := pickStr(t == "", "", canonicalPathKey(filepath.Dir(t), goos))
	return pickStr(dk == "", "", dk+"/"+pickStr(goos == "windows" || goos == "darwin", strings.ToLower(filepath.Base(t)), filepath.Base(t)))
}
func samePathKey(a, b, goos string, fn func(string, string) string) bool {
	k := fn(a, goos)
	return k != "" && k == fn(b, goos)
}
func sameCLITarget(a, b, goos string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	if stA, e1 := os.Stat(a); e1 == nil {
		if stB, e2 := os.Stat(b); e2 == nil && os.SameFile(stA, stB) {
			return true
		}
	}
	return samePathKey(a, b, goos, canonicalPathKey)
}
func splitPathList(pathEnv, goos string) (out []string) {
	for part := range strings.SplitSeq(pathEnv, pickStr(goos == "windows", ";", ":")) {
		if entry := strings.TrimSpace(strings.Trim(strings.TrimSpace(part), `"`)); entry != "" {
			out = append(out, entry)
		}
	}
	return out
}
func expandPathDir(dir, goos, homeDir string) string {
	return pickStr(goos != "windows" && homeDir != "" && (dir == "~" || strings.HasPrefix(dir, "~/")), filepath.Join(homeDir, strings.TrimPrefix(strings.TrimPrefix(dir, "~"), "/")), dir)
}
func normalizeWindowsPathEntry(entry string) string {
	v := strings.ReplaceAll(strings.TrimSpace(strings.Trim(strings.TrimSpace(entry), `"`)), "/", `\`)
	for len(v) > 1 && strings.HasSuffix(v, `\`) && !(len(v) == 3 && v[1] == ':') {
		v = v[:len(v)-1]
	}
	return v
}
func scanCLIPathEntries(env CLILinkEnv, st *CLILinkStatus, binName string, pathLists []string, expandDir func(string) string, extra *CLIConflictEntry, override func(cand string) (skip bool, kind string, canTakeover bool)) string {
	seen, seenC, activeResolved := map[string]bool{}, map[string]bool{}, ""
	addConflict := func(e CLIConflictEntry) {
		if k := linkLocationKey(e.Path, env.GOOS); k != "" && !seenC[k] {
			seenC[k], st.Conflicts = true, append(st.Conflicts, e)
		}
	}
	for _, list := range pathLists {
		for _, rawDir := range splitPathList(list, env.GOOS) {
			cand := filepath.Clean(filepath.Join(expandDir(rawDir), binName))
			ek := linkLocationKey(cand, env.GOOS)
			if fi, err := os.Stat(cand); ek == "" || seen[ek] || err != nil || !fi.Mode().IsRegular() || (env.GOOS != "windows" && fi.Mode()&0o111 == 0) {
				seen[ek] = ek != ""
				continue
			}
			seen[ek] = true
			resolved := cliResolvedPath(cand)
			if st.ActivePath == "" {
				st.ActivePath, activeResolved = cand, resolved
			}
			if !sameCLITarget(cand, st.BundledPath, env.GOOS) {
				if skip, kind, canTakeover := override(cand); !skip {
					addConflict(CLIConflictEntry{Path: cand, ResolvedPath: resolved, Kind: cmp.Or(kind, pickStr(isStudioBundledTarget(resolved, env.GOOS, false), "other_studio", "custom")), CanTakeover: canTakeover})
				}
			}
		}
	}
	if extra != nil {
		addConflict(*extra)
	}
	if st.ActivePath != "" && !sameCLITarget(activeResolved, st.BundledPath, env.GOOS) && env.ProbeVersion != nil {
		st.ActiveVersion = env.ProbeVersion(context.Background(), st.ActivePath)
	}
	return activeResolved
}
func probeExternalCLIVersion(ctx context.Context, binPath string) string {
	if strings.TrimSpace(binPath) == "" {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binPath, "--version")
	var out bytes.Buffer
	cmd.WaitDelay, cmd.Stdout = 500*time.Millisecond, &out
	if cmd.Run() != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(out.String()), "\r", "\n"), "\n")
	if f := strings.Fields(line); len(f) >= 2 && strings.EqualFold(strings.TrimSuffix(f[0], ".exe"), "inferyard") {
		ver := strings.TrimPrefix(strings.TrimSpace(f[1]), "v")
		return pickStr(ver != "" && !strings.ContainsAny(ver, "\r\n\t "), ver, "")
	}
	return ""
}
