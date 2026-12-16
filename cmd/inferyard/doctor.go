package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	doctorStatusOK       = "ok"
	doctorStatusConflict = "conflict"
	doctorProbeTimeout   = 3 * time.Second
)

type doctorActiveInfo struct {
	ExecutablePath string `json:"executable_path"`
	ResolvedPath   string `json:"resolved_path"`
	Version        string `json:"version"`
	ManagedBy      string `json:"managed_by"`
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
	GOOS, PathEnv, HomeDir, LocalAppData, ProgramFiles string
	ActiveInfo                                         installInfo
	ActiveVersion                                      string
	ExtraStudioPaths                                   []string
	IgnoreSystemStudio                                 bool
	Probe                                              func(ctx context.Context, binPath string) (doctorProbeResult, error)
}

func runDoctor(args []string) int {
	const cmd = "doctor"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	jsonFlag := fs.Bool("json", false, "emit machine-readable JSON output")
	if code, ok := parseFlagSet(fs, cmd, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError(cmd, "unexpected positional arguments")
	}
	if code, ok := rejectExplicitFalseFlags(fs, cmd, boolFlagCheck{"json", jsonFlag}); !ok {
		return code
	}

	homeDir, _ := os.UserHomeDir()
	var extraStudio []string
	if envStudio := strings.TrimSpace(os.Getenv("INFERYARD_STUDIO_CLI")); envStudio != "" {
		extraStudio = append(extraStudio, envStudio)
	}
	report := runDoctorScan(context.Background(), doctorScanConfig{
		GOOS:               runtime.GOOS,
		PathEnv:            os.Getenv("PATH"),
		HomeDir:            homeDir,
		LocalAppData:       os.Getenv("LOCALAPPDATA"),
		ProgramFiles:       os.Getenv("ProgramFiles"),
		ActiveInfo:         detectCurrentInstallInfo(),
		ActiveVersion:      effectiveVersion(),
		ExtraStudioPaths:   extraStudio,
		IgnoreSystemStudio: strings.TrimSpace(os.Getenv("INFERYARD_IGNORE_SYSTEM_STUDIO")) == "1",
		Probe:              probeCLIExecutable,
	})

	if *jsonFlag {
		if err := writeJSONLine(os.Stdout, report); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "encode doctor report: %v\n", err)
			return exitError
		}
	} else {
		writeDoctorTextReport(os.Stdout, report)
	}
	if report.Status != doctorStatusOK {
		return exitIncomplete
	}
	return exitOK
}

