package core

import (
	"os"
	"path/filepath"
	"strings"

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

func strataConfigAssetBases(rawMap map[string]any, cwd, workDir, cfgDir, dataDir string, rejectSymlink bool) []string {
	payload := rawMap
	if c := strings.TrimSpace(cwd); c != "" && (payload == nil || strings.TrimSpace(mapString(payload, "cwd")) == "") {
		payload = map[string]any{"cwd": c}
	}
	var rawBases []string
	for _, d := range []string{workDir, cfgDir, dataDir} {
		if d = strings.TrimSpace(d); d != "" {
			rawBases = append(rawBases, d)
		}
	}
	var bases []string
	for _, d := range config.OrderedBases(payload, rawBases, rejectSymlink) {
		if d = strings.TrimSpace(d); d != "" {
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				bases = append(bases, d)
			}
		}
	}
	return uniqueCleanPaths(bases)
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
