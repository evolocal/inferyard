package matrix

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/supervisor"
)

// liveServiceSnapshot stores immutable process identity and status snapshots in memory
// keyed by canonical supervisor root so reopened supervisors stop leftover services
// without writing transient receipt.json files to disk.
type liveServiceSnapshot struct {
	id         string
	dir        string
	logPath    string
	port       int
	pid        int
	startTicks int64
	status     string
	served     string
	family     string
	exitedCh   chan struct{}
}

var (
	liveServicesMu     sync.Mutex
	liveServicesByRoot = map[string]map[string]liveServiceSnapshot{}
)

func canonicalSupervisorRoot(root string) string {
	cleaned := filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func (s *ServiceSupervisor) registerLiveServiceLocked(svc *managedService) {
	if s == nil || svc == nil {
		return
	}
	key := canonicalSupervisorRoot(s.root)
	snap := liveServiceSnapshot{
		id:         svc.id,
		dir:        svc.dir,
		logPath:    svc.logPath,
		port:       svc.port,
		pid:        svc.pid,
		startTicks: svc.startTicks,
		status:     svc.status,
		served:     svc.served,
		family:     asString(svc.record["family"]),
		exitedCh:   svc.exitedCh,
	}
	liveServicesMu.Lock()
	byID := liveServicesByRoot[key]
	if byID == nil {
		byID = map[string]liveServiceSnapshot{}
		liveServicesByRoot[key] = byID
	}
	byID[svc.id] = snap
	liveServicesMu.Unlock()
}

func (s *ServiceSupervisor) unregisterLiveServiceLocked(serviceID string) {
	if s == nil || serviceID == "" {
		return
	}
	key := canonicalSupervisorRoot(s.root)
	liveServicesMu.Lock()
	if byID := liveServicesByRoot[key]; byID != nil {
		delete(byID, serviceID)
		if len(byID) == 0 {
			delete(liveServicesByRoot, key)
		}
	}
	liveServicesMu.Unlock()
}

func (s *ServiceSupervisor) loadReceipts() {
	// 1. Adopt any in-memory live services tracked under the same supervisor root.
	key := canonicalSupervisorRoot(s.root)
	liveServicesMu.Lock()
	var snaps []liveServiceSnapshot
	if byID := liveServicesByRoot[key]; len(byID) > 0 {
		snaps = make([]liveServiceSnapshot, 0, len(byID))
		for _, snap := range byID {
			snaps = append(snaps, snap)
		}
	}
	liveServicesMu.Unlock()
	for _, snap := range snaps {
		status := snap.status
		if (status == "starting" || status == "running" || status == "stopping") && !processIdentityMatches(snap.pid, snap.startTicks) {
			status = "exited"
			if snap.status == "stopping" {
				status = "stopped"
			}
		}
		s.services[snap.id] = &managedService{
			id:         snap.id,
			dir:        snap.dir,
			logPath:    snap.logPath,
			port:       snap.port,
			pid:        snap.pid,
			startTicks: snap.startTicks,
			status:     status,
			served:     snap.served,
			exitedCh:   snap.exitedCh,
			record: map[string]any{
				"service_id":   snap.id,
				"status":       status,
				"state":        status,
				"pid":          snap.pid,
				"start_ticks":  snap.startTicks,
				"port":         snap.port,
				"log_path":     snap.logPath,
				"family":       snap.family,
				"served_model": snap.served,
			},
		}
	}

	// 2. Read-only fallback for legacy receipt.json files left by older versions.
	matches, err := filepath.Glob(filepath.Join(s.root, "*", "receipt.json"))
	if err != nil {
		return
	}
	for _, path := range matches {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var rec map[string]any
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&rec); err != nil || rec == nil {
			continue
		}
		sid := asString(rec["service_id"])
		if sid == "" {
			continue
		}
		pid, _ := strictInt64(rec["pid"])
		ticks, _ := strictInt64(rec["start_ticks"])
		port, _ := strictInt64(rec["port"])
		status := asString(rec["status"])
		svc := &managedService{
			id:         sid,
			dir:        filepath.Dir(path),
			logPath:    asString(rec["log_path"]),
			port:       int(port),
			pid:        int(pid),
			startTicks: ticks,
			status:     status,
			served:     asString(rec["served_model"]),
			record:     rec,
		}
		if (status == "starting" || status == "running" || status == "stopping") && !processIdentityMatches(svc.pid, svc.startTicks) {
			svc.status = "exited"
			if status == "stopping" {
				svc.status = "stopped"
			}
			svc.record["status"] = svc.status
			svc.record["state"] = svc.status
		}
		s.services[sid] = svc
	}
}

func processIdentityMatches(pid int, ticks int64) bool {
	if pid <= 0 || ticks <= 0 {
		return false
	}
	cur, err := platforms.ProcessStartTicks(pid)
	return err == nil && cur == ticks
}

func (s *ServiceSupervisor) allocatePortLocked(preferred int) (int, error) {
	active := make(map[int]bool, len(s.services)+len(s.reserved))
	for p := range s.reserved {
		active[p] = true
	}
	for _, svc := range s.services {
		if svc.port > 0 && (svc.status == "starting" || svc.status == "running" || svc.status == "stopping") {
			active[svc.port] = true
		}
	}
	if preferred > 0 {
		if preferred > 65535 {
			return 0, errors.New("invalid service port")
		}
		if active[preferred] || !isLoopbackPortAvailable(preferred) {
			return 0, errors.New("service_port_in_use")
		}
		s.reserved[preferred] = true
		return preferred, nil
	}
	for port := defaultStartPort; port <= 65535; port++ {
		if !active[port] && isLoopbackPortAvailable(port) {
			s.reserved[port] = true
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func isLoopbackPortAvailable(port int) bool {
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func allocateFreeLoopbackPort() (int, error) {
	for port := defaultStartPort; port <= 65535; port++ {
		if isLoopbackPortAvailable(port) {
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func (s *ServiceSupervisor) waitForReady(ctx context.Context, svc *managedService) (bool, string, string) {
	defer s.httpClient.CloseIdleConnections()
	return supervisor.WaitForReady(ctx, s.httpClient, supervisor.WaitReadyOptions{
		Endpoint:            fmt.Sprintf("http://127.0.0.1:%d", svc.port),
		Timeout:             s.readyTimeout,
		Interval:            s.probeInterval,
		AllowModelsFallback: true,
		FetchServedModel:    true,
		ExitedCh:            svc.exitedCh,
	})
}

func mergeProcessEnv(family string, raw any) []string {
	var overrides map[string]string
	if rawMap := asMap(raw); len(rawMap) > 0 {
		overrides = make(map[string]string, len(rawMap))
		for k, v := range rawMap {
			if str, ok := v.(string); ok {
				overrides[k] = str
			}
		}
	}
	return supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
		Overrides:      overrides,
		Family:         family,
		LANAccess:      false,
		ApplyFastStart: true,
	})
}

func randomHex16() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
