package pages

import "inferyard/studio/internal/core"

func availableModelCount(models []core.ModelAsset) int {
	n := 0
	for _, m := range models {
		if m.Available {
			n++
		}
	}
	return n
}

func displayModelCount(models []core.ModelAsset) int {
	return availableModelCount(models)
}
