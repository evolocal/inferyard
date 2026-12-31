//go:build linux

package platforms

import (
	"context"
	"maps"
	"sync"
	"time"
)

const thermalNvidiaProbeTimeout = 2 * time.Second

type linuxThermalSampler struct {
	mu        sync.Mutex
	sensors   *LinuxSensors
	hasNvidia bool
}

func newHostThermalSampler() HostThermalSampler {
	ls := NewLinuxSensors("/sys", 256)
	hasNV := false
	if FindNVIDIASMI() != "" {
		probeCtx, cancel := context.WithTimeout(context.Background(), thermalNvidiaProbeTimeout)
		hasNV = len(sampleNvidiaGPUTemps(probeCtx)) > 0
		cancel()
	}
	return &linuxThermalSampler{sensors: ls, hasNvidia: hasNV}
}

func (s *linuxThermalSampler) Sample(ctx context.Context) ThermalReading {
	if s == nil || (ctx != nil && ctx.Err() != nil) {
		return ThermalReading{}
	}
	s.mu.Lock()
	var samples []map[string]any
	if s.sensors != nil {
		samples = s.sensors.Collect("washout", nil)
	}
	hasNvidia := s.hasNvidia
	s.mu.Unlock()

	temps, _ := extractLinuxSamples(samples)
	freqs := extractLinuxPolicyMaxFreqs(CPUPolicySnapshot("/sys"))
	hasLinux := len(temps) > 0 || len(freqs) > 0
	hasNV := false
	if hasNvidia {
		qCtx, cancel := context.WithTimeout(ctxOrBg(ctx), thermalNvidiaProbeTimeout)
		nvTemps := sampleNvidiaGPUTemps(qCtx)
		cancel()
		if len(nvTemps) > 0 {
			hasNV = true
			if temps == nil {
				temps = map[string]float64{}
			}
			maps.Copy(temps, nvTemps)
		}
	}
	var source string
	switch {
	case hasLinux && hasNV:
		source = "linux-sensors.v2+nvidia-smi"
	case hasLinux:
		source = "linux-sensors.v2"
	case hasNV:
		source = "nvidia-smi"
	}
	return buildThermalReading(source, temps, freqs)
}

func (s *linuxThermalSampler) Close() {}
