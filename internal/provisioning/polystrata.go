package provisioning

import (
	"context"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/supervisor/proctree"
)

const (
	PolystrataPinnedTag                = "v0.2.20-poly.5"
	PolystrataPinnedCommit             = "d62dfacbe185dfbb447e79c5fb1091ae189afc64"
	DefaultPolystrataSourceURL         = "https://github.com/simplexai-labs/PolyStrata/archive/d62dfacbe185dfbb447e79c5fb1091ae189afc64.tar.gz"
	DefaultPolystrataSourceBytes int64 = 50443059
	DefaultPolystrataSourceSHA256      = "7618eb62d56daec9b3d4d41155d5e5c1f90f0b3278616e3cc18a38d87c753dbf"
	PolystrataRuntimeReceiptDef        = "polystrata-runtime.v1"
	psMaxLogBytes                      = 16 * 1024 * 1024
)

var (
	psCUDA13Wheels       = []string{"nvidia-cublas==13.0.2.14", "nvidia-cuda-runtime==13.0.96"}
	psWinEngineBins      = map[string]bool{"strata-poly.exe": true, "strata.exe": true}
	psPosixEngineBins    = map[string]bool{"strata-poly": true, "strata": true}
	psPrebuiltExecs      = map[string]bool{"strata-poly.exe": true, "strata.exe": true, "strata-poly": true, "strata": true, "strata-vision": true, "strata-vision.exe": true}
	psSupportedPlatforms = map[string]bool{"Darwin/arm64": true, "Linux/x64": true, "Windows/x64": true}
	psValidBackends      = map[string]bool{"auto": true, "cuda": true, "hip": true, "metal": true}
	psValidModelSources  = map[string]bool{"auto": true, "huggingface": true, "modelscope": true}
	psURLEnvVars         = []string{"STRATA_ROCM_INDEX", "STRATA_PREBUILT_URL", "HF_ENDPOINT", "STRATA_MODELSCOPE_ENDPOINT"}
	psSlugRE             = regexp.MustCompile(`[^a-z0-9._-]+`)
	psVersionPartRE      = regexp.MustCompile(`\d+`)
)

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

