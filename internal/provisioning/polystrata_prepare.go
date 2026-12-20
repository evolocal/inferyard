package provisioning

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

// PolystrataPrepareOptions configures PreparePolystrata (`engine prepare-polystrata`).
type PolystrataPrepareOptions struct {
	OutDir, DataDir, Family, ModelSize     string
	ContextSize                            *int
	Backend, ModelSource, GGUFPath         string
	Source, ExpectedSHA256, Python         string
	EngineOnly, Resume                     bool
	PrebuiltSource, PrebuiltExpectedSHA256 string
	ProxyOrigin                            string
	Timeout                                time.Duration
	Emitter                                *ProgressEmitter
	Client                                 *HTTPClient
	PlatformInfo                           *[2]string
	MacOSVersion                           *string
	XcodeCLTCheck                          func() bool
	LinuxVenvCheck                         func(string) bool
	GPUProbe                               func(context.Context, string) map[string]any
	BuildToolsCheck                        func(bool) []string
	CPUFeaturesProbe                       func(string) (map[string]any, string, map[string]string)
	DiskFreeFn                             func(string) (int64, error)
	VenvCreatorFn                          func(string) (string, error)
	PipInstallerFn                         func(string, string, []string) error
	Env                                    map[string]string
}

func psResolveOutputPath(rawOut string, resume bool, inputs []string, stage string, mkdirParent, requireDirOnResume, classifyCause bool) (string, error) {
	if rawOut == "" {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	exp, err := expandUserPath(rawOut)
	if err != nil {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	ioFail := func(e error) error {
		cause := "io_error"
		if classifyCause && e != nil {
			cause = ClassifyOSError(e)
		}
		return NewPrepError("io_error", 4, FailureDetails(stage, cause))
	}
	absOut, err := evidence.AbsolutePreserveLinks(exp)
	if err != nil {
		return "", ioFail(err)
	}
	var parentRes string
	if mkdirParent {
		if err = os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
			return "", ioFail(err)
		}
		parentRes, err = evidence.ResolvePathStrict(filepath.Dir(absOut))
		if err != nil || !psIsDirPath(parentRes) {
			return "", ioFail(err)
		}
	} else {
		parentRes, err = evidence.ResolvePath(filepath.Dir(absOut))
		if err != nil || (psExistsLstat(parentRes) && !psIsDirPath(parentRes)) {
			return "", ioFail(err)
		}
	}
	outPath := filepath.Join(parentRes, filepath.Base(absOut))
	if resume {
		if requireDirOnResume && psExistsLstat(outPath) && (psIsLinkedPath(outPath) || !psIsDirPath(outPath)) {
			return "", NewPrepError("output_exists", 2, nil)
		}
		return outPath, nil
	}
	if psExistsLstat(absOut) || psExistsLstat(outPath) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	for _, inp := range inputs {
		if inp != "" {
			if resIn, rErr := evidence.ResolvePath(inp); rErr == nil && psIsWithinRoot(resIn, outPath) {
				return "", NewPrepError("invalid_input", 2, nil)
			}
		}
	}
	return outPath, nil
}

func psRunVenvSubprocess(ctx context.Context, cmdArgs []string, proxyOrigin string, envOverride map[string]string, timeout time.Duration, includeTail bool) error {
	baseEnv := os.Environ()
	for k, v := range envOverride {
		baseEnv = append(baseEnv, k+"="+v)
	}
	runEnv, err := ApplySubprocessProxyEnv(baseEnv, proxyOrigin, "")
	if err != nil {
		return err
	}
	runEnv = SanitizeInstallGitEnv(runEnv)
	cCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cCtx, cmdArgs[0], cmdArgs[1:]...)
	psConfigureProcGroup(cmd)
	cmd.Cancel = func() error {
		psTerminateProcessGroup(cmd, 0)
		return nil
	}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = runEnv
	var stdout, stderr bytes.Buffer
	flushLines := attachInstallerOutput(ctx, cmd, &stdout, &stderr)
	runErr := cmd.Run()
	flushLines()
	if runErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) || cCtx.Err() != nil {
			cause := "timeout"
			if cCtx.Err() == nil {
				cause = ClassifyOSError(runErr)
			}
			return NewPrepError("polystrata_venv_failed", 2, FailureDetails("setup_engine", cause))
		}
		details := FailureDetails("setup_engine", "polystrata_venv_failed")
		if includeTail {
			if tail := SanitizePolystrataLogLine(strings.TrimSpace(firstNonEmpty(stderr.String(), stdout.String()))); tail != "" {
				if len(tail) > 300 {
					tail = tail[len(tail)-300:]
				}
				details["detail"] = tail
			}
		}
		return NewPrepError("polystrata_venv_failed", 2, details)
	}
	return nil
}

