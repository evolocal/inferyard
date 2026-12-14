package core

import (
	"cmp"
	"encoding/json"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/l10n"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	defaultGracefulStopTimeout = 4 * time.Second
	maxKillStopTimeout         = 2 * time.Second
	treeStopPollInterval       = 10 * time.Millisecond
)

type (
	engineProcessIdentity = proctree.Identity
	engineProcessRow      = proctree.Row
	boundedProcessOutput  = proctree.BoundedOutput
)

var (
	engineProcessTableFunc    = proctree.Table
	engineProcessParentReader = proctree.ReadParent
	engineProcessGroupReader  = proctree.ReadGroup
)

func (s *Service) procOps() proctree.Ops {
	return proctree.Ops{
		Table:      engineProcessTableFunc,
		ReadParent: engineProcessParentReader,
		ReadGroup:  engineProcessGroupReader,
		ReadTicks:  s.processTicks,
	}
}

func applyNonLocalFastStartEnv(cmd *exec.Cmd, family string) {
	defaults := preparation.FastStartEnvDefaults(family)
	if len(defaults) == 0 {
		return
	}
	env := os.Environ()
	idxByKey := make(map[string]int, len(env))
	for i, pair := range env {
		if key, _, ok := strings.Cut(pair, "="); ok && key != "" {
			idxByKey[key] = i
		}
	}
	keys := make([]string, 0, len(defaults))
	for k := range defaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		v := defaults[k]
		if proctree.IsBlockedEnv(k, v) {
			continue
		}
		if idx, ok := idxByKey[k]; ok {
			if _, cur, _ := strings.Cut(env[idx], "="); strings.TrimSpace(cur) != "" {
				continue
			}
			if out == nil {
				out = slices.Clone(env)
			}
			out[idx] = k + "=" + v
			continue
		}
		if out == nil {
			out = slices.Clone(env)
		}
		out = append(out, k+"="+v)
	}
	if out != nil {
		cmd.Env = out
	}
}

func configureEngineProcess(cmd *exec.Cmd, startup Startup) error {
	if !startup.Local {
		if startup.WorkingDirectory != "" {
			cmd.Dir = startup.WorkingDirectory
		}
		applyNonLocalFastStartEnv(cmd, startup.Family)
		return nil
	}
	cmd.Dir = startup.WorkingDirectory
	environment := map[string]string{}
	for _, pair := range os.Environ() {
		if key, value, ok := strings.Cut(pair, "="); ok && key != "" && !proctree.IsBlockedEnv(key, value) {
			environment[key] = value
		}
	}
	if runtime.GOOS != "windows" && len(environment["TMPDIR"]) > 60 {
		if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
			environment["TMPDIR"] = "/tmp"
		}
	}
	for key, value := range startup.Environment {
		if !proctree.IsBlockedEnv(key, value) {
			environment[key] = value
		}
	}
	if startup.Family == "vllm" && !startup.LANAccess {
		if strings.TrimSpace(environment["VLLM_HOST_IP"]) == "" {
			environment["VLLM_HOST_IP"] = "127.0.0.1"
		}
		if strings.TrimSpace(environment["GLOO_SOCKET_IFNAME"]) == "" {
			for _, name := range []string{"lo0", "lo"} {
				if iface, err := net.InterfaceByName(name); err == nil && iface.Flags&net.FlagLoopback != 0 {
					environment["GLOO_SOCKET_IFNAME"] = name
					break
				}
			}
		}
	}
	environment = preparation.ApplyFastStartEnvDefaults(startup.Family, environment)
	keys := make([]string, 0, len(environment))
	for key, value := range environment {
		if !proctree.IsBlockedEnv(key, value) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	cmd.Env = make([]string, 0, len(keys))
	for _, key := range keys {
		cmd.Env = append(cmd.Env, key+"="+environment[key])
	}
	return proctree.IsolateProcess(cmd)
}

func (s *Service) sameEngineProcess(p engineProcessIdentity) (bool, error) {
	return s.procOps().SameProcess(p)
}

func ownerProcesses(owner engineOwner) []engineProcessIdentity {
	return append([]engineProcessIdentity{{PID: owner.PID, StartTicks: owner.StartTicks}}, owner.Workers...)
}

func (s *Service) refreshEngineTree(owner *engineOwner, path string) error {
	return s.refreshEngineTreeMode(owner, path, false)
}

func (s *Service) refreshEngineTreeMode(owner *engineOwner, path string, allowExitedRootGroup bool) error {
	if !owner.Local {
		return nil
	}
	workers, err := s.procOps().DiscoverWorkers(
		proctree.Identity{PID: owner.PID, StartTicks: owner.StartTicks},
		owner.ProcessGroup, owner.Workers, allowExitedRootGroup,
	)
	if err != nil {
		return err
	}
	next := *owner
	next.Workers = workers
	if reflect.DeepEqual(next, *owner) {
		return nil
	}
	if path != "" {
		if err := replaceEngineOwner(path, *owner, next); err != nil {
			return err
		}
	}
	*owner = next
	return nil
}

func replaceEngineOwner(path string, expected, next engineOwner) error {
	unlock, err := lockEngineOwner(path)
	if err != nil {
		return err
	}
	defer unlock()
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var current engineOwner
	if json.Unmarshal(raw, &current) != nil || !reflect.DeepEqual(current, expected) {
		return os.ErrInvalid
	}
	raw, err = json.Marshal(next)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Dir(path), path, raw, 0)
}

