package evidence

import (
	"strings"

	"inferyard/internal/engine"
)

func extractHTTPObservedParams(
	family string,
	eng map[string]any,
	capabilities map[string]any,
	out map[string]observedStartupParam,
) {
	endpoints, _ := asMap(capabilities["endpoints"])
	if len(endpoints) == 0 {
		return
	}
	drv, ok := engine.Lookup(family)
	if !ok {
		return
	}
	parser, ok := drv.(engine.StartupEvidenceParser)
	if !ok {
		return
	}
	for k, v := range parser.ExtractHTTPObservedParams(engine.HTTPObservedInput{
		EngineConfig: eng,
		Endpoints:    endpoints,
	}) {
		out[k] = observedStartupParam{value: v.Value, source: v.Source, full: v.Full}
	}
}

func extractLogObservedParams(family string, rawLog string, hasDraft bool, out map[string]observedStartupParam) {
	if strings.TrimSpace(rawLog) == "" {
		return
	}
	drv, ok := engine.Lookup(family)
	if !ok {
		return
	}
	parser, ok := drv.(engine.StartupEvidenceParser)
	if !ok {
		return
	}
	for k, v := range parser.ExtractLogObservedParams(engine.LogObservedInput{
		RawLog:   rawLog,
		HasDraft: hasDraft,
	}) {
		out[k] = observedStartupParam{value: v.Value, source: v.Source, full: v.Full}
	}
}