func runDoctorScan(ctx context.Context, cfg doctorScanConfig) doctorReport {
	cfg.GOOS = cmp.Or(cfg.GOOS, runtime.GOOS)
	if cfg.Probe == nil {
		cfg.Probe = probeCLIExecutable
	}

	report := doctorReport{
		Status: doctorStatusOK,
		Active: doctorActiveInfo{
			ExecutablePath: cfg.ActiveInfo.ExecutablePath,
			ResolvedPath:   cfg.ActiveInfo.ResolvedPath,
			Version:        cfg.ActiveVersion,
			ManagedBy:      cfg.ActiveInfo.ManagedBy,
		},
		PathEntries:         []doctorEntry{},
		StudioInstallations: []doctorEntry{},
		Installations:       []doctorEntry{},
		Issues:              []doctorIssue{},
		Remediations:        []string{},
	}

	type cachedProbe struct {
		res doctorProbeResult
		err error
	}
	probeCache := map[string]cachedProbe{}
	activeKey := canonicalCompareKey(cfg.ActiveInfo.ResolvedPath, cfg.GOOS)

	probeEntry := func(entry *doctorEntry) {
		if entry.DanglingSymlink {
			return
		}
		target := cmp.Or(entry.ResolvedPath, entry.Path)
		key := canonicalCompareKey(target, cfg.GOOS)
		if key != "" && key == activeKey {
			entry.Version, entry.ManagedBy = cfg.ActiveVersion, cfg.ActiveInfo.ManagedBy
			return
		}
		cached, ok := probeCache[key]
		if !ok {
			pCtx, cancel := context.WithTimeout(ctx, doctorProbeTimeout)
			res, err := cfg.Probe(pCtx, target)
			cancel()
			cached = cachedProbe{res: res, err: err}
			probeCache[key] = cached
		}
		if cached.err != nil {
			entry.ProbeError = cached.err.Error()
		} else {
			entry.Version, entry.ManagedBy = cached.res.Version, cached.res.ManagedBy
		}
		if entry.ManagedBy == "" || entry.ManagedBy == "release" {
			entry.ManagedBy = detectInstallOwnership(target, cfg.GOOS, entry.Version, "", pathIsNonDir)
		}
	}

	binName := cliBinaryNameForOS(cfg.GOOS)
	seenPathClean := map[string]bool{}
	var firstRunnable *doctorEntry
	for _, dir := range splitPathListForOS(cfg.PathEnv, cfg.GOOS) {
		cand := filepath.Join(dir, binName)
		cleanKey := canonicalCompareKey(filepath.Clean(cand), cfg.GOOS)
		if seenPathClean[cleanKey] {
			continue
		}
		seenPathClean[cleanKey] = true
		entry, ok := inspectCandidateBinary(cand, "path", cfg.GOOS)
		if !ok {
			continue
		}
		probeEntry(&entry)
		if !entry.DanglingSymlink {
			if firstRunnable == nil {
				entry.ActiveOnPath = true
				cp := entry
				firstRunnable = &cp
			} else if canonicalCompareKey(entry.ResolvedPath, cfg.GOOS) != canonicalCompareKey(firstRunnable.ResolvedPath, cfg.GOOS) {
				entry.Shadowed = true
			}
		}
		report.PathEntries = append(report.PathEntries, entry)
	}

	studioCandidates := knownStudioPathsForOS(cfg.GOOS, cfg.HomeDir, cfg.LocalAppData, cfg.ProgramFiles, cfg.ExtraStudioPaths, cfg.IgnoreSystemStudio)
	seenStudioResolved := map[string]bool{}
	for _, cand := range studioCandidates {
		entry, ok := inspectCandidateBinary(cand, "studio", cfg.GOOS)
		if !ok {
			continue
		}
		probeEntry(&entry)
		if entry.DanglingSymlink {
			if !seenPathClean[canonicalCompareKey(filepath.Clean(entry.Path), cfg.GOOS)] {
				report.Installations = append(report.Installations, entry)
			}
			continue
		}
		if entry.ManagedBy != installOwnershipStudio && !isStudioBundledPath(entry.ResolvedPath, cfg.GOOS, pathIsNonDir) && !slices.Contains(cfg.ExtraStudioPaths, cand) {
			continue
		}
		rKey := canonicalCompareKey(entry.ResolvedPath, cfg.GOOS)
		if seenStudioResolved[rKey] {
			continue
		}
		seenStudioResolved[rKey] = true
		report.StudioInstallations = append(report.StudioInstallations, entry)
	}

	distinctResolved := map[string]doctorEntry{}
	distinctOrder := []string{}
	addDistinct := func(e doctorEntry) {
		if e.DanglingSymlink {
			report.Installations = append(report.Installations, e)
			return
		}
		rKey := canonicalCompareKey(e.ResolvedPath, cfg.GOOS)
		if rKey == "" {
			return
		}
		if _, exists := distinctResolved[rKey]; !exists {
			distinctResolved[rKey] = e
			distinctOrder = append(distinctOrder, rKey)
		}
	}
	for _, e := range report.PathEntries {
		addDistinct(e)
	}
	for _, e := range report.StudioInstallations {
		addDistinct(e)
	}
	if activeKey != "" {
		addDistinct(doctorEntry{
			Path:         cfg.ActiveInfo.ExecutablePath,
			ResolvedPath: cfg.ActiveInfo.ResolvedPath,
			Version:      cfg.ActiveVersion,
			ManagedBy:    cfg.ActiveInfo.ManagedBy,
			Source:       "active",
		})
	}
	for _, k := range distinctOrder {
		report.Installations = append(report.Installations, distinctResolved[k])
	}

	evaluateDoctorFindings(&report, cfg.GOOS, firstRunnable, distinctOrder, distinctResolved)
	return report
}

