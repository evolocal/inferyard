package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	installOwnershipStudio, installOwnershipStandalone, installOwnershipDev = "studio", "standalone", "dev"
	doctorStatusOK, doctorStatusConflict                                    = "ok", "conflict"
	doctorProbeTimeout, updateCheckTimeout, updateDownloadTimeout           = 3 * time.Second, 15 * time.Second, 120 * time.Second
	maxUpdateMetaBytes, maxUpdateBinaryBytes                                = 4 << 20, 256 << 20
	defaultUpdateManifestURL                                                = "https://updates.evolocal.ai/latest.json"
	defaultUpdateFallbackURL                                                = "https://api.github.com/repos/evolocal/inferyard/releases/latest"
	defaultUpdateR2DownloadBase                                             = "https://updates.evolocal.ai/releases"
	defaultUpdateDownloadURL                                                = "https://github.com/evolocal/inferyard/releases/download"
)

var (
	strictSemverRE  = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)$`)
	updateSHA256RE  = regexp.MustCompile(`^([0-9a-fA-F]{64})\s+\*?(\S+)$`)
	supportedCLITgt = map[string]bool{"darwin/arm64": true, "darwin/amd64": true, "linux/amd64": true, "linux/arm64": true, "windows/amd64": true}
	trustedHosts    = map[string]bool{
		"updates.evolocal.ai": true, "api.github.com": true, "github.com": true,
		"objects.githubusercontent.com": true, "release-assets.githubusercontent.com": true, "github-releases.githubusercontent.com": true,
	}
)

func init() {
	registerCmds(map[string]func([]string) int{
		"doctor": optCmd("doctor", "json:b+", handleDoctor),
		"update": optCmd("update", "check:b+ version~ manifest-url~="+defaultUpdateManifestURL+" download-base~ json:b+", handleUpdate),
	})
}

type installInfo struct {
	ExecutablePath string `json:"executable_path"`
	ResolvedPath   string `json:"resolved_path"`
	ManagedBy      string `json:"managed_by"`
}
type doctorActiveInfo struct {
	installInfo
	Version string `json:"version"`
}
type doctorEntry struct {
	Path            string `json:"path"`
	ResolvedPath    string `json:"resolved_path,omitempty"`
	SymlinkTarget   string `json:"symlink_target,omitempty"`
	DanglingSymlink bool   `json:"dangling_symlink,omitempty"`
	Version         string `json:"version,omitempty"`
	ManagedBy       string `json:"managed_by,omitempty"`
	Source          string `json:"source"`
	ActiveOnPath    bool   `json:"active_on_path,omitempty"`
	Shadowed        bool   `json:"shadowed,omitempty"`
	ProbeError      string `json:"probe_error,omitempty"`
}
type doctorIssue struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Paths   []string `json:"paths,omitempty"`
}
type doctorReport struct {
	Status              string           `json:"status"`
	Active              doctorActiveInfo `json:"active"`
	PathEntries         []doctorEntry    `json:"path_entries"`
	StudioInstallations []doctorEntry    `json:"studio_installations"`
	Installations       []doctorEntry    `json:"installations"`
	Issues              []doctorIssue    `json:"issues"`
	Remediations        []string         `json:"remediations"`
}
type doctorProbeResult struct{ Version, ManagedBy string }
type doctorScanConfig struct {
	GOOS, PathEnv, HomeDir, LocalAppData, ProgramFiles, ActiveVersion string
	ActiveInfo                                                        installInfo
	ExtraStudioPaths                                                  []string
	IgnoreSystemStudio                                                bool
	Probe                                                             func(context.Context, string) (doctorProbeResult, error)
}
type updateURLPolicy struct {
	hosts             map[string]bool
	allowLoopbackHTTP bool
}
type cliSemver struct{ Major, Minor, Patch int }
type updateManifest struct {
	TagName    string               `json:"tag_name"`
	Name       string               `json:"name"`
	HTMLURL    string               `json:"html_url"`
	Draft      bool                 `json:"draft"`
	Prerelease bool                 `json:"prerelease"`
	Assets     []updateReleaseAsset `json:"assets"`
}
type updateReleaseAsset struct {
	Name                string `json:"name"`
	BrowserDownloadURL  string `json:"browser_download_url"`
	FallbackDownloadURL string `json:"fallback_download_url,omitempty"`
	Size                int64  `json:"size"`
}
type updatePlan struct {
	TargetVersion, AssetName, AssetURL, ChecksumsURL, FallbackAssetURL, FallbackChecksumsURL, ReleaseURL string
}
type updateResult struct {
	Status          string `json:"status"`
	ManagedBy       string `json:"managed_by"`
	CanSelfUpdate   bool   `json:"can_self_update"`
	CurrentVersion  string `json:"current_version"`
	TargetVersion   string `json:"target_version,omitempty"`
	UpdateAvailable bool   `json:"update_available,omitempty"`
	ExecutablePath  string `json:"executable_path,omitempty"`
	ResolvedPath    string `json:"resolved_path,omitempty"`
	AssetName       string `json:"asset_name,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	Message         string `json:"message,omitempty"`
	Error           string `json:"error,omitempty"`
}
type updateOptions struct {
	Check                                                                                                                          bool
	TargetVersion, ManifestURL, FallbackURL, DownloadBase, GOOS, GOARCH, CurrentVersion, primaryDownloadBase, fallbackDownloadBase string
	Info                                                                                                                           installInfo
	HTTPClient                                                                                                                     *http.Client
	ApplyBinary                                                                                                                    func(string, []byte) error
}

