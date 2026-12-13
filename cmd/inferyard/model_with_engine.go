package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"

	"github.com/mattn/go-isatty"
)

type modelAcquireHardware struct {
	GOOS, GOARCH, GPUName string
	HasMetal, HasCUDA     bool
}

type detectedEngineCandidate struct {
	family, executable, workingDir, label, version, venvRoot string
	packages                                                 map[string]string
}

var (
	modelAcquireFn                           = provisioning.AcquireModel
	modelAcquireDetectEngines                = engines.Detect
	modelAcquireInitInstallation             = engines.InitInstallation
	modelAcquirePrepareEngine                = provisioning.PrepareEngine
	modelAcquirePrepareManagedVenv           = provisioning.PrepareManagedVenv
	modelAcquirePreparePolystrata            = provisioning.PreparePolystrata
	modelAcquirePrepareStrata                = provisioning.PrepareStrata
	modelAcquireDetectHardware               = defaultModelAcquireHardware
	modelAcquireIsTTY                        = defaultModelAcquireIsTTY
	modelAcquirePromptReader       io.Reader = os.Stdin
)

func defaultModelAcquireHardware(diskPath string) modelAcquireHardware {
	hw := catalog.DetectLocalHardware(diskPath)
	return modelAcquireHardware{
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		HasMetal: hw.Backend == "metal" || (runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"),
		HasCUDA:  hw.Backend == "cuda", GPUName: hw.GPULabel,
	}
}

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	fd := f.Fd()
	return isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
}

func defaultModelAcquireIsTTY() bool {
	return isTerminalFile(os.Stdin)
}

func acquireAndAttachEngine(ctx context.Context, opts provisioning.ModelAcquireOptions, engInfo map[string]any) (map[string]any, error) {
	details, err := modelAcquireFn(ctx, opts)
	if err != nil {
		return nil, err
	}
	details["engine"] = engInfo
	return details, nil
}

func acquireModelWithEngine(
	ctx context.Context, opts provisioning.ModelAcquireOptions, engineOut string, yes, progress bool,
) (map[string]any, error) {
	if err := provisioning.PreflightModelAcquire(opts); err != nil {
		return nil, err
	}
	hw := modelAcquireDetectHardware(opts.OutDir)
	res := provisioning.ResolveAutoInstallEngine(buildAutoEngineRequest(opts.Source, opts.Kind, hw))

	enginesParent := filepath.Join(filepath.Dir(opts.OutDir), "engines")
	cands, err := detectEnginesForAcquire(ctx, enginesParent, engineOut)
	if err != nil {
		return nil, err
	}
	if matched, ok := findSatisfiedEngine(res, cands); ok {
		return acquireAndAttachEngine(ctx, opts, alreadyInstalledEngineInfo(res, matched.path, matched.vlmVer))
	}

	action, targetDir, manualOnly := planAutoEngineAction(res, cands, enginesParent, engineOut)
	if manualOnly {
		return acquireModelManualOnlyEngine(ctx, opts, res, yes)
	}
	if !yes {
		skipInfo, err := confirmAutoEngineAction(action, res, targetDir)
		if err != nil {
			return nil, err
		}
		if skipInfo != nil {
			return acquireAndAttachEngine(ctx, opts, skipInfo)
		}
	}

	engDetails, err := executeAutoEngineAction(ctx, action, res, targetDir, opts, progressEmitterIfEnabled(progress))
	if err != nil {
		return nil, err
	}
	return acquireAndAttachEngine(ctx, opts, engDetails)
}

func alreadyInstalledEngineInfo(res provisioning.AutoEngineResolution, path, vlmVer string) map[string]any {
	engInfo := map[string]any{"status": "already_installed", "family": res.Family, "path": path}
	if res.RequiresMLXVLM && vlmVer != "" {
		engInfo["mlx_vlm_version"] = vlmVer
	}
	return engInfo
}

func planAutoEngineAction(
	res provisioning.AutoEngineResolution, cands []detectedEngineCandidate, enginesParent, engineOut string,
) (action, targetDir string, manualOnly bool) {
	if res.Family == "mlx-lm" && res.RequiresMLXVLM {
		if repairDir := findRepairableMLXLMDir(cands); repairDir != "" {
			return "repair_mlx_vlm", repairDir, false
		}
	}
	if res.Build.ManualOnly {
		return "", "", true
	}
	if engineOut == "" {
		engineOut = filepath.Join(enginesParent, defaultAutoEngineDirName(res.Build))
	}
	return "install", engineOut, false
}

