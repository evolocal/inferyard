package provisioning

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/platforms"
)

var (
	psMinMacOS           = []int{15, 0}
	psSupportedPlatforms = map[string]bool{"Darwin/arm64": true, "Linux/x64": true, "Windows/x64": true}
	psValidBackends      = map[string]bool{"auto": true, "cuda": true, "hip": true, "metal": true}
	psValidModelSources  = map[string]bool{"auto": true, "huggingface": true, "modelscope": true}
	psVersionPartRE      = regexp.MustCompile(`\d+`)
)

// PolystrataPreflightOptions configures RunPolystrataPreflight.
type PolystrataPreflightOptions struct {
	OutDir, DataDir, PrebuiltSource, Family, ModelSize string
	ContextSize                                        *int
	Backend, ModelSource, GGUFPath, ProxyOrigin        string
	Timeout                                            time.Duration
	EngineOnly, Resume                                 bool
	VenvPython                                         string
	PlatformInfo                                       *[2]string
	MacOSVersion                                       *string
	XcodeCLTCheck                                      func() bool
	LinuxVenvCheck                                     func(string) bool
	GPUProbe                                           func(context.Context, string) map[string]any
	BuildToolsCheck                                    func(bool) []string
	CPUFeaturesProbe                                   func(string) (map[string]any, string, map[string]string)
	DiskFreeFn                                         func(string) (int64, error)
	Env                                                map[string]string
}

// PolystrataPreflightResult captures validated prerequisites returned by RunPolystrataPreflight.
type PolystrataPreflightResult struct {
	Platform, Architecture        string
	ResolvedFamily, ResolvedModel string
	VenvCreator                   *PolystrataVenvCreator
	ReuseExistingVenv             bool
	OutFreeBytes, DataFreeBytes   *int64
	RuntimeRequired, ModelReq     int64
	DiskEstimateExact             bool
}

