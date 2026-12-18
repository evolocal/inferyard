package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	ExclusivityExclusive      = "exclusive"
	ExclusivityExternal       = "external"
	ExclusivityUnknown        = "unknown"
	exclusivityProbeTimeout   = 2 * time.Second
	maxExclusivityDetailConns = 32
)

type ExternalConnDetail struct {
	PID      int    `json:"pid,omitempty"`
	Command  string `json:"command,omitempty"`
	Address  string `json:"address,omitempty"`
	Excluded bool   `json:"excluded,omitempty"`
}

type ExternalConnProbe struct {
	Status      string               `json:"status"`
	DetectedAt  string               `json:"detected_at,omitempty"`
	Clients     []string             `json:"clients,omitempty"`
	Count       int                  `json:"count,omitempty"`
	Port        int                  `json:"port,omitempty"`
	SelfPID     int                  `json:"self_pid,omitempty"`
	ExcludePIDs []int                `json:"exclude_pids,omitempty"`
	Connections []ExternalConnDetail `json:"connections,omitempty"`
}

func InitialExclusivityEvidenceFromProbe(res ExternalConnProbe) *ExclusivityEvidence {
	if res.Status != ExclusivityExternal {
		return nil
	}
	return &ExclusivityEvidence{
		DetectedAt:  cmp.Or(res.DetectedAt, time.Now().UTC().Format(time.RFC3339Nano)),
		Source:      "initial",
		Port:        res.Port,
		SelfPID:     res.SelfPID,
		ExcludePIDs: slices.Clone(res.ExcludePIDs),
		Clients:     slices.Clone(res.Clients),
		Connections: slices.Clone(res.Connections),
	}
}

type lsofExecFunc func(ctx context.Context, port int) (stdout, stderr []byte, exitCode int, err error)

var (
	lsofRunner         lsofExecFunc = runLsofEstablished
	probePortFunc                   = probePortWithLsof
	descendantPIDsFunc              = descendantPIDsOf
	lookupLsofOnce                  = sync.OnceValues(func() (string, error) { return exec.LookPath("lsof") })
)

func ProbePortExternalConnections(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
	if port <= 0 || port > 65535 {
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	return probePortFunc(ctx, port, excludePIDs)
}

func probePortWithLsof(ctx context.Context, port int, excludePIDs []int) ExternalConnProbe {
	var nativeFallback ExternalConnProbe
	hasNativeExternal := false
	if canUseNativeIdleProbe(ctx) {
		probe, resolved, attrFallback := probeServerPortNative(port, excludePIDs)
		if resolved {
			return probe
		}
		if attrFallback {
			nativeFallback, hasNativeExternal = probe, true
		}
	}
	if runtime.GOOS == "windows" {
		if hasNativeExternal {
			return nativeFallback
		}
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	res := probePortUsingRunner(ctx, port, excludePIDs, lsofRunner)
	if res.Status == ExclusivityUnknown && hasNativeExternal {
		return nativeFallback
	}
	return res
}

func canUseNativeIdleProbe(ctx context.Context) bool {
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	return lsofRunner != nil && reflect.ValueOf(lsofRunner).Pointer() == reflect.ValueOf(runLsofEstablished).Pointer()
}

func probePortUsingRunner(ctx context.Context, port int, excludePIDs []int, runner lsofExecFunc) ExternalConnProbe {
	if port <= 0 || port > 65535 || runner == nil {
		return ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	}
	probeCtx, cancel := context.WithTimeout(cmp.Or[context.Context](ctx, context.Background()), exclusivityProbeTimeout)
	defer cancel()

	stdout, stderr, exitCode, err := runner(probeCtx, port)
	if early, done := resolveLsofRunnerOutcome(probeCtx, port, stdout, stderr, exitCode, err); done {
		return early
	}

	selfPID := os.Getpid()
	exclude, serverPIDs := buildProbeExclusions(selfPID, excludePIDs)
	sockets := parseLsofEstablishedSockets(stdout)
	clients, matched, hasUnexcluded := classifyLsofEstablished(sockets, port, exclude, serverPIDs)
	if len(clients) > 0 && hasUnexcluded && addDescendantExclusions(selfPID, exclude) {
		clients, matched, _ = classifyLsofEstablished(sockets, port, exclude, serverPIDs)
	}
	if len(clients) == 0 {
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}
	}
	return ExternalConnProbe{
		Status:      ExclusivityExternal,
		DetectedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		Clients:     clients,
		Count:       len(clients),
		Port:        port,
		SelfPID:     selfPID,
		ExcludePIDs: sortedExcludePIDs(exclude),
		Connections: matched,
	}
}

func resolveLsofRunnerOutcome(probeCtx context.Context, port int, stdout, stderr []byte, exitCode int, err error) (ExternalConnProbe, bool) {
	unknown := ExternalConnProbe{Status: ExclusivityUnknown, Port: port}
	if err == nil {
		if exitCode != 0 {
			return unknown, true
		}
		return ExternalConnProbe{}, false
	}
	if probeCtx.Err() != nil || errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return unknown, true
	}
	if exitCode == 1 && len(bytes.TrimSpace(stdout)) == 0 && len(bytes.TrimSpace(stderr)) == 0 {
		return ExternalConnProbe{Status: ExclusivityExclusive, Port: port}, true
	}
	return unknown, true
}

