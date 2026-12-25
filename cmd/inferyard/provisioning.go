package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"

	"github.com/mattn/go-isatty"
)

const polystrataSpec = "data-dir@ context:i backend{auto|cuda|hip|metal} model-source{auto|huggingface|modelscope} gguf-path@ proxy-origin* progress-stream:b+ timeout-seconds:f=3600"

func init() {
	registerCmds(map[string]func([]string) int{
		"model": sub("model", "resolve | acquire | acquire-polystrata", map[string]func([]string) int{
			"resolve": prepCmd("model resolve", "source! token-env* kind{auto|gguf|ninfer|directory}=auto proxy-origin* timeout-seconds:f=30",
				cmdErrCfg{label: "model resolve failed", successStatus: "resolved", includeCause: true}, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
					return provisioning.ResolveModelURL(ctx, provisioning.ModelResolveOptions{URL: a.s("source"), Kind: a.s("kind"), TokenEnv: a.s("token-env"), ProxyOrigin: a.s("proxy-origin"), Timeout: parseTransferTimeout(a.f("timeout-seconds"))})
				}),
			"acquire": runModelAcquire,
			"acquire-polystrata": prepCmd("model acquire-polystrata", "installation!@ family! model! "+polystrataSpec,
				cmdErrCfg{label: "PolyStrata model acquisition failed", successStatus: "acquired", includeCause: true, dedupeCause: true}, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
					return provisioning.AcquirePolystrataModel(ctx, provisioning.PolystrataModelAcquireOptions{
						InstallationPath: a.s("installation"), Family: a.s("family"), ModelSize: a.s("model"), DataDir: a.s("data-dir"), ContextSize: a.ip("context"),
						Backend: a.s("backend"), ModelSource: a.s("model-source"), GGUFPath: a.s("gguf-path"), ProxyOrigin: a.s("proxy-origin"),
						Timeout: parseTransferTimeout(a.f("timeout-seconds")), Emitter: progressEmitterIfEnabled(a.b("progress-stream")),
					})
				}),
		}),
		"engine": sub("engine", "acquire | prepare | prepare-venv | prepare-strata | prepare-polystrata | detect | check | init-installation | list | mirror-manifest | verify-catalog", map[string]func([]string) int{
			"acquire": prepCmd("engine acquire", "source! out!@ proxy-origin* resume:b+ progress-stream:b+ timeout-seconds:f=1800",
				cmdErrCfg{label: "engine acquisition failed", successStatus: "prepared", includeCause: true}, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
					return provisioning.AcquireEngine(ctx, provisioning.EngineAcquireOptions{Source: a.s("source"), OutDir: a.s("out"), ProxyOrigin: a.s("proxy-origin"), Resume: a.b("resume"), Timeout: parseTransferTimeout(a.f("timeout-seconds")), Emitter: progressEmitterIfEnabled(a.b("progress-stream"))})
				}),
			"prepare": prepCmd("engine prepare", "source! out!@ expected-sha256* profile* runtime-source:ss runtime-expected-sha256:ss proxy-origin* resume:b+ progress-stream:b+ timeout-seconds:f=1800",
				cmdErrCfg{label: "engine preparation failed", successStatus: "prepared", includeCause: true}, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
					shas := slices.Clone(a.ss("runtime-expected-sha256"))
					for i, s := range shas {
						shas[i] = cmp.Or(s, " ")
					}
					return provisioning.PrepareEngine(ctx, provisioning.EnginePrepareOptions{
						Source: a.s("source"), OutDir: a.s("out"), ExpectedSHA256: a.s("expected-sha256"), Profile: a.s("profile"),
						RuntimeURLs: a.ss("runtime-source"), RuntimeExpectedSHA256: shas, ProxyOrigin: a.s("proxy-origin"),
						Resume: a.b("resume"), Timeout: parseTransferTimeout(a.f("timeout-seconds")), Emitter: progressEmitterIfEnabled(a.b("progress-stream")),
					})
				}),
			"prepare-venv": func(args []string) int {
				spec := "family!{" + strings.Join(engine.IDsByStrategy(engine.UpdateStrategyManagedVenv), "|") + "} out!@ package:ss wheel-url:ss python=3.12 version release-id build-id upgrade:b+ proxy-origin progress-stream:b+"
				return prepCmd("engine prepare-venv", spec,
					cmdErrCfg{label: "engine venv preparation failed", successStatus: "prepared", includeCause: true, catchOSError: true}, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
						return provisioning.PrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
							OutDir: a.s("out"), Family: a.s("family"), Packages: a.ss("package"), WheelURLs: a.ss("wheel-url"), Python: a.s("python"),
							Version: a.s("version"), ReleaseID: a.s("release-id"), BuildID: a.s("build-id"), ProxyOrigin: a.s("proxy-origin"),
							Upgrade: a.b("upgrade"), Emitter: progressEmitterIfEnabled(a.b("progress-stream")),
						})
					})(args)
			},
			"prepare-strata": prepCmd("engine prepare-strata", "out!@ data-dir@ terminal expected-sha256* feed release-version skip-engine:b+ proxy-origin* resume:b+ progress-stream:b+ timeout-seconds:f=3600",
				cmdErrCfg{label: "Strata preparation failed", successStatus: "prepared", includeCause: true, dedupeCause: true}, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
					return provisioning.PrepareStrata(ctx, provisioning.StrataPrepareOptions{
						OutDir: a.s("out"), DataDir: a.s("data-dir"), TerminalSource: a.s("terminal"), ExpectedSHA256: a.s("expected-sha256"),
						FeedURL: a.s("feed"), ReleaseVersion: a.s("release-version"), SkipEngine: a.b("skip-engine"), Resume: a.b("resume"),
						ProxyOrigin: a.s("proxy-origin"), Timeout: parseTransferTimeout(a.f("timeout-seconds")), Emitter: progressEmitterIfEnabled(a.b("progress-stream")),
					})
				}),
			"prepare-polystrata": prepCmd("engine prepare-polystrata", "out!@ family model python source expected-sha256* engine-only:b+ prebuilt-source prebuilt-expected-sha256* resume:b+ "+polystrataSpec,
				cmdErrCfg{label: "PolyStrata preparation failed", successStatus: "prepared", includeCause: true, dedupeCause: true}, func(ctx context.Context, a *parsedOpts) (map[string]any, error) {
					return provisioning.PreparePolystrata(ctx, provisioning.PolystrataPrepareOptions{
						OutDir: a.s("out"), DataDir: a.s("data-dir"), Family: a.s("family"), ModelSize: a.s("model"), ContextSize: a.ip("context"),
						Backend: a.s("backend"), ModelSource: a.s("model-source"), GGUFPath: a.s("gguf-path"), Source: a.s("source"), ExpectedSHA256: a.s("expected-sha256"),
						Python: a.s("python"), EngineOnly: a.b("engine-only"), Resume: a.b("resume"), PrebuiltSource: a.s("prebuilt-source"),
						PrebuiltExpectedSHA256: a.s("prebuilt-expected-sha256"), ProxyOrigin: a.s("proxy-origin"),
						Timeout: parseTransferTimeout(a.f("timeout-seconds")), Emitter: progressEmitterIfEnabled(a.b("progress-stream")),
					})
				}),
			"detect":            optCmd("engine detect", "extra-path:ss", handleEngineDetect),
			"check":             optCmdEx("engine check", "engine@ runtime-receipt@ installation@", 0, "engine check failed: io_error", handleEngineCheck),
			"init-installation": func(args []string) int {
				spec := "family!{" + strings.Join(engine.IDs(), "|") + "} executable!@ out!@ working-directory@ runtime-root:ss data-dir@"
				return optCmdEx("engine init-installation", spec, 0, "engine installation init failed: io_error", handleEngineInitInstallation)(args)
			},
			"list":              optCmd("engine list", "json:b+", handleEngineList),
			"mirror-manifest":   optCmd("engine mirror-manifest", "mirror-base="+provisioning.DefaultEngineMirrorBase+" out~", handleEngineMirrorManifest),
			"verify-catalog":    optCmd("engine verify-catalog", "file@", handleEngineVerifyCatalog),
		}),
	})
}