func psEnsurePolystrataVenv(
	ctx context.Context, outDir, system string, timeout time.Duration,
	venvCreatorFn func(string) (string, error), venvPython string,
	resolved *PolystrataVenvCreator, reuseExisting *bool,
	proxyOrigin string, envOverride map[string]string, linuxVenvCheck func(string) bool,
) (string, error) {
	if err := psContextErr(ctx); err != nil {
		return "", err
	}
	venvDir := filepath.Join(outDir, ".venv")
	if psExistsLstat(venvDir) && psIsLinkedPath(venvDir) {
		return "", NewPrepError("polystrata_venv_invalid", 2, nil)
	}
	if venvCreatorFn != nil {
		if psIsRegularFilePath(filepath.Join(venvDir, "pyvenv.cfg")) {
			if existing := psPickVenvPython(venvDir, "", system); existing != "" {
				return existing, nil
			}
		}
		return venvCreatorFn(outDir)
	}
	if psIsRegularFilePath(filepath.Join(venvDir, "pyvenv.cfg")) {
		existing := psPickVenvPython(venvDir, "", system)
		canReuse := false
		if reuseExisting != nil {
			canReuse = *reuseExisting
		} else if venvPython == "" && existing != "" {
			v, _ := ProbePythonVersion(ctx, existing)
			canReuse = IsSupportedPolystrataPythonVersion(v)
		}
		if canReuse && existing != "" {
			return existing, nil
		}
	}
	if psExistsLstat(venvDir) {
		_ = os.RemoveAll(venvDir)
	}
	creator := resolved
	if creator == nil {
		var blockers []map[string]any
		creator, blockers = ResolvePolystrataVenvCreator(ctx, PolystrataPythonOptions{
			System: system, VenvPython: venvPython, Env: envOverride, VenvCheck: linuxVenvCheck,
		})
		if creator == nil {
			primary := "polystrata_python_unsupported"
			if len(blockers) > 0 {
				if c, ok := blockers[0]["code"].(string); ok && c != "" {
					primary = c
				}
			}
			d := FailureDetails("setup_engine", primary)
			d["blockers"] = blockers
			return "", NewPrepError(primary, 2, d)
		}
	}
	if err := psRunVenvSubprocess(ctx, creator.BuildVenvCommand(venvDir), proxyOrigin, envOverride, min(timeout, 300*time.Second), false); err != nil {
		return "", err
	}
	created := psPickVenvPython(venvDir, "", system)
	if created == "" {
		return "", NewPrepError("polystrata_venv_missing", 2, nil)
	}
	return created, nil
}

