package core

import "math"

// Phase weights (summing to 100) for multi-phase installs. Index i is UI phase i (Step i+1).
var (
	polystrataPhaseWeights      = []float64{5, 40, 45, 10}  // preflight, runtime download, setup_engine, verify/model
	strataPhaseWeights          = []float64{5, 45, 40, 10}  // preflight, terminal download, engine component, verify
	polystrataModelPhaseWeights = []float64{5, 85, 10}      // preflight, model download, verify
	managedEnginePhaseWeights   = []float64{10, 10, 70, 10} // uv, venv, pip install, register
)

// overallProgressCap keeps non-terminal tasks below 100 so only done reports completion.
const overallProgressCap = 99.0

func downloadPhaseWeights(task DownloadTask) []float64 {
	switch task.Kind {
	case "polystrata":
		return polystrataPhaseWeights
	case ManagedStrataInstallMode:
		return strataPhaseWeights
	case "polystrata_model":
		return polystrataModelPhaseWeights
	case "engine":
		if _, managed := managedEngineRequestFromTask(task); managed {
			return managedEnginePhaseWeights
		}
	}
	return nil
}

// downloadPhaseIndex mirrors the Studio phase-bar mapping: Step wins when it fits, else Stage.
func downloadPhaseIndex(task DownloadTask, n int) int {
	if task.Step != nil && *task.Step >= 1 && *task.Step <= n && (task.StepTotal == nil || *task.StepTotal == n) {
		return *task.Step - 1
	}
	idx := 0
	switch task.Stage {
	case "downloading_runtime", "extracting", "creating_venv":
		idx = 1
	case "setup_engine", "installing_packages":
		idx = 2
	case "downloading_model":
		if task.Kind == "polystrata_model" {
			idx = 1
		} else {
			idx = 3
		}
	case "verifying", "verifying_installation", "registering_engine":
		idx = n - 1
	}
	return min(max(idx, 0), n-1)
}

// downloadPhaseFraction is the in-phase completion: explicit Percent, else bytes, else phase start.
func downloadPhaseFraction(task DownloadTask) float64 {
	if task.Percent != nil && !math.IsNaN(*task.Percent) && !math.IsInf(*task.Percent, 0) {
		return min(1, max(0, *task.Percent/100))
	}
	if task.TotalBytes != nil && *task.TotalBytes > 0 {
		return min(1, max(0, float64(task.DownloadedBytes)/float64(*task.TotalBytes)))
	}
	return 0
}

func downloadPhaseKey(task DownloadTask) (int, bool) {
	if w := downloadPhaseWeights(task); w != nil {
		return downloadPhaseIndex(task, len(w)), true
	}
	return 0, false
}

// advanceDownloadProgress refreshes OverallPercent (monotonic, < 100 until done) and
// StageStartedAt (reset whenever the UI phase or raw stage changes). prev is the task
// state before the current mutation.
func advanceDownloadProgress(task *DownloadTask, prev DownloadTask) {
	advanceStageClock(task, prev)
	w := downloadPhaseWeights(*task)
	if w == nil {
		return
	}
	if task.State == "done" {
		task.OverallPercent = ptr(100.0)
		return
	}
	if task.State != "downloading" {
		return
	}
	idx := downloadPhaseIndex(*task, len(w))
	var base, total float64
	for i, v := range w {
		if i < idx {
			base += v
		}
		total += v
	}
	pct := min(overallProgressCap, 100*(base+w[idx]*downloadPhaseFraction(*task))/total)
	pct = math.Round(pct*100) / 100
	if task.OverallPercent != nil && *task.OverallPercent > pct {
		pct = *task.OverallPercent
	}
	task.OverallPercent = ptr(pct)
}

func advanceStageClock(task *DownloadTask, prev DownloadTask) {
	if task.State != "downloading" {
		return
	}
	prevIdx, prevOK := downloadPhaseKey(prev)
	idx, ok := downloadPhaseKey(*task)
	changed := prevOK != ok || prevIdx != idx || (!ok && prev.Stage != task.Stage)
	if task.StageStartedAt == "" || changed {
		task.StageStartedAt = now()
	}
}