type PolystrataModelAcquireOptions struct {
	InstallationPath, Family, ModelSize, DataDir string
	ContextSize                                  *int
	Backend, ModelSource, GGUFPath, ProxyOrigin  string
	Timeout                                      time.Duration
	Emitter                                      *ProgressEmitter
	PlatformInfo                                 *[2]string
	XcodeCLTCheck                                func() bool
	DiskFreeFn                                   func(string) (int64, error)
	Env                                          map[string]string
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func mustReadDir(dir string) []os.DirEntry { ents, _ := os.ReadDir(dir); return ents }

func psMakeBlocker(code, message, fixCmd string, extra map[string]any) map[string]any {
	b := map[string]any{"code": code, "message": message, "fix_command": nilIfEmpty(fixCmd)}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func psDiskBlocker(free, req int64, where string) map[string]any {
	return psMakeBlocker("polystrata_disk_insufficient", fmt.Sprintf("Insufficient disk space%s: %.1f GiB free, %.1f GiB required.", where, float64(free)/float64(platforms.GIB), float64(req)/float64(platforms.GIB)), "", map[string]any{"required_bytes": req, "free_bytes": free})
}

func psRaisePreflightBlockers(blockers []map[string]any) error {
	if len(blockers) == 0 {
		return nil
	}
	primary, _ := blockers[0]["code"].(string)
	return NewPrepError(primary, 2, map[string]any{"stage": "preflight", "failure_stage": "preflight", "failure_cause": primary, "blockers": blockers})
}

func psParseVer(raw string) []int {
	var out []int
	for _, p := range psVersionPartRE.FindAllString(strings.TrimSpace(raw), 3) {
		if n, err := strconv.Atoi(p); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func psNormalizePlatform(info *[2]string) (string, string) {
	if info == nil {
		p := NativePlatform()
		return p.System, p.Arch
	}
	arch := info[1]
	switch strings.ToLower(arch) {
	case "x86_64", "amd64", "x64":
		arch = "x64"
	case "aarch64", "arm64":
		arch = "arm64"
	}
	return info[0], arch
}

func psValidateCommonOpts(proxyOrigin, backend, modelSource string, ctxSize *int, timeout, defaultTO time.Duration) (time.Duration, error) {
	if proxyOrigin != "" {
		if _, err := ValidateProxyOrigin(proxyOrigin); err != nil {
			return 0, err
		}
	}
	if timeout == 0 {
		timeout = defaultTO
	}
	if timeout < 0 || (ctxSize != nil && (*ctxSize < 1 || *ctxSize > 524288)) ||
		(backend != "" && !psValidBackends[backend]) || (modelSource != "" && !psValidModelSources[modelSource]) {
		return 0, NewPrepError("invalid_input", 2, nil)
	}
	return timeout, nil
}

func psDiskFreeAndDev(p string, fn func(string) (int64, error)) (*int64, string) {
	anc := platforms.ExistingAncestor(p)
	if anc == "" {
		return nil, ""
	}
	if fn == nil {
		fn = platforms.DiskFreeBytes
	}
	var freePtr *int64
	if free, err := fn(anc); err == nil {
		freePtr = &free
	}
	if dev, _, _, _, ok := fileio.StatInodeMeta(anc); ok {
		return freePtr, strconv.FormatUint(dev, 10)
	}
	if runtime.GOOS == "windows" {
		if abs, err := filepath.Abs(anc); err == nil {
			return freePtr, strings.ToUpper(filepath.VolumeName(abs))
		}
	}
	return freePtr, ""
}

func psCheckEnvAndDataDir(env map[string]string, outDir, dataDir string, checkMismatch bool) []map[string]any {
	var blockers []map[string]any
	for _, k := range psURLEnvVars {
		if proctree.HasEmbeddedURLCredentials(env[k]) {
			blockers = append(blockers, psMakeBlocker("polystrata_credentialed_env_url", fmt.Sprintf("Environment variable %s contains embedded URL credentials.", k), "", nil))
			break
		}
	}
	if checkMismatch {
		destNorm, _ := evidence.ResolvePath(dataDir)
		for _, sub := range []string{"polystrata", "PolyStrata"} {
			if prev, _ := readStrictJSONMap(filepath.Join(outDir, ConfigDirName, sub, "settings.json"))["data_dir"].(string); strings.TrimSpace(prev) != "" {
				if exp, err := expandUserPath(strings.TrimSpace(prev)); err == nil {
					if prevNorm, err := evidence.ResolvePath(exp); err == nil && prevNorm != destNorm {
						return append(blockers, psMakeBlocker("polystrata_data_dir_mismatch", "Cannot change --data-dir when resuming an existing PolyStrata installation.", "", nil))
					}
				}
			}
		}
	}
	return blockers
}

func psMatchCatalogModel(family, model, system, backend string) map[string]any {
	if family == "" && model == "" {
		return nil
	}
	cat, _ := platforms.LoadStarterCatalog()
	fNorm, sNorm := strings.TrimSpace(family), strings.TrimSpace(model)
	var fallback, bySys map[string]any
	for _, e := range cat["polystrata_models"].([]map[string]any) {
		if (fNorm != "" && !strings.EqualFold(fmt.Sprint(e["family"]), fNorm)) || (sNorm != "" && !strings.EqualFold(fmt.Sprint(e["size"]), sNorm)) {
			continue
		}
		if fallback == nil {
			fallback = e
		}
		if pm, _ := e["platforms"].(map[string]any); system != "" && pm[system] != nil {
			if bySys == nil {
				bySys = e
			}
			if list, _ := pm[system].([]string); slices.Contains(list, backend) {
				return e
			}
		}
	}
	if bySys != nil {
		return bySys
	}
	return fallback
}

func psEstimateModelDiskBytes(system, backend, family, model, ggufPath string, resume bool, dataDir string, avx512 *bool) int64 {
	entry := psMatchCatalogModel(family, model, system, backend)
	if entry == nil {
		if ggufPath != "" {
			return platforms.GGUFWorkDiskBytes
		}
		return 24 * platforms.GIB
	}
	base := platforms.PolystrataModelDiskBytes(entry, system, ggufPath != "", avx512)
	if ggufPath != "" || !resume {
		return base
	}
	var already int64
	_ = filepath.WalkDir(filepath.Join(dataDir, "models"), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Type()&os.ModeSymlink == 0 {
			if low := strings.ToLower(d.Name()); strings.HasSuffix(low, ".part") || strings.HasSuffix(low, ".gguf") {
				if info, err := d.Info(); err == nil {
					already += info.Size()
				}
			}
		}
		return nil
	})
	return max(platforms.GGUFWorkDiskBytes, base-already)
}

func psValidateGGUF(ggufPath, system, family, model string) (string, string, []map[string]any) {
	info, err := os.Stat(ggufPath)
	if err != nil {
		return family, model, []map[string]any{psMakeBlocker("polystrata_gguf_path_missing", "The provided --gguf-path does not exist.", "", nil)}
	}
	files := map[string]bool{}
	if info.Mode().IsRegular() && strings.EqualFold(filepath.Ext(ggufPath), ".gguf") {
		files[strings.ToLower(filepath.Base(ggufPath))] = true
	} else if info.IsDir() {
		for _, e := range mustReadDir(ggufPath) {
			if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".gguf") {
				files[strings.ToLower(e.Name())] = true
			}
		}
	}
	if len(files) == 0 {
		return family, model, []map[string]any{psMakeBlocker("polystrata_gguf_path_invalid", "--gguf-path must be a .gguf file or directory containing .gguf files.", "", nil)}
	}
	if system != "Darwin" {
		return family, model, nil
	}
	fail := func(msg string) (string, string, []map[string]any) {
		return family, model, []map[string]any{psMakeBlocker("polystrata_gguf_unmatched_model", msg, "", nil)}
	}
	if family != "" && model != "" {
		if m := psMatchCatalogModel(family, model, "", ""); m != nil {
			if pm, _ := m["platforms"].(map[string]any); pm["Darwin"] == nil {
				return fail(fmt.Sprintf("Model %s/%s is not supported on macOS Metal.", family, model))
			}
			if gs, _ := m["gguf_sources"].(map[string]any); gs != nil {
				if exp, _ := gs["filename"].(string); exp != "" && !files[strings.ToLower(exp)] {
					return fail(fmt.Sprintf("Expected GGUF '%s' for %s/%s was not found at --gguf-path.", exp, family, model))
				}
			}
		}
		return family, model, nil
	}
	cat, _ := platforms.LoadStarterCatalog()
	var inferred [][2]string
	for _, e := range cat["polystrata_models"].([]map[string]any) {
		pm, _ := e["platforms"].(map[string]any)
		gs, _ := e["gguf_sources"].(map[string]any)
		exp, _ := gs["filename"].(string)
		f, s := fmt.Sprint(e["family"]), fmt.Sprint(e["size"])
		if pm["Darwin"] != nil && exp != "" && files[strings.ToLower(exp)] && (family == "" || strings.EqualFold(f, family)) && (model == "" || strings.EqualFold(s, model)) {
			inferred = append(inferred, [2]string{f, s})
		}
	}
	if len(inferred) == 1 {
		return inferred[0][0], inferred[0][1], nil
	}
	return fail("Could not uniquely match --gguf-path to a macOS PolyStrata model; specify --family and --model.")
}

func psHasXcodeCLT(ctx context.Context, override func() bool) bool {
	if override != nil {
		return override()
	}
	rc, out, ok := runProbeCmd(ctx, 10*time.Second, "xcode-select", "-p")
	return ok && rc == 0 && strings.TrimSpace(out) != "" && fileio.IsDir(strings.TrimSpace(out))
}

func psCheckGPUAndBuild(ctx context.Context, system, backend string, checkBuild bool, gpuProbe func(context.Context, string) map[string]any, buildCheck func(bool) []string) []map[string]any {
	if system != "Linux" && system != "Windows" {
		return nil
	}
	if gpuProbe == nil {
		gpuProbe = platforms.DetectGPUs
	}
	var nvidia, amd []map[string]any
	if res := gpuProbe(ctx, system); res != nil {
		var devs []map[string]any
		if raw, ok := res["devices"].([]map[string]any); ok {
			devs = raw
		} else if raw, ok := res["devices"].([]any); ok {
			for _, it := range raw {
				if d, ok := it.(map[string]any); ok {
					devs = append(devs, d)
				}
			}
		}
		for _, d := range devs {
			switch strings.ToLower(fmt.Sprint(d["vendor"])) {
			case "nvidia":
				nvidia = append(nvidia, d)
			case "amd":
				amd = append(amd, d)
			}
		}
	}
	switch {
	case backend == "cuda" && len(nvidia) == 0:
		return []map[string]any{psMakeBlocker("polystrata_nvidia_gpu_missing", "CUDA backend requested, but no NVIDIA GPU was detected.", "", nil)}
	case backend == "hip" && len(amd) == 0:
		return []map[string]any{psMakeBlocker("polystrata_amd_gpu_missing", "HIP backend requested, but no supported AMD GPU was detected.", "", nil)}
	case (backend == "" || backend == "auto") && len(nvidia) == 0 && len(amd) == 0:
		return []map[string]any{psMakeBlocker("polystrata_gpu_missing", "No supported NVIDIA or AMD GPU was detected for PolyStrata.", "", nil)}
	}
	var blockers []map[string]any
	usingCUDA := backend == "cuda" || (backend != "hip" && len(nvidia) > 0)
	if usingCUDA {
		maxMajor := -1
		for _, d := range nvidia {
			if v := psParseVer(fmt.Sprint(d["driver_version"])); len(v) > 0 {
				maxMajor = max(maxMajor, v[0])
			}
		}
		if maxMajor < 0 {
			blockers = append(blockers, psMakeBlocker("polystrata_nvidia_driver_unverified", "NVIDIA GPU driver version could not be verified.", "", nil))
		} else if maxMajor < 580 {
			blockers = append(blockers, psMakeBlocker("polystrata_nvidia_driver_too_old", fmt.Sprintf("NVIDIA driver %d is below the required 580+ for PolyStrata CUDA 13.", maxMajor), "", nil))
		}
	}
	if system == "Linux" && checkBuild {
		if buildCheck == nil {
			buildCheck = func(needNVCC bool) (miss []string) {
				if _, err := exec.LookPath("g++"); err != nil {
					miss = append(miss, "g++")
				}
				if needNVCC && !fileio.IsRegularFile("/usr/local/cuda/bin/nvcc") {
					if _, err := exec.LookPath("nvcc"); err != nil {
						miss = append(miss, "nvcc")
					}
				}
				return miss
			}
		}
		if missing := buildCheck(usingCUDA); len(missing) > 0 {
			fix := ""
			if slices.Contains(missing, "g++") {
				fix = "sudo apt install build-essential"
			}
			blockers = append(blockers, psMakeBlocker("polystrata_build_tools_missing", fmt.Sprintf("Missing Linux build tools: %s.", strings.Join(missing, ", ")), fix, nil))
		}
	}
	return blockers
}

func isCompatiblePolystrataBinary(binPath, system, arch string) bool {
	switch system {
	case "Darwin":
		want, ok := map[string]macho.Cpu{"arm64": macho.CpuArm64, "x64": macho.CpuAmd64}[arch]
		if f, err := macho.Open(binPath); err == nil {
			defer f.Close()
			return !ok || f.Cpu == want
		}
		if fat, err := macho.OpenFat(binPath); err == nil {
			defer fat.Close()
			return slices.ContainsFunc(fat.Arches, func(a macho.FatArch) bool { return !ok || a.Cpu == want })
		}
		return false
	case "Linux":
		f, err := elf.Open(binPath)
		if err != nil {
			return false
		}
		defer f.Close()
		want, ok := map[string]elf.Machine{"x64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[arch]
		return !ok || f.Machine == want
	case "Windows":
		f, err := pe.Open(binPath)
		if err != nil {
			return false
		}
		defer f.Close()
		want, ok := map[string]uint16{"x64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}[arch]
		return !ok || f.Machine == want
	}
	return true
}

func psResolveOutputPath(rawOut string, resume bool, inputs []string, mkdirParent, requireDirOnResume, classifyCause bool) (string, error) {
	exp, err := expandUserPath(rawOut)
	if rawOut == "" || err != nil {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	norm, outPath, err := resolveTargetDir(exp, mkdirParent)
	if err != nil && !mkdirParent {
		if abs, aErr := evidence.AbsolutePreserveLinks(exp); aErr == nil {
			if pRes, rErr := evidence.ResolvePath(filepath.Dir(abs)); rErr == nil && (!fileio.ExistsLstat(pRes) || fileio.IsDir(pRes)) {
				norm, outPath, err = abs, filepath.Join(pRes, filepath.Base(abs)), nil
			}
		}
	}
	if err != nil {
		cause := "io_error"
		if classifyCause {
			cause = classifyOSError(err)
		}
		return "", NewPrepError("io_error", 4, FailureDetails("preflight", cause))
	}
	if resume {
		if requireDirOnResume && fileio.ExistsLstat(outPath) && !isRegularDir(outPath) {
			return "", NewPrepError("output_exists", 2, nil)
		}
		return outPath, nil
	}
	if fileio.ExistsLstat(norm) || fileio.ExistsLstat(outPath) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	return outPath, checkInputsOutside(outPath, inputs)
}

func psHasExtractedFiles(outDir string) bool {
	has := func(d string) bool {
		return fileio.IsRegularNonSymlink(filepath.Join(d, "setup.py")) && fileio.IsRegularNonSymlink(filepath.Join(d, "serve", "server.py"))
	}
	return has(outDir) || (isRegularDir(filepath.Join(outDir, "terminal")) && has(filepath.Join(outDir, "terminal")))
}

func psReadBuildMeta(root, system string) (ver, backend string) {
	dirs := append(config.Q4LiteEngineDirs(root, system), filepath.Join(root, "terminal", "engine-poly"), filepath.Join(root, "engine-poly"), filepath.Join(root, "engine"), root)
	var m map[string]any
	for _, d := range dirs {
		for _, fn := range []string{"BUILD.json", "BUILD-poly.json", "BUILD-q36.json"} {
			if raw, err := os.ReadFile(filepath.Join(d, fn)); err == nil && len(raw) <= 64*1024 && json.Unmarshal(raw, &m) == nil && m != nil {
				for _, k := range []string{"version", "release", "tag", "commit"} {
					if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
						ver = strings.TrimSpace(s)
						break
					}
				}
				switch b := strings.ToLower(strings.TrimSpace(fmt.Sprint(m["backend"]))); b {
				case "rocm":
					backend = "hip"
				case "metal", "cuda", "hip", "cpu":
					backend = b
				}
				return ver, backend
			}
		}
	}
	return "", ""
}

func psRunVenvCmd(ctx context.Context, cmdArgs []string, proxyOrigin string, envOverride map[string]string, timeout time.Duration, includeTail bool) error {
	baseEnv := os.Environ()
	for k, v := range envOverride {
		baseEnv = append(baseEnv, k+"="+v)
	}
	runEnv, err := applySubprocessProxyEnv(baseEnv, proxyOrigin, "")
	if err != nil {
		return err
	}
	rc, stdout, stderr, runErr := runManagedCmd(ctx, cmdArgs, "", SanitizeInstallGitEnv(runEnv), timeout, nil, nil, true, true)
	if runErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		cause := classifyOSError(runErr)
		if errors.Is(runErr, context.DeadlineExceeded) {
			cause = "timeout"
		}
		return NewPrepError("polystrata_venv_failed", 2, FailureDetails("setup_engine", cause))
	}
	if rc != 0 {
		d := FailureDetails("setup_engine", "polystrata_venv_failed")
		if includeTail {
			if tail := sanitizePolystrataLogLine(strings.TrimSpace(firstNonEmpty(stderr, stdout))); tail != "" {
				d["detail"] = tail[max(0, len(tail)-300):]
			}
		}
		return NewPrepError("polystrata_venv_failed", 2, d)
	}
	return nil
}

func psInstallPrebuilt(ctx context.Context, outPath, prebuiltSource, expectedSHA, system, arch, reqBackend string, timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter) (string, error) {
	remote, localArchive, kind, err := managedResolveArchiveSource(prebuiltSource, DefaultPolystrataSourceURL, true)
	if err != nil {
		return "", err
	}
	parent := outPath
	if termDir := filepath.Join(outPath, "terminal"); isRegularDir(termDir) {
		parent = termDir
	}
	targetDir := filepath.Join(parent, "engine-poly")
	if fileio.ExistsLstat(targetDir) && !isRegularDir(targetDir) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	staging, err := os.MkdirTemp(parent, ".polystrata-prebuilt-")
	if err != nil {
		return "", diskErr(err)
	}
	defer os.RemoveAll(staging)
	archivePath, _, _, err := managedStageArchiveFile(ctx, staging, remote, localArchive, expectedSHA, timeout, proxyOrigin, client, emitter, "setup_engine", 3, 4, "downloading prebuilt strata-poly", "extracting prebuilt strata-poly", nil)
	if err != nil {
		return "", err
	}
	invalidErr, allowed := NewPrepError("polystrata_runtime_invalid", 2, FailureDetails("setup_engine", "polystrata_runtime_invalid")), psPosixEngineBins
	if system == "Windows" {
		allowed = psWinEngineBins
	}
	extracted := filepath.Join(staging, "extracted")
	if err := extractArchive(ctx, archivePath, extracted, kind, archiveExtractOpts{
		stripRoot: func(names []string) string { return stripSingleRootDir(names) },
		validate: func(files map[string]bool) error {
			for rel := range files {
				if path.Dir(rel) == "." && allowed[strings.ToLower(rel)] {
					return nil
				}
			}
			return invalidErr
		},
		forceExec: psPrebuiltExecs,
	}); err != nil {
		return "", err
	}
	if !slices.ContainsFunc(mustReadDir(extracted), func(e os.DirEntry) bool {
		p := filepath.Join(extracted, e.Name())
		return allowed[strings.ToLower(e.Name())] && fileio.IsRegularNonSymlink(p) && isCompatiblePolystrataBinary(p, system, arch)
	}) {
		return "", invalidErr
	}
	effBackend := reqBackend
	if effBackend != "metal" && effBackend != "cuda" && effBackend != "hip" {
		if _, effBackend = psReadBuildMeta(extracted, system); effBackend == "" {
			low := strings.ToLower(filepath.Base(archivePath))
			switch {
			case strings.Contains(low, "hip") || strings.Contains(low, "rocm"):
				effBackend = "hip"
			case strings.Contains(low, "cuda") || (system == "Windows" && strings.Contains(low, "strata-poly-windows")):
				effBackend = "cuda"
			case system == "Darwin" || strings.Contains(low, "macos"):
				effBackend = "metal"
			}
		}
	}
	if effBackend != "" {
		meta := readJSONMap(filepath.Join(extracted, "BUILD.json"), false)
		if meta == nil {
			meta = map[string]any{}
		}
		if v, _ := meta["backend"].(string); v == "" {
			meta["backend"] = effBackend
			if raw, err := marshalIndentedJSON(meta); err == nil {
				_ = os.WriteFile(filepath.Join(extracted, "BUILD.json"), raw, 0o644)
			}
		}
	}
	_ = SyncDirectory(extracted)
	_ = os.RemoveAll(targetDir)
	if err := os.Rename(extracted, targetDir); err != nil {
		return "", NewPrepError("io_error", 4, nil)
	}
	_ = SyncDirectory(parent)
	return effBackend, nil
}

func psValidModelConfigs(outDir, dataDir, system string) []string {
	dirs := []string{outDir, filepath.Join(outDir, "install"), firstNonEmpty(config.VersionedTerminal(outDir), filepath.Join(outDir, "terminal"))}
	if dataDir != "" && fileio.IsDir(dataDir) {
		dirs = append(dirs, dataDir, filepath.Join(dataDir, "models"))
		for _, e := range mustReadDir(filepath.Join(dataDir, "models")) {
			if e.IsDir() && e.Type()&os.ModeSymlink == 0 {
				dirs = append(dirs, filepath.Join(dataDir, "models", e.Name()))
			}
		}
	}
	type item struct {
		mtime int64
		path  string
	}
	seen, valid := map[string]bool{}, []item(nil)
	for _, d := range dirs {
		for _, e := range mustReadDir(d) {
			full := filepath.Join(d, e.Name())
			rawPath, err := evidence.ResolvePathStrict(full)
			if !strings.HasPrefix(e.Name(), "strata-") || !strings.HasSuffix(e.Name(), ".json") || err != nil || seen[rawPath] || !fileio.IsRegularFile(full) {
				continue
			}
			seen[rawPath] = true
			data := readStrictJSONMap(rawPath)
			exeRaw, _ := data["exe"].(string)
			if _, okArgs := data["args"].([]any); data == nil || strings.TrimSpace(exeRaw) == "" || !okArgs {
				continue
			}
			baseDir, exePath := outDir, exeRaw
			if cwd, _ := data["cwd"].(string); strings.TrimSpace(cwd) != "" {
				if baseDir = cwd; !filepath.IsAbs(cwd) {
					baseDir = filepath.Join(outDir, cwd)
				}
			}
			if !filepath.IsAbs(exeRaw) {
				exePath = filepath.Join(baseDir, exeRaw)
			}
			if info, err := os.Stat(exePath); err != nil || !isFileExecForSystem(info, system) {
				continue
			}
			if asset, _, _, _, iErr := config.InspectPolystrataPayload(data, []string{outDir, filepath.Dir(rawPath), dataDir}, true); iErr != nil || asset == "" {
				continue
			} else if strings.EqualFold(filepath.Ext(asset), ".gguf") && fileio.IsRegularFile(asset) {
				if meta, err := config.ReadGGUFMetadata(asset); err != nil || !config.PolystrataSupportedGGUFArchs[fmt.Sprint(meta["general.architecture"])] {
					continue
				}
			}
			var mt int64
			if fi, err := os.Stat(rawPath); err == nil {
				mt = fi.ModTime().UnixNano()
			}
			valid = append(valid, item{mt, rawPath})
		}
	}
	sort.Slice(valid, func(i, j int) bool {
		return valid[i].mtime > valid[j].mtime || (valid[i].mtime == valid[j].mtime && valid[i].path < valid[j].path)
	})
	out := make([]string, len(valid))
	for i, v := range valid {
		out[i] = v.path
	}
	return out
}

func psBuildInstallation(executable, workingDir, dataDir string) (map[string]any, error) {
	cwdRes, err := evidence.ResolvePathStrict(workingDir)
	if err != nil || !fileio.IsDir(cwdRes) {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	dirs := []string{
		filepath.Join(cwdRes, "serve"), filepath.Join(cwdRes, "terminal", "serve"), filepath.Join(cwdRes, "terminal", "tools"),
		filepath.Join(cwdRes, "terminal", "engine-poly"), filepath.Join(cwdRes, "terminal", "engine"), filepath.Join(cwdRes, "terminal", "engine-cuda12"),
		filepath.Join(cwdRes, "engine", "build-metal"), filepath.Join(cwdRes, "engine-poly"), filepath.Join(cwdRes, "build-metal"),
		filepath.Join(cwdRes, "engine", "build-vision"), filepath.Join(cwdRes, "build-vision"),
	}
	for _, vc := range []string{filepath.Dir(filepath.Dir(executable)), filepath.Join(cwdRes, ".venv"), filepath.Join(cwdRes, "terminal", ".venv")} {
		if executable != "" && fileio.IsRegularFile(filepath.Join(vc, "pyvenv.cfg")) {
			dirs = append(dirs, vc)
			break
		}
	}
	if !fileio.IsRegularFile(filepath.Join(cwdRes, "engine", "CMakeLists.txt")) {
		dirs = append(dirs, filepath.Join(cwdRes, "engine"))
	}
	return buildRuntimeInstallation("polystrata", executable, workingDir, dataDir, dirs)
}

func psReplaceNoProxyEnv(env []string, value string) []string {
	out := make([]string, 0, len(env)+2)
	for _, e := range env {
		if k, _, ok := strings.Cut(e, "="); !ok || !strings.EqualFold(k, "no_proxy") {
			out = append(out, e)
		}
	}
	return append(out, "NO_PROXY="+value, "no_proxy="+value)
}

func psBuildSetupEnv(root, modelSource, proxyOrigin string, isJSONL bool, env map[string]string) ([]string, error) {
	cfgDir := filepath.Join(root, ConfigDirName)
	if fileio.ExistsLstat(cfgDir) && !isRegularDir(cfgDir) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return nil, diskErr(err)
	}
	envMap := map[string]string{"PYTHONUNBUFFERED": "1", "PYTHONUTF8": "1"}
	for k, v := range psEnvMap(env) {
		envMap[k] = v
	}
	if runtime.GOOS == "windows" {
		envMap["APPDATA"] = cfgDir
	} else {
		envMap["XDG_CONFIG_HOME"] = cfgDir
	}
	if modelSource != "" {
		envMap["STRATA_SOURCE"] = modelSource
	}
	lookupCI := func(k string) string { v, _ := psLookupEnv(envMap, k, "Windows"); return v }
	effSrc, hfRaw := strings.ToLower(strings.TrimSpace(lookupCI("STRATA_SOURCE"))), strings.TrimSpace(lookupCI("HF_ENDPOINT"))
	effHF := normalizeHFEndpoint(hfRaw)
	if hfRaw != "" && IsHFMirrorHost(hfRaw) {
		ScrubHFCredentialEnv(envMap)
	}
	isHFMirror := effSrc != "modelscope" && effSrc != "ms" && hfRaw != "" && !isHFOriginHost(endpointHostname(effHF))
	if isHFMirror && strings.TrimSpace(lookupCI("HF_HUB_DISABLE_XET")) == "" {
		envMap["HF_HUB_DISABLE_XET"] = "1"
	}
	baseEnv := make([]string, 0, len(envMap))
	for k, v := range envMap {
		baseEnv = append(baseEnv, k+"="+v)
	}
	if isHFMirror && isJSONL {
		return psReplaceNoProxyEnv(stripSubprocessProxyEnv(baseEnv), "*"), nil
	}
	runEnv, err := applySubprocessProxyEnv(baseEnv, proxyOrigin, "")
	if err != nil {
		return nil, err
	}
	if isHFMirror {
		h := endpointHostname(effHF)
		return psReplaceNoProxyEnv(runEnv, mergeNoProxy(lookupCI("NO_PROXY"), lookupCI("no_proxy"), h, "."+h, HFMirrorHost, "."+HFMirrorHost, "hf.co", ".hf.co", "huggingface.co", ".huggingface.co")), nil
	}
	if proxyOrigin != "" && strings.EqualFold(strings.TrimSpace(modelSource), "modelscope") {
		return psReplaceNoProxyEnv(runEnv, mergeNoProxy(lookupCI("NO_PROXY"), lookupCI("no_proxy"), "modelscope.cn", ".modelscope.cn")), nil
	}
	return runEnv, nil
}

func psRunSetup(ctx context.Context, root, venvPy, dataDir, logPath, mode, system, family, model, backend, modelSource, gguf string, ctxSize *int, proxyOrigin string, env map[string]string, timeout time.Duration, emitter *ProgressEmitter) (string, error) {
	cmdArgs := []string{venvPy, "-u", firstNonEmpty(config.ResolvePolystrataSetupScript(root), filepath.Join(root, "setup.py")), "--yes", "--no-start", "--data-dir", dataDir}
	for _, pair := range [][2]string{{"--family", family}, {"--model", model}, {"--source", modelSource}} {
		if pair[1] != "" {
			cmdArgs = append(cmdArgs, pair[0], pair[1])
		}
	}
	if ctxSize != nil {
		cmdArgs = append(cmdArgs, "--context", strconv.Itoa(*ctxSize))
	}
	if (backend == "cuda" || backend == "hip") && system != "Darwin" {
		cmdArgs = append(cmdArgs, "--backend", backend)
	}
	if gguf != "" {
		if system == "Darwin" {
			dir := gguf
			if !fileio.IsDir(gguf) {
				dir = filepath.Dir(gguf)
			}
			cmdArgs = append(cmdArgs, "--gguf-dir", dir, "--no-download-models")
		} else {
			cmdArgs = append(cmdArgs, "--custom-gguf", gguf)
		}
	}
	isJSONL := mode == "jsonl"
	if isJSONL && system != "Darwin" {
		cmdArgs = append(cmdArgs, "--output", "jsonl")
	}
	runEnv, err := psBuildSetupEnv(root, modelSource, proxyOrigin, isJSONL, env)
	if err != nil {
		return "", err
	}
	if fileio.ExistsLstat(logPath) && (fileio.IsLinkedPath(logPath) || fileio.IsDir(logPath)) {
		return "", NewPrepError("output_exists", 2, nil)
	}
	stage, step, stepTotal, initDetail := "setup_engine", 3, 4, "running PolyStrata setup.py"
	if isJSONL {
		stage, step, stepTotal, initDetail = "downloading_model", 2, 3, fmt.Sprintf("acquiring PolyStrata model %s/%s", family, model)
	}
	curStep := &step
	emitter.Emit(stage, 0, nil, curStep, &stepTotal, nil, initDetail, true)
	mkErr := func(reason, cause string, code int, extra map[string]any) *PreparationError {
		d := FailureDetails(stage, cause)
		for k, v := range extra {
			d[k] = v
		}
		if logPath != "" {
			d["log_path"] = logPath
		}
		return NewPrepError(reason, code, d)
	}
	if ctx != nil && ctx.Err() != nil {
		return "", mkErr("polystrata_setup_cancelled", "cancelled", 130, nil)
	}
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", diskErr(err)
	}
	defer logFile.Close()
	logWritten := 0
	writeLog := func(text string) string {
		cleaned := sanitizePolystrataLogLine(text)
		if cleaned != "" && logWritten+len(cleaned)+1 <= psMaxLogBytes {
			_, _ = logFile.WriteString(cleaned + "\n")
			logWritten += len(cleaned) + 1
		}
		return cleaned
	}
	var lastErr, lastStderr, reportedCfg string
	var lastErrMeta map[string]any
	var lineMu sync.Mutex
	outW := &LineSplitWriter{mu: &lineMu, fn: func(raw string) {
		if !isJSONL {
			stage, curStep = parsePolystrataSetupLine(writeLog(raw), stage, curStep, emitter)
			return
		}
		p := parsePolystrataSetupJSONLLine(raw, stage, curStep, emitter, 3)
		stage, curStep = p.Stage, p.Step
		if p.RunConfig != "" {
			reportedCfg = p.RunConfig
		}
		if p.ErrorDetail != "" {
			lastErr, lastErrMeta = sanitizePolystrataLogLine(p.ErrorDetail), p.ErrorMeta
			writeLog("[error] " + lastErr)
		} else if !p.Matched {
			stage, curStep = parsePolystrataSetupLine(writeLog(raw), stage, curStep, emitter)
		}
	}}
	errW := outW
	if isJSONL {
		errW = &LineSplitWriter{mu: &lineMu, fn: func(raw string) {
			if cleaned := writeLog(raw); cleaned != "" {
				lastStderr = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cleaned), "[X]"))
			}
		}}
	}
	if timeout <= 0 {
		timeout = 3600 * time.Second
	}
	rc, _, _, runErr := runManagedCmd(ctx, cmdArgs, root, runEnv, timeout, outW, errW, false, true)
	outW.Flush()
	if errW != outW {
		errW.Flush()
	}
	if runErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return "", mkErr("polystrata_setup_cancelled", "cancelled", 130, nil)
		}
		if errors.Is(runErr, context.DeadlineExceeded) {
			return "", mkErr("polystrata_setup_timeout", "timeout", 2, nil)
		}
		return "", NewPrepError("polystrata_setup_failed", 2, FailureDetails(stage, classifyOSError(runErr)))
	}
	if rc != 0 {
		extra := map[string]any{"exit_code": rc}
		if isJSONL {
			if msg := firstNonEmpty(lastErr, lastStderr); msg != "" {
				extra["detail"] = msg[:min(len(msg), 300)]
			}
			for k, v := range lastErrMeta {
				if s, ok := v.(string); ok {
					extra[k] = sanitizePolystrataLogLine(s)
				} else {
					extra[k] = v
				}
			}
		}
		return "", mkErr("polystrata_setup_failed", "polystrata_setup_failed", 2, extra)
	}
	return reportedCfg, nil
}