func acquireModelManualOnlyEngine(
	ctx context.Context, opts provisioning.ModelAcquireOptions, res provisioning.AutoEngineResolution, yes bool,
) (map[string]any, error) {
	_, _ = fmt.Fprintf(os.Stderr, "note: manual engine setup required for %s on %s (%s)\n", res.Family, res.Build.Platform, res.Build.ManualReason)
	if res.Build.ReleaseURL != "" {
		_, _ = fmt.Fprintf(os.Stderr, "release: %s\n", res.Build.ReleaseURL)
	}
	engMeta := map[string]any{
		"status": "manual_required", "family": res.Family, "version": res.Build.Version,
		"reason": res.Build.ManualReason, "release_url": res.Build.ReleaseURL,
	}
	if !yes {
		if !modelAcquireIsTTY() {
			return nil, provisioning.NewPrepError("engine_install_confirmation_required", exitBlocked, map[string]any{
				"reason": "engine_install_confirmation_required",
				"hint":   "pass --yes to download the model without automatic engine installation, or omit --with-engine",
				"engine": engMeta,
			})
		}
		if !promptConfirmStderr("Continue downloading model only? [y/N]: ") {
			return nil, provisioning.NewPrepError("engine_install_confirmation_required", exitBlocked, map[string]any{
				"reason": "manual_engine_declined", "engine": engMeta,
			})
		}
	}
	return acquireAndAttachEngine(ctx, opts, engMeta)
}

func buildAutoEngineRequest(source, kind string, hw modelAcquireHardware) provisioning.AutoEngineResolveRequest {
	req := provisioning.AutoEngineResolveRequest{
		Source: source, Format: kind, Name: filepath.Base(strings.TrimRight(source, "/")),
		GOOS: hw.GOOS, GOARCH: hw.GOARCH, HasMetal: hw.HasMetal, HasCUDA: hw.HasCUDA, GPUName: hw.GPUName,
	}
	doc, _, _, err := catalog.LoadBestCatalog()
	if err != nil || doc == nil {
		return req
	}
	if m, art := findCatalogArtifact(doc, source); art != nil {
		applyCatalogArtifact(&req, m, art, kind, hw.GOOS)
	}
	return req
}

func findCatalogArtifact(doc *catalog.RawCatalog, source string) (*catalog.RawModel, *catalog.RawArtifact) {
	for i := range doc.Models {
		m := &doc.Models[i]
		for j := range m.Artifacts {
			if artifactMatchesSource(m.Artifacts[j], source) {
				return m, &m.Artifacts[j]
			}
		}
	}
	return nil, nil
}

func artifactMatchesSource(art catalog.RawArtifact, source string) bool {
	if art.ID == source {
		return true
	}
	if source == "" {
		return false
	}
	hfURL, _, msURL, _ := catalog.ArtifactURLs(art)
	return source == hfURL || source == msURL
}

func applyCatalogArtifact(
	req *provisioning.AutoEngineResolveRequest, m *catalog.RawModel, art *catalog.RawArtifact, kind, goos string,
) {
	req.CatalogID, req.Architecture, req.Name = art.ID, m.Architecture, art.Title.En
	if req.Name == "" {
		req.Name = m.Title
	}
	if kind == "" || kind == "auto" {
		req.Format = art.Format
	}
	if art.Note != nil {
		req.Note = art.Note.En
	}
	req.PreferredEngine = preferredCatalogEngineForOS(*art, goos)
}

func preferredCatalogEngineForOS(art catalog.RawArtifact, goos string) string {
	if art.Sources.Polystrata != nil {
		return "polystrata"
	}
	osKey := map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[goos]
	for _, p := range art.Profiles {
		if osKey != "" && len(p.Platforms) > 0 {
			if _, ok := p.Platforms[osKey]; ok && p.Engine != "" {
				return p.Engine
			}
		}
	}
	if len(art.Profiles) > 0 {
		return art.Profiles[0].Engine
	}
	return ""
}

func detectEnginesForAcquire(ctx context.Context, enginesParent, engineOut string) ([]detectedEngineCandidate, error) {
	var extra []string
	if engineOut != "" {
		extra = append(extra, engineOut)
	}
	if entries, err := os.ReadDir(enginesParent); err == nil {
		extra = append(extra, enginesParent)
		for _, e := range entries {
			if e.IsDir() {
				extra = append(extra, filepath.Join(enginesParent, e.Name()))
			}
		}
	}
	execRes, err := modelAcquireDetectEngines(ctx, engines.DetectOptions{ExtraPaths: extra})
	if err != nil {
		return nil, err
	}
	var out []detectedEngineCandidate
	if execRes != nil && execRes.Details != nil {
		if rawList, ok := execRes.Details["candidates"].([]map[string]any); ok {
			for _, item := range rawList {
				out = append(out, candidateFromDetectMap(item))
			}
		}
	}
	return append(out, scanInstallationCandidates(enginesParent, engineOut)...), nil
}

