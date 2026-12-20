package main

import (
	"bufio"
	"cmp"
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

func isTerminalFile(f *os.File) bool {
	return f != nil && (isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd()))
}

func defaultModelAcquireIsTTY() bool { return isTerminalFile(os.Stdin) }

func defaultModelAcquireHardware(diskPath string) modelAcquireHardware {
	hw := catalog.DetectLocalHardware(diskPath)
	return modelAcquireHardware{
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		HasMetal: hw.Backend == "metal" || (runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"),
		HasCUDA:  hw.Backend == "cuda", GPUName: hw.GPULabel,
	}
}

func acquireAndAttachEngine(ctx context.Context, opts provisioning.ModelAcquireOptions, engInfo map[string]any) (map[string]any, error) {
	details, err := modelAcquireFn(ctx, opts)
	if err != nil {
		return nil, err
	}
	details["engine"] = engInfo
	return details, nil
}

func acquireModelWithEngine(ctx context.Context, opts provisioning.ModelAcquireOptions, engineOut string, yes, progress bool) (map[string]any, error) {
	if err := provisioning.PreflightModelAcquire(opts); err != nil {
		return nil, err
	}
	res := provisioning.ResolveAutoInstallEngine(buildAutoEngineRequest(opts.Source, opts.Kind, modelAcquireDetectHardware(opts.OutDir)))
	enginesParent := filepath.Join(filepath.Dir(opts.OutDir), "engines")
	cands, err := detectEnginesForAcquire(ctx, enginesParent, engineOut)
	if err != nil {
		return nil, err
	}
	if path, vlmVer, ok := findSatisfiedEngine(res, cands); ok {
		engInfo := map[string]any{"status": "already_installed", "family": res.Family, "path": path}
		if res.RequiresMLXVLM && vlmVer != "" {
			engInfo["mlx_vlm_version"] = vlmVer
		}
		return acquireAndAttachEngine(ctx, opts, engInfo)
	}

	action, targetDir, manualOnly := planAutoEngineAction(res, cands, enginesParent, engineOut)
	if manualOnly {
		return acquireModelManualOnlyEngine(ctx, opts, res, yes)
	}
	if !yes {
		if !modelAcquireIsTTY() {
			return nil, provisioning.NewPrepError("engine_install_confirmation_required", exitBlocked, map[string]any{
				"reason": "engine_install_confirmation_required",
				"hint":   "pass --yes to confirm automatic engine installation or repair, or omit --with-engine",
				"engine": map[string]any{"action": action, "family": res.Family, "version": res.Build.Version, "out_dir": targetDir, "mode": string(res.Build.InstallMode)},
			})
		}
		prompt := fmt.Sprintf("Install engine %s %s into %s? [y/N]: ", res.Family, res.Build.Version, targetDir)
		if action == "repair_mlx_vlm" {
			prompt = fmt.Sprintf("Install mlx-vlm %s into existing mlx-lm venv at %s? [y/N]: ", provisioning.MLXVLMVersion, targetDir)
		}
		if !promptConfirmStderr(prompt) {
			return acquireAndAttachEngine(ctx, opts, map[string]any{
				"status": "skipped_by_user", "action": action, "family": res.Family, "version": res.Build.Version, "out_dir": targetDir,
			})
		}
	}

	engDetails, err := executeAutoEngineAction(ctx, action, res, targetDir, opts, progressEmitterIfEnabled(progress))
	if err != nil {
		return nil, err
	}
	return acquireAndAttachEngine(ctx, opts, engDetails)
}

func planAutoEngineAction(res provisioning.AutoEngineResolution, cands []detectedEngineCandidate, enginesParent, engineOut string) (string, string, bool) {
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

func acquireModelManualOnlyEngine(ctx context.Context, opts provisioning.ModelAcquireOptions, res provisioning.AutoEngineResolution, yes bool) (map[string]any, error) {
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
	for i := range doc.Models {
		m := &doc.Models[i]
		for j := range m.Artifacts {
			art := &m.Artifacts[j]
			hfURL, _, msURL, _ := catalog.ArtifactURLs(*art)
			if art.ID != source && (source == "" || (source != hfURL && source != msURL)) {
				continue
			}
			req.CatalogID, req.Architecture, req.Name = art.ID, m.Architecture, cmp.Or(art.Title.En, m.Title)
			if kind == "" || kind == "auto" {
				req.Format = art.Format
			}
			if art.Note != nil {
				req.Note = art.Note.En
			}
			req.PreferredEngine = preferredCatalogEngineForOS(*art, hw.GOOS)
			return req
		}
	}
	return req
}

func preferredCatalogEngineForOS(art catalog.RawArtifact, goos string) string {
	if art.Sources.Polystrata != nil {
		return "polystrata"
	}
	osKey := map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[goos]
	for _, p := range art.Profiles {
		if osKey != "" {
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
				c := detectedEngineCandidate{
					family: strings.TrimSpace(stringField(item, "family")), executable: strings.TrimSpace(stringField(item, "executable")),
					workingDir: strings.TrimSpace(stringField(item, "working_directory")),
					label:      strings.TrimSpace(stringField(item, "label")), version: strings.TrimSpace(stringField(item, "version")),
				}
				roots, _ := item["runtime_roots"].([]string)
				for _, h := range append(append([]string{}, roots...), c.executable, c.workingDir) {
					if v := engines.VenvRootFromExecutable(h); v != "" {
						c.venvRoot = v
						break
					}
				}
				c.packages, _ = item["packages"].(map[string]string)
				out = append(out, c)
			}
		}
	}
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
		out = append(out, detectedEngineCandidate{
			family: strings.TrimSpace(doc.Family), executable: strings.TrimSpace(doc.Executable), workingDir: dir,
			version: strings.TrimSpace(doc.Version), venvRoot: cmp.Or(engines.VenvRootFromExecutable(doc.Executable), engines.VenvRootFromExecutable(dir)),
		})
	}
	return out, nil
}

