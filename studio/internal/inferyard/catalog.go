package inferyard

import "inferyard/internal/catalog"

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
