package matrix

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	rt "inferyard/internal/runtime"
	"inferyard/internal/supervisor/proctree"
)

const (
	defaultPreflightAttempts = 5
	defaultPreflightSettle   = 500 * time.Millisecond
	maxPreflightSettle       = 4 * time.Second
)

type Probes struct {
	HostDirty    func(ctx context.Context) bool
	AvailableRAM func(ctx context.Context) int64
	FreeVRAM     func(ctx context.Context) *int64
	ProcessNames func(ctx context.Context) map[string]struct{}
	Sleep        func(ctx context.Context, d time.Duration) error
}

func DefaultProbes() Probes { return DefaultProbesWithStatePath("") }

func DefaultProbesWithStatePath(statePath string) Probes {
	return Probes{
		HostDirty:    func(context.Context) bool { return defaultHostDirty(statePath) },
		AvailableRAM: defaultAvailableRAM,
		FreeVRAM:     defaultFreeVRAM,
		ProcessNames: defaultProcessNames,
		Sleep:        sleepWithContext,
	}
}

func (p Probes) withDefaults() Probes {
	def := DefaultProbes()
	if p.HostDirty == nil {
		p.HostDirty = def.HostDirty
	}
	if p.AvailableRAM == nil {
		p.AvailableRAM = def.AvailableRAM
	}
	if p.FreeVRAM == nil {
		p.FreeVRAM = def.FreeVRAM
	}
	if p.ProcessNames == nil {
		p.ProcessNames = def.ProcessNames
	}
	if p.Sleep == nil {
		p.Sleep = def.Sleep
	}
	return p
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		if ctx != nil {
			return ctx.Err()
		}
		return nil
	}
	if ctx == nil {
		time.Sleep(d)
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func defaultHostDirty(statePath string) bool {
	resolved, err := rt.ResolveHostStatePath(statePath)
	if err != nil {
		return false
	}
	raw, err := hostlock.ReadStateBytes(resolved)
	if err != nil {
		return true
	}
	if raw == nil {
		return false
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return true
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return true
	}
	if !asBool(doc["dirty"]) {
		return false
	}
	token, _ := RecoveryFields(resolved, nil, platforms.ProcessStartTicks)
	return token == ""
}

func defaultAvailableRAM(ctx context.Context) int64 {
	return availableRAMFromEnv(ctx, platforms.EnvironmentSnapshot)
}

func availableRAMFromEnv(ctx context.Context, envFn func(context.Context, map[string]any) (map[string]any, error)) int64 {
	if ctx == nil {
		ctx = context.Background()
	}
	snap, err := envFn(ctx, map[string]any{})
	if err != nil {
		return -1
	}
	if avail, ok := optionalInt64(snap["mem_available_bytes"]); ok && avail >= 0 {
		return avail
	}
	return -1
}

func maxObservedFreeVRAM(snap map[string]any) *int64 {
	if snap == nil || asString(snap["status"]) != "observed" {
		return nil
	}
	devices, ok := asSliceOfMaps(snap["devices"])
	if !ok || len(devices) == 0 {
		return nil
	}
	var maxFree int64
	found := false
	for _, dev := range devices {
		if v, ok := strictInt64(dev["memory_free_bytes"]); ok && v >= 0 && (!found || v > maxFree) {
			maxFree, found = v, true
		}
	}
	if !found {
		return nil
	}
	return &maxFree
}

func isUnifiedMemoryEnv(snap map[string]any) bool {
	if snap == nil {
		return false
	}
	if gpu, ok := snap["gpu"].(map[string]any); ok {
		if devices, ok := asSliceOfMaps(gpu["devices"]); ok {
			for _, dev := range devices {
				if strings.EqualFold(asString(dev["memory_kind"]), "shared_host") {
					return true
				}
			}
		}
	}
	if strings.EqualFold(asString(snap["platform"]), "darwin") {
		arch := strings.ToLower(strings.TrimSpace(asString(snap["architecture"])))
		if arch == "arm64" || arch == "aarch64" {
			return true
		}
		if strings.Contains(strings.ToLower(asString(snap["cpu_model"])), "apple") {
			return true
		}
	}
	return false
}

func isAbsentNVIDIAReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case "", "nvidia_smi_not_found", "no_nvidia_devices", "unsupported_platform":
		return true
	default:
		return false
	}
}