func runModelAcquire(args []string) int {
	const cmd = "model acquire"
	a, code := parseOpts(cmd, args, "source! out!@ mirror{huggingface|modelscope} token-env* kind{auto|gguf|ninfer|directory}=auto proxy-origin* resume:b+ progress-stream:b+ timeout-seconds:f=1800 with-engine:b engine-out~ yes/y:b")
	if code >= 0 {
		return code
	}
	absEngineOut := ""
	if a.s("engine-out") != "" {
		var err error
		if absEngineOut, err = evidence.AbsolutePreserveLinks(a.s("engine-out")); err != nil {
			return emitIOFailure(cmd, "")
		}
	}
	opts := provisioning.ModelAcquireOptions{
		Source: a.s("source"), OutDir: a.s("out"), Kind: a.s("kind"), Mirror: a.s("mirror"), TokenEnv: a.s("token-env"), ProxyOrigin: a.s("proxy-origin"),
		Resume: a.b("resume"), RequirePinned: true, Timeout: parseTransferTimeout(a.f("timeout-seconds")), ProgressStream: pick[io.Writer](a.b("progress-stream"), os.Stderr, nil),
	}
	return runProvisioned(cmd, cmdErrCfg{label: "model acquisition failed", successStatus: "prepared", includeCause: true}, func(ctx context.Context) (map[string]any, error) {
		if !a.b("with-engine") {
			return modelAcquireFn(ctx, opts)
		}
		return acquireModelWithEngine(ctx, opts, absEngineOut, a.b("yes"), a.b("progress-stream"))
	})
}