func findSatisfiedEngine(res provisioning.AutoEngineResolution, cands []detectedEngineCandidate) (string, string, bool) {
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
		return cmp.Or(c.executable, c.workingDir), vlmVer, true
	}
	return "", "", false
}

func collectLlamaCandidateHints(c detectedEngineCandidate) []string {
	hints := []string{c.version, c.label, c.executable, c.workingDir}
	for _, dir := range []string{c.workingDir, filepath.Dir(c.executable), filepath.Dir(filepath.Dir(c.executable))} {
		if dir == "" || dir == "." {
			continue
		}
		if rcpt := provisioning.ReadManagedEngineReceipt(dir); rcpt != nil {
			for _, k := range []string{"version", "source_url"} {
				if v := stringField(rcpt, k); v != "" {
					hints = append(hints, v)
				}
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

func defaultAutoEngineDirName(b provisioning.AutoEngineBuildSpec) string {
	raw := b.Family
	if b.Version != "" {
		raw += "-" + b.Version
	}
	var sb strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('-')
		}
	}
	return strings.Trim(sb.String(), "-._")
}

func promptConfirmStderr(prompt string) bool {
	_, _ = fmt.Fprint(os.Stderr, prompt)
	line, _ := bufio.NewReader(modelAcquirePromptReader).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

func executeAutoEngineAction(
	ctx context.Context, action string, res provisioning.AutoEngineResolution, targetDir string,
	opts provisioning.ModelAcquireOptions, emitter *provisioning.ProgressEmitter,
) (map[string]any, error) {
	if action == "repair_mlx_vlm" {
		out, err := modelAcquirePrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
			OutDir: targetDir, Family: "mlx-lm", WheelURLs: provisioning.MLXVLMRepairWheelURLs(), Packages: provisioning.MLXVLMRepairPackages(),
			ProxyOrigin: opts.ProxyOrigin, Upgrade: true, Emitter: emitter,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"status": "repaired", "action": "repair_mlx_vlm", "family": "mlx-lm", "out_dir": targetDir,
			"mlx_vlm_version": provisioning.MLXVLMVersion, "installation_path": stringField(out, "installation_path"),
		}, nil
	}
	b := res.Build
	result := map[string]any{
		"status": "installed", "action": "install", "family": b.Family,
		"version": b.Version, "mode": string(b.InstallMode), "out_dir": targetDir,
	}
	switch b.InstallMode {
	case provisioning.AutoEngineInstallDirect:
		out, err := modelAcquirePrepareEngine(ctx, provisioning.EnginePrepareOptions{
			Source: b.SourceURL, OutDir: targetDir, ExpectedSHA256: b.ExpectedSHA256, Profile: b.Profile,
			RuntimeSources: b.RuntimeSources, ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: opts.Timeout, Emitter: emitter,
		})
		if err != nil {
			return nil, err
		}
		engPath := stringField(out, "engine")
		result["path"] = engPath
		instPath := ""
		if engPath != "" {
			cand := filepath.Join(targetDir, "installation.json")
			if _, err := os.Stat(cand); !os.IsNotExist(err) {
				instPath = cand
			} else if initRes, err := modelAcquireInitInstallation(ctx, engines.InitInstallationOptions{
				Family: b.Family, Executable: engPath, OutPath: cand, WorkingDirectory: targetDir,
			}); err == nil && initRes != nil && initRes.ExitCode == 0 {
				instPath = cand
			}
		}
		result["installation_path"] = instPath
		return result, nil
	case provisioning.AutoEngineInstallManagedVenv:
		out, err := modelAcquirePrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
			OutDir: targetDir, Family: b.Family, Python: b.Python, WheelURLs: b.WheelURLs, Packages: b.Packages,
			Version: b.Version, ReleaseID: b.ReleaseID, BuildID: b.BuildID, ProxyOrigin: opts.ProxyOrigin, Emitter: emitter,
		})
		if err != nil {
			return nil, err
		}
		result["installation_path"] = stringField(out, "installation_path")
		return result, nil
	case provisioning.AutoEngineInstallManagedSetup:
		var out map[string]any
		var err error
		if b.Family == "strata" {
			out, err = modelAcquirePrepareStrata(ctx, provisioning.StrataPrepareOptions{
				OutDir: targetDir, TerminalSource: b.SourceURL, ExpectedSHA256: b.ExpectedSHA256, FeedURL: b.FeedURL,
				ReleaseVersion: b.Version, ProxyOrigin: opts.ProxyOrigin, Timeout: opts.Timeout, Emitter: emitter,
			})
		} else {
			out, err = modelAcquirePreparePolystrata(ctx, provisioning.PolystrataPrepareOptions{
				OutDir: targetDir, Source: b.SourceURL, ExpectedSHA256: b.ExpectedSHA256, PrebuiltSource: b.PrebuiltURL,
				PrebuiltExpectedSHA256: b.PrebuiltSHA256, Backend: b.Backend, EngineOnly: true,
				ProxyOrigin: opts.ProxyOrigin, Timeout: opts.Timeout, Emitter: emitter,
			})
		}
		if err != nil {
			return nil, err
		}
		result["installation_path"] = stringField(out, "installation_path")
		return result, nil
	default:
		return nil, provisioning.NewPrepError("engine_install_failed", exitBlocked, map[string]any{"failure_cause": "unsupported_auto_install_mode"})
	}
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}
