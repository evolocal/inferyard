package provisioning

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func psEnvMap(override map[string]string) map[string]string {
	if override != nil {
		return override
	}
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

func psLookupEnv(env map[string]string, key, system string) (string, bool) {
	if v, ok := env[key]; ok {
		return v, true
	}
	if system == "Windows" {
		for k, v := range env {
			if strings.EqualFold(k, key) {
				return v, true
			}
		}
	}
	return "", false
}

func psSearchPath(env map[string]string, system string) string {
	if env != nil {
		if v, ok := psLookupEnv(env, "PATH", system); ok {
			return v
		}
	}
	return os.Getenv("PATH")
}

func psLookPathIn(name, searchPath, system string) string {
	if searchPath == "" || name == "" {
		return ""
	}
	exts := []string{""}
	if system == "Windows" && filepath.Ext(name) == "" {
		exts = []string{".exe", ".cmd", ".bat", ""}
	}
	for _, dir := range filepath.SplitList(searchPath) {
		if dir == "" {
			continue
		}
		for _, ext := range exts {
			cand := filepath.Join(dir, name+ext)
			if info, err := os.Stat(cand); err == nil && psFileExecutable(info, system) {
				if abs, aErr := filepath.Abs(cand); aErr == nil {
					return abs
				}
				return cand
			}
		}
	}
	return ""
}

func psPickVenvPython(venvDir, preferred, system string) string {
	type dirSpec struct {
		dir   string
		names []string
	}
	search := []dirSpec{{filepath.Join(venvDir, "bin"), []string{"python", "python3"}}}
	if system == "Windows" {
		search = []dirSpec{
			{filepath.Join(venvDir, "Scripts"), []string{"python.exe", "python"}},
			{venvDir, []string{"python.exe", "python"}},
		}
	}
	allowedParents := map[string]bool{}
	for _, s := range search {
		allowedParents[filepath.Clean(s.dir)] = true
	}
	var cands []string
	seen := map[string]bool{}
	add := func(p string) {
		if c := filepath.Clean(p); !seen[c] {
			seen[c] = true
			cands = append(cands, c)
		}
	}
	if preferred != "" && allowedParents[filepath.Clean(filepath.Dir(preferred))] {
		add(preferred)
	}
	for _, s := range search {
		for _, n := range s.names {
			add(filepath.Join(s.dir, n))
		}
	}
	for _, p := range cands {
		if info, err := os.Stat(p); err == nil && psFileExecutable(info, system) {
			return p
		}
	}
	return ""
}

// PolystrataCUDA13Wheels lists the pinned CUDA 13 Python runtime wheels for Linux/Windows CUDA engine-only installs.
var PolystrataCUDA13Wheels = []string{"nvidia-cublas==13.0.2.14", "nvidia-cuda-runtime==13.0.96"}

func psInstallVenvPackages(
	ctx context.Context, venvPy, reqFile string, extra []string,
	uvExe, proxyOrigin string, timeout time.Duration, envOverride map[string]string,
	pipInstaller func(string, string, []string) error,
) error {
	if reqFile == "" && len(extra) == 0 {
		return nil
	}
	if pipInstaller != nil {
		return pipInstaller(venvPy, reqFile, extra)
	}
	var cmd []string
	if uvExe != "" {
		cmd = []string{uvExe, "pip", "install", "--python", venvPy}
	} else {
		cmd = []string{venvPy, "-m", "pip", "install"}
	}
	if reqFile != "" {
		cmd = append(cmd, "-r", reqFile)
	}
	cmd = append(cmd, extra...)
	return psRunVenvSubprocess(ctx, cmd, proxyOrigin, envOverride, min(timeout, 600*time.Second), true)
}

type psEngineOnlyPlan struct {
	outPath, dataPath, prebuiltSHA string
	timeout                        time.Duration
	reusedRuntime                  bool
	pf                             *PolystrataPreflightResult
	opts                           PolystrataPrepareOptions
}

func (p *psEngineOnlyPlan) installPackages(ctx context.Context, venvPy, effBackend string) error {
	sys := p.pf.Platform
	reqFile := ""
	for _, cand := range []string{filepath.Join(p.outPath, "terminal", "requirements.txt"), filepath.Join(p.outPath, "requirements.txt")} {
		if psIsRegularNonSymlink(cand) {
			reqFile = cand
			break
		}
	}
	var extraWheels []string
	if (sys == "Linux" || sys == "Windows") && effBackend == "cuda" {
		extraWheels = PolystrataCUDA13Wheels
	}
	uvExe := ""
	if p.pf.VenvCreator != nil && p.pf.VenvCreator.Kind == "uv" {
		uvExe = p.pf.VenvCreator.Executable
	} else if p.pf.VenvCreator == nil || p.pf.VenvCreator.Explicit {
		uvExe = psFindUVExecutable(ctx, p.opts.Env, sys, true, true)
	}
	s3, st := 3, 4
	p.opts.Emitter.Emit("setup_engine", 0, nil, &s3, &st, nil, "installing runtime packages", true)
	return psInstallVenvPackages(ctx, venvPy, reqFile, extraWheels, uvExe, p.opts.ProxyOrigin, p.timeout, p.opts.Env, p.opts.PipInstallerFn)
}

func (p *psEngineOnlyPlan) finalize(ctx context.Context, effBackend string, commit func()) (map[string]any, error) {
	sys := p.pf.Platform
	resumed := p.opts.Resume && p.reusedRuntime
	s4, st := 4, 4
	p.opts.Emitter.Emit("verifying", 0, nil, &s4, &st, nil, "verifying PolyStrata engine", true)
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	binaries, _, instMap, err := psVerifyPolystrataInstallation(p.outPath, p.dataPath, sys, false, "")
	if err != nil {
		return nil, err
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	instTarget := filepath.Join(p.outPath, InstallationFileName)
	hadInst := psExistsLstat(instTarget)
	instPath, err := psWriteInstallationFile(instTarget, instMap, p.opts.Resume)
	if err != nil {
		return nil, err
	}
	if err := psContextErr(ctx); err != nil {
		if !hadInst {
			_ = os.Remove(instPath)
		}
		return nil, err
	}
	commit()
	pct := 100.0
	p.opts.Emitter.Emit("verifying", 0, nil, &s4, &st, &pct, "PolyStrata engine verified", true)
	var verVal, bkVal any
	if v := psReadBuildVersion(p.outPath, sys); v != "" {
		verVal = v
	}
	if b := firstNonEmpty(psReadBuildBackend(p.outPath, sys), effBackend); b != "" {
		bkVal = b
	}
	return map[string]any{
		"out": p.outPath, "data_dir": p.dataPath, "installation_path": instPath, "installation": instMap,
		"version": verVal, "backend": bkVal, "engine_only": true, "binaries": binaries,
		"resumed": resumed, "ready_to_run": true, "model_requests_sent": 0,
	}, nil
}

// PreparePolystrataEngineOnly installs/upgrades PolyStrata runtime, `.venv`, and prebuilt `strata-poly` without models.
func PreparePolystrataEngineOnly(ctx context.Context, opts PolystrataPrepareOptions) (map[string]any, error) {
	prebuiltSHA, err := ValidateSHA256(opts.PrebuiltExpectedSHA256)
	if err != nil {
		return nil, err
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 1800 * time.Second
	}
	remote, localArchive, kind, expectedSHA, outPath, dataPath, err := psResolvePrepareSetup(opts, nil)
	if err != nil {
		return nil, err
	}
	pf, err := RunPolystrataPreflight(ctx, PolystrataPreflightOptions{
		OutDir: outPath, DataDir: dataPath, EngineOnly: true, PrebuiltSource: opts.PrebuiltSource,
		Backend: opts.Backend, ProxyOrigin: opts.ProxyOrigin, Timeout: timeout, Resume: opts.Resume,
		VenvPython: opts.Python, PlatformInfo: opts.PlatformInfo, MacOSVersion: opts.MacOSVersion,
		LinuxVenvCheck: opts.LinuxVenvCheck, GPUProbe: opts.GPUProbe, DiskFreeFn: opts.DiskFreeFn, Env: opts.Env,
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
	plan := &psEngineOnlyPlan{
		outPath: outPath, dataPath: dataPath, prebuiltSHA: prebuiltSHA,
		timeout: timeout, reusedRuntime: reusedRuntime, pf: pf, opts: opts,
	}
	return plan.runSteps(ctx)
}

func (p *psEngineOnlyPlan) runSteps(ctx context.Context) (map[string]any, error) {
	sys, arch := p.pf.Platform, p.pf.Architecture
	s3, st := 3, 4
	venvDetail := "creating Python environment"
	if p.pf.ReuseExistingVenv {
		venvDetail = "reusing Python environment"
	}
	p.opts.Emitter.Emit("setup_engine", 0, nil, &s3, &st, nil, venvDetail, true)
	var venvBackup, pub *psStagedBackup
	var err error
	if p.opts.Resume && !p.pf.ReuseExistingVenv {
		if venvBackup, err = psStageDirBackup(filepath.Join(p.outPath, ".venv")); err != nil {
			return nil, err
		}
	}
	rollbackAll := func() {
		pub.rollback()
		venvBackup.rollback()
	}
	reuseFlag := p.pf.ReuseExistingVenv
	venvPy, err := psEnsurePolystrataVenv(ctx, p.outPath, sys, p.timeout, p.opts.VenvCreatorFn, p.opts.Python, p.pf.VenvCreator, &reuseFlag, p.opts.ProxyOrigin, p.opts.Env, p.opts.LinuxVenvCheck)
	if err != nil {
		rollbackAll()
		return nil, err
	}
	effBackend := p.opts.Backend
	if p.opts.PrebuiltSource != "" {
		pub, err = psInstallPrebuiltBinary(ctx, p.outPath, p.opts.PrebuiltSource, p.prebuiltSHA, sys, arch, p.opts.Backend, p.timeout, p.opts.ProxyOrigin, p.opts.Client, p.opts.Emitter)
		if err != nil {
			rollbackAll()
			return nil, err
		}
		if pub.backend != "" {
			effBackend = pub.backend
		}
	}
	if err := p.installPackages(ctx, venvPy, effBackend); err != nil {
		rollbackAll()
		return nil, err
	}
	if err := psContextErr(ctx); err != nil {
		rollbackAll()
		return nil, err
	}
	res, err := p.finalize(ctx, effBackend, func() {
		pub.commit()
		venvBackup.commit()
	})
	if err != nil {
		rollbackAll()
		return nil, err
	}
	return res, nil
}