func candidateFromDetectMap(item map[string]any) detectedEngineCandidate {
	c := detectedEngineCandidate{
		family: strings.TrimSpace(stringField(item, "family")), executable: strings.TrimSpace(stringField(item, "executable")),
		workingDir: strings.TrimSpace(stringField(item, "working_directory")),
		label:      strings.TrimSpace(stringField(item, "label")), version: strings.TrimSpace(stringField(item, "version")),
	}
	var rootHints []string
	if roots, ok := item["runtime_roots"].([]string); ok {
		rootHints = append(rootHints, roots...)
	}
	for _, h := range append(rootHints, c.executable, c.workingDir) {
		if v := engines.VenvRootFromExecutable(h); v != "" {
			c.venvRoot = v
			break
		}
	}
	if pkgs, ok := item["packages"].(map[string]string); ok {
		c.packages = pkgs
	}
	return c
}

func scanInstallationCandidates(enginesParent, engineOut string) []detectedEngineCandidate {
	var instPaths []string
	if engineOut != "" {
		instPaths = append(instPaths, filepath.Join(engineOut, "installation.json"))
	}
	if entries, err := os.ReadDir(enginesParent); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				instPaths = append(instPaths, filepath.Join(enginesParent, e.Name(), "installation.json"))
			}
		}
	}
	var out []detectedEngineCandidate
	for _, p := range instPaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var doc struct{ Family, Executable, WorkingDirectory, Version string }
		if json.Unmarshal(raw, &doc) != nil || strings.TrimSpace(doc.Family) == "" {
			continue
		}
		dir := filepath.Dir(p)
		venvRoot := engines.VenvRootFromExecutable(doc.Executable)
		if venvRoot == "" {
			venvRoot = engines.VenvRootFromExecutable(dir)
		}
		out = append(out, detectedEngineCandidate{
			family: strings.TrimSpace(doc.Family), executable: strings.TrimSpace(doc.Executable),
			workingDir: dir, version: strings.TrimSpace(doc.Version), venvRoot: venvRoot,
		})
	}
	return out
}

func findSatisfiedEngine(res provisioning.AutoEngineResolution, cands []detectedEngineCandidate) (struct{ path, vlmVer string }, bool) {
	for _, c := range cands {
		if !strings.EqualFold(c.family, res.Family) {
			continue
		}
		if res.Family == "llama-cpp" {
			hints := collectLlamaCandidateHints(c)
			if res.RequiresPrism && !strings.Contains(strings.ToLower(strings.Join(hints, " ")), "prism") {
				continue
			}
			if res.RequiresQwen4 && !provisioning.LlamaVersionSupportsQwen4(hints...) {
				continue
			}
		}
		vlmVer := ""
		if res.Family == "mlx-lm" && res.RequiresMLXVLM {
			vlmVer = candidateMLXVLMVersion(c)
			if !engines.MLXVLMVersionSatisfied(vlmVer) {
				continue
			}
		}
		p := c.executable
		if p == "" {
			p = c.workingDir
		}
		return struct{ path, vlmVer string }{path: p, vlmVer: vlmVer}, true
	}
	return struct{ path, vlmVer string }{}, false
}

func collectLlamaCandidateHints(c detectedEngineCandidate) []string {
	hints := []string{c.version, c.label, c.executable, c.workingDir}
	for _, dir := range []string{c.workingDir, filepath.Dir(c.executable), filepath.Dir(filepath.Dir(c.executable))} {
		if dir == "" || dir == "." {
			continue
		}
		if rcpt := provisioning.ReadManagedEngineReceipt(dir); rcpt != nil {
			if v, _ := rcpt["version"].(string); v != "" {
				hints = append(hints, v)
			}
			if u, _ := rcpt["source_url"].(string); u != "" {
				hints = append(hints, u)
			}
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "engine-prepare.json")); err == nil {
			var doc struct {
				SourceURL string `json:"source_url"`
			}
			if json.Unmarshal(raw, &doc) == nil && doc.SourceURL != "" {
				hints = append(hints, doc.SourceURL)
			}
		}
	}
	return hints
}

func candidateMLXVLMVersion(c detectedEngineCandidate) string {
	for k, v := range c.packages {
		if strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "_", "-") == "mlx-vlm" && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if c.venvRoot != "" {
		return engines.VenvPackageVersion(c.venvRoot, "mlx-vlm")
	}
	return ""
}

func findRepairableMLXLMDir(cands []detectedEngineCandidate) string {
	for _, c := range cands {
		if !strings.EqualFold(c.family, "mlx-lm") {
			continue
		}
		var dirs []string
		if c.venvRoot != "" && strings.EqualFold(filepath.Base(c.venvRoot), "venv") {
			dirs = append(dirs, filepath.Dir(c.venvRoot))
		}
		if c.workingDir != "" {
			dirs = append(dirs, c.workingDir)
		}
		for _, d := range dirs {
			if provisioning.ValidateManagedVenvTarget(d, "mlx-lm") == nil {
				return d
			}
		}
	}
	return ""
}
