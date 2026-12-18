package matrix

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestPreflightAdmitFailFastNonRetryable(t *testing.T) {
	t.Run("vram_unobservable", func(t *testing.T) {
		minVRAM := 8.0
		vramCalls := 0
		sleepCalls := 0
		probes := Probes{
			HostDirty:    func(context.Context) bool { return false },
			AvailableRAM: func(context.Context) int64 { return 64 * GiB },
			FreeVRAM: func(context.Context) *int64 {
				vramCalls++
				return nil
			},
			ProcessNames: func(context.Context) map[string]struct{} { return nil },
			Sleep: func(context.Context, time.Duration) error {
				sleepCalls++
				return nil
			},
		}
		reason, err := Admit(context.Background(), PreflightPolicy{MinFreeVRAMGiB: &minVRAM}, probes, 0, -1)
		if err != nil {
			t.Fatalf("Admit unexpected error: %v", err)
		}
		if reason != "vram_unobservable" {
			t.Fatalf("reason = %q, want vram_unobservable", reason)
		}
		if vramCalls != 1 || sleepCalls != 0 {
			t.Fatalf("expected immediate fail-fast without sleep: vramCalls=%d sleepCalls=%d", vramCalls, sleepCalls)
		}
	})

	t.Run("host_lock_dirty", func(t *testing.T) {
		dirtyCalls := 0
		sleepCalls := 0
		probes := Probes{
			HostDirty: func(context.Context) bool {
				dirtyCalls++
				return true
			},
			AvailableRAM: func(context.Context) int64 { return 64 * GiB },
			FreeVRAM:     func(context.Context) *int64 { v := int64(24 * GiB); return &v },
			ProcessNames: func(context.Context) map[string]struct{} { return nil },
			Sleep: func(context.Context, time.Duration) error {
				sleepCalls++
				return nil
			},
		}
		reason, err := Admit(context.Background(), PreflightPolicy{}, probes, 0, -1)
		if err != nil {
			t.Fatalf("Admit unexpected error: %v", err)
		}
		if reason != "host_lock_dirty" {
			t.Fatalf("reason = %q, want host_lock_dirty", reason)
		}
		if dirtyCalls != 1 || sleepCalls != 0 {
			t.Fatalf("expected immediate fail-fast without sleep: dirtyCalls=%d sleepCalls=%d", dirtyCalls, sleepCalls)
		}
	})
}

func TestPreflightAdmitExponentialBackoffAndRecovery(t *testing.T) {
	t.Run("transient_exhaustion_exponential_backoff", func(t *testing.T) {
		minVRAM := 16.0
		lowVRAM := int64(4 * GiB)
		var sleeps []time.Duration
		vramCalls := 0
		probes := Probes{
			HostDirty:    func(context.Context) bool { return false },
			AvailableRAM: func(context.Context) int64 { return 64 * GiB },
			FreeVRAM: func(context.Context) *int64 {
				vramCalls++
				return &lowVRAM
			},
			ProcessNames: func(context.Context) map[string]struct{} { return nil },
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		}
		reason, err := Admit(context.Background(), PreflightPolicy{MinFreeVRAMGiB: &minVRAM}, probes, 0, -1)
		if err != nil {
			t.Fatalf("Admit unexpected error: %v", err)
		}
		if reason != "free_vram_below_threshold" {
			t.Fatalf("reason = %q, want free_vram_below_threshold", reason)
		}
		wantSleeps := []time.Duration{
			500 * time.Millisecond,
			1 * time.Second,
			2 * time.Second,
			4 * time.Second,
		}
		if vramCalls != defaultPreflightAttempts || !slices.Equal(sleeps, wantSleeps) {
			t.Fatalf("vramCalls=%d sleeps=%v, want attempts=%d sleeps=%v", vramCalls, sleeps, defaultPreflightAttempts, wantSleeps)
		}
	})

	t.Run("transient_recovers_mid_retry", func(t *testing.T) {
		var sleeps []time.Duration
		calls := 0
		probes := Probes{
			HostDirty:    func(context.Context) bool { return false },
			AvailableRAM: func(context.Context) int64 { return 64 * GiB },
			FreeVRAM:     func(context.Context) *int64 { v := int64(24 * GiB); return &v },
			ProcessNames: func(context.Context) map[string]struct{} {
				calls++
				if calls < 3 {
					return map[string]struct{}{"llama-server": {}}
				}
				return map[string]struct{}{}
			},
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
		}
		reason, err := Admit(context.Background(), PreflightPolicy{ForbidProcesses: []string{"llama-server"}}, probes, 0, -1)
		if err != nil {
			t.Fatalf("Admit unexpected error: %v", err)
		}
		if reason != "" {
			t.Fatalf("reason = %q, want empty on recovery", reason)
		}
		wantSleeps := []time.Duration{500 * time.Millisecond, 1 * time.Second}
		if calls != 3 || !slices.Equal(sleeps, wantSleeps) {
			t.Fatalf("calls=%d sleeps=%v, want calls=3 sleeps=%v", calls, sleeps, wantSleeps)
		}
	})
}
