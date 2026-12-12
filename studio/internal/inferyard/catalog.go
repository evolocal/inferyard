package inferyard

import (
	"encoding/json"
	"errors"

	"inferyard/internal/catalog"
)

const ModelCatalogRecommendationDefinition = catalog.RecommendationDefinition

// Keep the CLI snapshot and Studio's live recommendations on the same types.
type (
	LocalizedText             = catalog.LocalizedText
	ModelCatalogHardware      = catalog.HardwareProfile
	ModelCatalogFit           = catalog.FitResult
	ModelCatalogEvidence      = catalog.RawEvidence
	ModelCatalogVariant       = catalog.RecommendedVariant
	ModelCatalogFamily        = catalog.RecommendedModel
	ModelCatalogSpotlightPick = catalog.SpotlightPick
	ModelCatalogSpotlight     = catalog.Spotlight
	ModelCatalogPendingItem   = catalog.PendingItem
	ModelCatalogStats         = catalog.CatalogStats
	ModelCatalogSnapshot      = catalog.RecommendationSnapshot
)

func ParseModelCatalogRecommendation(raw []byte) (ModelCatalogSnapshot, error) {
	invalid := errors.New("invalid model catalog recommendation result")
	var env struct {
		Command string          `json:"command"`
		Status  string          `json:"status"`
		Details json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || len(env.Details) == 0 {
		return ModelCatalogSnapshot{}, invalid
	}
	if env.Command != "catalog recommend" && env.Command != "catalog list" {
		return ModelCatalogSnapshot{}, invalid
	}
	var out ModelCatalogSnapshot
	if err := json.Unmarshal(env.Details, &out); err != nil || out.Definition != ModelCatalogRecommendationDefinition {
		return ModelCatalogSnapshot{}, invalid
	}
	return out, nil
}
