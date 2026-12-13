package remotenode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"inferyard/studio/internal/core/proctree"
)

func TestAutostartInstallReplacesRunningLinuxService(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("linux autostart replacement test requires POSIX paths")
	}

	t.Run("systemd_enable_and_restart", func(t *testing.T) {
		root := evalSymlinksOrClean(t.TempDir())
		stateDir, sdDir := filepath.Join(root, "state"), filepath.Join(root, "systemd")
		var calls [][]string
		mgr := &AutostartManager{
			StateDir:    stateDir,
			GOOS:        "linux",
			Directories: map[string]string{"systemd": sdDir},
			Runner: func(_ context.Context, argv []string) ([]byte, error) {
				calls = append(calls, slices.Clone(argv))
				return nil, nil
			},
		}
		wantCalls := [][]string{
			{"systemctl", "--user", "daemon-reload"},
			{"systemctl", "--user", "enable", SystemdUnitFilename},
			{"systemctl", "--user", "restart", SystemdUnitFilename},
		}
		v1Cmd := []string{"/opt/inferyard/1.2.3/inferyardd", "node", "connect", "--state-dir", stateDir}
		res, err := mgr.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: v1Cmd})
		if err != nil || res.Mode != "systemd_user" || !equalCommandSlices(calls, wantCalls) {
			t.Fatalf("initial systemd Install = (%+v, %v), calls=%#v", res, err, calls)
		}

		calls = nil
		v2Cmd := []string{"/opt/inferyard/1.2.4/inferyardd", "node", "connect", "--state-dir", stateDir}
		if _, err := mgr.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: v2Cmd}); err != nil || !equalCommandSlices(calls, wantCalls) {
			t.Fatalf("upgrade systemd Install err=%v calls=%#v want=%#v", err, calls, wantCalls)
		}
		if body, err := os.ReadFile(res.Path); err != nil || !strings.Contains(string(body), "/opt/inferyard/1.2.4/inferyardd") {
			t.Fatalf("unit file not updated to 1.2.4: err=%v body=%s", err, string(body))
		}
	})

	t.Run("fallback_stops_verified_pid_only", func(t *testing.T) {
		root := evalSymlinksOrClean(t.TempDir())
		stateDir, fbDir := filepath.Join(root, "state"), filepath.Join(root, "fallback")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		pidPath := filepath.Join(stateDir, AgentPIDFilename)
		cmdV2 := []string{"/opt/inferyard/1.2.4/inferyardd", "node", "connect", "--state-dir", stateDir}

		// Verified JSON agent.pid is terminated BEFORE start-agent.sh runs.
		oldProc := startStandaloneEchoProc(t)
		if err := writeAtomicPrivateJSON(pidPath, proctree.Identity{PID: oldProc.pid, StartTicks: oldProc.startTicks}); err != nil {
			t.Fatal(err)
		}
		ranScript := false
		mgr := &AutostartManager{
			StateDir:    stateDir,
			GOOS:        "linux",
			Directories: map[string]string{"fallback": fbDir},
			Runner: func(_ context.Context, _ []string) ([]byte, error) {
				ranScript = true
				if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("agent.pid still existed before fallback script ran: err=%v", err)
				}
				if oldProc.isAlive() {
					t.Errorf("verified old agent pid=%d still alive before fallback script ran", oldProc.pid)
				}
				return nil, nil
			},
		}
		res, err := mgr.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: cmdV2})
		if err != nil || res.Mode != "background_script" || !ranScript {
			t.Fatalf("fallback Install = (%+v, %v), ranScript=%v", res, err, ranScript)
		}

		// Legacy plain-int agent.pid is deleted WITHOUT killing unrelated process.
		plainProc := startStandaloneEchoProc(t)
		if err := os.WriteFile(pidPath, []byte(strconv.FormatInt(plainProc.pid, 10)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mgr.Runner = func(_ context.Context, _ []string) ([]byte, error) { return nil, nil }
		if _, err := mgr.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: cmdV2}); err != nil {
			t.Fatalf("fallback Install(plain pid): %v", err)
		}
		if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected legacy plain agent.pid removed, err=%v", err)
		}
		assertProcStillAlive(t, plainProc, "fallback install with legacy plain-int agent.pid")
	})
}

func evalSymlinksOrClean(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func equalCommandSlices(got, want [][]string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !slices.Equal(got[i], want[i]) {
			return false
		}
	}
	return true
}