func psVerifyPolystrataInstallation(outPath, dataPath, system string, requireConfigs bool, logPath string) (map[string]string, []string, map[string]any, error) {
	mkErr := func(reason string) error {
		d := FailureDetails("verifying", reason)
		if logPath != "" {
			d["log_path"] = logPath
		}
		return NewPrepError(reason, 2, d)
	}
	venvPy := psPickVenvPython(filepath.Join(outPath, ".venv"), "", system)
	if venvPy == "" {
		return nil, nil, nil, mkErr("polystrata_venv_missing")
	}
	bins, err := config.ValidatePolystrataOnlyLayout(outPath, venvPy, system)
	if err != nil {
		return nil, nil, nil, mkErr(err.Error())
	}
	var cfgs []string
	if requireConfigs {
		cfgs = psValidModelConfigs(outPath, dataPath, system)
		if len(cfgs) == 0 {
			return nil, nil, nil, mkErr("polystrata_config_missing")
		}
	}
	dd := ""
	if psIsDirPath(dataPath) {
		dd = dataPath
	}
	inst, err := psBuildInstallation("polystrata", venvPy, outPath, dd, system)
	if err != nil {
		return nil, nil, nil, mkErr(err.Error())
	}
	return bins, cfgs, inst, nil
}

func psReadBuildJSON(root, system string) map[string]any {
	dirs := config.Q4LiteEngineDirs(root, system)
	for _, rel := range [][]string{{"terminal", "engine-poly"}, {"terminal", "engine"}, {"terminal", "engine-cuda12"}, {"engine", "build-metal"}, {"engine-poly"}, {"build-metal"}, {"engine"}, {}} {
		dirs = append(dirs, filepath.Join(append([]string{root}, rel...)...))
	}
	for _, d := range dirs {
		for _, fn := range []string{"BUILD.json", "BUILD-poly.json", "BUILD-q36.json"} {
			p := filepath.Join(d, fn)
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Size() <= 64*1024 {
				if m := psReadJSONMap(p); m != nil {
					return m
				}
			}
		}
	}
	return nil
}

