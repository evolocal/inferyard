//go:build darwin

package platforms

import (
	"context"
	"sync"
)

type darwinThermalSampler struct {
	mu      sync.Mutex
	sensors *MacOSSensors
	closed  bool
}

func newHostThermalSampler() HostThermalSampler {
	return &darwinThermalSampler{sensors: NewMacOSSensors()}
}

func (s *darwinThermalSampler) Sample(ctx context.Context) ThermalReading {
	if s == nil || (ctx != nil && ctx.Err() != nil) {
		return ThermalReading{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.sensors == nil {
		return ThermalReading{}
	}
	temps := extractMacOSSamples(s.sensors.Collect("washout", nil))
	return buildThermalReading("macos-smc.v1", temps, nil)
}

func (s *darwinThermalSampler) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && s.sensors != nil {
		s.sensors.Close()
		s.sensors = nil
		s.closed = true
	}
}
