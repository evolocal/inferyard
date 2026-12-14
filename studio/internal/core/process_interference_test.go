package core

import (
	"context"
	"testing"

	"inferyard/internal/platforms"
)

func TestCloseInterferenceProcessProtectsActivePrimaryAndManagedEngines(t *testing.T) {
	cases := []struct {
		name      string
		origin    string
		serviceID string
		pid       int64
		ticks     int64
	}{
		{name: "benchmark_primary", origin: EngineOriginBenchmark, pid: 55101, ticks: 7001},
		{name: "context_speed_primary", origin: EngineOriginContextSpeed, pid: 55102, ticks: 7002},
		{name: "standalone_managed", origin: EngineOriginStandalone, serviceID: "svc-1", pid: 55103, ticks: 7003},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestService(t, Options{})
			externalCalled := false
			t.Cleanup(SetTestCloseInterferenceProcess(func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, error) {
				externalCalled = true
				return platforms.ProcessCloseResult{Status: "requested"}, nil
			}))

			entry := &engineEntry{
				state: EngineState{
					State:      "running",
					Origin:     tc.origin,
					ServiceID:  tc.serviceID,
					Pid:        tc.pid,
					StartTicks: tc.ticks,
				},
			}
			s.mu.Lock()
			if tc.serviceID != "" {
				s.services[tc.serviceID] = entry
			} else {
				s.engine = entry
			}
			s.runs = append(s.runs, &runEntry{Task: RunTask{State: "running"}})
			s.mu.Unlock()
			t.Cleanup(func() {
				s.mu.Lock()
				delete(s.services, tc.serviceID)
				if s.engine == entry {
					s.engine = nil
				}
				s.runs = nil
				s.mu.Unlock()
			})

			res, apiErr := s.CloseInterferenceProcess(context.Background(), platforms.ProcessCloseRequest{
				Name:    "llama.cpp",
				Targets: []platforms.ProcessCloseTarget{{PID: int(tc.pid), StartTicks: tc.ticks}},
			})
			if apiErr == nil || apiErr.Code != "run_active" {
				t.Fatalf("expected run_active error for %s, got res=%+v err=%+v", tc.name, res, apiErr)
			}
			if res.Status != "blocked" {
				t.Fatalf("expected blocked status for %s, got %+v", tc.name, res)
			}
			if externalCalled {
				t.Fatalf("active Studio engine (%s) must never fall through to external process close", tc.name)
			}
		})
	}
}
