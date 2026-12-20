package evidence

import (
	"strconv"

	"inferyard/internal/engine"
)

func extractRequestedStartupParams(
	family string,
	eng map[string]any,
	args []string,
	expectedCtx int64,
	hasCtx bool,
) map[string]string {
	if drv, ok := engine.Lookup(family); ok {
		if parser, ok := drv.(engine.StartupEvidenceParser); ok {
			if parsed := parser.ExtractRequestedParams(engine.RequestedParamsInput{
				EngineConfig: eng,
				Args:         args,
				ExpectedCtx:  expectedCtx,
				HasCtx:       hasCtx,
			}); parsed != nil {
				return parsed
			}
			return map[string]string{}
		}
	}
	out := map[string]string{}
	if hasCtx && expectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(expectedCtx, 10)
	}
	return out
}