func psPreflightPrepare(ctx context.Context, opts PolystrataPrepareOptions, outPath, dataPath, ggufResolved, sys, arch string) (string, string, bool, *psVenvCreator, error) {
	resFam, resMod, platKey := opts.Family, opts.ModelSize, sys+"/"+arch
	var blockers []map[string]any
	if !psSupportedPlatforms[platKey] {
		blockers = append(blockers, psMakeBlocker("polystrata_platform_unsupported", fmt.Sprintf("PolyStrata does not support %s/%s.", sys, arch), "", nil))
	} else if opts.Backend != "" && opts.Backend != "auto" && ((sys == "Darwin") != (opts.Backend == "metal")) {
		blockers = append(blockers, psMakeBlocker("polystrata_backend_unsupported", fmt.Sprintf("Backend '%s' is not supported on %s.", opts.Backend, sys), "", nil))
	}
	blockers = append(blockers, psCheckEnvAndDataDir(psEnvMap(opts.Env), outPath, dataPath, !opts.EngineOnly)...)
	if !opts.EngineOnly && ggufResolved != "" {
		var gb []map[string]any
		resFam, resMod, gb = psValidateGGUF(ggufResolved, sys, resFam, resMod)
		blockers = append(blockers, gb...)
	}
	if sys == "Darwin" && arch == "arm64" {
		rawVer := ""
		if opts.MacOSVersion != nil {
			rawVer = *opts.MacOSVersion
		} else if runtime.GOOS == "darwin" {
			if rc, out, ok := runProbeCmd(ctx, 5*time.Second, "sw_vers", "-productVersion"); ok && rc == 0 {
				rawVer = strings.TrimSpace(out)
			}
		}
		if pv := psParseVer(rawVer); len(pv) == 0 || pv[0] < 15 {
			blockers = append(blockers, psMakeBlocker("polystrata_macos_too_old", "macOS 15.0 or newer is required for PolyStrata Metal.", "", nil))
		}
		if !opts.EngineOnly && !psHasXcodeCLT(ctx, opts.XcodeCLTCheck) {
			blockers = append(blockers, psMakeBlocker("polystrata_xcode_clt_missing", "Xcode Command Line Tools are required on macOS.", "xcode-select --install", nil))
		}
	}
	if opts.EngineOnly && opts.PrebuiltSource == "" && !(opts.Resume && fileio.IsDir(outPath) && len(config.FindPolystrataOnlyEngineBinaries(outPath, sys, "")) > 0) {
		blockers = append(blockers, psMakeBlocker("local_engine_polystrata_engine_missing", "Engine-only PolyStrata setup requires --prebuilt-source.", "", nil))
	}
	reuseVenv := false
	if opts.Resume && opts.Python == "" && isRegularDir(outPath) && (opts.EngineOnly || fileio.IsRegularFile(filepath.Join(outPath, RuntimeReceiptName))) &&
		fileio.IsRegularFile(filepath.Join(outPath, ".venv", "pyvenv.cfg")) && !fileio.IsLinkedPath(filepath.Join(outPath, ".venv")) {
		if exPy := pickVenvPython(filepath.Join(outPath, ".venv"), "", sys); exPy != "" {
			if v, _, ok := probePythonInterpreter(ctx, exPy, sys); ok && isSupportedPolystrataPython(v) {
				reuseVenv = true
			}
		}
	}
	var creator *psVenvCreator
	if psSupportedPlatforms[platKey] && !reuseVenv {
		var pyB []map[string]any
		creator, pyB = resolvePolystrataVenvCreator(ctx, psPythonOpts{sys, opts.Python, opts.Env, opts.LinuxVenvCheck, nil})
		blockers = append(blockers, pyB...)
	}
	blockers = append(blockers, psCheckGPUAndBuild(ctx, sys, opts.Backend, !opts.EngineOnly, opts.GPUProbe, opts.BuildToolsCheck)...)
	rtNeed := platforms.DefaultRuntimeDiskBytes
	if opts.Resume && fileio.IsRegularFile(filepath.Join(outPath, RuntimeReceiptName)) && psHasExtractedFiles(outPath) {
		rtNeed = platforms.ResumeRuntimeDiskBytes
	}
	outFree, outDev := psDiskFreeAndDev(outPath, opts.DiskFreeFn)
	if opts.EngineOnly {
		if outFree != nil && *outFree < rtNeed {
			blockers = append(blockers, psDiskBlocker(*outFree, rtNeed, ""))
		}
	} else {
		var avx512 *bool
		if sys == "Linux" || sys == "Windows" {
			probe := opts.CPUFeaturesProbe
			if probe == nil {
				probe = platforms.CPUFeaturesSnapshot
			}
			if feats, _, _ := probe(sys); feats != nil {
				if b, ok := feats["avx512"].(bool); ok {
					avx512 = &b
				}
			}
		}
		modNeed := psEstimateModelDiskBytes(sys, opts.Backend, resFam, resMod, ggufResolved, opts.Resume, dataPath, avx512)
		dataFree, dataDev := psDiskFreeAndDev(dataPath, opts.DiskFreeFn)
		if outFree != nil && dataFree != nil && outDev != "" && outDev == dataDev {
			if comb := rtNeed + modNeed; *outFree < comb {
				blockers = append(blockers, psDiskBlocker(*outFree, comb, ""))
			}
		} else {
			if outFree != nil && *outFree < rtNeed {
				blockers = append(blockers, psDiskBlocker(*outFree, rtNeed, " at --out"))
			}
			if dataFree != nil && *dataFree < modNeed {
				blockers = append(blockers, psDiskBlocker(*dataFree, modNeed, " at --data-dir"))
			}
		}
	}
	return resFam, resMod, reuseVenv, creator, psRaisePreflightBlockers(blockers)
}