func psParseVersion(raw string) []int {
	parts := psVersionPartRE.FindAllString(strings.TrimSpace(raw), 3)
	if len(parts) == 0 {
		return nil
	}
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func psCmpVer(a, b []int) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// RunPolystrataPreflight validates prerequisites read-only and returns structured blockers on failure.
func RunPolystrataPreflight(ctx context.Context, opts PolystrataPreflightOptions) (*PolystrataPreflightResult, error) {
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	if opts.Timeout < 0 || (opts.ContextSize != nil && (*opts.ContextSize < 1 || *opts.ContextSize > 524288)) ||
		(opts.Backend != "" && !psValidBackends[opts.Backend]) ||
		(opts.ModelSource != "" && !psValidModelSources[opts.ModelSource]) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if psExistsLstat(opts.DataDir) && (psIsLinkedPath(opts.DataDir) || !psIsDirPath(opts.DataDir)) {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if opts.EngineOnly && opts.Resume && psExistsLstat(opts.OutDir) && (psIsLinkedPath(opts.OutDir) || !psIsDirPath(opts.OutDir)) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	sys, arch := NativePlatform().System, NativePlatform().Arch
	if opts.PlatformInfo != nil {
		sys = opts.PlatformInfo[0]
		switch opts.PlatformInfo[1] {
		case "x86_64", "AMD64", "amd64":
			arch = "x64"
		case "aarch64":
			arch = "arm64"
		default:
			arch = opts.PlatformInfo[1]
		}
	}
	resFam, resMod := opts.Family, opts.ModelSize
	var blockers []map[string]any
	platKey := sys + "/" + arch
	if !psSupportedPlatforms[platKey] {
		blockers = append(blockers, psMakeBlocker("polystrata_platform_unsupported",
			fmt.Sprintf("PolyStrata managed setup does not support %s/%s.", sys, arch), "", nil))
	} else if opts.Backend != "" && opts.Backend != "auto" {
		if sys == "Darwin" && opts.Backend != "metal" {
			blockers = append(blockers, psMakeBlocker("polystrata_backend_unsupported",
				fmt.Sprintf("Backend '%s' is not supported on macOS (use metal or auto).", opts.Backend), "", nil))
		} else if sys != "Darwin" && opts.Backend == "metal" {
			blockers = append(blockers, psMakeBlocker("polystrata_backend_unsupported",
				"Metal backend is only supported on Apple Silicon macOS.", "", nil))
		}
	}
	blockers = append(blockers, psCheckCredentialedEnvURLs(psEnvMap(opts.Env))...)
	if !opts.EngineOnly {
		blockers = append(blockers, psDetectSiblingMigrationRisk(opts.OutDir, opts.DataDir)...)
		if opts.GGUFPath != "" {
			gb := psValidateGGUFPath(opts.GGUFPath)
			blockers = append(blockers, gb...)
			if len(gb) == 0 && sys == "Darwin" {
				var mb []map[string]any
				resFam, resMod, mb = psResolveMacOSGGUFChoice(opts.GGUFPath, resFam, resMod)
				blockers = append(blockers, mb...)
			}
		}
	}
	if sys == "Darwin" && arch == "arm64" {
		rawVer := psCurrentMacOSVersion(ctx)
		if opts.MacOSVersion != nil {
			rawVer = *opts.MacOSVersion
		}
		if pv := psParseVersion(rawVer); pv == nil || psCmpVer(pv, psMinMacOS) < 0 {
			blockers = append(blockers, psMakeBlocker("polystrata_macos_too_old",
				"macOS 15.0 or newer is required for PolyStrata Metal.", "", nil))
		}
		if !opts.EngineOnly {
			chk := opts.XcodeCLTCheck
			if chk == nil {
				chk = func() bool { return psDefaultXcodeCLTCheck(ctx) }
			}
			if !chk() {
				blockers = append(blockers, psMakeBlocker("polystrata_xcode_clt_missing",
					"Xcode Command Line Tools are required to build PolyStrata on macOS.", "xcode-select --install", nil))
			}
		}
		if err := psContextErr(ctx); err != nil {
			return nil, err
		}
	}
	if opts.EngineOnly {
		var existingBins map[string]string
		if opts.Resume && psIsDirPath(opts.OutDir) {
			existingBins = config.FindPolystrataOnlyEngineBinaries(opts.OutDir, sys, "")
		}
		if opts.PrebuiltSource == "" && len(existingBins) == 0 {
			blockers = append(blockers, psMakeBlocker("local_engine_polystrata_engine_missing",
				"Engine-only PolyStrata setup requires --prebuilt-source.", "", nil))
		}
	}
	reusableVenv := false
	var resolvedCreator *PolystrataVenvCreator
	if opts.Resume && opts.VenvPython == "" && psIsDirPath(opts.OutDir) && !psIsLinkedPath(opts.OutDir) &&
		(opts.EngineOnly || psIsRegularFilePath(filepath.Join(opts.OutDir, RuntimeReceiptName))) &&
		psIsRegularFilePath(filepath.Join(opts.OutDir, ".venv", "pyvenv.cfg")) && !psIsLinkedPath(filepath.Join(opts.OutDir, ".venv")) {
		if exPy := psPickVenvPython(filepath.Join(opts.OutDir, ".venv"), "", sys); exPy != "" {
			if v, ok := ProbePythonVersion(ctx, exPy); ok && IsSupportedPolystrataPythonVersion(v) {
				reusableVenv = true
			}
		}
	}
	if psSupportedPlatforms[platKey] && !reusableVenv {
		var pyBlockers []map[string]any
		resolvedCreator, pyBlockers = ResolvePolystrataVenvCreator(ctx, PolystrataPythonOptions{
			System: sys, VenvPython: opts.VenvPython, Env: opts.Env, VenvCheck: opts.LinuxVenvCheck,
		})
		if err := psContextErr(ctx); err != nil {
			return nil, err
		}
		blockers = append(blockers, pyBlockers...)
	}
	buildChk, famForBuild := opts.BuildToolsCheck, resFam
	if opts.EngineOnly {
		famForBuild = ""
		buildChk = func(bool) []string { return nil }
	}
	blockers = append(blockers, psCheckGPUAndBuildTools(ctx, sys, opts.Backend, famForBuild, opts.GPUProbe, buildChk)...)
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}

	runtimeExtracted := opts.Resume && psIsRegularFilePath(filepath.Join(opts.OutDir, RuntimeReceiptName)) && psHasExtractedPolystrataFiles(opts.OutDir)
	runtimeNeeded := platforms.DefaultRuntimeDiskBytes
	if runtimeExtracted {
		runtimeNeeded = platforms.ResumeRuntimeDiskBytes
	}
	outFree, outDev := psDiskFreeAndDev(opts.OutDir, opts.DiskFreeFn)
	if opts.EngineOnly {
		if outFree != nil && *outFree < runtimeNeeded {
			blockers = append(blockers, psDiskBlocker(*outFree, runtimeNeeded,
				fmt.Sprintf("Insufficient disk space: %.1f GiB free, %.1f GiB required.", float64(*outFree)/float64(platforms.GIB), float64(runtimeNeeded)/float64(platforms.GIB))))
		}
		if err := psRaisePreflightBlockers(blockers); err != nil {
			return nil, err
		}
		return &PolystrataPreflightResult{
			Platform: sys, Architecture: arch, VenvCreator: resolvedCreator, ReuseExistingVenv: reusableVenv,
			OutFreeBytes: outFree, RuntimeRequired: runtimeNeeded,
		}, nil
	}
	var avx512 *bool
	if sys == "Linux" || sys == "Windows" {
		probe := opts.CPUFeaturesProbe
		if probe == nil {
			probe = platforms.CPUFeaturesSnapshot
		}
		feats, _, _ := probe(sys)
		if b, ok := feats["avx512"].(bool); ok {
			avx512 = &b
		}
	}
	modelNeeded, exact := psEstimateModelDiskBytes(sys, opts.Backend, resFam, resMod, opts.GGUFPath, opts.Resume, opts.DataDir, avx512)
	hint := ""
	if !exact && resFam == "" && resMod == "" && opts.GGUFPath == "" {
		hint = " (conservative fallback because --family/--model were not specified; pass --family and --model for an exact requirement)"
	}
	dataFree, dataDev := psDiskFreeAndDev(opts.DataDir, opts.DiskFreeFn)
	if outFree != nil && dataFree != nil && outDev != nil && dataDev != nil && *outDev == *dataDev {
		if combined := runtimeNeeded + modelNeeded; *outFree < combined {
			blockers = append(blockers, psDiskBlocker(*outFree, combined,
				fmt.Sprintf("Insufficient free disk space: %.1f GiB available, at least %.1f GiB required.%s", float64(*outFree)/float64(platforms.GIB), float64(combined)/float64(platforms.GIB), hint)))
		}
	} else {
		if outFree != nil && *outFree < runtimeNeeded {
			blockers = append(blockers, psDiskBlocker(*outFree, runtimeNeeded,
				fmt.Sprintf("Insufficient disk space at --out: %.1f GiB available, at least %.1f GiB required.", float64(*outFree)/float64(platforms.GIB), float64(runtimeNeeded)/float64(platforms.GIB))))
		}
		if dataFree != nil && *dataFree < modelNeeded {
			blockers = append(blockers, psDiskBlocker(*dataFree, modelNeeded,
				fmt.Sprintf("Insufficient disk space at --data-dir: %.1f GiB available, at least %.1f GiB required.%s", float64(*dataFree)/float64(platforms.GIB), float64(modelNeeded)/float64(platforms.GIB), hint)))
		}
	}
	if err := psRaisePreflightBlockers(blockers); err != nil {
		return nil, err
	}
	return &PolystrataPreflightResult{
		Platform: sys, Architecture: arch, ResolvedFamily: resFam, ResolvedModel: resMod,
		VenvCreator: resolvedCreator, ReuseExistingVenv: reusableVenv,
		OutFreeBytes: outFree, DataFreeBytes: dataFree,
		RuntimeRequired: runtimeNeeded, ModelReq: modelNeeded, DiskEstimateExact: exact,
	}, nil
}