func evaluateDoctorFindings(report *doctorReport, goos string, firstRunnable *doctorEntry, distinctOrder []string, distinctResolved map[string]doctorEntry) {
	remediationSeen := map[string]bool{}
	addRemediation := func(msg string) {
		if msg = strings.TrimSpace(msg); msg != "" && !remediationSeen[msg] {
			remediationSeen[msg] = true
			report.Remediations = append(report.Remediations, msg)
		}
	}
	addIssue := func(code, msg string, paths ...string) {
		report.Issues = append(report.Issues, doctorIssue{Code: code, Message: msg, Paths: paths})
	}

	for _, e := range report.Installations {
		if e.DanglingSymlink {
			addIssue("dangling_symlink", fmt.Sprintf("Dangling symlink at %s -> %s", e.Path, e.SymlinkTarget), e.Path)
			addRemediation(removeFileHint(e.Path, goos) + " to clear the stale symlink, then link InferYard Studio or reinstall standalone CLI.")
		}
	}

	if firstRunnable != nil && len(report.StudioInstallations) > 0 && firstRunnable.ManagedBy != installOwnershipStudio {
		studio := report.StudioInstallations[0]
		addIssue(
			"standalone_shadows_studio",
			fmt.Sprintf("PATH resolves inferyard to %s (%s, %s), shadowing InferYard Studio CLI at %s (%s).",
				firstRunnable.Path, firstRunnable.ManagedBy, formatDoctorVersion(firstRunnable.Version),
				studio.ResolvedPath, formatDoctorVersion(studio.Version)),
			firstRunnable.Path, studio.ResolvedPath,
		)
		addRemediation(relinkStudioHint(firstRunnable.Path, studio.ResolvedPath, goos))
	}

	var shadowed []doctorEntry
	for _, e := range report.PathEntries {
		if e.Shadowed {
			shadowed = append(shadowed, e)
		}
	}
	if len(shadowed) > 0 && firstRunnable != nil {
		paths := []string{firstRunnable.Path}
		for _, s := range shadowed {
			paths = append(paths, s.Path)
			if s.ManagedBy != installOwnershipStudio {
				addRemediation(fmt.Sprintf("Remove shadowed CLI copy: %s", removeFileHint(s.Path, goos)))
			} else if firstRunnable.ManagedBy != installOwnershipStudio {
				addRemediation(relinkStudioHint(firstRunnable.Path, s.ResolvedPath, goos))
			}
		}
		addIssue("path_shadowing", fmt.Sprintf("Multiple inferyard binaries found on PATH (%d shadowed behind %s).", len(shadowed), firstRunnable.Path), paths...)
	}

	activeKey := canonicalCompareKey(report.Active.ResolvedPath, goos)
	if firstRunnable != nil && activeKey != "" && activeKey != canonicalCompareKey(firstRunnable.ResolvedPath, goos) {
		addIssue("active_differs_from_path", fmt.Sprintf("Running binary (%s) differs from first inferyard on PATH (%s).", report.Active.ResolvedPath, firstRunnable.Path), report.Active.ResolvedPath, firstRunnable.Path)
	}

	versions := map[string]bool{}
	var versionPaths []string
	for _, k := range distinctOrder {
		if v := strings.TrimSpace(distinctResolved[k].Version); v != "" {
			versions[v] = true
			versionPaths = append(versionPaths, distinctResolved[k].ResolvedPath)
		}
	}
	if len(versions) > 1 {
		addIssue("version_mismatch", fmt.Sprintf("Multiple inferyard versions detected (%d distinct versions).", len(versions)), versionPaths...)
	}

	if len(distinctOrder) > 1 && len(report.Issues) == 0 {
		paths := make([]string, 0, len(distinctOrder))
		for _, k := range distinctOrder {
			paths = append(paths, distinctResolved[k].ResolvedPath)
		}
		addIssue("multiple_installations", fmt.Sprintf("Detected %d distinct inferyard installations.", len(distinctOrder)), paths...)
		if len(report.StudioInstallations) > 0 {
			addRemediation("Use InferYard Studio's bundled CLI (Settings -> CLI) and remove extra standalone copies.")
		} else {
			addRemediation("Keep a single inferyard installation and remove extra copies.")
		}
	}
	if len(report.Issues) > 0 {
		report.Status = doctorStatusConflict
	}
}

func inspectCandidateBinary(path, source, goos string) (doctorEntry, bool) {
	clean := filepath.Clean(path)
	linfo, err := os.Lstat(clean)
	if err != nil {
		return doctorEntry{}, false
	}
	entry := doctorEntry{Path: clean, Source: source}
	st := linfo
	if linfo.Mode()&os.ModeSymlink != 0 {
		if target, rErr := os.Readlink(clean); rErr == nil {
			entry.SymlinkTarget = target
		}
		statInfo, sErr := os.Stat(clean)
		if sErr != nil {
			entry.DanglingSymlink = true
			return entry, true
		}
		st = statInfo
	}
	if st.IsDir() || (goos != "windows" && st.Mode()&0o111 == 0) {
		return doctorEntry{}, false
	}
	resolved, rErr := filepath.EvalSymlinks(clean)
	if rErr != nil {
		resolved = clean
	}
	entry.ResolvedPath = filepath.Clean(resolved)
	return entry, true
}

