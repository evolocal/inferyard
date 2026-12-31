//go:build windows

package platforms

import (
	"context"
	"time"
)

const thermalNvidiaProbeTimeout = 2 * time.Second

type windowsThermalSampler struct {
	hasNvidia bool
}

func newHostThermalSampler() HostThermalSampler {
	hasNV := false
	if FindNVIDIASMI() != "" {
		probeCtx, cancel := context.WithTimeout(context.Background(), thermalNvidiaProbeTimeout)
		hasNV = len(sampleNvidiaGPUTemps(probeCtx)) > 0
		cancel()
	}
	return &windowsThermalSampler{hasNvidia: hasNV}
}

func (s *windowsThermalSampler) Sample(ctx context.Context) ThermalReading {
	if s == nil || !s.hasNvidia || (ctx != nil && ctx.Err() != nil) {
		return ThermalReading{}
	}
	qCtx, cancel := context.WithTimeout(ctxOrBg(ctx), thermalNvidiaProbeTimeout)
	nvTemps := sampleNvidiaGPUTemps(qCtx)
	cancel()
	return buildThermalReading("nvidia-smi", nvTemps, nil)
}

func (s *windowsThermalSampler) Close() {}