func PreparePolystrata(ctx context.Context, opts PolystrataPrepareOptions) (map[string]any, error) {
	if err := proctree.ContextErr(ctx); err != nil {
		return nil, err
	}
	prebuiltSHA, err := validateSHA256(opts.PrebuiltExpectedSHA256)
	if opts.EngineOnly && err != nil {
		return nil, err
	}
	defaultTO := 3600 * time.Second
	if opts.EngineOnly {
		defaultTO = 1800 * time.Second
	}
	timeout, err := psValidateCommonOpts(opts.ProxyOrigin, opts.Backend, opts.ModelSource, opts.ContextSize, opts.Timeout, defaultTO)
	if err != nil {
		return nil, err
	}
	ggufResolved, inputs := "", []string(nil)
	if !opts.EngineOnly && opts.GGUFPath != "" {
		if ggufResolved = managedDefaultDataPath(opts.GGUFPath, opts.GGUFPath); fileio.ExistsLstat(ggufResolved) {
			inputs = []string{ggufResolved}
		}
	}
	remote, localArchive, kind, err := managedResolveArchiveSource(opts.Source, DefaultPolystrataSourceURL, true)
	if err != nil {
		return nil, err
	}
	sha, err := validateSHA256(opts.ExpectedSHA256)
	if err != nil {
		return nil, err
	}
	if remote != nil && remote.URL == DefaultPolystrataSourceURL {
		if sha != "" && sha != DefaultPolystrataSourceSHA256 {
			return nil, NewPrepError("engine_checksum_mismatch", 2, FailureDetails("verify", "engine_checksum_mismatch"))
		}
		sha = DefaultPolystrataSourceSHA256
	}
	outPath, err := psResolveOutputPath(opts.OutDir, opts.Resume, inputs, false, opts.EngineOnly, true)
	if err != nil {
		return nil, err
	}
	dataPath := managedDefaultDataPath(opts.DataDir, filepath.Join(filepath.Dir(outPath), "PolyStrata-data"))
	if fileio.ExistsLstat(dataPath) && !isRegularDir(dataPath) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	opts.Emitter.Emit("preflight", 0, nil, ptr(1), ptr(4), nil, "checking prerequisites", true)
	sys, arch := psNormalizePlatform(opts.PlatformInfo)
	resFam, resMod, reuseVenv, creator, err := psPreflightPrepare(ctx, opts, outPath, dataPath, ggufResolved, sys, arch)
	if err != nil {
		return nil, err
	}
	sourceID := "local:" + localArchive
	if remote != nil {
		sourceID = remote.URL
	}
	reusedRuntime, archiveDigest, _, err := stageManagedRuntimeArchive(ctx, managedRuntimeStageOpts{
		outDir: outPath, extractDir: outPath, receiptDef: PolystrataRuntimeReceiptDef, sourceID: sourceID,
		remote: remote, localArchive: localArchive, kind: kind, expectedSHA: sha, resume: opts.Resume, resumePartInOut: true, strictReuse: true,
		timeout: timeout, proxyOrigin: opts.ProxyOrigin, client: opts.Client, emitter: opts.Emitter,
		dlDetail: "downloading PolyStrata runtime", unpackDetail: "extracting PolyStrata runtime",
		receiptReady: func(map[string]any) bool { return psHasExtractedFiles(outPath) },
		extractOpts: archiveExtractOpts{
			stripRoot:  func(names []string) string { return stripSingleRootDir(names, "setup.py", "terminal/setup.py") },
			isReserved: func(n string) bool { return managedReservedNames[strings.ToLower(n)] },
			validate: func(e map[string]bool) error {
				if (e["setup.py"] && e["serve/server.py"]) || (e["terminal/setup.py"] && e["terminal/serve/server.py"]) {
					return nil
				}
				return NewPrepError("polystrata_runtime_invalid", 2, nil)
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if !reusedRuntime {
		if raw, rErr := marshalIndentedJSON(map[string]any{"definition": PolystrataRuntimeReceiptDef, "source": sourceID, "archive_sha256": archiveDigest}); rErr != nil || os.WriteFile(filepath.Join(outPath, RuntimeReceiptName), raw, 0o600) != nil {
			return nil, diskErr(rErr)
		}
	}
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		return nil, diskErr(err)
	}
	detail := "creating Python environment"
	if reuseVenv {
		detail = "reusing Python environment"
	}
	opts.Emitter.Emit("setup_engine", 0, nil, ptr(3), ptr(4), nil, detail, true)

	venvDir, venvPy := filepath.Join(outPath, ".venv"), ""
	if fileio.ExistsLstat(venvDir) && fileio.IsLinkedPath(venvDir) {
		return nil, NewPrepError("polystrata_venv_invalid", 2, nil)
	}
	if fileio.IsRegularFile(filepath.Join(venvDir, "pyvenv.cfg")) && (opts.VenvCreatorFn != nil || reuseVenv) {
		venvPy = pickVenvPython(venvDir, "", sys)
	}
	if venvPy == "" {
		if opts.VenvCreatorFn != nil {
			if venvPy, err = opts.VenvCreatorFn(outPath); err != nil {
				return nil, err
			}
		} else {
			_ = os.RemoveAll(venvDir)
			if creator == nil {
				return nil, NewPrepError("polystrata_python_unsupported", 2, FailureDetails("setup_engine", "polystrata_python_unsupported"))
			}
			if err := psRunVenvCmd(ctx, creator.buildVenvCommand(venvDir), opts.ProxyOrigin, opts.Env, min(timeout, 300*time.Second), false); err != nil {
				return nil, err
			}
			if venvPy = pickVenvPython(venvDir, "", sys); venvPy == "" {
				return nil, NewPrepError("polystrata_venv_missing", 2, nil)
			}
		}
	}

	effBackend, logPath := opts.Backend, ""
	if opts.EngineOnly {
		if opts.PrebuiltSource != "" {
			if pb, err := psInstallPrebuilt(ctx, outPath, opts.PrebuiltSource, prebuiltSHA, sys, arch, opts.Backend, timeout, opts.ProxyOrigin, opts.Client, opts.Emitter); err != nil {
				return nil, err
			} else {
				effBackend = firstNonEmpty(pb, effBackend)
			}
		}
		reqFile := ""
		for _, c := range []string{filepath.Join(outPath, "terminal", "requirements.txt"), filepath.Join(outPath, "requirements.txt")} {
			if fileio.IsRegularNonSymlink(c) {
				reqFile = c
				break
			}
		}
		var extraWheels []string
		if (sys == "Linux" || sys == "Windows") && effBackend == "cuda" {
			extraWheels = psCUDA13Wheels
		}
		opts.Emitter.Emit("setup_engine", 0, nil, ptr(3), ptr(4), nil, "installing runtime packages", true)
		if reqFile != "" || len(extraWheels) > 0 {
			if opts.PipInstallerFn != nil {
				if err := opts.PipInstallerFn(venvPy, reqFile, extraWheels); err != nil {
					return nil, err
				}
			} else {
				uvExe := ""
				if creator != nil && creator.kind == "uv" {
					uvExe = creator.executable
				} else if creator == nil || creator.explicit {
					uvExe = findUVExecutable(ctx, opts.Env, sys, false, true)
				}
				cmd := []string{venvPy, "-m", "pip", "install"}
				if uvExe != "" {
					cmd = []string{uvExe, "pip", "install", "--python", venvPy}
				}
				if reqFile != "" {
					cmd = append(cmd, "-r", reqFile)
				}
				if err := psRunVenvCmd(ctx, append(cmd, extraWheels...), opts.ProxyOrigin, opts.Env, min(timeout, 600*time.Second), true); err != nil {
					return nil, err
				}
			}
		}
	} else {
		logPath = filepath.Join(outPath, SetupLogName)
		if _, err := psRunSetup(ctx, outPath, venvPy, dataPath, logPath, "text", sys, firstNonEmpty(resFam, opts.Family), firstNonEmpty(resMod, opts.ModelSize), opts.Backend, opts.ModelSource, ggufResolved, opts.ContextSize, opts.ProxyOrigin, opts.Env, timeout, opts.Emitter); err != nil {
			return nil, err
		}
	}

	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), nil, "verifying PolyStrata installation", true)
	mkVErr := func(reason string) error {
		d := FailureDetails("verifying", reason)
		if logPath != "" {
			d["log_path"] = logPath
		}
		return NewPrepError(reason, 2, d)
	}
	vp := pickVenvPython(venvDir, "", sys)
	if vp == "" {
		return nil, mkVErr("polystrata_venv_missing")
	}
	binaries, err := config.ValidatePolystrataOnlyLayout(outPath, vp, sys)
	if err != nil {
		return nil, mkVErr(err.Error())
	}
	var cfgs []string
	if !opts.EngineOnly {
		if cfgs = psValidModelConfigs(outPath, dataPath, sys); len(cfgs) == 0 {
			return nil, mkVErr("polystrata_config_missing")
		}
	}
	dd := ""
	if fileio.IsDir(dataPath) {
		dd = dataPath
	}
	instMap, err := psBuildInstallation(vp, outPath, dd)
	if err != nil {
		return nil, mkVErr(err.Error())
	}
	instPath, err := managedWriteInstallationFile(filepath.Join(outPath, InstallationFileName), instMap, opts.Resume)
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), ptr(100.0), "PolyStrata installation verified", true)
	v, b := psReadBuildMeta(outPath, sys)
	res := map[string]any{
		"out": outPath, "data_dir": dataPath, "installation_path": instPath, "installation": instMap,
		"version": nilIfEmpty(v), "backend": nilIfEmpty(b), "resumed": opts.Resume && reusedRuntime, "ready_to_run": true, "model_requests_sent": 0,
	}
	if opts.EngineOnly {
		res["backend"], res["engine_only"], res["binaries"] = nilIfEmpty(firstNonEmpty(b, effBackend)), true, binaries
	} else {
		res["model_config_path"], res["model_configs"], res["log_path"] = cfgs[0], cfgs, logPath
	}
	return res, nil
}