func probeCLIExecutable(ctx context.Context, binPath string) (doctorProbeResult, error) {
	out, err := exec.CommandContext(ctx, binPath, "--versions").Output()
	if err == nil {
		var payload struct {
			ToolVersion string `json:"tool_version"`
			ManagedBy   string `json:"managed_by"`
			Source      string `json:"source"`
		}
		if jErr := json.Unmarshal(out, &payload); jErr == nil && strings.TrimSpace(payload.ToolVersion) != "" {
			mb := cmp.Or(strings.TrimSpace(payload.ManagedBy), strings.TrimSpace(payload.Source))
			return doctorProbeResult{Version: strings.TrimPrefix(strings.TrimSpace(payload.ToolVersion), "v"), ManagedBy: mb}, nil
		}
	}
	outV, errV := exec.CommandContext(ctx, binPath, "--version").Output()
	if errV != nil {
		return doctorProbeResult{}, cmp.Or(err, errV)
	}
	fields := strings.Fields(strings.TrimSpace(string(outV)))
	if len(fields) >= 2 && strings.EqualFold(strings.TrimSuffix(fields[0], ".exe"), "inferyard") {
		res := doctorProbeResult{Version: strings.TrimPrefix(fields[1], "v")}
		for _, f := range fields[2:] {
			if v, ok := strings.CutPrefix(f, "source="); ok {
				res.ManagedBy = strings.TrimSpace(v)
			}
		}
		return res, nil
	}
	return doctorProbeResult{}, fmt.Errorf("unrecognized version output")
}

func doctorEntryTag(e doctorEntry) string {
	switch {
	case e.DanglingSymlink:
		return "dangling symlink"
	case e.ActiveOnPath:
		return "active on PATH"
	case e.Shadowed:
		return "shadowed"
	default:
		return "same target"
	}
}

func writeDoctorTextReport(w io.Writer, report doctorReport) {
	statusLabel := "OK"
	if report.Status != doctorStatusOK {
		statusLabel = "CONFLICT"
	}
	_, _ = fmt.Fprintf(w, "InferYard CLI Doctor: %s\n", statusLabel)
	_, _ = fmt.Fprintf(w, "Active CLI: %s (v%s, managed_by=%s)\n", report.Active.ExecutablePath, report.Active.Version, report.Active.ManagedBy)
	if report.Active.ResolvedPath != "" && report.Active.ResolvedPath != report.Active.ExecutablePath {
		_, _ = fmt.Fprintf(w, "  Resolved: %s\n", report.Active.ResolvedPath)
	}
	if len(report.PathEntries) > 0 {
		_, _ = fmt.Fprintln(w, "\nPATH entries (in precedence order):")
		for i, e := range report.PathEntries {
			meta := doctorEntryTag(e)
			if e.Version != "" {
				meta += ", v" + e.Version
			}
			if e.ManagedBy != "" {
				meta += ", " + e.ManagedBy
			}
			suffix := ""
			if e.SymlinkTarget != "" {
				suffix = " -> " + e.SymlinkTarget
			}
			_, _ = fmt.Fprintf(w, "  %d. %s [%s]%s\n", i+1, e.Path, meta, suffix)
		}
	}
	if len(report.StudioInstallations) > 0 {
		_, _ = fmt.Fprintln(w, "\nInferYard Studio CLI:")
		for _, s := range report.StudioInstallations {
			_, _ = fmt.Fprintf(w, "  - %s (%s)\n", s.ResolvedPath, formatDoctorVersion(s.Version))
		}
	}
	if len(report.Issues) > 0 {
		_, _ = fmt.Fprintln(w, "\nIssues:")
		for _, issue := range report.Issues {
			_, _ = fmt.Fprintf(w, "  - [%s] %s\n", issue.Code, issue.Message)
		}
	}
	if len(report.Remediations) > 0 {
		_, _ = fmt.Fprintln(w, "\nRecommended actions:")
		for _, rem := range report.Remediations {
			_, _ = fmt.Fprintf(w, "  - %s\n", rem)
		}
	}
}

func removeFileHint(path, goos string) string {
	if goos == "windows" {
		return fmt.Sprintf(`Remove-Item -LiteralPath "%s"`, path)
	}
	return fmt.Sprintf(`rm "%s"`, path)
}

func relinkStudioHint(standalonePath, studioPath, goos string) string {
	if goos == "windows" {
		return fmt.Sprintf(`Remove "%s" and ensure "%s" is on your user PATH (or enable CLI in InferYard Studio Settings -> CLI).`, standalonePath, osDirName(studioPath, goos))
	}
	return fmt.Sprintf(`rm "%s" && ln -sf "%s" "%s" (or enable CLI in InferYard Studio Settings -> CLI).`, standalonePath, studioPath, standalonePath)
}

func formatDoctorVersion(v string) string {
	if v = strings.TrimSpace(v); v == "" {
		return "version unknown"
	}
	return "v" + strings.TrimPrefix(v, "v")
}
