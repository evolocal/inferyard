package pages

import "inferyard/studio/internal/core"

// downloadsScope narrows the shared download list to the tasks a page owns.
type downloadsScope int

const (
	downloadsScopeAll downloadsScope = iota
	// downloadsScopeModels hides engine installs; they live on the Engines page and sidebar.
	downloadsScopeModels
)

func (sc downloadsScope) includes(kind string) bool {
	return sc != downloadsScopeModels || !isEngineDownloadKind(kind)
}

func scopedRemoteDownloads(tasks []core.RemoteDownloadTask, sc downloadsScope) []core.RemoteDownloadTask {
	out := make([]core.RemoteDownloadTask, 0, len(tasks))
	for _, task := range tasks {
		if sc.includes(task.Kind) {
			out = append(out, task)
		}
	}
	return out
}

// activeEngineInstallCount counts running engine installs on the active node for the sidebar.
func (s *viewState) activeEngineInstallCount() int {
	n := 0
	for _, task := range s.activeDownloads() {
		if task.State == "downloading" && isEngineDownloadKind(task.Kind) {
			n++
		}
	}
	return n
}

// downloadsPage is where "view downloads" entries land: Engines for engine-only work,
// Models for model-only work, and Overview (which lists every task) when both run.
func (s *viewState) downloadsPage() string {
	hasEngine, hasModel := false, false
	for _, task := range s.activeDownloads() {
		if terminal(task.State) {
			continue
		}
		if isEngineDownloadKind(task.Kind) {
			hasEngine = true
		} else {
			hasModel = true
		}
	}
	switch {
	case hasEngine && hasModel:
		return "overview"
	case hasEngine:
		return "engines"
	default:
		return "models"
	}
}
