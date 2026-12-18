package runtime

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"inferyard/internal/config"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const llamaCppSlotsDebugAdapter = "llama_cpp_b11146_v1"

// PreflightOptions configures StaticPreflight behavior and provides optional test seams.
type PreflightOptions struct {
	Diagnostic        bool
	EnvironmentPolicy map[string]any
	Bundle            map[string]any
	MaterializedMLX   *embedded.MLXMaterialized

	PlatformSystem     string
	ProcessStartTicks  func(pid int) (int64, error)
	InspectLiveProcess func(pid int) (platforms.LiveProcessSnapshot, error)
	VerifyListener     func(host string, port int, rootPID int, allowChildren bool) (int, string, error)
	ObserveWorkers     func(rootPID int) ([]map[string]any, error)
	ReadProcessEnvVar  func(pid int, key string) (string, bool, error)
	EnvironmentFn      func(ctx context.Context, constants map[string]any) (map[string]any, error)
	DiskFreeFn         func(path string) (int64, error)
	BackendGPUFn       func(ctx context.Context, system, backend string) (map[string]any, error)
	HasMappedInodeFn   func(pid int, device uint32, inode uint64) (bool, error)
}

// PreflightResult captures the verified host, process, file, and environment identity produced by StaticPreflight.
type PreflightResult struct {
	Identity             map[string]any
	Files                []config.FileIdentity
	Origin               string
	Address              string
	Port                 int
	Process              map[string]any
	Environment          map[string]any
	EnvironmentAdmission map[string]any
	DiskFreeBytes        int64
	LocalEngine          map[string]any
	RuntimeLibraryHashes map[string]any
	Bundle               map[string]any
	ProcessStartTicksFn  func(pid int) (int64, error)
}

