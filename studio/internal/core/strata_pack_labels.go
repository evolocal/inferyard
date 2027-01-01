package core

import (
	"path/filepath"

	"inferyard/internal/config"
	"inferyard/studio/internal/inferyard"
)

func ModelAssetFormatLabel(m ModelAsset) string {
	if m.Format == "strata_pack" {
		if m.PackFamily == inferyard.StrataFamily {
			return trCat("f:strata_pack_official", "Strata Pack")
		}
		return trCat("f:strata_pack", "PolyStrata Pack")
	}
	return ModelFormatLabel(m.Format)
}

func validateStrataConfigForScan(cfg strataConfigFile, packFamily string) bool {
	var bases []string
	for _, b := range []string{cfg.workDir, filepath.Dir(cfg.full), cfg.dataDir} {
		if b != "" {
			bases = append(bases, b)
		}
	}
	var err error
	if packFamily == inferyard.StrataFamily {
		_, _, _, _, err = config.InspectStrataPayload(cfg.rawMap, bases, true)
	} else {
		_, _, _, _, err = config.InspectPolystrataPayload(cfg.rawMap, bases, true)
	}
	return err == nil
}