func psReadBuildVersion(root, system string) string {
	m := psReadBuildJSON(root, system)
	for _, k := range []string{"version", "release", "tag", "commit"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func psReadBuildBackend(root, system string) string {
	m := psReadBuildJSON(root, system)
	if s, ok := m["backend"].(string); ok {
		b := strings.ToLower(strings.TrimSpace(s))
		if b == "rocm" {
			return "hip"
		}
		if b == "metal" || b == "cuda" || b == "hip" || b == "cpu" {
			return b
		}
	}
	return ""
}

func psResolvePrepareSetup(opts PolystrataPrepareOptions, inputs []string) (*EngineSource, string, string, string, string, string, error) {
	remote, localArchive, kind, err := psResolveArchiveSource(opts.Source, DefaultPolystrataSourceURL, true)
	if err != nil {
		return nil, "", "", "", "", "", err
	}
	sha, err := ValidateSHA256(opts.ExpectedSHA256)
	if err != nil {
		return nil, "", "", "", "", "", err
	}
	checkedSHA, err := psCheckDefaultPolystrataSHA256(remote, sha)
	if err != nil {
		return nil, "", "", "", "", "", err
	}
	outPath, err := psResolveOutputPath(opts.OutDir, opts.Resume, inputs, "preflight", false, false, true)
	if err != nil {
		return nil, "", "", "", "", "", err
	}
	dataPath := psDefaultDataPath(opts.DataDir, filepath.Join(filepath.Dir(outPath), "PolyStrata-data"))
	s1, st := 1, 4
	opts.Emitter.Emit("preflight", 0, nil, &s1, &st, nil, "checking prerequisites", true)
	return remote, localArchive, kind, checkedSHA, outPath, dataPath, nil
}

// PreparePolystrata implements `engine prepare-polystrata` (both full and `--engine-only` modes).
func PreparePolystrata(ctx context.Context, opts PolystrataPrepareOptions) (map[string]any, error) {
	if opts.EngineOnly {
		return PreparePolystrataEngineOnly(ctx, opts)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 3600 * time.Second
	}
	ggufResolved := ""
	var inputs []string
	if opts.GGUFPath != "" {
		ggufResolved = psDefaultDataPath(opts.GGUFPath, opts.GGUFPath)
		if psExistsLstat(ggufResolved) {
			inputs = []string{ggufResolved}
		}
	}
	remote, localArchive, kind, expectedSHA, outPath, dataPath, err := psResolvePrepareSetup(opts, inputs)
	if err != nil {
		return nil, err
	}
	pf, err := RunPolystrataPreflight(ctx, PolystrataPreflightOptions{
		OutDir: outPath, DataDir: dataPath, Family: opts.Family, ModelSize: opts.ModelSize,
		ContextSize: opts.ContextSize, Backend: opts.Backend, ModelSource: opts.ModelSource,
		GGUFPath: ggufResolved, ProxyOrigin: opts.ProxyOrigin, Timeout: timeout, Resume: opts.Resume,
		VenvPython: opts.Python, PlatformInfo: opts.PlatformInfo, MacOSVersion: opts.MacOSVersion,
		XcodeCLTCheck: opts.XcodeCLTCheck, LinuxVenvCheck: opts.LinuxVenvCheck, GPUProbe: opts.GPUProbe,
		BuildToolsCheck: opts.BuildToolsCheck, CPUFeaturesProbe: opts.CPUFeaturesProbe, DiskFreeFn: opts.DiskFreeFn, Env: opts.Env,
	})
	if err != nil {
		return nil, err
	}
	reusedRuntime, err := psAcquirePolystrataRuntimeTree(ctx, outPath, remote, localArchive, kind, expectedSHA, opts.Resume, timeout, opts.ProxyOrigin, opts.Client, opts.Emitter)
	if err != nil {
		return nil, err
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		return nil, diskErr(err)
	}
	s3, s4, st := 3, 4, 4
	detail := "creating Python environment"
	if pf.ReuseExistingVenv {
		detail = "reusing Python environment"
	}
	opts.Emitter.Emit("setup_engine", 0, nil, &s3, &st, nil, detail, true)
	reuseFlag := pf.ReuseExistingVenv
	venvPy, err := psEnsurePolystrataVenv(ctx, outPath, pf.Platform, timeout, opts.VenvCreatorFn, opts.Python, pf.VenvCreator, &reuseFlag, opts.ProxyOrigin, opts.Env, opts.LinuxVenvCheck)
	if err != nil {
		return nil, err
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	logPath := filepath.Join(outPath, SetupLogName)
	if _, err := psRunSetupProcess(ctx, psSetupRequest{
		root: outPath, venvPy: venvPy, dataDir: dataPath, logPath: logPath, mode: "text", system: pf.Platform,
		family: firstNonEmpty(pf.ResolvedFamily, opts.Family), model: firstNonEmpty(pf.ResolvedModel, opts.ModelSize),
		contextSize: opts.ContextSize, backend: opts.Backend, modelSource: opts.ModelSource, gguf: ggufResolved,
		proxyOrigin: opts.ProxyOrigin, env: opts.Env, timeout: timeout, emitter: opts.Emitter,
	}); err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, &s4, &st, nil, "verifying PolyStrata installation", true)
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	_, cfgs, instMap, err := psVerifyPolystrataInstallation(outPath, dataPath, pf.Platform, true, logPath)
	if err != nil {
		return nil, err
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	instPath, err := psWriteInstallationFile(filepath.Join(outPath, InstallationFileName), instMap, opts.Resume)
	if err != nil {
		return nil, err
	}
	pct := 100.0
	opts.Emitter.Emit("verifying", 0, nil, &s4, &st, &pct, "PolyStrata installation verified", true)
	var verVal, bkVal any
	if v := psReadBuildVersion(outPath, pf.Platform); v != "" {
		verVal = v
	}
	if b := psReadBuildBackend(outPath, pf.Platform); b != "" {
		bkVal = b
	}
	return map[string]any{
		"out": outPath, "data_dir": dataPath, "installation_path": instPath, "installation": instMap,
		"model_config_path": cfgs[0], "model_configs": cfgs, "log_path": logPath,
		"version": verVal, "backend": bkVal, "resumed": opts.Resume && reusedRuntime,
		"ready_to_run": true, "model_requests_sent": 0,
	}, nil
}
