package localnode

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"

	"inferyard/internal/preparation"
	"inferyard/studio/internal/core/proctree"
)

// ProcessOps abstracts OS process inspection and signaling so unit tests can inject
// failure/mismatch cases while production uses native proctree primitives.
type ProcessOps struct {
	ReadTicks    func(pid int64) (int64, error)
	Signal       func(pid int64, sig os.Signal) error
	Isolate      func(cmd *exec.Cmd) error
	GracefulWait time.Duration
}

func (p ProcessOps) readTicks(pid int64) (int64, error) {
	if p.ReadTicks != nil {
		return p.ReadTicks(pid)
	}
	return proctree.StartTicks(pid)
}

func (p ProcessOps) signal(pid int64, sig os.Signal) error {
	if p.Signal != nil {
		return p.Signal(pid, sig)
	}
	return proctree.SignalPID(pid, sig)
}

func (p ProcessOps) isolate(cmd *exec.Cmd) error {
	if p.Isolate != nil {
		return p.Isolate(cmd)
	}
	return proctree.IsolateProcess(cmd)
}

func (p ProcessOps) gracefulWait() time.Duration {
	if p.GracefulWait > 0 {
		return p.GracefulWait
	}
	return 1500 * time.Millisecond
}

// VerifyAndStop checks that pid currently matches expectedTicks before sending SIGTERM
// (and escalating to SIGKILL if it refuses to exit while still holding expectedTicks).
// If identity is unreadable or mismatched, it sends 0 signals and returns ErrIdentityUnverified.
func VerifyAndStop(ops ProcessOps, pid, expectedTicks int64, reaped <-chan struct{}) error {
	alive, err := verifyExactIdentity(ops, pid, expectedTicks)
	if err != nil || !alive {
		return err
	}
	if err := sendStopSignal(ops, pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("signal SIGTERM pid=%d: %w", pid, err)
	}
	gone, err := waitUntilGone(ops, pid, expectedTicks, reaped, ops.gracefulWait())
	if err != nil || gone {
		return err
	}
	return escalateKill(ops, pid, expectedTicks, reaped)
}

func verifyExactIdentity(ops ProcessOps, pid, expectedTicks int64) (bool, error) {
	if pid <= 0 || expectedTicks <= 0 {
		return false, fmt.Errorf("%w: invalid recorded identity (%d, %d)", ErrIdentityUnverified, pid, expectedTicks)
	}
	ticks, err := ops.readTicks(pid)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || ticks <= 0 {
		return false, fmt.Errorf("%w: unreadable pid=%d (%v)", ErrIdentityUnverified, pid, err)
	}
	if ticks != expectedTicks {
		return false, fmt.Errorf("%w: pid=%d start_ticks mismatch want=%d got=%d", ErrIdentityUnverified, pid, expectedTicks, ticks)
	}
	return true, nil
}

func escalateKill(ops ProcessOps, pid, expectedTicks int64, reaped <-chan struct{}) error {
	ticks, err := ops.readTicks(pid)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || ticks <= 0 {
		return fmt.Errorf("%w: unreadable before SIGKILL pid=%d (%v)", ErrIdentityUnverified, pid, err)
	}
	if ticks != expectedTicks {
		return nil
	}
	if err := sendStopSignal(ops, pid, os.Kill); err != nil {
		return fmt.Errorf("signal SIGKILL pid=%d: %w", pid, err)
	}
	gone, err := waitUntilGone(ops, pid, expectedTicks, reaped, time.Second)
	if err != nil {
		return err
	}
	if !gone {
		return fmt.Errorf("process pid=%d did not exit after SIGKILL", pid)
	}
	return nil
}

func sendStopSignal(ops ProcessOps, pid int64, sig os.Signal) error {
	err := ops.signal(pid, sig)
	if err == nil || errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func waitUntilGone(ops ProcessOps, pid, expectedTicks int64, reaped <-chan struct{}, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		if isReaped(reaped) {
			return true, nil
		}
		ticks, err := ops.readTicks(pid)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil || ticks <= 0 {
			return false, fmt.Errorf("%w: unreadable while waiting pid=%d (%v)", ErrIdentityUnverified, pid, err)
		}
		if ticks != expectedTicks {
			return true, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		sleepOrReaped(reaped, min(10*time.Millisecond, remaining))
	}
}

func isReaped(reaped <-chan struct{}) bool {
	if reaped == nil {
		return false
	}
	select {
	case <-reaped:
		return true
	default:
		return false
	}
}

func sleepOrReaped(reaped <-chan struct{}, d time.Duration) {
	if reaped == nil {
		time.Sleep(d)
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-reaped:
	case <-timer.C:
	}
}

func cleanupOrphanChild(ops ProcessOps, cmd *exec.Cmd, pid, ticks int64) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if pid > 0 && ticks > 0 {
		if err := VerifyAndStop(ops, pid, ticks, nil); err != nil {
			_ = cmd.Process.Kill()
		}
	} else {
		_ = cmd.Process.Kill()
	}
	_ = cmd.Wait()
}

// scrubbedChildEnv mirrors Studio core's engine_process_tree child env filtering so
// secrets, tokens, URL credentials, and unsafe loader hooks never leak into spawned services.
func scrubbedChildEnv(extra []string) []string {
	return scrubbedChildEnvForFamily(extra, "")
}

func scrubbedChildEnvForFamily(extra []string, family string) []string {
	environment := make(map[string]string)
	applyScrubbedEnvPairs(environment, os.Environ(), false)
	applyScrubbedEnvPairs(environment, extra, true)
	if strings.TrimSpace(family) != "" {
		environment = preparation.ApplyFastStartEnvDefaults(family, environment)
	}

	keys := make([]string, 0, len(environment))
	for key := range environment {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+environment[key])
	}
	return out
}

func applyScrubbedEnvPairs(dst map[string]string, pairs []string, deleteBlocked bool) {
	for _, pair := range pairs {
		key, value, ok := parseSafeEnvPair(pair)
		if !ok {
			continue
		}
		if proctree.IsBlockedEnv(key, value) {
			if deleteBlocked {
				delete(dst, key)
			}
			continue
		}
		dst[key] = value
	}
}

func parseSafeEnvPair(pair string) (string, string, bool) {
	key, value, ok := strings.Cut(pair, "=")
	if !ok || key == "" || strings.ContainsRune(key, 0) || strings.ContainsRune(value, 0) {
		return "", "", false
	}
	return key, value, true
}
