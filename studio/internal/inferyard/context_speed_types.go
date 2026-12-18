package inferyard

import "inferyard/internal/analysis"

// Keep Studio's context-speed result types on the same definitions as internal/analysis.
type (
	ContextSpeedResult = analysis.ContextSpeedResult
	SpeedRef           = analysis.SpeedRef
	SpeedValue[T any]  = analysis.SpeedValue[T]
	SpeedSource        = analysis.SpeedSource
	SpeedMetadata      = analysis.SpeedMetadata
	SpeedExecution     = analysis.SpeedExecution
	SpeedMeasurement   = analysis.SpeedMeasurement
	SpeedRunRef        = analysis.SpeedRunRef
	SpeedSample        = analysis.SpeedSample
	SpeedColumns       = analysis.SpeedColumns
	SpeedProof         = analysis.SpeedProof
	SpeedTiming        = analysis.SpeedTiming
	SpeedStatistics    = analysis.SpeedStatistics
	SpeedSummary       = analysis.SpeedSummary
	SpeedReadError     = analysis.SpeedReadError
)
