package pages

import "inferyard/internal/config"

func appendLlamaPreviewCompanions(toks []string, modelPath string) []string {
	if modelPath == "" {
		return toks
	}
	comp := config.ResolveModelCompanions(modelPath)
	for _, ple := range comp.PLEPaths {
		toks = append(toks, "--ple", ple)
	}
	for _, mm := range comp.MMProjPaths {
		toks = append(toks, "--mmproj", mm)
	}
	return toks
}