func (v cliSemver) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }
func cliBinaryNameForOS(goos string) string {
	return pick(goos == "windows", "inferyard.exe", "inferyard")
}
func formatDoctorVersion(v string) string {
	return pick(strings.TrimSpace(v) == "", "version unknown", "v"+strings.TrimPrefix(strings.TrimSpace(v), "v"))
}
func cliReleaseAssetName(ver, goos, goarch string) string {
	return fmt.Sprintf("inferyard-v%s-%s-%s%s", ver, goos, goarch, pick(goos == "windows", ".exe", ""))
}

func detectCurrentInstallInfo() installInfo {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		abs, _ := filepath.Abs(os.Args[0])
		exe = cmp.Or(abs, os.Args[0])
	}
	exe = filepath.Clean(exe)
	res, err := filepath.EvalSymlinks(exe)
	res = filepath.Clean(pick(err == nil && strings.TrimSpace(res) != "", res, exe))
	return installInfo{exe, res, detectInstallOwnership(res, runtime.GOOS, effectiveVersion(), installSource, pathIsNonDir)}
}
func pathIsNonDir(p string) bool {
	st, err := os.Stat(strings.TrimSpace(p))
	return strings.TrimSpace(p) != "" && err == nil && !st.IsDir()
}
func canonicalCompareKey(p, goos string) string {
	c := filepath.Clean(strings.TrimSpace(p))
	return pick(c == "." || c == "", "", pick(goos == "windows" || goos == "darwin", strings.ToLower(c), c))
}
func osDirName(p, goos string) string {
	if goos != "windows" {
		return path.Dir(p)
	}
	c := strings.TrimRight(strings.ReplaceAll(p, "/", `\`), `\`)
	idx := strings.LastIndex(c, `\`)
	return pick(idx < 0, ".", pick(idx == 0, `\`, pick(idx == 2 && len(c) >= 2 && c[1] == ':', c[:min(3, len(c))], c[:max(idx, 0)])))
}
func joinOSPath(dir, elem, goos string) string {
	if goos != "windows" {
		return path.Join(dir, elem)
	}
	return pick(dir == "" || dir == ".", elem, strings.TrimRight(dir, `\/`)+`\`+strings.TrimLeft(elem, `\/`))
}

func detectInstallOwnership(resolvedPath, goos, ver, buildSource string, exists func(string) bool) string {
	src := strings.ToLower(strings.TrimSpace(buildSource))
	if src == installOwnershipDev || strings.EqualFold(strings.TrimSpace(ver), "dev") {
		return installOwnershipDev
	}
	if src == installOwnershipStudio {
		return installOwnershipStudio
	}
	if exists == nil {
		exists = func(string) bool { return false }
	}
	if norm := strings.ReplaceAll(strings.TrimSpace(resolvedPath), `\`, "/"); norm != "" {
		if strings.Contains(strings.ToLower(norm), "/inferyard studio dev.app/") {
			return installOwnershipDev
		}
		parts := strings.Split(norm, "/")
		joinN := func(n int) string {
			p := strings.Join(parts[:n], "/")
			return pick(goos == "windows", strings.ReplaceAll(p, "/", `\`), p)
		}
		for i, seg := range parts {
			low := strings.ToLower(seg)
			if strings.HasPrefix(low, "go-build") {
				return installOwnershipDev
			}
			if low == "build" && i > 0 && parts[i-1] != "" {
				if par := joinN(i); exists(joinOSPath(par, "go.mod", goos)) || exists(joinOSPath(joinOSPath(par, "studio", goos), "VERSION", goos)) ||
					(i > 1 && strings.EqualFold(parts[i-1], "studio") && exists(joinOSPath(joinN(i-1), "go.mod", goos))) {
					return installOwnershipDev
				}
			}
		}
	}
	return pick(isStudioBundledPath(resolvedPath, goos, exists), installOwnershipStudio, installOwnershipStandalone)
}

func isStudioBundledPath(resolvedPath, goos string, exists func(string) bool) bool {
	if strings.TrimSpace(resolvedPath) == "" {
		return false
	}
	dir := osDirName(resolvedPath, goos)
	switch goos {
	case "darwin":
		low := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(resolvedPath), `\`, "/"))
		return strings.Contains(low, "/inferyard studio.app/contents/macos/") || strings.Contains(low, "/inferyard studio.app/contents/resources/bin/") || exists(joinOSPath(dir, "inferyard-studio", goos))
	case "windows":
		par, base := osDirName(dir, goos), strings.TrimRight(strings.ReplaceAll(dir, "/", `\`), `\`)
		return exists(joinOSPath(dir, "inferyard-studio.exe", goos)) || (strings.EqualFold(base[strings.LastIndex(base, `\`)+1:], "bin") && par != "" && par != dir && exists(joinOSPath(par, "inferyard-studio.exe", goos)))
	default:
		return exists(joinOSPath(dir, "inferyard-studio", goos))
	}
}

func handleDoctor(a *parsedOpts) int {
	home, _ := os.UserHomeDir()
	var extra []string
	if env := strings.TrimSpace(os.Getenv("INFERYARD_STUDIO_CLI")); env != "" {
		extra = []string{env}
	}
	rep := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS: runtime.GOOS, PathEnv: os.Getenv("PATH"), HomeDir: home, LocalAppData: os.Getenv("LOCALAPPDATA"), ProgramFiles: os.Getenv("ProgramFiles"),
		ActiveInfo: detectCurrentInstallInfo(), ActiveVersion: effectiveVersion(), ExtraStudioPaths: extra,
		IgnoreSystemStudio: strings.TrimSpace(os.Getenv("INFERYARD_IGNORE_SYSTEM_STUDIO")) == "1", Probe: probeCLIExecutable,
	})
	exitCode := pick(rep.Status == doctorStatusOK, exitOK, exitIncomplete)
	if a.b("json") {
		return emitJSONOut("doctor report", rep, exitCode)
	}
	writeDoctorTextReport(os.Stdout, rep)
	return exitCode
}

func runDoctorScan(ctx context.Context, cfg doctorScanConfig) doctorReport {
	cfg.GOOS = cmp.Or(cfg.GOOS, runtime.GOOS)
	if cfg.Probe == nil {
		cfg.Probe = probeCLIExecutable
	}
	rep := doctorReport{
		Status: doctorStatusOK, Active: doctorActiveInfo{cfg.ActiveInfo, cfg.ActiveVersion},
		PathEntries: []doctorEntry{}, StudioInstallations: []doctorEntry{}, Installations: []doctorEntry{}, Issues: []doctorIssue{}, Remediations: []string{},
	}
	type cached struct {
		res doctorProbeResult
		err error
	}
	cache, activeKey := map[string]cached{}, canonicalCompareKey(cfg.ActiveInfo.ResolvedPath, cfg.GOOS)
	probe := func(e *doctorEntry) {
		if e.DanglingSymlink {
			return
		}
		target := cmp.Or(e.ResolvedPath, e.Path)
		key := canonicalCompareKey(target, cfg.GOOS)
		if key != "" && key == activeKey {
			e.Version, e.ManagedBy = cfg.ActiveVersion, cfg.ActiveInfo.ManagedBy
			return
		}
		c, ok := cache[key]
		if !ok {
			pCtx, cancel := context.WithTimeout(ctx, doctorProbeTimeout)
			c.res, c.err = cfg.Probe(pCtx, target)
			cancel()
			cache[key] = c
		}
		if c.err != nil {
			e.ProbeError = c.err.Error()
		} else {
			e.Version, e.ManagedBy = c.res.Version, c.res.ManagedBy
		}
		if e.ManagedBy == "" || e.ManagedBy == "release" {
			e.ManagedBy = detectInstallOwnership(target, cfg.GOOS, e.Version, "", pathIsNonDir)
		}
	}
	binName, seenPath, seenStudio := cliBinaryNameForOS(cfg.GOOS), map[string]bool{}, map[string]bool{}
	var first *doctorEntry
	for _, dir := range strings.Split(cfg.PathEnv, pick(cfg.GOOS == "windows", ";", ":")) {
		if dir = strings.TrimSpace(dir); dir == "" {
			continue
		}
		cand := filepath.Join(dir, binName)
		ck := canonicalCompareKey(filepath.Clean(cand), cfg.GOOS)
		if seenPath[ck] {
			continue
		}
		seenPath[ck] = true
		if e, ok := inspectCandidateBinary(cand, "path", cfg.GOOS); ok {
			probe(&e)
			if !e.DanglingSymlink {
				if first == nil {
					e.ActiveOnPath = true
					cp := e
					first = &cp
				} else if canonicalCompareKey(e.ResolvedPath, cfg.GOOS) != canonicalCompareKey(first.ResolvedPath, cfg.GOOS) {
					e.Shadowed = true
				}
			}
			rep.PathEntries = append(rep.PathEntries, e)
		}
	}
	studioPaths := slices.Clone(cfg.ExtraStudioPaths)
	addStudio := func(ok bool, ps ...string) {
		if ok {
			studioPaths = append(studioPaths, ps...)
		}
	}
	if !cfg.IgnoreSystemStudio {
		addStudio(cfg.GOOS == "darwin", "/Applications/InferYard Studio.app/Contents/MacOS/inferyard", "/Applications/InferYard Studio.app/Contents/Resources/bin/inferyard")
		addStudio(cfg.GOOS == "darwin" && cfg.HomeDir != "", filepath.Join(cfg.HomeDir, "Applications", "InferYard Studio.app", "Contents", "MacOS", "inferyard"), filepath.Join(cfg.HomeDir, "Applications", "InferYard Studio.app", "Contents", "Resources", "bin", "inferyard"))
		addStudio(cfg.GOOS == "windows" && cfg.LocalAppData != "", filepath.Join(cfg.LocalAppData, "Programs", "InferYard Studio", "bin", "inferyard.exe"))
		addStudio(cfg.GOOS == "windows" && cfg.ProgramFiles != "", filepath.Join(cfg.ProgramFiles, "InferYard Studio", "bin", "inferyard.exe"))
		addStudio(cfg.GOOS == "linux" && cfg.HomeDir != "", filepath.Join(cfg.HomeDir, ".local", "bin", "inferyard"))
	}
	for _, cand := range studioPaths {
		e, ok := inspectCandidateBinary(cand, "studio", cfg.GOOS)
		if !ok {
			continue
		}
		probe(&e)
		if e.DanglingSymlink {
			if !seenPath[canonicalCompareKey(filepath.Clean(e.Path), cfg.GOOS)] {
				rep.Installations = append(rep.Installations, e)
			}
		} else if e.ManagedBy == installOwnershipStudio || isStudioBundledPath(e.ResolvedPath, cfg.GOOS, pathIsNonDir) || slices.Contains(cfg.ExtraStudioPaths, cand) {
			if rk := canonicalCompareKey(e.ResolvedPath, cfg.GOOS); !seenStudio[rk] {
				seenStudio[rk], rep.StudioInstallations = true, append(rep.StudioInstallations, e)
			}
		}
	}
	all := append(slices.Clone(rep.PathEntries), rep.StudioInstallations...)
	if activeKey != "" {
		all = append(all, doctorEntry{Path: cfg.ActiveInfo.ExecutablePath, ResolvedPath: cfg.ActiveInfo.ResolvedPath, Version: cfg.ActiveVersion, ManagedBy: cfg.ActiveInfo.ManagedBy, Source: "active"})
	}
	seenInst, vers, verPaths, allPaths := map[string]bool{}, map[string]bool{}, []string{}, []string{}
	for _, e := range all {
		if e.DanglingSymlink {
			rep.Installations = append(rep.Installations, e)
		} else if k := canonicalCompareKey(e.ResolvedPath, cfg.GOOS); k != "" && !seenInst[k] {
			seenInst[k], rep.Installations, allPaths = true, append(rep.Installations, e), append(allPaths, e.ResolvedPath)
			if v := strings.TrimSpace(e.Version); v != "" {
				vers[v], verPaths = true, append(verPaths, e.ResolvedPath)
			}
		}
	}
	remSeen := map[string]bool{}
	addRem := func(msg string) {
		if msg = strings.TrimSpace(msg); msg != "" && !remSeen[msg] {
			remSeen[msg], rep.Remediations = true, append(rep.Remediations, msg)
		}
	}
	addIssue := func(code, msg string, paths ...string) {
		rep.Issues = append(rep.Issues, doctorIssue{code, msg, paths})
	}
	rmHint := func(p string) string {
		return pick(cfg.GOOS == "windows", fmt.Sprintf(`Remove-Item -LiteralPath "%s"`, p), fmt.Sprintf(`rm "%s"`, p))
	}
	relinkHint := func(s, st string) string {
		return pick(cfg.GOOS == "windows",
			fmt.Sprintf(`Remove "%s" and ensure "%s" is on your user PATH (or enable CLI in InferYard Studio Settings -> Desktop & Background -> Command-Line Tool).`, s, osDirName(st, cfg.GOOS)),
			fmt.Sprintf(`rm "%s" && ln -sf "%s" "%s" (or enable CLI in InferYard Studio Settings -> Desktop & Background -> Command-Line Tool).`, s, st, s))
	}
	for _, e := range rep.Installations {
		if e.DanglingSymlink {
			addIssue("dangling_symlink", fmt.Sprintf("Dangling symlink at %s -> %s", e.Path, e.SymlinkTarget), e.Path)
			addRem(rmHint(e.Path) + " to clear the stale symlink, then link InferYard Studio or reinstall standalone CLI.")
		}
	}
	if first != nil {
		if len(rep.StudioInstallations) > 0 && first.ManagedBy != installOwnershipStudio {
			st := rep.StudioInstallations[0]
			addIssue("standalone_shadows_studio", fmt.Sprintf("PATH resolves inferyard to %s (%s, %s), shadowing InferYard Studio CLI at %s (%s).",
				first.Path, first.ManagedBy, formatDoctorVersion(first.Version), st.ResolvedPath, formatDoctorVersion(st.Version)), first.Path, st.ResolvedPath)
			addRem(relinkHint(first.Path, st.ResolvedPath))
		}
		paths := []string{first.Path}
		for _, s := range rep.PathEntries {
			if !s.Shadowed {
				continue
			}
			paths = append(paths, s.Path)
			if s.ManagedBy != installOwnershipStudio {
				addRem("Remove shadowed CLI copy: " + rmHint(s.Path))
			} else if first.ManagedBy != installOwnershipStudio {
				addRem(relinkHint(first.Path, s.ResolvedPath))
			}
		}
		if len(paths) > 1 {
			addIssue("path_shadowing", fmt.Sprintf("Multiple inferyard binaries found on PATH (%d shadowed behind %s).", len(paths)-1, first.Path), paths...)
		}
		if ak := canonicalCompareKey(rep.Active.ResolvedPath, cfg.GOOS); ak != "" && ak != canonicalCompareKey(first.ResolvedPath, cfg.GOOS) {
			addIssue("active_differs_from_path", fmt.Sprintf("Running binary (%s) differs from first inferyard on PATH (%s).", rep.Active.ResolvedPath, first.Path), rep.Active.ResolvedPath, first.Path)
		}
	}
	if len(vers) > 1 {
		addIssue("version_mismatch", fmt.Sprintf("Multiple inferyard versions detected (%d distinct versions).", len(vers)), verPaths...)
	}
	if len(allPaths) > 1 && len(rep.Issues) == 0 {
		addIssue("multiple_installations", fmt.Sprintf("Detected %d distinct inferyard installations.", len(allPaths)), allPaths...)
		addRem(pick(len(rep.StudioInstallations) > 0, "Use InferYard Studio's bundled CLI (Settings -> Desktop & Background -> Command-Line Tool) and remove extra standalone copies.", "Keep a single inferyard installation and remove extra copies."))
	}
	if len(rep.Issues) > 0 {
		rep.Status = doctorStatusConflict
	}
	return rep
}

func inspectCandidateBinary(p, source, goos string) (doctorEntry, bool) {
	clean := filepath.Clean(p)
	linfo, err := os.Lstat(clean)
	if err != nil {
		return doctorEntry{}, false
	}
	e, st := doctorEntry{Path: clean, Source: source}, linfo
	if linfo.Mode()&os.ModeSymlink != 0 {
		e.SymlinkTarget, _ = os.Readlink(clean)
		if st, err = os.Stat(clean); err != nil {
			e.DanglingSymlink = true
			return e, true
		}
	}
	if st.IsDir() || (goos != "windows" && st.Mode()&0o111 == 0) {
		return doctorEntry{}, false
	}
	res, err := filepath.EvalSymlinks(clean)
	e.ResolvedPath = filepath.Clean(pick(err == nil, res, clean))
	return e, true
}

func probeCLIExecutable(ctx context.Context, binPath string) (doctorProbeResult, error) {
	var p struct {
		ToolVersion string `json:"tool_version"`
		ManagedBy   string `json:"managed_by"`
		Source      string `json:"source"`
	}
	out, err := exec.CommandContext(ctx, binPath, "--versions").Output()
	if err == nil && json.Unmarshal(out, &p) == nil && strings.TrimSpace(p.ToolVersion) != "" {
		return doctorProbeResult{strings.TrimPrefix(strings.TrimSpace(p.ToolVersion), "v"), cmp.Or(strings.TrimSpace(p.ManagedBy), strings.TrimSpace(p.Source))}, nil
	}
	outV, errV := exec.CommandContext(ctx, binPath, "--version").Output()
	if errV != nil {
		return doctorProbeResult{}, cmp.Or(err, errV)
	}
	if f := strings.Fields(strings.TrimSpace(string(outV))); len(f) >= 2 && strings.EqualFold(strings.TrimSuffix(f[0], ".exe"), "inferyard") {
		res := doctorProbeResult{Version: strings.TrimPrefix(f[1], "v")}
		for _, tok := range f[2:] {
			if v, ok := strings.CutPrefix(tok, "source="); ok {
				res.ManagedBy = strings.TrimSpace(v)
			}
		}
		return res, nil
	}
	return doctorProbeResult{}, fmt.Errorf("unrecognized version output")
}

func writeDoctorTextReport(w io.Writer, r doctorReport) {
	sec := func(t string, n int) bool {
		if n > 0 {
			_, _ = fmt.Fprintln(w, "\n"+t)
		}
		return n > 0
	}
	_, _ = fmt.Fprintf(w, "InferYard CLI Doctor: %s\nActive CLI: %s (v%s, managed_by=%s)\n", pick(r.Status == doctorStatusOK, "OK", "CONFLICT"), r.Active.ExecutablePath, r.Active.Version, r.Active.ManagedBy)
	if r.Active.ResolvedPath != "" && r.Active.ResolvedPath != r.Active.ExecutablePath {
		_, _ = fmt.Fprintf(w, "  Resolved: %s\n", r.Active.ResolvedPath)
	}
	if sec("PATH entries (in precedence order):", len(r.PathEntries)) {
		for i, e := range r.PathEntries {
			tag := cmp.Or(pick(e.DanglingSymlink, "dangling symlink", ""), pick(e.ActiveOnPath, "active on PATH", ""), pick(e.Shadowed, "shadowed", ""), "same target")
			_, _ = fmt.Fprintf(w, "  %d. %s [%s%s%s]%s\n", i+1, e.Path, tag, pick(e.Version != "", ", v"+e.Version, ""), pick(e.ManagedBy != "", ", "+e.ManagedBy, ""), pick(e.SymlinkTarget != "", " -> "+e.SymlinkTarget, ""))
		}
	}
	if sec("InferYard Studio CLI:", len(r.StudioInstallations)) {
		for _, s := range r.StudioInstallations {
			_, _ = fmt.Fprintf(w, "  - %s (%s)\n", s.ResolvedPath, formatDoctorVersion(s.Version))
		}
	}
	if sec("Issues:", len(r.Issues)) {
		for _, issue := range r.Issues {
			_, _ = fmt.Fprintf(w, "  - [%s] %s\n", issue.Code, issue.Message)
		}
	}
	if sec("Recommended actions:", len(r.Remediations)) {
		for _, rem := range r.Remediations {
			_, _ = fmt.Fprintf(w, "  - %s\n", rem)
		}
	}
}

func updateURLPolicyForOptions(opts updateOptions) updateURLPolicy {
	p := updateURLPolicy{hosts: maps.Clone(trustedHosts)}
	for _, raw := range []string{opts.ManifestURL, opts.FallbackURL, opts.DownloadBase, opts.primaryDownloadBase, opts.fallbackDownloadBase} {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Host != "" && u.User == nil {
			if host := strings.ToLower(u.Hostname()); host != "" {
				p.hosts[host], p.allowLoopbackHTTP = true, p.allowLoopbackHTTP || (strings.EqualFold(u.Scheme, "http") && isLoopbackHost(host))
			}
		}
	}
	return p
}
func (p updateURLPolicy) allowsURL(raw string) bool {
	u, ok := parseValidUpdateURL(raw)
	return ok && (!strings.EqualFold(u.Scheme, "http") || (p.allowLoopbackHTTP && isLoopbackHost(u.Hostname()))) && (len(p.hosts) == 0 || p.hosts[strings.ToLower(u.Hostname())])
}
func parseStrictSemver(raw string) (cliSemver, bool) {
	m := strictSemverRE.FindStringSubmatch(strings.TrimPrefix(strings.TrimSpace(raw), "v"))
	if m == nil {
		return cliSemver{}, false
	}
	a, e1 := strconv.Atoi(m[1])
	b, e2 := strconv.Atoi(m[2])
	c, e3 := strconv.Atoi(m[3])
	return cliSemver{a, b, c}, e1 == nil && e2 == nil && e3 == nil
}

func handleUpdate(a *parsedOpts) int {
	mURL, dlBase, ver := a.s("manifest-url"), a.s("download-base"), a.s("version")
	_, okVer := parseStrictSemver(ver)
	if c := checkArgs("update",
		argCheck{!validateUpdateHTTPURL(mURL), "invalid --manifest-url: " + mURL},
		argCheck{dlBase != "" && !validateUpdateHTTPURL(dlBase), "invalid --download-base: " + dlBase},
		argCheck{ver != "" && !okVer, fmt.Sprintf("invalid --version %q (expected strict X.Y.Z)", ver)},
	); c >= 0 {
		return c
	}
	res, exitCode := executeUpdate(context.Background(), updateOptions{
		Check: a.b("check"), TargetVersion: ver, ManifestURL: mURL, FallbackURL: pick(a.has("manifest-url"), "", defaultUpdateFallbackURL),
		DownloadBase: dlBase, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, CurrentVersion: effectiveVersion(), Info: detectCurrentInstallInfo(),
	})
	if a.b("json") {
		return emitJSONOut("update result", res, exitCode)
	}
	if exitCode == exitOK {
		_, _ = fmt.Fprintln(os.Stdout, res.Message)
	} else {
		_, _ = fmt.Fprintln(os.Stderr, cmp.Or(res.Message, pick(res.Error != "", "update failed: "+res.Error, "update exited with status "+res.Status)))
	}
	return exitCode
}

func executeUpdate(ctx context.Context, opts updateOptions) (updateResult, int) {
	opts.GOOS, opts.GOARCH, opts.ManifestURL = cmp.Or(opts.GOOS, runtime.GOOS), cmp.Or(opts.GOARCH, runtime.GOARCH), cmp.Or(opts.ManifestURL, defaultUpdateManifestURL)
	if opts.ApplyBinary == nil {
		opts.ApplyBinary = applySelfUpdateBinary
	}
	res := updateResult{
		ManagedBy: opts.Info.ManagedBy, CanSelfUpdate: opts.Info.ManagedBy == installOwnershipStandalone,
		CurrentVersion: strings.TrimPrefix(strings.TrimSpace(opts.CurrentVersion), "v"), ExecutablePath: opts.Info.ExecutablePath, ResolvedPath: opts.Info.ResolvedPath,
	}
	fail := func(msg string) (updateResult, int) { res.Status, res.Error = "error", msg; return res, exitError }
	if !opts.Check {
		if msg, ok := map[string][2]string{
			installOwnershipStudio: {"managed_by_studio", "This inferyard CLI is bundled with InferYard Studio. Update it using InferYard Studio's built-in updater (Settings -> Desktop & Background -> Software Update)."},
			installOwnershipDev:    {"managed_by_dev", "Refusing to self-update a development build. Rebuild from source or install a standalone release."},
		}[opts.Info.ManagedBy]; ok {
			res.Status, res.Message = msg[0], msg[1]
			return res, exitBlocked
		}
	}
	if !supportedCLITgt[opts.GOOS+"/"+opts.GOARCH] {
		return fail(fmt.Sprintf("unsupported platform %s/%s for CLI self-update", opts.GOOS, opts.GOARCH))
	}
	policy := updateURLPolicyForOptions(opts)
	plan, err := resolveUpdatePlan(ctx, wrapUpdateHTTPClient(opts.HTTPClient, updateCheckTimeout, policy), opts)
	if err != nil {
		return fail(err.Error())
	}
	res.TargetVersion, res.AssetName = plan.TargetVersion, plan.AssetName
	targetSV, okTarget := parseStrictSemver(plan.TargetVersion)
	if !okTarget {
		return fail(fmt.Sprintf("invalid target release version %q", plan.TargetVersion))
	}
	s, curPre, badCur := res.CurrentVersion, false, false
	if base, build, ok := strings.Cut(s, "+"); ok {
		s, badCur = base, build == "" || strings.ContainsAny(build, " \t\r\n")
	}
	if base, p, ok := strings.Cut(s, "-"); ok && !badCur {
		s, curPre, badCur = base, true, p == "" || strings.ContainsAny(p, " \t\r\n")
	}
	curSV, okCur := parseStrictSemver(s)
	okCur = okCur && !badCur
	explicit := strings.TrimSpace(opts.TargetVersion) != ""
	if !okCur && !explicit {
		return fail(fmt.Sprintf("invalid current version %q", res.CurrentVersion))
	}
	if okCur {
		c := cmp.Or(cmp.Compare(targetSV.Major, curSV.Major), cmp.Compare(targetSV.Minor, curSV.Minor), cmp.Compare(targetSV.Patch, curSV.Patch))
		if (explicit && c == 0 && !curPre) || (!explicit && ((curPre && c < 0) || (!curPre && c <= 0))) {
			res.Status, res.Message = "up_to_date", fmt.Sprintf("inferyard v%s is already up to date.%s", res.CurrentVersion, pick(opts.Info.ManagedBy == installOwnershipStudio, " (Managed by InferYard Studio.)", ""))
			return res, exitOK
		}
	}
	res.UpdateAvailable = true
	if opts.Check {
		res.Status = "update_available"
		res.Message = fmt.Sprintf("Update available: v%s -> v%s. %s", res.CurrentVersion, plan.TargetVersion,
			pick(opts.Info.ManagedBy == installOwnershipStudio, "This CLI is bundled with InferYard Studio; update via InferYard Studio's built-in updater.", "Run `inferyard update` to install."))
		return res, exitOK
	}
	if plan.ChecksumsURL == "" || plan.AssetURL == "" {
		return fail(fmt.Sprintf("release v%s is missing download URLs for %s or SHA256SUMS", plan.TargetVersion, plan.AssetName))
	}
	binBytes, actualHex, err := downloadAndVerifyUpdate(ctx, wrapUpdateHTTPClient(opts.HTTPClient, updateDownloadTimeout, policy), plan, res.CurrentVersion, policy)
	if err != nil {
		return fail(err.Error())
	}
	targetPath := cmp.Or(strings.TrimSpace(opts.Info.ResolvedPath), strings.TrimSpace(opts.Info.ExecutablePath))
	if targetPath == "" {
		return fail("unable to determine target executable path")
	}
	if err := opts.ApplyBinary(targetPath, binBytes); err != nil {
		return fail(err.Error())
	}
	res.Status, res.SHA256, res.Message = "updated", actualHex, fmt.Sprintf("Updated inferyard from v%s to v%s at %s.", res.CurrentVersion, plan.TargetVersion, targetPath)
	return res, exitOK
}

func downloadAndVerifyUpdate(ctx context.Context, client *http.Client, plan updatePlan, curVer string, policy updateURLPolicy) ([]byte, string, error) {
	sumsCache, failedSums, binCache := map[string]string{}, map[string]bool{}, map[string][]byte{}
	attempts := [][2]string{{plan.ChecksumsURL, plan.AssetURL}}
	if plan.FallbackAssetURL != "" {
		attempts = append(attempts, [2]string{plan.ChecksumsURL, plan.FallbackAssetURL})
	}
	if plan.FallbackChecksumsURL != "" {
		attempts = append(attempts, [2]string{plan.FallbackChecksumsURL, cmp.Or(plan.FallbackAssetURL, plan.AssetURL)})
	}
	var firstErr, lastErr error
	for _, a := range attempts {
		if failedSums[a[0]] {
			continue
		}
		exp, ok := sumsCache[a[0]]
		var err error
		if !ok {
			var raw []byte
			if raw, err = httpDownloadBytes(ctx, client, a[0], maxUpdateMetaBytes, curVer, policy); err != nil {
				err = fmt.Errorf("download SHA256SUMS: %w", err)
			} else if exp, err = parseSHA256SumsEntry(raw, plan.AssetName); err == nil {
				sumsCache[a[0]] = exp
			}
			failedSums[a[0]] = err != nil
		}
		var bin []byte
		if err == nil {
			if bin, ok = binCache[a[1]]; !ok {
				if bin, err = httpDownloadBytes(ctx, client, a[1], maxUpdateBinaryBytes, curVer, policy); err != nil {
					err = fmt.Errorf("download %s: %w", plan.AssetName, err)
				} else {
					binCache[a[1]] = bin
				}
			}
		}
		if err == nil {
			sum := sha256.Sum256(bin)
			if actual := hex.EncodeToString(sum[:]); subtle.ConstantTimeCompare([]byte(actual), []byte(exp)) == 1 {
				return bin, actual, nil
			} else {
				err = fmt.Errorf("SHA-256 checksum mismatch for %s (expected %s, got %s)", plan.AssetName, exp, actual)
			}
		}
		firstErr, lastErr = cmp.Or(firstErr, err), err
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			break
		}
	}
	if lastErr != nil && lastErr != firstErr {
		return nil, "", fmt.Errorf("%v (fallback %w)", firstErr, lastErr)
	}
	return nil, "", firstErr
}

func resolveUpdatePlan(ctx context.Context, client *http.Client, opts updateOptions) (updatePlan, error) {
	policy := updateURLPolicyForOptions(opts)
	trimURL := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }
	primaryDL, fallbackDL, dlBase := cmp.Or(trimURL(opts.primaryDownloadBase), defaultUpdateR2DownloadBase), cmp.Or(trimURL(opts.fallbackDownloadBase), defaultUpdateDownloadURL), trimURL(opts.DownloadBase)
	if explicit := strings.TrimSpace(opts.TargetVersion); explicit != "" {
		sv, ok := parseStrictSemver(explicit)
		if !ok {
			return updatePlan{}, fmt.Errorf("invalid version %q", explicit)
		}
		ver, asset := sv.String(), cliReleaseAssetName(sv.String(), opts.GOOS, opts.GOARCH)
		pBase := pick(dlBase != "", dlBase, primaryDL+"/v"+ver)
		plan := updatePlan{TargetVersion: ver, AssetName: asset, AssetURL: pBase + "/" + asset, ChecksumsURL: pBase + "/SHA256SUMS"}
		if fbBase := fallbackDL + "/v" + ver; dlBase == "" && fbBase != pBase {
			plan.FallbackAssetURL, plan.FallbackChecksumsURL = fbBase+"/"+asset, fbBase+"/SHA256SUMS"
		}
		return plan, nil
	}
	manifestURL := cmp.Or(strings.TrimSpace(opts.ManifestURL), defaultUpdateManifestURL)
	manifest, sv, err := fetchUpdateManifest(ctx, client, manifestURL, opts.CurrentVersion, policy)
	if err != nil && strings.TrimSpace(opts.FallbackURL) != "" && !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
		if fb, fbSV, fbErr := fetchUpdateManifest(ctx, client, opts.FallbackURL, opts.CurrentVersion, policy); fbErr == nil {
			manifest, sv, err = fb, fbSV, nil
		}
	}
	if err != nil {
		return updatePlan{}, err
	}
	ver, assetName := sv.String(), cliReleaseAssetName(sv.String(), opts.GOOS, opts.GOARCH)
	plan := updatePlan{TargetVersion: ver, AssetName: assetName, ReleaseURL: manifest.HTMLURL}
	if dlBase != "" {
		plan.AssetURL, plan.ChecksumsURL = dlBase+"/"+assetName, dlBase+"/SHA256SUMS"
		return plan, nil
	}
	for _, asset := range manifest.Assets {
		primaryURL, fbURL := strings.TrimSpace(asset.BrowserDownloadURL), strings.TrimSpace(asset.FallbackDownloadURL)
		if !policy.allowsURL(primaryURL) {
			continue
		}
		fbURL = pick(policy.allowsURL(fbURL) && fbURL != primaryURL, fbURL, "")
		if asset.Name == assetName {
			plan.AssetURL, plan.FallbackAssetURL = primaryURL, fbURL
		} else if asset.Name == "SHA256SUMS" {
			plan.ChecksumsURL, plan.FallbackChecksumsURL = primaryURL, fbURL
		}
	}
	if manifestURL == defaultUpdateManifestURL && strings.TrimSpace(opts.FallbackURL) != "" {
		fbBase := fallbackDL + "/v" + ver
		if plan.AssetURL != "" && plan.FallbackAssetURL == "" && fbBase+"/"+assetName != plan.AssetURL {
			plan.FallbackAssetURL = fbBase + "/" + assetName
		}
		if plan.ChecksumsURL != "" && plan.FallbackChecksumsURL == "" && fbBase+"/SHA256SUMS" != plan.ChecksumsURL {
			plan.FallbackChecksumsURL = fbBase + "/SHA256SUMS"
		}
	}
	return plan, nil
}

func fetchUpdateManifest(ctx context.Context, client *http.Client, rawURL, curVer string, policy updateURLPolicy) (updateManifest, cliSemver, error) {
	body, err := httpDownloadBytes(ctx, client, rawURL, maxUpdateMetaBytes, curVer, policy)
	if err != nil {
		return updateManifest{}, cliSemver{}, fmt.Errorf("fetch update manifest %s: %w", rawURL, err)
	}
	var m updateManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return updateManifest{}, cliSemver{}, fmt.Errorf("parse update manifest: %w", err)
	}
	if m.Draft || m.Prerelease {
		return m, cliSemver{}, fmt.Errorf("latest release %q is marked draft or prerelease", m.TagName)
	}
	sv, ok := parseStrictSemver(m.TagName)
	if !ok {
		return m, cliSemver{}, fmt.Errorf("invalid release tag %q in manifest", m.TagName)
	}
	return m, sv, nil
}

func httpDownloadBytes(ctx context.Context, client *http.Client, rawURL string, maxBytes int64, curVer string, policy updateURLPolicy) ([]byte, error) {
	if !policy.allowsURL(rawURL) {
		return nil, fmt.Errorf("invalid or untrusted URL %q", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "inferyard-cli"+pick(strings.TrimSpace(curVer) != "", "/"+strings.TrimSpace(curVer), ""))
	if parsed, pErr := url.Parse(rawURL); pErr == nil && strings.EqualFold(parsed.Hostname(), "api.github.com") {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err == nil && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds maximum allowed size (%d bytes)", maxBytes)
	}
	return data, err
}

func parseSHA256SumsEntry(raw []byte, assetName string) (string, error) {
	if !utf8.Valid(raw) {
		return "", errors.New("SHA256SUMS is not valid UTF-8")
	}
	found := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if m := updateSHA256RE.FindStringSubmatch(strings.TrimSpace(line)); m != nil && strings.TrimPrefix(m[2], "./") == assetName {
			if d := strings.ToLower(m[1]); found != "" && found != d {
				return "", fmt.Errorf("conflicting SHA256SUMS entries for %s", assetName)
			} else {
				found = d
			}
		}
	}
	if found == "" {
		return "", fmt.Errorf("missing SHA-256 entry for %s in SHA256SUMS", assetName)
	}
	return found, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	ip := net.ParseIP(h)
	return h == "localhost" || (ip != nil && ip.IsLoopback())
}
func parseValidUpdateURL(raw string) (*url.URL, bool) {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	return u, s != "" && !strings.ContainsAny(s, " \t\r\n\x00") && err == nil && u.Host != "" && u.Hostname() != "" && u.User == nil && (strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http"))
}
func validateUpdateHTTPURL(raw string) bool {
	u, ok := parseValidUpdateURL(raw)
	return ok && (!strings.EqualFold(u.Scheme, "http") || isLoopbackHost(u.Hostname()))
}

func wrapUpdateHTTPClient(base *http.Client, timeout time.Duration, policy updateURLPolicy) *http.Client {
	copied := http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	if base != nil {
		copied = *base
	}
	prev := copied.CheckRedirect
	copied.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if prev != nil {
			if err := prev(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL == nil || !policy.allowsURL(req.URL.String()) {
			return fmt.Errorf("refusing redirect to untrusted URL %q", req.URL)
		}
		return nil
	}
	return &copied
}

func stageUpdateBinary(dir, pattern string, payload []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fmt.Errorf("create staged binary: %w", err)
	}
	p := f.Name()
	if _, err = f.Write(payload); err == nil {
		if err = f.Sync(); err == nil && mode != 0 {
			err = f.Chmod(mode)
		}
	}
	if cErr := f.Close(); err == nil {
		err = cErr
	}
	if err != nil {
		_ = os.Remove(p)
		return "", fmt.Errorf("stage binary: %w", err)
	}
	return p, nil
}
