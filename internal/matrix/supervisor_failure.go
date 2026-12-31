package matrix

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/localnode"
	"inferyard/internal/platforms"
	"inferyard/internal/supervisor"
)

type StartFailureError struct {
	Failure supervisor.StartFailure
}

func (e *StartFailureError) Error() string {
	if e == nil {
		return string(supervisor.FailureStartFailed)
	}
	return e.Failure.Error()
}

func (s *ServiceSupervisor) effectiveReadyTimeout(svc *managedService) time.Duration {
	if s.explicitTimeout && s.readyTimeout > 0 {
		return s.readyTimeout
	}
	if svc != nil && svc.modelBytes > 0 {
		return supervisor.RecommendedReadyTimeout(svc.modelBytes)
	}
	if s.readyTimeout > 0 {
		return s.readyTimeout
	}
	return defaultReadyTimeout
}

func (s *ServiceSupervisor) classifyWaitFailure(svc *managedService, reason string, exitCode int, exitSig string) error {
	if reason == "cancelled" {
		return context.Canceled
	}
	preloadDetail := ""
	if strings.HasPrefix(reason, supervisor.PreloadFailureReasonPrefix) {
		preloadDetail = strings.TrimSpace(strings.TrimPrefix(reason, supervisor.PreloadFailureReasonPrefix))
		if preloadDetail == "" {
			preloadDetail = "preload_failed"
		}
	}
	availFn := s.availRAMFn
	if availFn == nil {
		availFn = defaultAvailableRAM
	}
	avail := availFn(context.Background())
	lowMem := avail > 0 && avail < platforms.MinAvailableMemoryBytes
	tail := supervisor.ReadLogTail(svc.logPath, 12)
	failure := supervisor.ClassifyStartFailure(supervisor.StartFailureInput{
		ExitCode:       exitCode,
		Signal:         exitSig,
		LogTail:        tail,
		TimedOut:       reason == "timeout",
		LowMemPressure: lowMem,
		PreloadDetail:  preloadDetail,
	})
	return &StartFailureError{Failure: failure}
}

func (s *ServiceSupervisor) classifyLocalNodeFailure(svc *managedService, rec localnode.ServiceRecord, hasRec bool) error {
	if !hasRec {
		return s.classifyWaitFailure(svc, "exited", 0, "")
	}
	reason := strings.TrimSpace(rec.ExitReason)
	if strings.HasPrefix(reason, supervisor.PreloadFailureReasonPrefix) {
		return s.classifyWaitFailure(svc, reason, 0, "")
	}
	if strings.HasPrefix(reason, "readiness_timeout") {
		return s.classifyWaitFailure(svc, "timeout", 0, "")
	}
	exitCode := 0
	if rec.ExitCode != nil {
		exitCode = *rec.ExitCode
	}
	exitSig := ""
	if strings.HasPrefix(reason, "signal:") {
		exitSig = strings.TrimSpace(strings.TrimPrefix(reason, "signal:"))
	}
	return s.classifyWaitFailure(svc, "exited", exitCode, exitSig)
}

func measureModelPathBytes(params map[string]any) int64 {
	raw := strings.TrimSpace(asString(params["model_path"]))
	if raw == "" {
		if plan := asMap(params["plan"]); plan != nil {
			raw = strings.TrimSpace(asString(plan["model_path"]))
		}
	}
	if raw == "" {
		return 0
	}
	info, err := os.Stat(raw)
	if err != nil {
		return 0
	}
	if info.Mode().IsRegular() {
		return info.Size()
	}
	if !info.IsDir() {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(raw, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if fi, sErr := d.Info(); sErr == nil && fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func (s *ServiceSupervisor) pickAvailablePort(ctx context.Context) (int, error) {
	if s == nil {
		return allocateFreeLoopbackPort()
	}
	sess, err := s.ensureSession(ctx)
	if err != nil {
		return 0, err
	}
	remotePorts := sess.ActivePorts(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	active := make(map[int]bool, len(s.services)+len(s.reserved)+len(remotePorts))
	for p := range s.reserved {
		active[p] = true
	}
	for p := range remotePorts {
		active[p] = true
	}
	for _, svc := range s.services {
		if svc.port > 0 && (svc.status == "starting" || svc.status == "running" || svc.status == "stopping") {
			active[svc.port] = true
		}
	}
	for port := defaultStartPort; port <= 65535; port++ {
		if !active[port] && isLoopbackPortAvailable(port) {
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func allocateFreeLoopbackPort() (int, error) {
	for port := defaultStartPort; port <= 65535; port++ {
		if isLoopbackPortAvailable(port) {
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func mergeProcessEnv(family string, raw any) []string {
	var overrides map[string]string
	switch m := raw.(type) {
	case map[string]string:
		if len(m) > 0 {
			overrides = make(map[string]string, len(m))
			for k, v := range m {
				overrides[k] = v
			}
		}
	case map[string]any:
		if len(m) > 0 {
			overrides = make(map[string]string, len(m))
			for k, v := range m {
				if str, ok := v.(string); ok {
					overrides[k] = str
				}
			}
		}
	}
	return supervisor.SanitizeProcessEnv(supervisor.EnvOptions{
		Overrides: overrides, Family: family, LANAccess: false, ApplyFastStart: true,
	})
}

func randomHex16() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
