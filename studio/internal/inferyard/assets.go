package inferyard

import (
	"errors"

	"inferyard/internal/platforms"
)

const AssetScanDefinition = platforms.AssetScanDefinition

// Keep Studio's asset scan types on the same definitions as internal/platforms.
type (
	ScannedModel  = platforms.ScannedModel
	ScannedEngine = platforms.ScannedEngine
	ScannedRoot   = platforms.ScannedRoot
	AssetScan     = platforms.AssetScan
)

func ParseAssetScan(raw []byte) (AssetScan, error) {
	invalid := errors.New("invalid asset scan result")
	data, err := unwrapStrictCommandDetails(raw, "assets scan", "scanned", false)
	if err != nil {
		return AssetScan{}, invalid
	}
	var out AssetScan
	if err := decodeStrictShape(data, &out); err != nil || out.Validate() != nil {
		return AssetScan{}, invalid
	}
	return out, nil
}