func (s *Service) ownedTreeAlive(owner *engineOwner, path string) (bool, error) {
	return s.ownedTreeAliveMode(owner, path, false)
}

func (s *Service) ownedTreeAliveMode(owner *engineOwner, path string, allowExitedRootGroup bool) (bool, error) {
	if err := s.refreshEngineTreeMode(owner, path, allowExitedRootGroup); err != nil {
		return false, err
	}
	alive := false
	for _, p := range ownerProcesses(*owner) {
		same, err := s.sameEngineProcess(p)
		if err != nil {
			return false, err
		}
		alive = alive || same
	}
	return alive, nil
}

func (s *Service) signalEngineTreeMode(owner *engineOwner, path string, sig os.Signal, allowExitedRootGroup bool) error {
	if err := s.refreshEngineTreeMode(owner, path, allowExitedRootGroup); err != nil {
		return err
	}
	for _, p := range ownerProcesses(*owner) {
		if _, err := s.sameEngineProcess(p); err != nil {
			return err
		}
	}
	for _, p := range ownerProcesses(*owner) {
		same, err := s.sameEngineProcess(p)
		if err != nil {
			return err
		}
		if !same {
			continue
		}
		if err = s.signalOwnedPID(p.PID, sig); err != nil {
			if same, checkErr := s.sameEngineProcess(p); checkErr != nil || same {
				return err
			}
		}
	}
	return nil
}

func (s *Service) terminateOwnedTree(owner *engineOwner, path string) *ApiError {
	return s.terminateOwnedTreeMode(owner, path, false)
}

func (s *Service) terminateOwnedTreeMode(owner *engineOwner, path string, liveSession bool) *ApiError {
	_, apiErr := s.terminateOwnedTreeWithWait(owner, path, liveSession, nil)
	return apiErr
}

func (s *Service) waitOwnedTreeExit(owner *engineOwner, path string, groupVerified bool, timeout time.Duration, waitCh <-chan error, reaped bool) (alive, nextReaped bool, err error) {
	alive, err = s.ownedTreeAliveMode(owner, path, groupVerified)
	if err != nil || !alive {
		return alive, reaped, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(treeStopPollInterval)
	defer ticker.Stop()
	for {
		var ch <-chan error
		if !reaped {
			ch = waitCh
		}
		select {
		case <-ch:
			reaped = true
		case <-ticker.C:
		case <-timer.C:
			alive, err = s.ownedTreeAliveMode(owner, path, groupVerified)
			return alive, reaped, err
		}
		alive, err = s.ownedTreeAliveMode(owner, path, groupVerified)
		if err != nil || !alive {
			return alive, reaped, err
		}
	}
}

func (s *Service) terminateOwnedTreeWithWait(owner *engineOwner, path string, liveSession bool, waitCh <-chan error) (bool, *ApiError) {
	termTimeout := cmp.Or(s.orphanStopTimeout, defaultGracefulStopTimeout)
	killTimeout := min(termTimeout, maxKillStopTimeout)
	groupVerified := liveSession
	reaped := false
	for _, step := range []struct {
		sig     os.Signal
		timeout time.Duration
	}{
		{sig: syscall.SIGTERM, timeout: termTimeout},
		{sig: os.Kill, timeout: killTimeout},
	} {
		if err := s.signalEngineTreeMode(owner, path, step.sig, groupVerified); err != nil {
			return reaped, orphanIdentityError()
		}
		groupVerified = true
		var alive bool
		var err error
		alive, reaped, err = s.waitOwnedTreeExit(owner, path, groupVerified, step.timeout, waitCh, reaped)
		if err != nil {
			return reaped, orphanIdentityError()
		}
		if !alive {
			return reaped, nil
		}
	}
	return reaped, &ApiError{Code: "engine_stop_failed", Message: l10n.TR("core.engine.err.tree_stop_failed")}
}

func buildOwnerPIDSnapshot(statePID int64, owner engineOwner) []int {
	raw := make([]int, 0, 2+len(owner.Workers))
	for _, pid := range []int64{statePID, owner.PID} {
		if pid > 0 {
			raw = append(raw, int(pid))
		}
	}
	for _, w := range owner.Workers {
		if w.PID > 0 {
			raw = append(raw, int(w.PID))
		}
	}
	return proctree.UniquePositivePIDs(raw)
}

func (s *Service) syncEntryPIDSnapshot(e *engineEntry) {
	if e == nil {
		return
	}
	snap := buildOwnerPIDSnapshot(e.owner.PID, e.owner)
	s.mu.Lock()
	if e.state.Pid > 0 {
		snap = buildOwnerPIDSnapshot(e.state.Pid, e.owner)
	}
	e.pidSnapshot = snap
	s.mu.Unlock()
}

func (s *Service) refreshEntryTree(e *engineEntry) error {
	if e == nil {
		return nil
	}
	err := s.refreshEngineTree(&e.owner, e.ownerPath)
	s.syncEntryPIDSnapshot(e)
	return err
}

func (s *Service) finishEngineTree(e *engineEntry) *ApiError {
	if !e.state.Local {
		return nil
	}
	return s.terminateOwnedTreeMode(&e.owner, e.ownerPath, true)
}
