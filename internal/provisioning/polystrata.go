package provisioning

import (
	"cmp"
	"context"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	"inferyard/internal/enginecatalog"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/supervisor/proctree"
)

const (
	PolystrataRuntimeReceiptDef, psMaxLogBytes = "polystrata-runtime.v1", 16 * 1024 * 1024
)

var (
	PolystrataPinnedTag, PolystrataPinnedCommit string
	DefaultPolystrataSourceURL                  string
	DefaultPolystrataSourceBytes                int64
	DefaultPolystrataSourceSHA256               string
)

func init() {
	_, rel := enginecatalog.Embedded().MustTrack("polystrata")
	PolystrataPinnedTag = rel.Version
	if rel.Source != nil {
		PolystrataPinnedCommit = rel.Source.Commit
		DefaultPolystrataSourceURL = rel.Source.URL
		DefaultPolystrataSourceBytes = rel.Source.Bytes
		DefaultPolystrataSourceSHA256 = rel.Source.SHA256
	}
}

type (
	PolystrataPrepareOptions struct {
		OutDir, DataDir, Family, ModelSize, Backend, ModelSource, GGUFPath, Source, ExpectedSHA256, Python, PrebuiltSource, PrebuiltExpectedSHA256, ProxyOrigin string
		ContextSize                                                                                                                                             *int
		EngineOnly, Resume                                                                                                                                      bool
		Timeout                                                                                                                                                 time.Duration
		Emitter                                                                                                                                                 *ProgressEmitter
		Client                                                                                                                                                  *HTTPClient
		PlatformInfo                                                                                                                                            *[2]string
		MacOSVersion                                                                                                                                            *string
		XcodeCLTCheck                                                                                                                                           func() bool
		LinuxVenvCheck                                                                                                                                          func(string) bool
		GPUProbe                                                                                                                                                func(context.Context, string) map[string]any
		BuildToolsCheck                                                                                                                                         func(bool) []string
		CPUFeaturesProbe                                                                                                                                        func(string) (map[string]any, string, map[string]string)
		DiskFreeFn                                                                                                                                              func(string) (int64, error)
		VenvCreatorFn                                                                                                                                           func(string) (string, error)
		PipInstallerFn                                                                                                                                          func(string, string, []string) error
		Env                                                                                                                                                     map[string]string
	}
	PolystrataModelAcquireOptions struct {
		InstallationPath, Family, ModelSize, DataDir, Backend, ModelSource, GGUFPath, ProxyOrigin string
		ContextSize                                                                               *int
		Timeout                                                                                   time.Duration
		Emitter                                                                                   *ProgressEmitter
		PlatformInfo                                                                              *[2]string
		XcodeCLTCheck                                                                             func() bool
		DiskFreeFn                                                                                func(string) (int64, error)
		Env                                                                                       map[string]string
	}
)

var (
	psCUDA13Wheels            = []string{"nvidia-cublas==13.0.2.14", "nvidia-cuda-runtime==13.0.96"}
	psWinEngineBins           = stringSet("strata-poly.exe", "strata.exe")
	psPosixEngineBins         = stringSet("strata-poly", "strata")
	psPrebuiltExecs           = stringSet("strata-poly.exe", "strata.exe", "strata-poly", "strata", "strata-vision", "strata-vision.exe")
	psSupportedPlatforms      = stringSet("Darwin/arm64", "Linux/x64", "Windows/x64")
	psValidBackends           = stringSet("auto", "cuda", "hip", "metal")
	psValidModelSources       = stringSet("auto", "huggingface", "modelscope")
	psURLEnvVars              = []string{"STRATA_ROCM_INDEX", "STRATA_PREBUILT_URL", "HF_ENDPOINT", "STRATA_MODELSCOPE_ENDPOINT"}
	psSlugRE, psVersionPartRE = regexp.MustCompile(`[^a-z0-9._-]+`), regexp.MustCompile(`\d+`)
)

