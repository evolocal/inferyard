package remotenode

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
)

func assertPathNotExist(t *testing.T, path, label string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s removed, err=%v", label, err)
	}
}

func TestAutostartManifestsRenderAllPlatformsWithoutHostSideEffects(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "isolated-node")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	explicitCmd := []string{"/opt/inferyard/inferyardd", "node", "connect", "--state-dir", stateDir}

	// 1. macOS LaunchAgent plist.
	plistBytes, err := RenderLaunchAgentPlist(stateDir, explicitCmd)
	if err != nil {
		t.Fatalf("RenderLaunchAgentPlist: %v", err)
	}
	var xmlCheck any
	if err := xml.Unmarshal(plistBytes, &xmlCheck); err != nil {
		t.Fatalf("invalid plist XML: %v\n%s", err, string(plistBytes))
	}
	plistText := string(plistBytes)
	for _, want := range []string{"io.inferyard.agent", "/opt/inferyard/inferyardd", "connect", stateDir, "<true/>"} {
		if !strings.Contains(plistText, want) {
			t.Fatalf("plist missing %q:\n%s", want, plistText)
		}
	}
	macDir := filepath.Join(root, "launch-agents")
	macMgr := &AutostartManager{StateDir: stateDir, GOOS: "darwin", Directories: map[string]string{"launch_agents": macDir}}
	macRes, err := macMgr.Install(context.Background(), AutostartInstallOptions{Command: explicitCmd})
	if err != nil || macRes.Mode != "launch_agent" || macRes.Path != filepath.Join(macDir, LaunchAgentFilename) {
		t.Fatalf("mac Install = (%+v, %v)", macRes, err)
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("plutil", "-lint", macRes.Path).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint: %v\n%s", err, string(out))
		}
	}

	// 2. Linux systemd unit + unquoted WorkingDirectory + ExecStart escaping + validation.
	sdCmd := func(dir string) []string { return []string{"/opt/inferyard/inferyardd", "node", "connect", "--state-dir", dir} }
	if plain, err := RenderSystemdUnit("/tmp/isolated-node", sdCmd("/tmp/isolated-node")); err != nil ||
		!strings.Contains(plain, "\nWorkingDirectory=/tmp/isolated-node\n") || strings.Contains(plain, `WorkingDirectory="`) {
		t.Fatalf("plain systemd unit invalid (err=%v):\n%s", err, plain)
	}
	pctDir := "/tmp/my state 100% dir"
	if pct, err := RenderSystemdUnit(pctDir, sdCmd(pctDir)); err != nil ||
		!strings.Contains(pct, "\nWorkingDirectory=/tmp/my state 100%% dir\n") || strings.Contains(pct, `WorkingDirectory="`) {
		t.Fatalf("pct WorkingDirectory invalid (err=%v):\n%s", err, pct)
	}
	specialDir := `/tmp/dir with "quote" %pct $HOME\slash`
	unit, err := RenderSystemdUnit(specialDir, []string{`/opt/my "bin" $v/inferyardd`, "node", "connect", "--state-dir", specialDir})
	if err != nil || !strings.Contains(unit, `ExecStart="/opt/my \"bin\" $v/inferyardd" `) ||
		!strings.Contains(unit, `\"quote\"`) || !strings.Contains(unit, `%%pct $$HOME\\slash`) ||
		!strings.Contains(unit, "\nWorkingDirectory=/tmp/dir with \"quote\" %%pct $HOME\\slash\n") {
		t.Fatalf("systemd escaping failed (err=%v):\n%s", err, unit)
	}
	for _, bad := range []string{"bad\nline", "bad\rline", "bad\x00nul"} {
		if _, err := RenderSystemdUnit("/tmp/isolated-node", []string{bad}); err == nil {
			t.Fatalf("must reject ExecStart %q", bad)
		}
	}
	for _, badDir := range []string{
		"", "relative/dir", " /tmp/leading", "/tmp/trailing ",
		"/tmp/bad\nline", "/tmp/bad\rline", "/tmp/bad\x00nul", "/tmp/a\tb", "/tmp/a\x1fb", "/tmp/a\x7fb",
	} {
		if _, err := RenderSystemdUnit(badDir, explicitCmd); err == nil {
			t.Fatalf("must reject WorkingDirectory %q", badDir)
		}
	}
	if runtime.GOOS != "windows" {
		sdDir := filepath.Join(root, "systemd")
		sdMgr := &AutostartManager{StateDir: stateDir, GOOS: "linux", Directories: map[string]string{"systemd": sdDir}}
		sdRes, err := sdMgr.Install(context.Background(), AutostartInstallOptions{Command: explicitCmd})
		if err != nil || sdRes.Mode != "systemd_user" || sdRes.Path != filepath.Join(sdDir, SystemdUnitFilename) {
			t.Fatalf("systemd Install = (%+v, %v)", sdRes, err)
		}
		if sdBody, _ := os.ReadFile(sdRes.Path); !strings.Contains(string(sdBody), `"/opt/inferyard/inferyardd" "node" "connect"`) ||
			!strings.Contains(string(sdBody), "\nWorkingDirectory="+stateDir+"\n") {
			t.Fatalf("unexpected systemd unit:\n%s", string(sdBody))
		}
	}

	// 3. Linux fallback script + POSIX shell quoting + JSON {pid,start_ticks} identity.
	fbDir := filepath.Join(root, "fallback")
	fbMgr := &AutostartManager{StateDir: stateDir, GOOS: "linux", Directories: map[string]string{"fallback": fbDir}}
	fbRes, err := fbMgr.Install(context.Background(), AutostartInstallOptions{Command: explicitCmd})
	if err != nil || fbRes.Mode != "background_script" || fbRes.Path != filepath.Join(fbDir, FallbackScriptFilename) {
		t.Fatalf("fallback Install = (%+v, %v)", fbRes, err)
	}
	fbRaw, _ := os.ReadFile(fbRes.Path)
	fbText := string(fbRaw)
	if !strings.HasPrefix(fbText, "#!/bin/sh\n") || !strings.Contains(fbText, "/opt/inferyard/inferyardd node connect --state-dir") ||
		!strings.Contains(fbText, `"start_ticks"`) || strings.Contains(fbText, "echo $! >") {
		t.Fatalf("unexpected fallback script:\n%s", fbText)
	}
	if runtime.GOOS != "windows" {
		if out, err := exec.Command("sh", "-n", fbRes.Path).CombinedOutput(); err != nil {
			t.Fatalf("sh -n fallback failed: %v\n%s", err, string(out))
		}
		verifyFallbackScriptParsers(t, fbText)
	}

	// 4. Windows registry_run command + quoting + env override.
	t.Setenv(WindowsRunKeyEnvVar, `HKCU\Software\InferYardEnvTest`)
	if got := WindowsRunKey(""); got != `HKCU\Software\InferYardEnvTest` {
		t.Fatalf("WindowsRunKey = %q", got)
	}
	winCmd, err := WindowsRunCommand(stateDir, `HKCU\Software\InferYardTest`, []string{`C:\Program Files\InferYard\inferyardd.exe`, "node", "connect", "--state-dir", `C:\Users\me\my dir\`})
	wantHead := []string{"reg", "add", `HKCU\Software\InferYardTest`, "/v", WindowsRunValue, "/t", "REG_SZ", "/d"}
	if err != nil || !slices.Equal(winCmd[:8], wantHead) || winCmd[9] != "/f" ||
		!strings.Contains(winCmd[8], `"C:\Program Files\InferYard\inferyardd.exe" node connect --state-dir "C:\Users\me\my dir\\"`) {
		t.Fatalf("WindowsRunCommand = (%#v, %v)", winCmd, err)
	}
	winMgr := &AutostartManager{StateDir: stateDir, GOOS: "windows", RegistryKey: `HKCU\Software\InferYardTest`}
	if winRes, err := winMgr.Install(context.Background(), AutostartInstallOptions{Command: explicitCmd}); err != nil ||
		winRes.Mode != "registry_run" || winRes.Value != WindowsRunValue || len(winRes.Command) == 0 {
		t.Fatalf("win Install = (%+v, %v)", winRes, err)
	}
}

func TestAutostartActivateUninstallAndLinuxPIDCleanup(t *testing.T) {
	// 1. macOS activate + uninstall.
	t.Run("darwin", func(t *testing.T) {
		stateDir, laDir := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "LaunchAgents")
		var calls [][]string
		uid := 502
		mgr := &AutostartManager{
			StateDir: stateDir, GOOS: "darwin", Directories: map[string]string{"launch_agents": laDir}, UID: &uid,
			Runner: func(_ context.Context, argv []string) ([]byte, error) { calls = append(calls, slices.Clone(argv)); return nil, nil },
		}
		res, err := mgr.Install(context.Background(), AutostartInstallOptions{
			Activate: true, Command: []string{"/bin/inferyardd", "node", "connect", "--state-dir", stateDir},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteAutostartMarker(stateDir, res); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 2 || calls[0][1] != "bootout" || calls[1][1] != "bootstrap" {
			t.Fatalf("darwin install calls = %#v", calls)
		}
		unRes, err := mgr.Uninstall(context.Background(), true)
		if err != nil || !unRes.Removed || len(calls) != 3 || calls[2][1] != "bootout" {
			t.Fatalf("darwin Uninstall = (%+v, %v), calls=%#v", unRes, err, calls)
		}
		assertPathNotExist(t, res.Path, "plist")
		assertPathNotExist(t, filepath.Join(stateDir, AutostartMarkerFilename), "autostart.json")
	})

	// 2. Linux systemd fallback + verified JSON PID cleanup + no blind kill.
	t.Run("linux_fallback_and_pid_cleanup", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("requires POSIX paths")
		}
		stateDir, xdgDir := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "xdg")
		t.Setenv("XDG_CONFIG_HOME", xdgDir)
		hasSD := true
		mgr := &AutostartManager{
			StateDir: stateDir, GOOS: "linux", HasSystemd: &hasSD,
			Runner: func(_ context.Context, argv []string) ([]byte, error) {
				if argv[0] == "systemctl" {
					return nil, errors.New("dbus unavailable")
				}
				return nil, nil
			},
		}
		res, err := mgr.Install(context.Background(), AutostartInstallOptions{
			Activate: true, Command: []string{"/usr/bin/inferyardd", "node", "connect", "--state-dir", stateDir},
		})
		if err != nil || res.Mode != "background_script" {
			t.Fatalf("linux fallback = (%+v, %v)", res, err)
		}
		assertPathNotExist(t, filepath.Join(xdgDir, "systemd", "user", SystemdUnitFilename), "systemd unit")

		pidPath := filepath.Join(stateDir, AgentPIDFilename)
		// (a) Verified JSON identity -> Uninstall terminates helper & removes agent.pid.
		procJSON := startStandaloneEchoProc(t)
		if err := writeAtomicPrivateJSON(pidPath, proctree.Identity{PID: procJSON.pid, StartTicks: procJSON.startTicks}); err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Uninstall(context.Background(), true); err != nil {
			t.Fatalf("Uninstall(json): %v", err)
		}
		select {
		case <-procJSON.exited:
		case <-time.After(4 * time.Second):
			t.Fatalf("JSON agent.pid %d not terminated", procJSON.pid)
		}
		assertPathNotExist(t, pidPath, "agent.pid")

		// (b) Plain int & (c) mismatched start_ticks -> delete agent.pid without killing process.
		for _, tc := range []struct {
			label string
			write func(*standaloneEchoProc) error
		}{
			{"plain-int", func(p *standaloneEchoProc) error { return os.WriteFile(pidPath, []byte(strconv.FormatInt(p.pid, 10)+"\n"), 0o600) }},
			{"mismatched-ticks", func(p *standaloneEchoProc) error {
				return writeAtomicPrivateJSON(pidPath, proctree.Identity{PID: p.pid, StartTicks: p.startTicks + 1})
			}},
		} {
			proc := startStandaloneEchoProc(t)
			if err := tc.write(proc); err != nil {
				t.Fatal(err)
			}
			if _, err := mgr.Uninstall(context.Background(), true); err != nil {
				t.Fatalf("Uninstall(%s): %v", tc.label, err)
			}
			assertPathNotExist(t, pidPath, tc.label)
			assertProcStillAlive(t, proc, tc.label)
		}

		// Refuse plain ints, PID <= 1, os.Getpid(), and start_ticks <= 0.
		for _, bad := range []string{
			"1\n", "0\n", fmt.Sprintf("%d\n", os.Getpid()),
			`{"pid":1,"start_ticks":100}`, fmt.Sprintf(`{"pid":%d,"start_ticks":100}`, os.Getpid()), `{"pid":99999,"start_ticks":0}`,
		} {
			_ = os.WriteFile(pidPath, []byte(bad), 0o600)
			if _, ok := readAgentPIDIdentity(pidPath); ok {
				t.Fatalf("must refuse %q", bad)
			}
		}
	})

	// 3. Windows activate + NoSpawn + uninstall.
	t.Run("windows", func(t *testing.T) {
		stateDir := filepath.Join(t.TempDir(), "win-state")
		var calls [][]string
		spawned := 0
		key := `HKCU\Software\InferYardWinTest`
		mgr := &AutostartManager{
			StateDir: stateDir, GOOS: "windows", RegistryKey: key,
			Runner:  func(_ context.Context, argv []string) ([]byte, error) { calls = append(calls, slices.Clone(argv)); return nil, nil },
			Spawner: func(_ string, _ []string) (int, error) { spawned++; return 4242, nil },
		}
		winCmd := []string{`C:\inferyardd.exe`, "node", "connect", "--state-dir", stateDir}
		if res, err := mgr.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: winCmd}); err != nil || spawned != 1 || res.PID == nil || *res.PID != 4242 {
			t.Fatalf("win Install = (%+v, %v), spawned=%d", res, err, spawned)
		}
		if res, err := mgr.Install(context.Background(), AutostartInstallOptions{Activate: true, NoSpawn: true, Command: winCmd}); err != nil || spawned != 1 || res.PID != nil {
			t.Fatalf("win NoSpawn = (%+v, %v), spawned=%d", res, err, spawned)
		}
		if _, err := mgr.Uninstall(context.Background(), true); err != nil {
			t.Fatalf("win Uninstall: %v", err)
		}
		if last := calls[len(calls)-1]; !slices.Equal(last, []string{"reg", "delete", key, "/v", WindowsRunValue, "/f"}) {
			t.Fatalf("reg delete = %#v", last)
		}
	})
}

func assertProcStillAlive(t *testing.T, proc *standaloneEchoProc, label string) {
	t.Helper()
	select {
	case <-proc.exited:
		t.Fatalf("%s must not kill pid %d", label, proc.pid)
	case <-time.After(150 * time.Millisecond):
	}
	if same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: proc.pid, StartTicks: proc.startTicks}); err != nil || !same {
		t.Fatalf("%s pid %d not alive: same=%v err=%v", label, proc.pid, same, err)
	}
}

func verifyFallbackScriptParsers(t *testing.T, script string) {
	t.Helper()
	var statLine, pidLine string
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, `"/proc/$1/stat"`) && strings.Contains(line, "awk") {
			statLine = strings.Replace(strings.TrimSpace(line), `"/proc/$1/stat"`, `"$1"`, 1)
		}
		if strings.Contains(line, "OLD_ID=") {
			pidLine = strings.TrimSpace(line)
		}
	}
	if statLine == "" || pidLine == "" {
		t.Fatalf("missing stat/pid parsers:\n%s", script)
	}
	dir := t.TempDir()
	runCheck := func(name, content, cmdline, want string, wantErr bool) {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, []byte(content), 0o600)
		out, err := exec.Command("sh", "-c", cmdline, "sh", p).Output()
		if (err != nil) != wantErr || strings.TrimSpace(string(out)) != want {
			t.Fatalf("%s = (%q, %v), want (%q, err=%v)", name, string(out), err, want, wantErr)
		}
	}
	runCheck("valid.stat", "4321 (my (agent) 1) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 987654 20\n", statLine, "987654", false)
	runCheck("zombie.stat", "4321 (agent) Z 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 987654 20\n", statLine, "", true)
	pidCmd := "PID_FILE=\"$1\"; " + pidLine + "; printf '%s' \"$OLD_ID\""
	runCheck("json.pid", "{\"pid\":4321,\"start_ticks\":987654}\n", pidCmd, "4321 987654", false)
	runCheck("plain.pid", "4321\n", pidCmd, "", false)
}
