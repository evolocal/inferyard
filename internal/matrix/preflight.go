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

// Probes provides injectable host admission probes.
type Probes struct {
	HostDirty    func(ctx context.Context) bool
	AvailableRAM func(ctx context.Context) int64
	FreeVRAM     func(ctx context.Context) *int64
	ProcessNames func(ctx context.Context) map[string]struct{}
	Sleep        func(ctx context.Context, d time.Duration) error
}

// DefaultProbes returns live OS probes for host admission checks.
func DefaultProbes() Probes { return DefaultProbesWithStatePath("") }

// DefaultProbesWithStatePath returns live OS probes using an optional host state path override.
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
	if ctx == nil {
		ctx = context.Background()
	}
	snap, err := platforms.EnvironmentSnapshot(ctx, map[string]any{})
	if err != nil {
		return 0
	}
	if avail, ok := optionalInt64(snap["mem_available_bytes"]); ok && avail > 0 {
		return avail
	}
	return 0
}

func defaultFreeVRAM(ctx context.Context) *int64 {
	if ctx == nil {
		ctx = context.Background()
	}
	snap := platforms.NVIDIASnapshotFresh(ctx)
	if asString(snap["status"]) != "observed" {
		return nil
	}
	devices, ok := asSliceOfMaps(snap["devices"])
	if !ok || len(devices) == 0 {
		return nil
	}
	var maxFree int64
	found := false
	for _, dev := range devices {
		if v, ok := strictInt64(dev["memory_free_bytes"]); ok && (!found || v > maxFree) {
			maxFree, found = v, true
		}
	}
	if !found {
		return nil
	}
	return &maxFree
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

// CheckOnce returns the first failing admission reason, or "" when admissible.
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
	if policy.MinAvailableRAMGiB != nil && float64(probes.AvailableRAM(ctx)) < (*policy.MinAvailableRAMGiB)*float64(GiB) {
		return "available_ram_below_threshold"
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

// Admit retries transient admission failures with exponential backoff while failing fast on
// host_lock_dirty and vram_unobservable.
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
		if reason == "" || reason == "host_lock_dirty" || reason == "vram_unobservable" {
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