func handleEngineDetect(a *parsedOpts) int {
	const cmd, ioMsg = "engine detect", "engine detect failed: io_error"
	absExtras, err := preserveLinkPaths(a.ss("extra-path"))
	if err != nil {
		return emitIOFailure(cmd, ioMsg)
	}
	ctx, stop := signalCtx()
	defer stop()
	if exec, err := engines.Detect(ctx, engines.DetectOptions{ExtraPaths: absExtras}); exec == nil {
		return emitExecStatus(cmd, ioMsg, ctx, err, 0, "", "", nil, nil, nil, false)
	} else {
		return emitExecStatus(cmd, ioMsg, ctx, err, exec.ExitCode, exec.Status, exec.Completeness, nil, exec.Limitations, exec.Details, true)
	}
}

func handleEngineCheck(a *parsedOpts) int {
	const cmd, ioMsg = "engine check", "engine check failed: io_error"
	if c := checkEngineSourceFlags(a, cmd); c >= 0 {
		return c
	}
	ctx, stop := signalCtx()
	defer stop()
	exec, err := engines.Check(ctx, engines.CheckOptions{EnginePath: a.s("engine"), RuntimeReceiptPath: a.s("runtime-receipt"), InstallationPath: a.s("installation")})
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || (exec != nil && exec.ExitCode == exitInterrupted) {
		return emitCancelled(cmd)
	}
	if err != nil || exec == nil {
		return emitIOFailure(cmd, ioMsg)
	}
	switch {
	case exec.ExitCode == exitOK && exec.Status == "checked" && exec.Details != nil:
		if _, isV2 := exec.Details["definition"]; !isV2 {
			if elig, ok := exec.Details["eligible"].(bool); ok && !elig && stringField(exec.Details, "reason") != "" {
				_, _ = fmt.Fprintf(os.Stderr, "engine ineligible: %s\n", stringField(exec.Details, "reason"))
			}
		}
	case exec.ExitCode == exitBlocked && exec.Details != nil && stringField(exec.Details, "field") != "":
		_, _ = fmt.Fprintf(os.Stderr, "%s: %s\n", stringField(exec.Details, "field"), stringField(exec.Details, "reason"))
	case (exec.ExitCode == exitBlocked || exec.ExitCode == exitError) && len(exec.Limitations) > 0:
		_, _ = fmt.Fprintf(os.Stderr, "engine check failed: %s\n", exec.Limitations[0])
	}
	return emitStatus(exec.ExitCode, cmd, exec.Status, exec.Completeness, nil, exec.Limitations, exec.Details)
}