// StatFile captures regular-file metadata without hashing, matching platforms/identity.py:stat_file.
func StatFile(targetPath string) (config.FileIdentity, error) {
	if targetPath == "" {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	if !info.Mode().IsRegular() {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	resolved, err := evidence.ResolvePath(targetPath)
	if err != nil {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	dev, ino, ok := platforms.FileDeviceInode(resolved)
	if !ok {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	return config.FileIdentity{
		Path:    resolved,
		Size:    info.Size(),
		Device:  dev,
		Inode:   ino,
		MtimeNS: info.ModTime().UnixNano(),
	}, nil
}

// ServiceOrigin parses rawURL into (originURL, resolvedAddress, port), matching identity.py:service_origin.
func ServiceOrigin(rawURL string) (string, string, int, error) {
	_, addr, port, err := resolveOrigin(rawURL, false)
	if err != nil {
		return "", "", 0, err
	}
	return rawURL, addr, port, nil
}

// ResolveLoopbackOrigin validates and resolves rawURL to a numeric loopback origin,
// matching platforms/identity.py:resolve_loopback_origin.
func ResolveLoopbackOrigin(rawURL string) (string, string, int, error) {
	if err := config.ValidateEndpoint(rawURL); err != nil {
		return "", "", 0, err
	}
	return resolveOrigin(rawURL, true)
}

func resolveOrigin(rawURL string, checkLoopback bool) (string, string, int, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return "", "", 0, &evidence.PreflightError{Code: "endpoint_pid_mismatch"}
	}
	port := 80
	if parsed.Scheme == "https" {
		port = 443
	}
	if ps := parsed.Port(); ps != "" {
		p, pErr := strconv.Atoi(ps)
		if pErr != nil || p < 1 || p > 65535 {
			return "", "", 0, &evidence.PreflightError{Code: "endpoint_pid_mismatch"}
		}
		port = p
	}
	address := parsed.Hostname()
	if strings.EqualFold(address, "localhost") {
		addrs, lErr := net.LookupHost("localhost")
		if lErr != nil || len(addrs) == 0 {
			return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
		}
		sort.Strings(addrs)
		chosen := ""
		for _, a := range addrs {
			ip, ipErr := netip.ParseAddr(a)
			if checkLoopback && (ipErr != nil || !ip.IsLoopback()) {
				return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
			}
			if a == "127.0.0.1" {
				chosen = a
			} else if chosen == "" {
				chosen = a
			}
		}
		address = chosen
	}
	host := address
	if strings.Contains(address, ":") {
		host = "[" + address + "]"
	}
	return fmt.Sprintf("%s://%s:%d", parsed.Scheme, host, port), address, port, nil
}

// CheckResources validates available host memory and output disk space against cfg["output"],
// matching platforms/identity.py:check_resources.
func CheckResources(cfg map[string]any, available any, freeDisk int64) error {
	avail, ok := strictInt64(available)
	if !ok {
		return &evidence.PreflightError{Code: "system_memory_unavailable"}
	}
	out := asMap(cfg["output"])
	minMem, _ := strictInt64(out["min_available_memory_bytes"])
	minDisk, _ := strictInt64(out["min_disk_bytes"])
	if avail < minMem {
		return &evidence.PreflightError{Code: "insufficient_available_memory"}
	}
	if freeDisk < minDisk {
		return &evidence.PreflightError{Code: "insufficient_output_disk"}
	}
	return nil
}

// StaticPreflight runs read-only host, file, library manifest, live process, listener, slots-debug,
// local-engine binding, GPU, resource, and environment admission checks, matching identity.py:static_preflight.
func StaticPreflight(ctx context.Context, cfg map[string]any, opts PreflightOptions) (PreflightResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return PreflightResult{}, err
	}
	system := opts.PlatformSystem
	if system == "" {
		system = platforms.PlatformName()
	}
	eng := asMap(cfg["engine"])
	backend := asString(eng["backend"])
	if backend == "" {
		backend = "cpu"
	}
	if system != "Linux" && system != "Windows" && system != "Darwin" {
		return PreflightResult{}, &evidence.PreflightError{Code: "unsupported_platform"}
	}
	if (backend == "metal" && system != "Darwin") || ((backend == "cuda" || backend == "hip") && system == "Darwin") {
		return PreflightResult{}, &evidence.PreflightError{Code: "unsupported_backend_platform"}
	}
	origin, address, port, err := ServiceOrigin(asString(asMap(cfg["endpoint"])["url"]))
	if err != nil {
		return PreflightResult{}, err
	}

	adapterName := asString(eng["adapter"])
	isLocalEngine := evidence.IsLocalConfig(cfg)
	if !isLocalEngine && (adapterName == "kvmem" || adapterName == "ninfer") && system != "Windows" {
		return PreflightResult{}, &evidence.PreflightError{Code: "lab_adapter_requires_windows"}
	}

	envFn := opts.EnvironmentFn
	if envFn == nil {
		envFn = platforms.EnvironmentSnapshot
	}
	diskFreeFn := opts.DiskFreeFn
	if diskFreeFn == nil {
		diskFreeFn = platforms.DiskFreeBytes
	}
	ancestor := platforms.ExistingAncestor(asString(asMap(cfg["output"])["root"]))

	var (
		localEngine map[string]any
		identities  []config.FileIdentity
		processInfo map[string]any
		libHashes   map[string]any
		procErr     error

		env    map[string]any
		envErr error

		gpuExtra map[string]any
		gpuErr   error

		diskFree int64
		diskErr  error
	)

	var wg sync.WaitGroup
	wg.Add(3)

	// 1. Asset integrity & live service process/listener binding verification.
	go func() {
		defer wg.Done()
		switch {
		case isLocalEngine:
			localEngine, identities, processInfo, procErr = verifyLocalEnginePreflight(ctx, cfg, system, opts)
		case adapterName == "kvmem" || adapterName == "ninfer":
			var labModelID, labEngineID config.FileIdentity
			labModelID, labEngineID, identities, libHashes, procErr = bindLabFiles(ctx, cfg)
			if procErr == nil {
				processInfo, procErr = verifyLabProcess(cfg, labModelID, labEngineID, origin, address, port, opts)
			}
		default:
			identities, libHashes, procErr = bindNonLocalFiles(ctx, cfg)
			if procErr == nil {
				processInfo, procErr = verifyNonLocalProcess(cfg, identities[0], identities[1], address, port, system, identities, opts)
			}
		}
	}()

	// 2. Host environment snapshot.
	go func() {
		defer wg.Done()
		env, envErr = envFn(ctx, nil)
	}()

	// 3. Output disk free space probe.
	go func() {
		defer wg.Done()
		diskFree, diskErr = diskFreeFn(ancestor)
	}()

	// 4. Optional backend GPU probe (independent of environment snapshot).
	if backend != "" && backend != "cpu" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn := opts.BackendGPUFn
			if fn == nil {
				fn = backendGPUPlatform
			}
			gpuExtra, gpuErr = fn(ctx, system, backend)
		}()
	}

	wg.Wait()

	// Preserve deterministic error precedence identical to sequential execution.
	if procErr != nil {
		return PreflightResult{}, procErr
	}
	if envErr != nil {
		return PreflightResult{}, envErr
	}
	if gpuErr != nil {
		return PreflightResult{}, gpuErr
	}
	for k, v := range gpuExtra {
		env[k] = v
	}
	if diskErr != nil {
		return PreflightResult{}, diskErr
	}
	if err := CheckResources(cfg, env["mem_available_bytes"], diskFree); err != nil {
		return PreflightResult{}, err
	}

	envAdm := EnvironmentAdmission(asMap(cfg["conditions"]), env, opts.Diagnostic, opts.EnvironmentPolicy)
	if blockers, _ := envAdm["blockers"].([]string); len(blockers) > 0 {
		return PreflightResult{}, &evidence.PreflightError{Code: "frozen_environment_mismatch"}
	}
	for _, item := range identities {
		if !item.Unchanged() {
			return PreflightResult{}, &evidence.PreflightError{Code: "identity_file_changed"}
		}
	}

	identityDoc := map[string]any{
		"origin":                origin,
		"process":               processInfo,
		"environment":           env,
		"verification":          "verified",
		"environment_admission": envAdm,
		"device_preflight": map[string]any{
			"hardware": map[string]any{"disk_free_bytes": diskFree},
		},
	}
	if localEngine != nil {
		identityDoc["local_engine"] = localEngine
	}
	return PreflightResult{
		Identity:             identityDoc,
		Files:                identities,
		Origin:               origin,
		Address:              address,
		Port:                 port,
		Process:              processInfo,
		Environment:          env,
		EnvironmentAdmission: envAdm,
		DiskFreeBytes:        diskFree,
		LocalEngine:          localEngine,
		RuntimeLibraryHashes: libHashes,
		Bundle:               opts.Bundle,
		ProcessStartTicksFn:  opts.ProcessStartTicks,
	}, nil
}
