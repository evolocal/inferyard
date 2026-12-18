package inferyard

import "inferyard/internal/config"

// Keep Studio's candidate description types on the same definitions as internal/config.
type (
	CandidateDescription       = config.CandidateDescription
	CandidateLaunch            = config.CandidateLaunch
	CandidateFileAsset         = config.CandidateFileAsset
	CandidateInstallationAsset = config.CandidateInstallationAsset
	CandidateModelAsset        = config.CandidateModelAsset
	CandidateAssets            = config.CandidateAssets
	CandidateEndpoint          = config.CandidateEndpoint
	CandidateConditions        = config.CandidateConditions
	CandidateGeneration        = config.CandidateGeneration
)