func handleEngineInitInstallation(a *parsedOpts) int {
	const cmd, ioMsg = "engine init-installation", "engine installation init failed: io_error"
	rtRoots, err := preserveLinkPaths(a.ss("runtime-root"))
	if err != nil {
		return emitIOFailure(cmd, ioMsg)
	}
	ctx, stop := signalCtx()
	defer stop()
	if exec, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{
		Family: a.s("family"), Executable: a.s("executable"), OutPath: a.s("out"), WorkingDirectory: a.s("working-directory"), RuntimeRoots: rtRoots, DataDir: a.s("data-dir"),
	}); exec == nil {
		return emitExecStatus(cmd, ioMsg, ctx, err, 0, "", "", nil, nil, nil, false)
	} else {
		return emitExecStatus(cmd, ioMsg, ctx, err, exec.ExitCode, exec.Status, exec.Completeness, nil, exec.Limitations, exec.Details, true)
	}
}

func handleEngineList(a *parsedOpts) int {
	manifest := engine.ExportManifest()
	if a.b("json") {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(manifest); err != nil {
			return emitIOError("engine list", err)
		}
		if _, err := os.Stdout.Write(buf.Bytes()); err != nil {
			return emitIOError("engine list", err)
		}
		return exitOK
	}
	for _, m := range manifest {
		if _, err := fmt.Fprintf(os.Stdout, "%-12s  %-12s  %-14s  %s\n", m.ID, m.DisplayName, m.UpdateStrategy, m.Description); err != nil {
			return emitIOError("engine list", err)
		}
	}
	return exitOK
}