func AcquirePolystrataModel(ctx context.Context, opts PolystrataModelAcquireOptions) (map[string]any, error) {
	timeout, err := psValidateCommonOpts(opts.ProxyOrigin, opts.Backend, opts.ModelSource, opts.ContextSize, opts.Timeout, 3600*time.Second)
	if err != nil {
		return nil, err
	}
	fam, mod := strings.TrimSpace(opts.Family), strings.TrimSpace(opts.ModelSize)
	if fam == "" || mod == "" || strings.ContainsAny(fam+mod, "\x00\r\n") {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	sys, _ := psNormalizePlatform(opts.PlatformInfo)
	instPath := managedDefaultDataPath(opts.InstallationPath, opts.InstallationPath)
	mkErr := func(reason, stage, logPath string) *PreparationError {
		d := FailureDetails(stage, reason)
		if logPath != "" {
			d["log_path"] = logPath
		}
		return NewPrepError(reason, 2, d)
	}
	doc := readStrictJSONMap(instPath)
	if doc == nil {
		return nil, mkErr("local_engine_installation_unreadable", "preflight", "")
	}
	if doc["family"] != "polystrata" {
		return nil, mkErr("local_engine_installation_rejected", "preflight", "")
	}
	wdRaw, _ := doc["working_directory"].(string)
	instRoot := managedDefaultDataPath(strings.TrimSpace(wdRaw), strings.TrimSpace(wdRaw))
	if strings.TrimSpace(wdRaw) == "" || !isRegularDir(instRoot) {
		return nil, NewPrepError("local_engine_cwd_invalid", 2, nil)
	}
	if instRoot, err = evidence.ResolvePathStrict(instRoot); err != nil {
		return nil, NewPrepError("local_engine_cwd_invalid", 2, nil)
	}
	if config.ResolvePolystrataSetupScript(instRoot) == "" {
		return nil, NewPrepError("local_engine_polystrata_layout_invalid", 2, nil)
	}
	pref, _ := doc["executable"].(string)
	venvPy := pickVenvPython(filepath.Join(instRoot, ".venv"), strings.TrimSpace(pref), sys)
	if venvPy == "" && strings.TrimSpace(pref) != "" && fileio.IsRegularNonSymlink(strings.TrimSpace(pref)) {
		venvPy, _ = evidence.ResolvePathStrict(strings.TrimSpace(pref))
	}
	if venvPy == "" {
		return nil, NewPrepError("polystrata_venv_missing", 2, nil)
	}
	docData, _ := doc["data_dir"].(string)
	dataPath := managedDefaultDataPath(strings.TrimSpace(firstNonEmpty(opts.DataDir, docData)), filepath.Join(filepath.Dir(instRoot), "PolyStrata-data"))
	if fileio.ExistsLstat(dataPath) && !isRegularDir(dataPath) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	opts.Emitter.Emit("preflight", 0, nil, ptr(1), ptr(3), nil, "checking prerequisites", true)
	blockers := psCheckEnvAndDataDir(psEnvMap(opts.Env), instRoot, dataPath, true)
	if sys == "Darwin" {
		isPack := strings.EqualFold(fam, "qwen") || strings.EqualFold(fam, "coder")
		if m := psMatchCatalogModel(fam, mod, sys, opts.Backend); m != nil {
			isPack = m["model_format"] == "strata_pack"
		}
		if isPack {
			if _, ok := config.FindPolystrataOnlyEngineBinaries(instRoot, sys, "")["strata"]; !ok && !psHasXcodeCLT(ctx, opts.XcodeCLTCheck) {
				blockers = append(blockers, psMakeBlocker("polystrata_xcode_clt_missing", "Xcode Command Line Tools are required on macOS.", "xcode-select --install", nil))
			}
		}
	}
	ggufResolved := ""
	if opts.GGUFPath != "" {
		ggufResolved = managedDefaultDataPath(opts.GGUFPath, opts.GGUFPath)
	}
	modelNeeded := psEstimateModelDiskBytes(sys, opts.Backend, fam, mod, ggufResolved, true, dataPath, nil)
	if free, _ := psDiskFreeAndDev(dataPath, opts.DiskFreeFn); free != nil && *free < modelNeeded {
		blockers = append(blockers, psDiskBlocker(*free, modelNeeded, " at --data-dir"))
	}
	if err := psRaisePreflightBlockers(blockers); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataPath, 0o755); err != nil {
		return nil, diskErr(err)
	}
	beforeMtime := map[string]int64{}
	for _, cfg := range psValidModelConfigs(instRoot, dataPath, sys) {
		if fi, err := os.Stat(cfg); err == nil {
			beforeMtime[cfg] = fi.ModTime().UnixNano()
		}
	}
	slug := strings.Trim(psSlugRE.ReplaceAllString(strings.ToLower(fam+"-"+mod), "-"), "-.")
	logPath := filepath.Join(dataPath, fmt.Sprintf(".inferyard-model-%s.log", firstNonEmpty(slug[:min(len(slug), 48)], "model")))
	reportedCfg, err := psRunSetup(ctx, instRoot, venvPy, dataPath, logPath, "jsonl", sys, fam, mod, opts.Backend, opts.ModelSource, ggufResolved, opts.ContextSize, opts.ProxyOrigin, opts.Env, timeout, opts.Emitter)
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(3), ptr(3), nil, "verifying PolyStrata model", true)
	primaryCfg, cfgs, err := psFinalizeModelConfigs(instRoot, dataPath, sys, reportedCfg, beforeMtime)
	if err != nil {
		return nil, err
	}
	if primaryCfg == "" {
		return nil, mkErr("polystrata_config_missing", "verifying", logPath)
	}
	refreshed, err := psBuildInstallation(venvPy, instRoot, dataPath)
	if err != nil {
		return nil, mkErr(err.Error(), "verifying", logPath)
	}
	for _, k := range []string{"executable", "working_directory", "data_dir", "runtime_roots"} {
		doc[k] = refreshed[k]
	}
	refreshedPath, err := managedWriteInstallationFile(instPath, doc, true)
	if err != nil {
		return nil, mkErr(err.Error(), "verifying", logPath)
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(3), ptr(3), ptr(100.0), "PolyStrata model verified", true)
	return map[string]any{
		"installation_path": refreshedPath, "data_dir": dataPath, "model_config_path": primaryCfg,
		"model_configs": cfgs, "log_path": logPath, "family": fam, "model": mod, "ready_to_run": true, "model_requests_sent": 0,
	}, nil
}