func freeVRAMFromProbes(
	ctx context.Context,
	platform string,
	nvidiaFn func(context.Context) map[string]any,
	gpuDetectFn func(context.Context, string) map[string]any,
	envFn func(context.Context, map[string]any) (map[string]any, error),
) *int64 {
	if ctx == nil {
		ctx = context.Background()
	}
	nvSnap := nvidiaFn(ctx)
	if v := maxObservedFreeVRAM(nvSnap); v != nil {
		return v
	}
	if gpuDetectFn != nil && !strings.EqualFold(platform, "darwin") {
		if v := maxObservedFreeVRAM(gpuDetectFn(ctx, platform)); v != nil {
			return v
		}
	}
	if !isAbsentNVIDIAReason(asString(nvSnap["reason"])) {
		return nil
	}
	if envFn == nil {
		return nil
	}
	envSnap, err := envFn(ctx, map[string]any{})
	if err != nil {
		return nil
	}
	if gpu, ok := envSnap["gpu"].(map[string]any); ok {
		if v := maxObservedFreeVRAM(gpu); v != nil {
			return v
		}
	}
	if isUnifiedMemoryEnv(envSnap) {
		if avail, ok := optionalInt64(envSnap["mem_available_bytes"]); ok && avail >= 0 {
			return &avail
		}
	}
	return nil
}

func defaultFreeVRAM(ctx context.Context) *int64 {
	return freeVRAMFromProbes(ctx, platforms.PlatformName(), platforms.NVIDIASnapshotFresh, platforms.DetectGPUs, platforms.EnvironmentSnapshot)
}

func defaultProcessNames(_ context.Context) map[string]struct{} {
	names := make(map[string]struct{})
	rows, err := proctree.TableFresh()
	if err != nil {
		return names
	}
	for _, row := range rows {
		if exe, err := platforms.ProcessExecutable(int(row.PID)); err == nil && exe != "" {
			if norm := normalizeProcessName(filepath.Base(exe)); norm != "" {
				names[norm] = struct{}{}
			}
		}
	}
	return names
}

func normalizeProcessName(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".exe")
}

func CheckOnce(ctx context.Context, policy PreflightPolicy, probes Probes) string {
	probes = probes.withDefaults()
	if probes.HostDirty(ctx) {
		return "host_lock_dirty"
	}
	if len(policy.ForbidProcesses) > 0 {
		running := probes.ProcessNames(ctx)
		for _, name := range policy.ForbidProcesses {
			if _, exists := running[normalizeProcessName(name)]; exists {
				return "residual_process"
			}
		}
	}
	if policy.MinAvailableRAMGiB != nil {
		avail := probes.AvailableRAM(ctx)
		if avail < 0 {
			return "ram_unobservable"
		}
		if float64(avail) < (*policy.MinAvailableRAMGiB)*float64(GiB) {
			return "available_ram_below_threshold"
		}
	}
	if policy.MinFreeVRAMGiB != nil {
		free := probes.FreeVRAM(ctx)
		if free == nil {
			return "vram_unobservable"
		}
		if float64(*free) < (*policy.MinFreeVRAMGiB)*float64(GiB) {
			return "free_vram_below_threshold"
		}
	}
	return ""
}

func Admit(ctx context.Context, policy PreflightPolicy, probes Probes, attempts int, settle time.Duration) (string, error) {
	probes = probes.withDefaults()
	if attempts <= 0 {
		attempts = defaultPreflightAttempts
	}
	if settle < 0 {
		settle = defaultPreflightSettle
	}
	var reason string
	for attempt := range attempts {
		if ctx != nil && ctx.Err() != nil {
			return "", ctx.Err()
		}
		reason = CheckOnce(ctx, policy, probes)
		if reason == "" || reason == "host_lock_dirty" || reason == "vram_unobservable" || reason == "ram_unobservable" {
			return reason, nil
		}
		if attempt+1 < attempts {
			step := settle
			capDur := max(maxPreflightSettle, settle)
			for range attempt {
				if step >= capDur/2 {
					step = capDur
					break
				}
				step *= 2
			}
			if err := probes.Sleep(ctx, min(step, capDur)); err != nil {
				return "", err
			}
		}
	}
	return reason, nil
}