func handleEngineMirrorManifest(a *parsedOpts) int {
	const cmd = "engine mirror-manifest"
	base, ok := provisioning.ValidateEngineMirrorBase(a.s("mirror-base"))
	if !ok {
		return emitArgumentError(cmd, "invalid --mirror-base URL")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(provisioning.BuildTier2MirrorManifest(base))
	if err == nil && a.has("out") {
		if a.s("out") == "" {
			return emitArgumentError(cmd, "--out cannot be empty")
		}
		var absOut string
		if absOut, err = evidence.AbsolutePreserveLinks(a.s("out")); err == nil {
			err = evidence.AtomicBytes(absOut, buf.Bytes())
		}
	} else if err == nil {
		_, err = os.Stdout.Write(buf.Bytes())
	}
	if err != nil {
		return emitIOError(cmd, err)
	}
	return exitOK
}

func handleEngineVerifyCatalog(a *parsedOpts) int {
	const cmd = "engine verify-catalog"
	var (
		cat    *enginecatalog.VerifiedCatalog
		err    error
		source = "embedded"
	)
	if p := strings.TrimSpace(a.s("file")); p != "" {
		source = p
		var raw []byte
		if raw, err = os.ReadFile(p); err != nil {
			return emitIOError(cmd, err)
		}
		cat, err = enginecatalog.Parse(raw)
	} else {
		cat, err = enginecatalog.Parse(embedded.VerifiedEnginesJSON())
	}
	if err != nil {
		return emitStatus(exitBlocked, cmd, "invalid", "", nil, []string{err.Error()}, map[string]any{"source": source})
	}
	return emitStatus(exitOK, cmd, "verified", "", nil, nil, map[string]any{
		"source":         source,
		"schema_version": cat.SchemaVersion,
		"generated_at":   cat.GeneratedAt,
		"families":       len(cat.Engines),
		"tier2_assets":   len(cat.Tier2Artifacts()),
	})
}

// --- Auto-engine provisioning (--with-engine) ---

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
	return modelAcquireHardware{runtime.GOOS, runtime.GOARCH, hw.GPULabel, hw.Backend == "metal" || (runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"), hw.Backend == "cuda"}
}

func acquireModelWithEngine(ctx context.Context, opts provisioning.ModelAcquireOptions, engineOut string, yes, progress bool) (map[string]any, error) {
	if err := provisioning.PreflightModelAcquire(opts); err != nil {
		return nil, err
	}
	finish := func(eng map[string]any) (map[string]any, error) {
		det, err := modelAcquireFn(ctx, opts)
		if err == nil {
			det["engine"] = eng
		}
		return det, err
	}
	confirmErr := func(reason, hint string, eng map[string]any) error {
		det := map[string]any{"reason": reason, "engine": eng}
		if hint != "" {
			det["hint"] = hint
		}
		return provisioning.NewPrepError("engine_install_confirmation_required", exitBlocked, det)
	}
	promptYN := func(prompt string) bool {
		_, _ = fmt.Fprint(os.Stderr, prompt)
		line, _ := bufio.NewReader(modelAcquirePromptReader).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		return ans == "y" || ans == "yes"
	}
	res := provisioning.ResolveAutoInstallEngine(buildAutoEngineRequest(opts.Source, opts.Kind, modelAcquireDetectHardware(opts.OutDir)))
	enginesParent := filepath.Join(filepath.Dir(opts.OutDir), "engines")
	cands, err := detectEnginesForAcquire(ctx, enginesParent, engineOut)
	if err != nil {
		return nil, err
	}
	if p, vlmVer, ok := findSatisfiedEngine(res, cands); ok {
		eng := map[string]any{"status": "already_installed", "family": res.Family, "path": p}
		if res.RequiresMLXVLM && vlmVer != "" {
			eng["mlx_vlm_version"] = vlmVer
		}
		return finish(eng)
	}
	action, targetDir, manualOnly := planAutoEngineAction(res, cands, enginesParent, engineOut)
	if manualOnly {
		_, _ = fmt.Fprintf(os.Stderr, "note: manual engine setup required for %s on %s (%s)\n", res.Family, res.Build.Platform, res.Build.ManualReason)
		if res.Build.ReleaseURL != "" {
			_, _ = fmt.Fprintf(os.Stderr, "release: %s\n", res.Build.ReleaseURL)
		}
		meta := map[string]any{"status": "manual_required", "family": res.Family, "version": res.Build.Version, "reason": res.Build.ManualReason, "release_url": res.Build.ReleaseURL}
		if !yes {
			if !modelAcquireIsTTY() {
				return nil, confirmErr("engine_install_confirmation_required", "pass --yes to download the model without automatic engine installation, or omit --with-engine", meta)
			}
			if !promptYN("Continue downloading model only? [y/N]: ") {
				return nil, confirmErr("manual_engine_declined", "", meta)
			}
		}
		return finish(meta)
	}
	if !yes {
		if !modelAcquireIsTTY() {
			return nil, confirmErr("engine_install_confirmation_required", "pass --yes to confirm automatic engine installation or repair, or omit --with-engine",
				map[string]any{"action": action, "family": res.Family, "version": res.Build.Version, "out_dir": targetDir, "mode": string(res.Build.InstallMode)})
		}
		prompt := pick(action == "repair_mlx_vlm",
			fmt.Sprintf("Install mlx-vlm %s into existing mlx-lm venv at %s? [y/N]: ", provisioning.MLXVLMVersion, targetDir),
			fmt.Sprintf("Install engine %s %s into %s? [y/N]: ", res.Family, res.Build.Version, targetDir))
		if !promptYN(prompt) {
			return finish(map[string]any{"status": "skipped_by_user", "action": action, "family": res.Family, "version": res.Build.Version, "out_dir": targetDir})
		}
	}
	if engDet, err := executeAutoEngineAction(ctx, action, res, targetDir, opts, progressEmitterIfEnabled(progress)); err != nil {
		return nil, err
	} else {
		return finish(engDet)
	}
}

func planAutoEngineAction(res provisioning.AutoEngineResolution, cands []detectedEngineCandidate, enginesParent, engineOut string) (string, string, bool) {
	if res.Family == "mlx-lm" && res.RequiresMLXVLM {
		for _, c := range cands {
			if !strings.EqualFold(c.family, "mlx-lm") {
				continue
			}
			for _, d := range []string{pick(c.venvRoot != "" && strings.EqualFold(filepath.Base(c.venvRoot), "venv"), filepath.Dir(c.venvRoot), ""), c.workingDir} {
				if d != "" && provisioning.ValidateManagedVenvTarget(d, "mlx-lm") == nil {
					return "repair_mlx_vlm", d, false
				}
			}
		}
	}
	if res.Build.ManualOnly {
		return "", "", true
	}
	if engineOut == "" {
		raw := res.Build.Family + pick(res.Build.Version != "", "-"+res.Build.Version, "")
		engineOut = filepath.Join(enginesParent, strings.Trim(strings.Map(func(r rune) rune {
			return pick((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-', r, '-')
		}, raw), "-._"))
	}
	return "install", engineOut, false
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
	osKey := map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[hw.GOOS]
	for i := range doc.Models {
		m := &doc.Models[i]
		for j := range m.Artifacts {
			art := &m.Artifacts[j]
			if hfURL, _, msURL, _ := catalog.ArtifactURLs(*art); art.ID != source && (source == "" || (source != hfURL && source != msURL)) {
				continue
			}
			req.CatalogID, req.Architecture, req.Name = art.ID, m.Architecture, cmp.Or(art.Title.En, m.Title)
			req.Format = pick(kind == "" || kind == "auto", art.Format, kind)
			if art.Note != nil {
				req.Note = art.Note.En
			}
			if art.Sources.Polystrata != nil {
				req.PreferredEngine = "polystrata"
				return req
			}
			for _, p := range art.Profiles {
				if _, ok := p.Platforms[osKey]; osKey != "" && p.Engine != "" && ok {
					req.PreferredEngine = p.Engine
					return req
				}
			}
			if len(art.Profiles) > 0 {
				req.PreferredEngine = art.Profiles[0].Engine
			}
			return req
		}
	}
	return req
}

func detectEnginesForAcquire(ctx context.Context, enginesParent, engineOut string) ([]detectedEngineCandidate, error) {
	var extra, instPaths []string
	addDir := func(d string) {
		extra, instPaths = append(extra, d), append(instPaths, filepath.Join(d, "installation.json"))
	}
	if engineOut != "" {
		addDir(engineOut)
	}
	if entries, err := os.ReadDir(enginesParent); err == nil {
		extra = append(extra, enginesParent)
		for _, e := range entries {
			if e.IsDir() {
				addDir(filepath.Join(enginesParent, e.Name()))
			}
		}
	}
	execRes, err := modelAcquireDetectEngines(ctx, engines.DetectOptions{ExtraPaths: extra})
	if err != nil {
		return nil, err
	}
	var out []detectedEngineCandidate
	if execRes != nil && execRes.Details != nil {
		rawList, _ := execRes.Details["candidates"].([]map[string]any)
		for _, item := range rawList {
			c := detectedEngineCandidate{
				family: strings.TrimSpace(stringField(item, "family")), executable: strings.TrimSpace(stringField(item, "executable")),
				workingDir: strings.TrimSpace(stringField(item, "working_directory")),
				label:      strings.TrimSpace(stringField(item, "label")), version: strings.TrimSpace(stringField(item, "version")),
			}
			roots, _ := item["runtime_roots"].([]string)
			for _, h := range append(slices.Clone(roots), c.executable, c.workingDir) {
				if v := engines.VenvRootFromExecutable(h); v != "" {
					c.venvRoot = v
					break
				}
			}
			c.packages, _ = item["packages"].(map[string]string)
			out = append(out, c)
		}
	}
	for _, p := range instPaths {
		var doc struct{ Family, Executable, WorkingDirectory, Version string }
		if raw, err := os.ReadFile(p); err == nil && json.Unmarshal(raw, &doc) == nil && strings.TrimSpace(doc.Family) != "" {
			dir := filepath.Dir(p)
			out = append(out, detectedEngineCandidate{
				family: strings.TrimSpace(doc.Family), executable: strings.TrimSpace(doc.Executable), workingDir: dir,
				version: strings.TrimSpace(doc.Version), venvRoot: cmp.Or(engines.VenvRootFromExecutable(doc.Executable), engines.VenvRootFromExecutable(dir)),
			})
		}
	}
	return out, nil
}

func findSatisfiedEngine(res provisioning.AutoEngineResolution, cands []detectedEngineCandidate) (string, string, bool) {
	for _, c := range cands {
		if !strings.EqualFold(c.family, res.Family) {
			continue
		}
		if res.Family == "llama-cpp" {
			hints := []string{c.version, c.label, c.executable, c.workingDir}
			for _, dir := range []string{c.workingDir, filepath.Dir(c.executable), filepath.Dir(filepath.Dir(c.executable))} {
				if dir == "" || dir == "." {
					continue
				}
				if rcpt := provisioning.ReadManagedEngineReceipt(dir); rcpt != nil {
					hints = append(hints, stringField(rcpt, "version"), stringField(rcpt, "source_url"))
				}
				var doc struct {
					SourceURL string `json:"source_url"`
				}
				if raw, err := os.ReadFile(filepath.Join(dir, "engine-prepare.json")); err == nil && json.Unmarshal(raw, &doc) == nil && doc.SourceURL != "" {
					hints = append(hints, doc.SourceURL)
				}
			}
			if (res.RequiresPrism && !strings.Contains(strings.ToLower(strings.Join(hints, " ")), "prism")) ||
				(res.RequiresQwen4 && !provisioning.LlamaVersionSupportsQwen4(hints...)) {
				continue
			}
		}
		vlmVer := ""
		if res.Family == "mlx-lm" && res.RequiresMLXVLM {
			for k, v := range c.packages {
				if strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), "_", "-") == "mlx-vlm" && strings.TrimSpace(v) != "" {
					vlmVer = strings.TrimSpace(v)
					break
				}
			}
			if vlmVer == "" && c.venvRoot != "" {
				vlmVer = engines.VenvPackageVersion(c.venvRoot, "mlx-vlm")
			}
			if !engines.MLXVLMVersionSatisfied(vlmVer) {
				continue
			}
		}
		return cmp.Or(c.executable, c.workingDir), vlmVer, true
	}
	return "", "", false
}

func executeAutoEngineAction(ctx context.Context, action string, res provisioning.AutoEngineResolution, targetDir string, opts provisioning.ModelAcquireOptions, emitter *provisioning.ProgressEmitter) (map[string]any, error) {
	if action == "repair_mlx_vlm" {
		out, err := modelAcquirePrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
			OutDir: targetDir, Family: "mlx-lm", WheelURLs: provisioning.MLXVLMRepairWheelURLs(), Packages: provisioning.MLXVLMRepairPackages(),
			ProxyOrigin: opts.ProxyOrigin, Upgrade: true, Emitter: emitter,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "repaired", "action": "repair_mlx_vlm", "family": "mlx-lm", "out_dir": targetDir, "mlx_vlm_version": provisioning.MLXVLMVersion, "installation_path": stringField(out, "installation_path")}, nil
	}
	b := res.Build
	result := map[string]any{"status": "installed", "action": "install", "family": b.Family, "version": b.Version, "mode": string(b.InstallMode), "out_dir": targetDir}
	var (
		out map[string]any
		err error
	)
	switch b.InstallMode {
	case provisioning.AutoEngineInstallDirect:
		out, err = modelAcquirePrepareEngine(ctx, provisioning.EnginePrepareOptions{
			Source: b.SourceURL, OutDir: targetDir, ExpectedSHA256: b.ExpectedSHA256, Profile: b.Profile,
			RuntimeSources: b.RuntimeSources, ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: opts.Timeout, Emitter: emitter,
		})
	case provisioning.AutoEngineInstallManagedVenv:
		out, err = modelAcquirePrepareManagedVenv(ctx, provisioning.ManagedVenvOptions{
			OutDir: targetDir, Family: b.Family, Python: b.Python, WheelURLs: b.WheelURLs, Packages: b.Packages,
			Version: b.Version, ReleaseID: b.ReleaseID, BuildID: b.BuildID, ProxyOrigin: opts.ProxyOrigin, Emitter: emitter,
		})
	case provisioning.AutoEngineInstallManagedSetup:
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
	default:
		return nil, provisioning.NewPrepError("engine_install_failed", exitBlocked, map[string]any{"failure_cause": "unsupported_auto_install_mode"})
	}
	if err != nil {
		return nil, err
	}
	result["installation_path"] = stringField(out, "installation_path")
	if b.InstallMode == provisioning.AutoEngineInstallDirect {
		engPath, instPath := stringField(out, "engine"), ""
		result["path"] = engPath
		if engPath != "" {
			cand := filepath.Join(targetDir, "installation.json")
			if _, sErr := os.Stat(cand); !os.IsNotExist(sErr) {
				instPath = cand
			} else if initRes, iErr := modelAcquireInitInstallation(ctx, engines.InitInstallationOptions{Family: b.Family, Executable: engPath, OutPath: cand, WorkingDirectory: targetDir}); iErr == nil && initRes != nil && initRes.ExitCode == 0 {
				instPath = cand
			}
		}
		result["installation_path"] = instPath
	}
	return result, nil
}