func psFinalizeModelConfigs(instRoot, dataPath, sys, reportedCfg string, beforeMtime map[string]int64) (string, []string, error) {
	cfgs := psValidModelConfigs(instRoot, dataPath, sys)
	instRes, _ := evidence.ResolvePathStrict(instRoot)
	dataRes, _ := evidence.ResolvePathStrict(dataPath)
	reportedRes := ""
	if reportedCfg != "" {
		cand := managedDefaultDataPath(reportedCfg, reportedCfg)
		if !filepath.IsAbs(cand) {
			cand = filepath.Join(instRes, cand)
		}
		if fileio.IsRegularNonSymlink(cand) {
			reportedRes, _ = evidence.ResolvePathStrict(cand)
		}
	}
	moved, updated := map[string]string{}, []string(nil)
	for _, raw := range cfgs {
		fi, err := os.Stat(raw)
		if err != nil || (beforeMtime[raw] == fi.ModTime().UnixNano() && raw != reportedRes) {
			continue
		}
		if filepath.Dir(raw) == dataRes || !fileio.IsWithinRoot(raw, instRes) {
			updated = append(updated, raw)
			continue
		}
		dest := filepath.Join(dataRes, filepath.Base(raw))
		if !(fileio.ExistsLstat(dest) && fileio.IsLinkedPath(dest)) {
			if payload, err := os.ReadFile(raw); err == nil {
				if err := evidence.AtomicBytes(dest, payload); err != nil {
					return "", nil, diskErr(err)
				}
				dstRes, _ := evidence.ResolvePathStrict(dest)
				moved[raw] = firstNonEmpty(dstRes, dest)
				_ = os.Remove(raw)
			}
		}
	}
	if len(moved) > 0 {
		cfgs = psValidModelConfigs(instRoot, dataPath, sys)
	}
	cands := []string{firstNonEmpty(moved[reportedRes], reportedRes)}
	for _, dst := range moved {
		cands = append(cands, dst)
	}
	for _, c := range append(cands, updated...) {
		if c != "" && slices.Contains(cfgs, c) {
			return c, cfgs, nil
		}
	}
	return "", cfgs, nil
}
