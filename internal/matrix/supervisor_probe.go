package matrix

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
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
	deadline := time.Now().Add(s.readyTimeout)
	backoff := []time.Duration{
		5 * time.Millisecond,
		10 * time.Millisecond,
		25 * time.Millisecond,
		50 * time.Millisecond,
		75 * time.Millisecond,
	}
	attempt := 0
	healthUnsupported := false
	for {
		if ctx != nil && ctx.Err() != nil {
			return false, "", "cancelled"
		}
		select {
		case <-svc.exitedCh:
			return false, "", "exited"
		default:
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, "", "timeout"
		}
		probeTimeout := 1500 * time.Millisecond
		if remaining < probeTimeout {
			probeTimeout = remaining
		}
		if probeTimeout < 100*time.Millisecond {
			probeTimeout = 100 * time.Millisecond
		}
		if ready, served := s.probeOnce(ctx, svc.port, probeTimeout, &healthUnsupported); ready {
			select {
			case <-svc.exitedCh:
				return false, "", "exited"
			default:
				return true, served, ""
			}
		}
		if ctx != nil && ctx.Err() != nil {
			return false, "", "cancelled"
		}
		select {
		case <-svc.exitedCh:
			return false, "", "exited"
		default:
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			return false, "", "timeout"
		}
		idx := attempt
		if idx >= len(backoff) {
			idx = len(backoff) - 1
		}
		step := backoff[idx]
		if step > s.probeInterval {
			step = s.probeInterval
		}
		if step > remaining {
			step = remaining
		}
		attempt++
		timer := time.NewTimer(step)
		if ctx != nil {
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, "", "cancelled"
			case <-svc.exitedCh:
				timer.Stop()
				return false, "", "exited"
			case <-timer.C:
			}
		} else {
			select {
			case <-svc.exitedCh:
				timer.Stop()
				return false, "", "exited"
			case <-timer.C:
			}
		}
	}
}

func (s *ServiceSupervisor) probeOnce(ctx context.Context, port int, timeout time.Duration, healthUnsupported *bool) (bool, string) {
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	if healthUnsupported != nil && *healthUnsupported {
		mStatus, mBody := s.httpGet(ctx, base+"/v1/models", timeout)
		if mStatus == http.StatusOK {
			return true, extractServedModel(mBody)
		}
		return false, ""
	}
	status, _ := s.httpGet(ctx, base+"/health", timeout)
	if status == http.StatusOK {
		_, body := s.httpGet(ctx, base+"/v1/models", timeout)
		return true, extractServedModel(body)
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		if healthUnsupported != nil {
			*healthUnsupported = true
		}
		mStatus, mBody := s.httpGet(ctx, base+"/v1/models", timeout)
		if mStatus == http.StatusOK {
			return true, extractServedModel(mBody)
		}
	}
	return false, ""
}

func (s *ServiceSupervisor) httpGet(ctx context.Context, rawURL string, timeout time.Duration) (int, []byte) {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if len(body) == 65536 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	}
	return resp.StatusCode, body
}

func extractServedModel(raw []byte) string {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return ""
	}
	data, ok := payload["data"].([]any)
	if !ok || len(data) == 0 {
		return ""
	}
	first, ok := data[0].(map[string]any)
	if !ok {
		return ""
	}
	return strings.TrimSpace(asString(first["id"]))
}

func mergeProcessEnv(family string, raw any) []string {
	env := os.Environ()
	overrides := asMap(raw)
	defaults := preparation.FastStartEnvDefaults(family)
	if len(overrides) == 0 && len(defaults) == 0 {
		return env
	}
	byKey := make(map[string]string, len(env)+len(overrides)+len(defaults))
	order := make([]string, 0, len(env)+len(overrides)+len(defaults))
	for _, item := range env {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		if _, exists := byKey[k]; !exists {
			order = append(order, k)
		}
		byKey[k] = v
	}
	for k, v := range overrides {
		if str, ok := v.(string); ok {
			if _, exists := byKey[k]; !exists {
				order = append(order, k)
			}
			byKey[k] = str
		}
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+byKey[k])
	}
	if len(defaults) > 0 {
		out, _ = preparation.ApplyFastStartEnvSlice(family, out)
	}
	return out
}

func randomHex16() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
