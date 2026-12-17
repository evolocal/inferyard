package core

import (
	"cmp"
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"inferyard/internal/provisioning"
)

const (
	HFEndpointSourceMirrorSetting   = "mirror_setting"
	HFEndpointSourceEnv             = "env"
	HFEndpointSourceDefault         = "default"
	HFEndpointSourceDefaultMirror   = "default_mirror"
	HFEndpointSourceOfficialSetting = "official_setting"
	defaultHFMirrorProbeTimeout     = 8 * time.Second
)

// HFMirrorProbeResponse reports the live probe outcome together with Studio's
// resolved HF endpoint configuration.
type HFMirrorProbeResponse struct {
	provisioning.HFMirrorProbeResult
	UseHFMirror         bool   `json:"use_hf_mirror"`
	EffectiveHFEndpoint string `json:"effective_hf_endpoint"`
	HFEndpointSource    string `json:"hf_endpoint_source"`
	CheckedAt           string `json:"checked_at"`
}

var (
	probeHFMirrorMu sync.RWMutex
	probeHFMirrorFn = provisioning.ProbeHFMirror
)

// SetTestProbeHFMirror overrides the provisioning HF mirror probe in tests.
func SetTestProbeHFMirror(fn func(context.Context, provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult) func() {
	probeHFMirrorMu.Lock()
	prev := probeHFMirrorFn
	if fn == nil {
		probeHFMirrorFn = provisioning.ProbeHFMirror
	} else {
		probeHFMirrorFn = fn
	}
	probeHFMirrorMu.Unlock()
	return func() {
		probeHFMirrorMu.Lock()
		probeHFMirrorFn = prev
		probeHFMirrorMu.Unlock()
	}
}

// EffectiveHFEndpointInfo returns the effective Hugging Face endpoint URL and its source.
//
//   - explicitly enabled  -> hf-mirror
//   - explicitly disabled -> the official endpoint, pinning it even when HF_ENDPOINT is set
//   - unset (never chosen) -> HF_ENDPOINT when it points at a non-official endpoint, else hf-mirror
func EffectiveHFEndpointInfo(setting *bool) (endpoint, source string) {
	if setting != nil {
		if *setting {
			return HFMirrorEndpoint, HFEndpointSourceMirrorSetting
		}
		return provisioning.DefaultHFEndpoint, HFEndpointSourceOfficialSetting
	}
	if strings.TrimSpace(os.Getenv("HF_ENDPOINT")) != "" {
		if base := provisioning.HFEndpointBase(); base != provisioning.DefaultHFEndpoint {
			return base, HFEndpointSourceEnv
		}
	}
	return HFMirrorEndpoint, HFEndpointSourceDefaultMirror
}

// ProbeHFMirror checks direct connectivity to the configured Hugging Face mirror
// endpoint, bypassing download and system HTTP proxies.
func (s *Service) ProbeHFMirror(ctx context.Context) (HFMirrorProbeResponse, *ApiError) {
	if ctx == nil {
		ctx = cmp.Or[context.Context](s.ctx, context.Background())
	}
	useMirror := s.UseHFMirror()
	effEndpoint, source := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	target := HFMirrorEndpoint
	if source == HFEndpointSourceEnv {
		target = effEndpoint
	}
	probeHFMirrorMu.RLock()
	fn := probeHFMirrorFn
	probeHFMirrorMu.RUnlock()
	res := fn(ctx, provisioning.HFMirrorProbeOptions{
		Endpoint: target,
		Timeout:  defaultHFMirrorProbeTimeout,
	})
	if res.Endpoint == "" {
		res.Endpoint = target
	}
	return HFMirrorProbeResponse{
		HFMirrorProbeResult: res,
		UseHFMirror:         useMirror,
		EffectiveHFEndpoint: effEndpoint,
		HFEndpointSource:    source,
		CheckedAt:           now(),
	}, nil
}
