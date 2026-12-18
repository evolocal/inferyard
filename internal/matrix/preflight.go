package matrix

import (
	"context"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	rt "inferyard/internal/runtime"
)

const (
	defaultPreflightAttempts = 5
	defaultPreflightSettle   = 500 * time.Millisecond
	maxPreflightSettle       = 4 * time.Second
)

func isNonRetryablePreflightReason(reason string) bool {
	return reason == "host_lock_dirty" || reason == "vram_unobservable"
}

func preflightBackoffDuration(base time.Duration, attempt int) time.Duration {
	if base <= 0 {
		return 0
	}
	if attempt < 0 {
		attempt = 0
	}
	capDur := maxPreflightSettle
	if base > capDur {
		capDur = base
	}
	step := base
	for i := 0; i < attempt; i++ {
		if step >= capDur/2 {
			return capDur
		}
		step *= 2
	}
	if step > capDur {
		return capDur
	}
	return step
}

// Probes provides injectable host admission probes matching matrix/preflight.py:Probes.
type Probes struct {
	HostDirty    func(ctx context.Context) bool
	AvailableRAM func(ctx context.Context) int64
	FreeVRAM     func(ctx context.Context) *int64
	ProcessNames func(ctx context.Context) map[string]struct{}
	Sleep        func(ctx context.Context, d time.Duration) error
}

// DefaultProbes returns live OS probes for host admission checks.
func DefaultProbes() Probes {
	return DefaultProbesWithStatePath("")
}

// DefaultProbesWithStatePath returns live OS probes using an optional host state path override.
func DefaultProbesWithStatePath(statePath string) Probes {
	return Probes{
		HostDirty: func(_ context.Context) bool {
			return defaultHostDirty(statePath)
		},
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
	statePath = resolved
	raw, err := hostlock.ReadStateBytes(statePath)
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
	dirty, _ := doc["dirty"].(bool)
	if !dirty {
		return false
	}
	token, _ := RecoveryFields(statePath, nil, platforms.ProcessStartTicks)
	return token == ""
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
		if v, ok := strictInt64(dev["memory_free_bytes"]); ok {
			if !found || v > maxFree {
				maxFree = v
				found = true
			}
		}
	}
	if !found {
		return nil
	}
	return &maxFree
}

func normalizeProcessName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.TrimSuffix(lower, ".exe")
}

// CheckOnce returns the first failing admission reason, or "" when the host is admissible.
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

// Admit retries transient admission failures with exponential backoff (500ms -> 1s -> 2s -> 4s
// by default) to let memory from a prior trial settle, while failing fast on non-self-healing
// conditions such as host_lock_dirty and vram_unobservable.
func Admit(
	ctx context.Context,
	policy PreflightPolicy,
	probes Probes,
	attempts int,
	settle time.Duration,
) (string, error) {
	probes = probes.withDefaults()
	if attempts <= 0 {
		attempts = defaultPreflightAttempts
	}
	if settle < 0 {
		settle = defaultPreflightSettle
	}
	var reason string
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx != nil && ctx.Err() != nil {
			return "", ctx.Err()
		}
		reason = CheckOnce(ctx, policy, probes)
		if reason == "" || isNonRetryablePreflightReason(reason) {
			return reason, nil
		}
		if attempt+1 < attempts {
			if err := probes.Sleep(ctx, preflightBackoffDuration(settle, attempt)); err != nil {
				return "", err
			}
		}
	}
	return reason, nil
}
