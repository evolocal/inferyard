//go:build windows

package remotenode

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"inferyard/internal/supervisor/proctree"
)

func currentUID() int {
	return 0
}

func startWindowsBackgroundAgent(stateDir string, argv []string) (int, error) {
	pidPath := filepath.Join(stateDir, AgentPIDFilename)
	if id, ok := readAgentPIDIdentity(pidPath); ok {
		if same, err := (proctree.Ops{}).SameProcess(id); err == nil && same {
			return int(id.PID), nil
		}
	}
	logPath := filepath.Join(stateDir, "agent.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = stateDir
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: winCreateNewProcessGroup | winCreateNoWindow,
	}
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		return 0, startErr
	}
	pid := cmd.Process.Pid
	ticks, _ := proctree.StartTicks(int64(pid))
	_ = writeAtomicPrivateJSON(pidPath, map[string]any{
		"pid":         pid,
		"start_ticks": ticks,
	})
	_ = cmd.Process.Release()
	return pid, nil
}
