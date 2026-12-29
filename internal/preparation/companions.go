package preparation

import (
	"inferyard/internal/config"
	"inferyard/internal/provisioning"
)

type llamaCppCompanions struct {
	plePaths    []string
	mmprojPaths []string
}

func resolveLlamaCppCompanions(modelPath string) (llamaCppCompanions, error) {
	comp := config.ResolveModelCompanions(modelPath)
	if comp.HasMissingPLE() {
		return llamaCppCompanions{}, provisioning.NewPrepError("ple_companion_missing", 2, nil)
	}
	if comp.HasMissingMMProj() {
		return llamaCppCompanions{}, provisioning.NewPrepError("mmproj_companion_missing", 2, nil)
	}
	return llamaCppCompanions{plePaths: comp.PLEPaths, mmprojPaths: comp.MMProjPaths}, nil
}

func appendLlamaCompanionFlags(argv []string, modelPath string) []string {
	comp := config.ResolveModelCompanions(modelPath)
	for _, p := range comp.PLEPaths {
		argv = append(argv, "--ple", p)
	}
	for _, p := range comp.MMProjPaths {
		argv = append(argv, "--mmproj", p)
	}
	return argv
}
