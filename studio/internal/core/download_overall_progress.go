package core

import (
	"cmp"
	"math"
)

// Phase weights (summing to 100) for multi-phase installs. Index i is UI phase i (Step i+1).
var (
	polystrataPhaseWeights      = []float64{5, 40, 45, 10}  // preflight, runtime download, setup_engine, verify/model
	strataPhaseWeights          = []float64{5, 45, 40, 10}  // preflight, terminal download, engine component, verify
	polystrataModelPhaseWeights = []float64{5, 85, 10}      // preflight, model download, verify
	managedEnginePhaseWeights   = []float64{10, 10, 70, 10} // uv, venv, pip install, register
	venvEngineUpdateWeights     = []float64{5, 80, 15}      // uv, pip upgrade, verify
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
	case "engine_update":
		return venvEngineUpdateWeights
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
		if task.Kind == "engine_update" {
			idx = 1
		} else {
			idx = 2
		}
	case "upgrading":
		idx = 1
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

// prebuiltSetupShare is the slice of setup_engine given to a prebuilt binary download
// (byte progress); the uv / pip install (percent progress) fills the rest of the phase.
const prebuiltSetupShare = 0.35

func explicitPhaseFraction(task DownloadTask) (pct, bytes *float64) {
	if task.Percent != nil && !math.IsNaN(*task.Percent) && !math.IsInf(*task.Percent, 0) {
		pct = ptr(min(1, max(0, *task.Percent/100)))
	}
	if task.TotalBytes != nil && *task.TotalBytes > 0 {
		bytes = ptr(min(1, max(0, float64(task.DownloadedBytes)/float64(*task.TotalBytes))))
	}
	return pct, bytes
}

// downloadPhaseFraction is the in-phase completion: explicit Percent, else bytes, else phase start.
// In setup_engine a byte-only event (prebuilt download) maps to [0, prebuiltSetupShare] and later
// percent events (installer) to [prebuiltSetupShare, 1]; without a prebuilt the installer gets [0, 1].
func downloadPhaseFraction(task *DownloadTask) float64 {
	pct, bytes := explicitPhaseFraction(*task)
	if task.Stage != "setup_engine" {
		return *cmp.Or(pct, bytes, ptr(0.0))
	}
	if pct == nil && bytes != nil {
		task.setupBytesSeen = true
		return prebuiltSetupShare * *bytes
	}
	if pct == nil {
		return 0
	}
	floor := 0.0
	if task.setupBytesSeen {
		floor = prebuiltSetupShare
	}
	return floor + (1-floor)**pct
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
	pct := min(overallProgressCap, 100*(base+w[idx]*downloadPhaseFraction(task))/total)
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
	if changed {
		task.setupBytesSeen = false
	}
	if task.StageStartedAt == "" || changed {
		task.StageStartedAt = now()
	}
}

// ManagedEngineInstallStages are the managed venv install stages in UI phase order (Step = index+1).
var ManagedEngineInstallStages = []string{"preparing_uv", "creating_venv", "installing_packages", "registering_engine"}

// VenvEngineUpdateStages are the in-place venv upgrade stages in UI phase order (Step = index+1).
var VenvEngineUpdateStages = []string{"preparing_uv", "installing_packages", "verifying_installation"}

// IsManagedEngineInstallTask reports whether task is a managed venv engine install (kind=engine with a
// family:release:build identity) rather than a plain engine archive download.
func IsManagedEngineInstallTask(task DownloadTask) bool {
	_, ok := managedEngineRequestFromTask(task)
	return ok
}
