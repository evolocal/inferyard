package localnode

import (
	"context"
	"net/http"
	"strings"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/supervisor"
)

const (
	defaultReadinessPollInterval = 100 * time.Millisecond
	defaultReadinessTimeout      = 10 * time.Minute
)

func resolveReadinessFamily(fam string, rec ServiceRecord) string {
	trimmed := strings.TrimSpace(fam)
	if trimmed != "" {
		if d, ok := engine.Lookup(trimmed); ok {
			return d.ID()
		}
		if inferred := resolveFamily("", rec.Cmd, rec.Args); inferred != "" {
			return inferred
		}
		return trimmed
	}
	return resolveFamily("", rec.Cmd, rec.Args)
}

func (d *Daemon) startReadinessMonitor(rec ServiceRecord, fam string, reqMLXVLM bool, readyTimeout time.Duration, reaped <-chan struct{}) {
	ep := strings.TrimSpace(rec.Endpoint)
	if rec.State != ServiceStateStarting || ep == "" || rec.PID <= 0 || rec.StartTicks <= 0 {
		return
	}
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		return
	}
	d.wg.Add(1)
	d.mu.Unlock()

	timeout := defaultReadinessTimeout
	if readyTimeout > 0 {
		timeout = readyTimeout
	}
	probeTimeout := min(2*time.Second, max(timeout, 100*time.Millisecond))
	resolvedFam := resolveReadinessFamily(fam, rec)

	go func() {
		defer d.wg.Done()
		probeCtx, cancelProbe := context.WithCancel(context.Background())
		defer cancelProbe()
		go func() {
			select {
			case <-d.stopCh:
				cancelProbe()
			case <-reaped:
				cancelProbe()
			case <-probeCtx.Done():
			}
		}()

		health := &http.Client{Timeout: probeTimeout, Transport: &http.Transport{MaxIdleConnsPerHost: 2}}
		defer health.CloseIdleConnections()

		deadline := time.Now().Add(timeout)
		ticker := time.NewTicker(defaultReadinessPollInterval)
		defer ticker.Stop()
		useModelsFallback := false

		for {
			if !d.isServiceStillStarting(rec.ServiceID, rec.PID, rec.StartTicks) {
				return
			}
			res := supervisor.ProbeHealthWithMetadata(probeCtx, health, supervisor.HealthProbeOptions{
				Endpoint:            ep,
				Family:              resolvedFam,
				AllowModelsFallback: true,
				UseModelsFallback:   useModelsFallback,
				RequireMLXVLM:       reqMLXVLM,
				Timeout:             probeTimeout,
			})
			if probeCtx.Err() != nil {
				return
			}
			useModelsFallback = useModelsFallback || res.Health.UseModelsFallback
			if res.Health.Ready {
				ctx, cancel := dbCtx()
				_, _ = d.markServiceReady(ctx, rec.ServiceID, rec.PID, rec.StartTicks, res.ServedModel, res.ContextWindow)
				cancel()
				return
			}
			fatalErr := strings.TrimSpace(res.Health.FatalErr)
			if fatalErr != "" || time.Now().After(deadline) {
				reason := fatalErr
				if reason != "" && res.Health.FailureReason == "preload_failed" && !strings.HasPrefix(reason, supervisor.PreloadFailureReasonPrefix) {
					reason = supervisor.PreloadFailureReasonPrefix + reason
				}
				if reason == "" {
					reason = "readiness_timeout"
					if fr := strings.TrimSpace(res.Health.FailureReason); fr != "" {
						reason = "readiness_timeout: " + fr
					}
				}
				d.logger().Warn("localnode_service_readiness_failed",
					"service_id", rec.ServiceID,
					"pid", rec.PID,
					"endpoint", ep,
					"fatal_err", res.Health.FatalErr,
					"failure_reason", res.Health.FailureReason,
				)
				d.failStartingService(rec.ServiceID, rec.PID, rec.StartTicks, reason)
				return
			}
			select {
			case <-d.stopCh:
				return
			case <-reaped:
				return
			case <-ticker.C:
			}
		}
	}()
}

func (d *Daemon) isServiceStillStarting(serviceID string, pid, startTicks int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closing {
		return false
	}
	ms := d.services[serviceID]
	return ms != nil && !ms.stopping && ms.rec.PID == pid && ms.rec.StartTicks == startTicks && ms.rec.State == ServiceStateStarting
}