func nilIfEmpty(s string) any              { return pick(s == "", any(nil), any(s)) }
func mustReadDir(dir string) []os.DirEntry { ents, _ := os.ReadDir(dir); return ents }
func psBlocker(code, message, fixCmd string) map[string]any {
	return map[string]any{"code": code, "message": message, "fix_command": nilIfEmpty(fixCmd)}
}
func psDiskBlocker(free, req int64, where string) map[string]any {
	b := psBlocker("polystrata_disk_insufficient", fmt.Sprintf("Insufficient disk space%s: %.1f GiB free, %.1f GiB required.", where, float64(free)/float64(platforms.GIB), float64(req)/float64(platforms.GIB)), "")
	b["required_bytes"], b["free_bytes"] = req, free
	return b
}
func psVerifyWrap(e error, logPath string) error {
	if e == nil {
		return nil
	}
	return stageErr(e.Error(), "verifying", e.Error(), "", logPath, 2, nil)
}
func psRaisePreflightBlockers(blockers []map[string]any) error {
	if len(blockers) == 0 {
		return nil
	}
	primary := strVal(blockers[0], "code")
	return NewPrepError(primary, 2, map[string]any{"stage": "preflight", "failure_stage": "preflight", "failure_cause": primary, "blockers": blockers})
}
func psParseVer(raw string) (out []int) {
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
	return info[0], cmp.Or(map[string]string{"x86_64": "x64", "amd64": "x64", "x64": "x64", "aarch64": "arm64", "arm64": "arm64"}[strings.ToLower(info[1])], info[1])
}
func psValidateCommonOpts(proxyOrigin, backend, modelSource string, ctxSize *int, timeout, defaultTO time.Duration) (time.Duration, error) {
	to, err := resolveTimeoutProxy(proxyOrigin, timeout, defaultTO, "invalid_input")
	failIf(&err, (ctxSize != nil && (*ctxSize < 1 || *ctxSize > 524288)) || (backend != "" && !psValidBackends[backend]) || (modelSource != "" && !psValidModelSources[modelSource]), "invalid_input")
	return to, err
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
	if abs, err := filepath.Abs(anc); runtime.GOOS == "windows" && err == nil {
		return freePtr, strings.ToUpper(filepath.VolumeName(abs))
	}
	return freePtr, ""
}
func psCheckEnvAndDataDir(env map[string]string, outDir, dataDir string, checkMismatch bool) []map[string]any {
	var blockers []map[string]any
	for _, k := range psURLEnvVars {
		if proctree.HasEmbeddedURLCredentials(env[k]) {
			blockers = append(blockers, psBlocker("polystrata_credentialed_env_url", fmt.Sprintf("Environment variable %s contains embedded URL credentials.", k), ""))
			break
		}
	}
	if checkMismatch {
		destNorm, _ := evidence.ResolvePath(dataDir)
		for _, sub := range []string{"polystrata", "PolyStrata"} {
			if prev := trimVal(readStrictJSONMap(filepath.Join(outDir, ConfigDirName, sub, "settings.json")), "data_dir"); prev != "" {
				if exp, err := expandUserPath(prev); err == nil {
					if prevNorm, err := evidence.ResolvePath(exp); err == nil && prevNorm != destNorm {
						return append(blockers, psBlocker("polystrata_data_dir_mismatch", "Cannot change --data-dir when resuming an existing PolyStrata installation.", ""))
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
	return pick(bySys != nil, bySys, fallback)
}
func psEstimateModelDiskBytes(system, backend, family, model, ggufPath string, resume bool, dataDir string, avx512 *bool) int64 {
	entry := psMatchCatalogModel(family, model, system, backend)
	if entry == nil {
		return pick(ggufPath != "", platforms.GGUFWorkDiskBytes, 24*platforms.GIB)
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
		return family, model, []map[string]any{psBlocker("polystrata_gguf_path_missing", "The provided --gguf-path does not exist.", "")}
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
		return family, model, []map[string]any{psBlocker("polystrata_gguf_path_invalid", "--gguf-path must be a .gguf file or directory containing .gguf files.", "")}
	}
	if system != "Darwin" {
		return family, model, nil
	}
	fail := func(msg string) (string, string, []map[string]any) {
		return family, model, []map[string]any{psBlocker("polystrata_gguf_unmatched_model", msg, "")}
	}
	if family != "" && model != "" {
		if m := psMatchCatalogModel(family, model, "", ""); m != nil {
			if pm, _ := m["platforms"].(map[string]any); pm["Darwin"] == nil {
				return fail(fmt.Sprintf("Model %s/%s is not supported on macOS Metal.", family, model))
			}
			if gs, _ := m["gguf_sources"].(map[string]any); gs != nil {
				if exp := strVal(gs, "filename"); exp != "" && !files[strings.ToLower(exp)] {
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
		exp, f, s := strVal(gs, "filename"), fmt.Sprint(e["family"]), fmt.Sprint(e["size"])
		inferred = appendIf(inferred, pm["Darwin"] != nil && exp != "" && files[strings.ToLower(exp)] && (family == "" || strings.EqualFold(f, family)) && (model == "" || strings.EqualFold(s, model)), [2]string{f, s})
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
		devs, _ := res["devices"].([]map[string]any)
		if raw, ok := res["devices"].([]any); ok {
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
		return []map[string]any{psBlocker("polystrata_nvidia_gpu_missing", "CUDA backend requested, but no NVIDIA GPU was detected.", "")}
	case backend == "hip" && len(amd) == 0:
		return []map[string]any{psBlocker("polystrata_amd_gpu_missing", "HIP backend requested, but no supported AMD GPU was detected.", "")}
	case (backend == "" || backend == "auto") && len(nvidia) == 0 && len(amd) == 0:
		return []map[string]any{psBlocker("polystrata_gpu_missing", "No supported NVIDIA or AMD GPU was detected for PolyStrata.", "")}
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
			blockers = append(blockers, psBlocker("polystrata_nvidia_driver_unverified", "NVIDIA GPU driver version could not be verified.", ""))
		} else if maxMajor < 580 {
			blockers = append(blockers, psBlocker("polystrata_nvidia_driver_too_old", fmt.Sprintf("NVIDIA driver %d is below the required 580+ for PolyStrata CUDA 13.", maxMajor), ""))
		}
	}
	if system == "Linux" && checkBuild {
		if buildCheck == nil {
			buildCheck = func(needNVCC bool) (miss []string) {
				_, eG := exec.LookPath("g++")
				_, eN := exec.LookPath("nvcc")
				return appendIf(appendIf(miss, eG != nil, "g++"), needNVCC && !fileio.IsRegularFile("/usr/local/cuda/bin/nvcc") && eN != nil, "nvcc")
			}
		}
		if missing := buildCheck(usingCUDA); len(missing) > 0 {
			blockers = append(blockers, psBlocker("polystrata_build_tools_missing", fmt.Sprintf("Missing Linux build tools: %s.", strings.Join(missing, ", ")), pick(slices.Contains(missing, "g++"), "sudo apt install build-essential", "")))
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
		return "", prepErr("invalid_input")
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
		return "", NewPrepError("io_error", 4, FailureDetails("preflight", pick(classifyCause, classifyOSError(err), "io_error")))
	}
	if resume {
		return outPath, errIf(requireDirOnResume && fileio.ExistsLstat(outPath) && !isRegularDir(outPath), "output_exists")
	}
	if fileio.ExistsLstat(norm) || fileio.ExistsLstat(outPath) {
		return "", prepErr("output_exists")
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
				ver = psFirstJSONText(m, "version", "release", "tag", "commit")
				switch b := normLower(fmt.Sprint(m["backend"])); b {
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
		return dlErr("polystrata_venv_failed", "setup_engine", pick(errors.Is(runErr, context.DeadlineExceeded), "timeout", classifyOSError(runErr)))
	}
	if rc != 0 {
		return stageErr("polystrata_venv_failed", "setup_engine", "polystrata_venv_failed", pick(includeTail, tailLog(cmp.Or(stderr, stdout), 300), ""), "", 2, nil)
	}
	return nil
}
func psInstallPrebuilt(ctx context.Context, outPath, prebuiltSource, expectedSHA, system, arch, reqBackend string, timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter) (string, error) {
	remote, localArchive, kind, err := managedResolveArchiveSource(prebuiltSource, DefaultPolystrataSourceURL, true)
	parent := pick(isRegularDir(filepath.Join(outPath, "terminal")), filepath.Join(outPath, "terminal"), outPath)
	targetDir := filepath.Join(parent, "engine-poly")
	failIf(&err, fileio.ExistsLstat(targetDir) && !isRegularDir(targetDir), "output_exists")
	staging := tryGet(&err, func() (string, error) {
		s, e := os.MkdirTemp(parent, ".polystrata-prebuilt-")
		return s, wrapDiskErr(e)
	})
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	archivePath, _, _, err := managedStageArchiveFile(ctx, staging, remote, localArchive, expectedSHA, timeout, proxyOrigin, client, emitter, "setup_engine", 3, 4, "downloading prebuilt strata-poly", "extracting prebuilt strata-poly", nil)
	if err != nil {
		return "", err
	}
	invalidErr, allowed := dlErr("polystrata_runtime_invalid", "setup_engine", "polystrata_runtime_invalid"), pick(system == "Windows", psWinEngineBins, psPosixEngineBins)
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
			switch low := strings.ToLower(filepath.Base(archivePath)); {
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
		if strVal(meta, "backend") == "" {
			meta["backend"] = effBackend
			if raw, err := marshalIndentedJSON(meta); err == nil {
				_ = os.WriteFile(filepath.Join(extracted, "BUILD.json"), raw, 0o644)
			}
		}
	}
	_ = SyncDirectory(extracted)
	_ = os.RemoveAll(targetDir)
	if err := os.Rename(extracted, targetDir); err != nil {
		return "", prepErr4("io_error")
	}
	_ = SyncDirectory(parent)
	return effBackend, nil
}
func psValidModelConfigs(outDir, dataDir, system string) []string {
	dirs := []string{outDir, filepath.Join(outDir, "install"), cmp.Or(config.VersionedTerminal(outDir), filepath.Join(outDir, "terminal"))}
	if dataDir != "" && fileio.IsDir(dataDir) {
		dirs = append(dirs, dataDir, filepath.Join(dataDir, "models"))
		for _, e := range mustReadDir(filepath.Join(dataDir, "models")) {
			dirs = appendIf(dirs, e.IsDir() && e.Type()&os.ModeSymlink == 0, filepath.Join(dataDir, "models", e.Name()))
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
			exeRaw := strVal(data, "exe")
			if _, okArgs := data["args"].([]any); data == nil || strings.TrimSpace(exeRaw) == "" || !okArgs {
				continue
			}
			baseDir := outDir
			if cwd := strVal(data, "cwd"); strings.TrimSpace(cwd) != "" {
				baseDir = pick(filepath.IsAbs(cwd), cwd, filepath.Join(outDir, cwd))
			}
			if !statExec(pick(filepath.IsAbs(exeRaw), exeRaw, filepath.Join(baseDir, exeRaw)), system) {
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
	dirs = appendIf(dirs, !fileio.IsRegularFile(filepath.Join(cwdRes, "engine", "CMakeLists.txt")), filepath.Join(cwdRes, "engine"))
	return buildRuntimeInstallation("polystrata", executable, workingDir, dataDir, dirs)
}
func psBuildSetupEnv(root, modelSource, proxyOrigin string, isJSONL bool, env map[string]string) ([]string, error) {
	cfgDir := filepath.Join(root, ConfigDirName)
	err := errIf(fileio.ExistsLstat(cfgDir) && !isRegularDir(cfgDir), "output_exists")
	tryDo(&err, func() error { return mkdirDisk(cfgDir) })
	if err != nil {
		return nil, err
	}
	envMap := map[string]string{"PYTHONUNBUFFERED": "1", "PYTHONUTF8": "1"}
	maps.Copy(envMap, psEnvMap(env))
	envMap[pick(runtime.GOOS == "windows", "APPDATA", "XDG_CONFIG_HOME")] = cfgDir
	if modelSource != "" {
		envMap["STRATA_SOURCE"] = modelSource
	}
	lookupCI := func(k string) string { v, _ := psLookupEnv(envMap, k, "Windows"); return v }
	effSrc, hfRaw := normLower(lookupCI("STRATA_SOURCE")), strings.TrimSpace(lookupCI("HF_ENDPOINT"))
	effHF := normalizeHFEndpoint(hfRaw)
	if hfRaw != "" && IsHFMirrorHost(hfRaw) {
		ScrubHFCredentialEnv(envMap)
	}
	isHFMirror := effSrc != "modelscope" && effSrc != "ms" && hfRaw != "" && !isHFOriginHost(endpointHostname(effHF))
	if isHFMirror && strings.TrimSpace(lookupCI("HF_HUB_DISABLE_XET")) == "" {
		maps.DeleteFunc(envMap, func(k, _ string) bool { return strings.EqualFold(k, "HF_HUB_DISABLE_XET") })
		envMap["HF_HUB_DISABLE_XET"] = "1"
	}
	baseEnv := make([]string, 0, len(envMap))
	for k, v := range envMap {
		baseEnv = append(baseEnv, k+"="+v)
	}
	replaceNoProxy := func(e []string, val string) []string {
		return append(slices.DeleteFunc(slices.Clone(e), func(s string) bool {
			k, _, ok := strings.Cut(s, "=")
			return ok && strings.EqualFold(k, "no_proxy")
		}), "NO_PROXY="+val, "no_proxy="+val)
	}
	if isHFMirror && isJSONL {
		return replaceNoProxy(stripSubprocessProxyEnv(baseEnv), "*"), nil
	}
	runEnv, err := applySubprocessProxyEnv(baseEnv, proxyOrigin, "")
	if err != nil {
		return nil, err
	}
	if isHFMirror {
		h := endpointHostname(effHF)
		return replaceNoProxy(runEnv, mergeNoProxy(lookupCI("NO_PROXY"), lookupCI("no_proxy"), h, "."+h, HFMirrorHost, "."+HFMirrorHost, "hf.co", ".hf.co", "huggingface.co", ".huggingface.co")), nil
	}
	if proxyOrigin != "" && strings.EqualFold(strings.TrimSpace(modelSource), "modelscope") {
		return replaceNoProxy(runEnv, mergeNoProxy(lookupCI("NO_PROXY"), lookupCI("no_proxy"), "modelscope.cn", ".modelscope.cn")), nil
	}
	return runEnv, nil
}
func psRunSetup(ctx context.Context, root, venvPy, dataDir, logPath, mode, system, family, model, backend, modelSource, gguf string, ctxSize *int, proxyOrigin string, env map[string]string, timeout time.Duration, emitter *ProgressEmitter) (string, error) {
	cmdArgs := []string{venvPy, "-u", cmp.Or(config.ResolvePolystrataSetupScript(root), filepath.Join(root, "setup.py")), "--yes", "--no-start", "--data-dir", dataDir}
	for _, pair := range [][2]string{{"--family", family}, {"--model", model}, {"--source", modelSource}} {
		cmdArgs = appendIf(cmdArgs, pair[1] != "", pair[0], pair[1])
	}
	if ctxSize != nil {
		cmdArgs = append(cmdArgs, "--context", strconv.Itoa(*ctxSize))
	}
	cmdArgs = appendIf(cmdArgs, (backend == "cuda" || backend == "hip") && system != "Darwin", "--backend", backend)
	if gguf != "" {
		cmdArgs = append(cmdArgs, pick(system == "Darwin", []string{"--gguf-dir", pick(fileio.IsDir(gguf), gguf, filepath.Dir(gguf)), "--no-download-models"}, []string{"--custom-gguf", gguf})...)
	}
	isJSONL := mode == "jsonl"
	cmdArgs = appendIf(cmdArgs, isJSONL && system != "Darwin", "--output", "jsonl")
	runEnv, err := psBuildSetupEnv(root, modelSource, proxyOrigin, isJSONL, env)
	failIf(&err, fileio.ExistsLstat(logPath) && (fileio.IsLinkedPath(logPath) || fileio.IsDir(logPath)), "output_exists")
	if err != nil {
		return "", err
	}
	stage, step, stepTotal := pick(isJSONL, "downloading_model", "setup_engine"), pick(isJSONL, 2, 3), pick(isJSONL, 3, 4)
	curStep := &step
	emitter.Emit(stage, 0, nil, curStep, &stepTotal, nil, pick(isJSONL, fmt.Sprintf("acquiring PolyStrata model %s/%s", family, model), "running PolyStrata setup.py"), true)
	if ctx != nil && ctx.Err() != nil {
		return "", stageErr("polystrata_setup_cancelled", stage, "cancelled", "", logPath, 130, nil)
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
		stage, curStep, reportedCfg = p.Stage, p.Step, cmp.Or(p.RunConfig, reportedCfg)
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
	rc, _, _, runErr := runManagedCmd(ctx, cmdArgs, root, runEnv, pick(timeout > 0, timeout, 3600*time.Second), outW, errW, false, true)
	outW.Flush()
	if errW != outW {
		errW.Flush()
	}
	if runErr != nil {
		if ctx != nil && ctx.Err() != nil {
			return "", stageErr("polystrata_setup_cancelled", stage, "cancelled", "", logPath, 130, nil)
		}
		if errors.Is(runErr, context.DeadlineExceeded) {
			return "", stageErr("polystrata_setup_timeout", stage, "timeout", "", logPath, 2, nil)
		}
		return "", dlErr("polystrata_setup_failed", stage, classifyOSError(runErr))
	}
	if rc != 0 {
		extra := map[string]any{"exit_code": rc}
		if isJSONL {
			if msg := cmp.Or(lastErr, lastStderr); msg != "" {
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
		return "", stageErr("polystrata_setup_failed", stage, "polystrata_setup_failed", "", logPath, 2, extra)
	}
	return reportedCfg, nil
}
func psPreflightPrepare(ctx context.Context, opts PolystrataPrepareOptions, outPath, dataPath, ggufResolved, sys, arch string) (string, string, bool, *psVenvCreator, error) {
	resFam, resMod, platKey := opts.Family, opts.ModelSize, sys+"/"+arch
	var blockers []map[string]any
	addB := func(code, msg, fix string) { blockers = append(blockers, psBlocker(code, msg, fix)) }
	addDisk := func(free *int64, req int64, where string) {
		if free != nil && *free < req {
			blockers = append(blockers, psDiskBlocker(*free, req, where))
		}
	}
	if !psSupportedPlatforms[platKey] {
		addB("polystrata_platform_unsupported", fmt.Sprintf("PolyStrata does not support %s/%s.", sys, arch), "")
	} else if opts.Backend != "" && opts.Backend != "auto" && ((sys == "Darwin") != (opts.Backend == "metal")) {
		addB("polystrata_backend_unsupported", fmt.Sprintf("Backend '%s' is not supported on %s.", opts.Backend, sys), "")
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
			addB("polystrata_macos_too_old", "macOS 15.0 or newer is required for PolyStrata Metal.", "")
		}
		if !opts.EngineOnly && !psHasXcodeCLT(ctx, opts.XcodeCLTCheck) {
			addB("polystrata_xcode_clt_missing", "Xcode Command Line Tools are required on macOS.", "xcode-select --install")
		}
	}
	if opts.EngineOnly && opts.PrebuiltSource == "" && !(opts.Resume && fileio.IsDir(outPath) && len(config.FindPolystrataOnlyEngineBinaries(outPath, sys, "")) > 0) {
		addB("local_engine_polystrata_engine_missing", "Engine-only PolyStrata setup requires --prebuilt-source.", "")
	}
	reuseVenv := false
	if opts.Resume && opts.Python == "" && isRegularDir(outPath) && (opts.EngineOnly || fileio.IsRegularFile(filepath.Join(outPath, RuntimeReceiptName))) &&
		fileio.IsRegularFile(filepath.Join(outPath, ".venv", "pyvenv.cfg")) && !fileio.IsLinkedPath(filepath.Join(outPath, ".venv")) {
		if exPy := pickVenvPython(filepath.Join(outPath, ".venv"), "", sys); exPy != "" {
			v, _, ok := probePythonInterpreter(ctx, exPy, sys)
			reuseVenv = ok && isSupportedPolystrataPython(v)
		}
	}
	var creator *psVenvCreator
	if psSupportedPlatforms[platKey] && !reuseVenv {
		var pyB []map[string]any
		creator, pyB = resolvePolystrataVenvCreator(ctx, psPythonOpts{sys, opts.Python, opts.Env, opts.LinuxVenvCheck, nil})
		blockers = append(blockers, pyB...)
	}
	blockers = append(blockers, psCheckGPUAndBuild(ctx, sys, opts.Backend, !opts.EngineOnly, opts.GPUProbe, opts.BuildToolsCheck)...)
	rtNeed := pick(opts.Resume && fileio.IsRegularFile(filepath.Join(outPath, RuntimeReceiptName)) && psHasExtractedFiles(outPath), platforms.ResumeRuntimeDiskBytes, platforms.DefaultRuntimeDiskBytes)
	outFree, outDev := psDiskFreeAndDev(outPath, opts.DiskFreeFn)
	if opts.EngineOnly {
		addDisk(outFree, rtNeed, "")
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
			addDisk(outFree, rtNeed+modNeed, "")
		} else {
			addDisk(outFree, rtNeed, " at --out")
			addDisk(dataFree, modNeed, " at --data-dir")
		}
	}
	return resFam, resMod, reuseVenv, creator, psRaisePreflightBlockers(blockers)
}
func PreparePolystrata(ctx context.Context, opts PolystrataPrepareOptions) (map[string]any, error) {
	err := proctree.ContextErr(ctx)
	prebuiltSHA := ""
	if opts.EngineOnly {
		prebuiltSHA = tryGet(&err, func() (string, error) { return validateSHA256(opts.PrebuiltExpectedSHA256) })
	}
	timeout := tryGet(&err, func() (time.Duration, error) {
		return psValidateCommonOpts(opts.ProxyOrigin, opts.Backend, opts.ModelSource, opts.ContextSize, opts.Timeout, pick(opts.EngineOnly, 1800*time.Second, 3600*time.Second))
	})
	ggufResolved, inputs := "", []string(nil)
	if !opts.EngineOnly && opts.GGUFPath != "" {
		if ggufResolved = managedDefaultDataPath(opts.GGUFPath, opts.GGUFPath); fileio.ExistsLstat(ggufResolved) {
			inputs = []string{ggufResolved}
		}
	}
	remote, localArchive, kind := tryGet3(&err, func() (*engineSource, string, string, error) {
		return managedResolveArchiveSource(opts.Source, DefaultPolystrataSourceURL, true)
	})
	sha := tryGet(&err, func() (string, error) { return validateSHA256(opts.ExpectedSHA256) })
	if err == nil && remote != nil && remote.URL == DefaultPolystrataSourceURL {
		if sha != "" && sha != DefaultPolystrataSourceSHA256 {
			err = dlErr(engineChecksumMismatch, "verify", engineChecksumMismatch)
		} else {
			sha = DefaultPolystrataSourceSHA256
		}
	}
	outPath := tryGet(&err, func() (string, error) {
		return psResolveOutputPath(opts.OutDir, opts.Resume, inputs, false, opts.EngineOnly, true)
	})
	dataPath := managedDefaultDataPath(opts.DataDir, filepath.Join(filepath.Dir(outPath), "PolyStrata-data"))
	failIf(&err, fileio.ExistsLstat(dataPath) && !isRegularDir(dataPath), "invalid_input")
	if err != nil {
		return nil, err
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
		outDir: outPath, extractDir: outPath, receiptDef: PolystrataRuntimeReceiptDef, sourceID: sourceID, remote: remote, localArchive: localArchive, kind: kind, expectedSHA: sha,
		resume: opts.Resume, resumePartInOut: true, strictReuse: true, timeout: timeout, proxyOrigin: opts.ProxyOrigin, client: opts.Client, emitter: opts.Emitter,
		dlDetail: "downloading PolyStrata runtime", unpackDetail: "extracting PolyStrata runtime", receiptReady: func(map[string]any) bool { return psHasExtractedFiles(outPath) },
		extractOpts: archiveExtractOpts{
			stripRoot:  func(names []string) string { return stripSingleRootDir(names, "setup.py", "terminal/setup.py") },
			isReserved: func(n string) bool { return managedReservedNames[strings.ToLower(n)] },
			validate: func(e map[string]bool) error {
				return errIf(!((e["setup.py"] && e["serve/server.py"]) || (e["terminal/setup.py"] && e["terminal/serve/server.py"])), "polystrata_runtime_invalid")
			},
		},
	})
	if err == nil && !reusedRuntime {
		err = writeRuntimeReceipt(filepath.Join(outPath, RuntimeReceiptName), map[string]any{"definition": PolystrataRuntimeReceiptDef, "source": sourceID, "archive_sha256": archiveDigest})
	}
	tryDo(&err, func() error { return mkdirDisk(dataPath) })
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("setup_engine", 0, nil, ptr(3), ptr(4), nil, pick(reuseVenv, "reusing Python environment", "creating Python environment"), true)
	venvDir, venvPy := filepath.Join(outPath, ".venv"), ""
	if fileio.ExistsLstat(venvDir) && fileio.IsLinkedPath(venvDir) {
		return nil, prepErr("polystrata_venv_invalid")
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
				return nil, dlErr("polystrata_python_unsupported", "setup_engine", "polystrata_python_unsupported")
			}
			if err := psRunVenvCmd(ctx, creator.buildVenvCommand(venvDir), opts.ProxyOrigin, opts.Env, min(timeout, 300*time.Second), false); err != nil {
				return nil, err
			}
			if venvPy = pickVenvPython(venvDir, "", sys); venvPy == "" {
				return nil, prepErr("polystrata_venv_missing")
			}
		}
	}
	effBackend, logPath := opts.Backend, ""
	if opts.EngineOnly {
		if opts.PrebuiltSource != "" {
			pb, err := psInstallPrebuilt(ctx, outPath, opts.PrebuiltSource, prebuiltSHA, sys, arch, opts.Backend, timeout, opts.ProxyOrigin, opts.Client, opts.Emitter)
			if err != nil {
				return nil, err
			}
			effBackend = cmp.Or(pb, effBackend)
		}
		reqFile := ""
		for _, c := range []string{filepath.Join(outPath, "terminal", "requirements.txt"), filepath.Join(outPath, "requirements.txt")} {
			if fileio.IsRegularNonSymlink(c) {
				reqFile = c
				break
			}
		}
		extraWheels := pick((sys == "Linux" || sys == "Windows") && effBackend == "cuda", psCUDA13Wheels, nil)
		opts.Emitter.Emit("setup_engine", 0, nil, ptr(3), ptr(4), nil, "installing runtime packages", true)
		if reqFile != "" || len(extraWheels) > 0 {
			if opts.PipInstallerFn != nil {
				err = opts.PipInstallerFn(venvPy, reqFile, extraWheels)
			} else {
				uvExe := ""
				if creator != nil && creator.kind == "uv" {
					uvExe = creator.executable
				} else if creator == nil || creator.explicit {
					uvExe = findUVExecutable(ctx, opts.Env, sys, false, true)
				}
				cmd := appendIf(pick(uvExe != "", []string{uvExe, "pip", "install", "--python", venvPy}, []string{venvPy, "-m", "pip", "install"}), reqFile != "", "-r", reqFile)
				err = psRunVenvCmd(ctx, append(cmd, extraWheels...), opts.ProxyOrigin, opts.Env, min(timeout, 600*time.Second), true)
			}
		}
	} else {
		logPath = filepath.Join(outPath, SetupLogName)
		_, err = psRunSetup(ctx, outPath, venvPy, dataPath, logPath, "text", sys, cmp.Or(resFam, opts.Family), cmp.Or(resMod, opts.ModelSize), opts.Backend, opts.ModelSource, ggufResolved, opts.ContextSize, opts.ProxyOrigin, opts.Env, timeout, opts.Emitter)
	}
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), nil, "verifying PolyStrata installation", true)
	vp := pickVenvPython(venvDir, "", sys)
	if vp == "" {
		return nil, stageErr("polystrata_venv_missing", "verifying", "polystrata_venv_missing", "", logPath, 2, nil)
	}
	binaries, e := config.ValidatePolystrataOnlyLayout(outPath, vp, sys)
	err = psVerifyWrap(e, logPath)
	var cfgs []string
	if err == nil && !opts.EngineOnly {
		if cfgs = psValidModelConfigs(outPath, dataPath, sys); len(cfgs) == 0 {
			err = stageErr("polystrata_config_missing", "verifying", "polystrata_config_missing", "", logPath, 2, nil)
		}
	}
	var instMap map[string]any
	if err == nil {
		instMap, e = psBuildInstallation(vp, outPath, pick(fileio.IsDir(dataPath), dataPath, ""))
		err = psVerifyWrap(e, logPath)
	}
	instPath := tryGet(&err, func() (string, error) {
		return managedWriteInstallationFile(filepath.Join(outPath, InstallationFileName), instMap, opts.Resume)
	})
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(4), ptr(4), ptr(100.0), "PolyStrata installation verified", true)
	v, b := psReadBuildMeta(outPath, sys)
	res := map[string]any{"out": outPath, "data_dir": dataPath, "installation_path": instPath, "installation": instMap, "version": nilIfEmpty(v), "backend": nilIfEmpty(b), "resumed": opts.Resume && reusedRuntime, "ready_to_run": true, "model_requests_sent": 0}
	if opts.EngineOnly {
		res["backend"], res["engine_only"], res["binaries"] = nilIfEmpty(cmp.Or(b, effBackend)), true, binaries
	} else {
		res["model_config_path"], res["model_configs"], res["log_path"] = cfgs[0], cfgs, logPath
	}
	return res, nil
}
func AcquirePolystrataModel(ctx context.Context, opts PolystrataModelAcquireOptions) (map[string]any, error) {
	timeout, err := psValidateCommonOpts(opts.ProxyOrigin, opts.Backend, opts.ModelSource, opts.ContextSize, opts.Timeout, 3600*time.Second)
	fam, mod := strings.TrimSpace(opts.Family), strings.TrimSpace(opts.ModelSize)
	failIf(&err, fam == "" || mod == "" || strings.ContainsAny(fam+mod, "\x00\r\n"), "invalid_input")
	if err != nil {
		return nil, err
	}
	sys, _ := psNormalizePlatform(opts.PlatformInfo)
	instPath := managedDefaultDataPath(opts.InstallationPath, opts.InstallationPath)
	doc := readStrictJSONMap(instPath)
	wdRaw := trimVal(doc, "working_directory")
	instRoot := managedDefaultDataPath(wdRaw, wdRaw)
	var rErr error
	if doc != nil && doc["family"] == "polystrata" && wdRaw != "" && isRegularDir(instRoot) {
		instRoot, rErr = evidence.ResolvePathStrict(instRoot)
	}
	switch {
	case doc == nil:
		return nil, dlErr("local_engine_installation_unreadable", "preflight", "local_engine_installation_unreadable")
	case doc["family"] != "polystrata":
		return nil, dlErr("local_engine_installation_rejected", "preflight", "local_engine_installation_rejected")
	case wdRaw == "" || !isRegularDir(instRoot) || rErr != nil:
		return nil, prepErr("local_engine_cwd_invalid")
	case config.ResolvePolystrataSetupScript(instRoot) == "":
		return nil, prepErr("local_engine_polystrata_layout_invalid")
	}
	pref := trimVal(doc, "executable")
	venvPy := pickVenvPython(filepath.Join(instRoot, ".venv"), pref, sys)
	if venvPy == "" && pref != "" && fileio.IsRegularNonSymlink(pref) {
		venvPy, _ = evidence.ResolvePathStrict(pref)
	}
	dataPath := managedDefaultDataPath(strings.TrimSpace(cmp.Or(opts.DataDir, strVal(doc, "data_dir"))), filepath.Join(filepath.Dir(instRoot), "PolyStrata-data"))
	failIf(&err, venvPy == "", "polystrata_venv_missing")
	failIf(&err, fileio.ExistsLstat(dataPath) && !isRegularDir(dataPath), "invalid_input")
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("preflight", 0, nil, ptr(1), ptr(3), nil, "checking prerequisites", true)
	blockers := psCheckEnvAndDataDir(psEnvMap(opts.Env), instRoot, dataPath, true)
	if sys == "Darwin" {
		isPack := strings.EqualFold(fam, "qwen") || strings.EqualFold(fam, "coder")
		if m := psMatchCatalogModel(fam, mod, sys, opts.Backend); m != nil {
			isPack = m["model_format"] == "strata_pack"
		}
		if _, ok := config.FindPolystrataOnlyEngineBinaries(instRoot, sys, "")["strata"]; isPack && !ok && !psHasXcodeCLT(ctx, opts.XcodeCLTCheck) {
			blockers = append(blockers, psBlocker("polystrata_xcode_clt_missing", "Xcode Command Line Tools are required on macOS.", "xcode-select --install"))
		}
	}
	ggufResolved := pick(opts.GGUFPath != "", managedDefaultDataPath(opts.GGUFPath, opts.GGUFPath), "")
	modelNeeded := psEstimateModelDiskBytes(sys, opts.Backend, fam, mod, ggufResolved, true, dataPath, nil)
	if free, _ := psDiskFreeAndDev(dataPath, opts.DiskFreeFn); free != nil && *free < modelNeeded {
		blockers = append(blockers, psDiskBlocker(*free, modelNeeded, " at --data-dir"))
	}
	err = psRaisePreflightBlockers(blockers)
	tryDo(&err, func() error { return mkdirDisk(dataPath) })
	if err != nil {
		return nil, err
	}
	beforeMtime := map[string]int64{}
	for _, cfg := range psValidModelConfigs(instRoot, dataPath, sys) {
		if fi, err := os.Stat(cfg); err == nil {
			beforeMtime[cfg] = fi.ModTime().UnixNano()
		}
	}
	slug := strings.Trim(psSlugRE.ReplaceAllString(strings.ToLower(fam+"-"+mod), "-"), "-.")
	logPath := filepath.Join(dataPath, fmt.Sprintf(".inferyard-model-%s.log", cmp.Or(slug[:min(len(slug), 48)], "model")))
	reportedCfg, err := psRunSetup(ctx, instRoot, venvPy, dataPath, logPath, "jsonl", sys, fam, mod, opts.Backend, opts.ModelSource, ggufResolved, opts.ContextSize, opts.ProxyOrigin, opts.Env, timeout, opts.Emitter)
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(3), ptr(3), nil, "verifying PolyStrata model", true)
	primaryCfg, cfgs, err := psFinalizeModelConfigs(instRoot, dataPath, sys, reportedCfg, beforeMtime)
	if err == nil && primaryCfg == "" {
		err = stageErr("polystrata_config_missing", "verifying", "polystrata_config_missing", "", logPath, 2, nil)
	}
	var refreshed map[string]any
	var refreshedPath string
	if err == nil {
		var e error
		refreshed, e = psBuildInstallation(venvPy, instRoot, dataPath)
		err = psVerifyWrap(e, logPath)
	}
	if err == nil {
		for _, k := range []string{"executable", "working_directory", "data_dir", "runtime_roots"} {
			doc[k] = refreshed[k]
		}
		var e error
		refreshedPath, e = managedWriteInstallationFile(instPath, doc, true)
		err = psVerifyWrap(e, logPath)
	}
	if err != nil {
		return nil, err
	}
	opts.Emitter.Emit("verifying", 0, nil, ptr(3), ptr(3), ptr(100.0), "PolyStrata model verified", true)
	return map[string]any{"installation_path": refreshedPath, "data_dir": dataPath, "model_config_path": primaryCfg, "model_configs": cfgs, "log_path": logPath, "family": fam, "model": mod, "ready_to_run": true, "model_requests_sent": 0}, nil
}
func psFinalizeModelConfigs(instRoot, dataPath, sys, reportedCfg string, beforeMtime map[string]int64) (string, []string, error) {
	cfgs := psValidModelConfigs(instRoot, dataPath, sys)
	instRes, _ := evidence.ResolvePathStrict(instRoot)
	dataRes, _ := evidence.ResolvePathStrict(dataPath)
	reportedRes := ""
	if reportedCfg != "" {
		cand := managedDefaultDataPath(reportedCfg, reportedCfg)
		cand = pick(filepath.IsAbs(cand), cand, filepath.Join(instRes, cand))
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
				moved[raw] = cmp.Or(dstRes, dest)
				_ = os.Remove(raw)
			}
		}
	}
	if len(moved) > 0 {
		cfgs = psValidModelConfigs(instRoot, dataPath, sys)
	}
	cands := []string{cmp.Or(moved[reportedRes], reportedRes)}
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
