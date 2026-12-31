package engine

import "strings"

const (
	MetadataKindSplashStatus     = "splash_status"
	MetadataKindLlamaProps       = "llama_props"
	MetadataKindStrataStatus     = "strata_status"
	MetadataKindOMLXModelsStatus = "omlx_models_status"
	MetadataKindMLXVersion       = "mlx_version"
	MetadataKindGenericStatus    = "generic_status"
)

type MetadataProbeSpec struct {
	Path string
	Kind string
}

func ObservedMetadataProbes(family string) (primary []MetadataProbeSpec, fallback []MetadataProbeSpec) {
	switch strings.TrimSpace(family) {
	case "splash":
		return []MetadataProbeSpec{{Path: "/status", Kind: MetadataKindSplashStatus}}, nil
	case "llama-cpp":
		return []MetadataProbeSpec{{Path: "/props", Kind: MetadataKindLlamaProps}}, nil
	case "strata", "polystrata":
		return []MetadataProbeSpec{{Path: "/v1/status", Kind: MetadataKindStrataStatus}}, nil
	case "omlx":
		return []MetadataProbeSpec{{Path: "/v1/models/status", Kind: MetadataKindOMLXModelsStatus}}, nil
	case "mlx-lm":
		return nil, []MetadataProbeSpec{{Path: "/version", Kind: MetadataKindMLXVersion}}
	case "":
		return []MetadataProbeSpec{{Path: "/props", Kind: MetadataKindLlamaProps}},
			[]MetadataProbeSpec{
				{Path: "/status", Kind: MetadataKindGenericStatus},
				{Path: "/props", Kind: MetadataKindLlamaProps},
			}
	default:
		return nil, nil
	}
}

func MLXArgsUseVLMServer(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-m" && strings.TrimSpace(args[i+1]) == "mlx_vlm.server" {
			return true
		}
	}
	return false
}