func buildProbeExclusions(selfPID int, excludePIDs []int) (map[int]bool, map[int]bool) {
	exclude := make(map[int]bool, len(excludePIDs)+4)
	exclude[selfPID] = true
	serverPIDs := make(map[int]bool, len(excludePIDs))
	for _, pid := range excludePIDs {
		if pid > 0 {
			exclude[pid] = true
			serverPIDs[pid] = true
		}
	}
	return exclude, serverPIDs
}

func addDescendantExclusions(selfPID int, exclude map[int]bool) bool {
	if descendantPIDsFunc == nil {
		return false
	}
	added := false
	for _, pid := range descendantPIDsFunc(selfPID) {
		if pid > 0 && !exclude[pid] {
			exclude[pid] = true
			added = true
		}
	}
	return added
}

func sortedExcludePIDs(exclude map[int]bool) []int {
	if len(exclude) == 0 {
		return nil
	}
	pids := make([]int, 0, len(exclude))
	for pid, ok := range exclude {
		if ok && pid > 0 {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids
}

func (s *Service) ProbeServiceConnections(ctx context.Context, serviceID string) ExternalConnProbe {
	id := strings.TrimSpace(serviceID)
	if id == "" {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	s.mu.Lock()
	entry := s.findManagedEntryLocked(id)
	if entry == nil {
		s.mu.Unlock()
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	port, exclude := cmp.Or(entry.state.Port, portFromEndpoint(entry.state.Endpoint)), entryProcessPIDsLocked(entry)
	s.mu.Unlock()
	if port <= 0 {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	return ProbePortExternalConnections(ctx, port, exclude)
}

func (s *Service) ProbeEndpointConnections(ctx context.Context, endpoint string, extraExcludePIDs ...int) ExternalConnProbe {
	port := portFromEndpoint(endpoint)
	if port <= 0 {
		return ExternalConnProbe{Status: ExclusivityUnknown}
	}
	exclude := s.managedPIDsOnPort(port)
	for _, pid := range extraExcludePIDs {
		if pid > 0 {
			exclude = append(exclude, pid)
		}
	}
	return ProbePortExternalConnections(ctx, port, exclude)
}

func (s *Service) managedPIDsOnPort(port int) []int {
	if port <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var pids []int
	s.forEachActiveEntryLocked(func(e *engineEntry) {
		if entryEffectivePort(e) == port {
			pids = append(pids, entryProcessPIDsLocked(e)...)
		}
	})
	return pids
}
