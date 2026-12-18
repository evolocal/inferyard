package inferyard

import "inferyard/internal/engines"

const (
	LocalEngineDetectDefinition = engines.LocalEngineDetectDefinition
	LocalEngineInitDefinition   = engines.LocalEngineInitDefinition
)

// Keep Studio's local engine detection/init types on the same definitions as internal/engines.
type (
	DetectedEngine         = engines.DetectedEngine
	EngineDetectResult     = engines.EngineDetectResult
	InitInstallationResult = engines.InitInstallationResult
)
