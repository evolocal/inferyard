package core

import (
	"context"
	"inferyard/internal/tuning"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Domain state components embedded in Service.
//
// Lock ordering invariants:
//   - Outer serialization locks (settingsMu, envExecMu, progressExecMu,
//     exclusivityMu, presetsMu) may call into Service methods that acquire
//     mu, checkMu, or caches.mu, but must never be acquired while holding mu.
//   - mu is the primary runtime coordination lock guarding serviceLifecycle
//     flags (closing, updateApplying), settingsState.settings, engineRuntime
//     mutable maps/entries, gatewayRuntime fields, sweepRuntime coordination
//     fields, workspaceRuntime mutable state, and execRuntime.execClosed.
//   - checkMu, envMu, execMu, and caches.mu are leaf or narrow-scope
//     locks that guard only their owning domain struct and never acquire
//     settingsMu or outer serialization locks.
//   - sweepIOMu serializes on-disk sweep.json reads/writes independently of mu.

// serviceLifecycle owns Service context cancellation and ordered shutdown coordination.
// closing, updateApplying, and shutdownErr are guarded by Service.mu;
// shutdownOnce/shutdownDone/queueDone coordinate single-execution teardown.
type serviceLifecycle struct {
	ctx            context.Context
	cancel         context.CancelFunc
	closing        bool
	updateApplying bool
	shutdownErr    error
	shutdownOnce   sync.Once
	shutdownDone   chan struct{}
	queueDone      chan struct{}
}

// settingsState owns persisted user settings.
// settingsMu serializes patch/save operations (acquired before Service.mu);
// settings is read/written under Service.mu; settingsPath is immutable after New.
type settingsState struct {
	settingsMu   sync.Mutex
	settings     UserSettings
	settingsPath string
}

// engineRuntime owns local engine and managed standalone services (stored uniformly
// in services, with the primary engine keyed by primaryEngineServiceKey), orphan
// records, port reservations, exit notices, and process lifecycle hooks/timings.
// Mutable runtime maps/entries (orphan, services, orphanedServices,
// reservedPorts, preparingServices, exitNotices, exitNoticesLoaded,
// keepServicesOnShutdown) are guarded by Service.mu.
// Configuration hooks/intervals (identityReader, processSignal, engineTimeout,
// orphanStopTimeout, adoptPollInterval, runtimeMemInterval) are set during New
// or test setup prior to concurrent use.
type engineRuntime struct {
	orphan                 *orphanEngine
	services               map[string]*engineEntry
	orphanedServices       map[string]*orphanEngine
	reservedPorts          map[int]bool
	preparingServices      map[string]preparingService
	startingEngineDone     chan struct{}
	startingServices       map[string]chan struct{}
	exitNotices            []ServiceExitNotice
	exitNoticesLoaded      bool
	keepServicesOnShutdown *bool
	engineTimeout          time.Duration
	orphanStopTimeout      time.Duration
	adoptPollInterval      time.Duration
	runtimeMemInterval     time.Duration
	identityReader         func(int64) (int64, error)
	processSignal          func(int64, os.Signal) error
}

func newEngineRuntime(o Options) engineRuntime {
	return engineRuntime{
		services:          map[string]*engineEntry{},
		orphanedServices:  map[string]*orphanEngine{},
		reservedPorts:     map[int]bool{},
		preparingServices: map[string]preparingService{},
		startingServices:  map[string]chan struct{}{},
		engineTimeout:     o.EngineStartTimeout,
		orphanStopTimeout: o.OrphanStopTimeout,
		identityReader:    o.ProcessStartTicks,
		processSignal:     o.SignalProcess,
	}
}

// engineCheckState owns local engine eligibility verification state.
// All fields except checkSem (bounded concurrency semaphore) and checkRetry
// (retry cooldown) are guarded by checkMu.
type engineCheckState struct {
	checkMu         sync.Mutex
	checks          map[string]engineCheckEntry
	checkInflight   map[string]bool
	checkNames      []engineCheckTarget
	checkCLI        string
	checkGeneration uint64
	checkMutSeq     atomic.Uint64
	checkSupported  bool
	checkSem        chan struct{}
	checkRetry      time.Duration
}

func newEngineCheckState() engineCheckState {
	workers := min(max(runtime.GOMAXPROCS(0)/2, 4), 8)
	return engineCheckState{
		checks:         map[string]engineCheckEntry{},
		checkInflight:  map[string]bool{},
		checkSupported: true,
		checkSem:       make(chan struct{}, workers),
		checkRetry:     time.Minute,
	}
}

// envSetupState owns local environment provisioning state.
// envExecMu serializes environment setup runs; envMu guards envState, envCancel,
// envDone, envRunID, envWaitHook, and envAutoEnabled; envAutoOnce ensures single
// automatic bootstrap trigger.
type envSetupState struct {
	envExecMu      sync.Mutex
	envMu          sync.Mutex
	envState       EnvironmentState
	envCancel      context.CancelFunc
	envDone        chan struct{}
	envRunID       uint64
	envWaitHook    func(uint64)
	envAutoOnce    sync.Once
	envAutoEnabled bool
}

// sweepRuntime owns active Config Sweep execution coordination and sweep store I/O locking.
// activeSweep, activeSweepNode, sweepCancel, sweepUserCancelled, sweepDone, and
// sweepTarget are guarded by Service.mu; sweepIOMu guards sweep.json filesystem I/O;
// noiseAssessor is immutable after New.
type sweepRuntime struct {
	sweepIOMu          sync.RWMutex
	activeSweep        string
	activeSweepNode    string
	sweepCancel        context.CancelFunc
	sweepUserCancelled bool
	sweepDone          chan struct{}
	sweepTarget        sweepTarget
	noiseAssessor      func(tuning.NoiseSignals) tuning.NoiseAssessment
}

// workspaceRuntime owns local workspace snapshots, active run/download queues,
// preset/exclusivity persistence locks, and report creation concurrency gating.
// device/deviceGeneration/assets/assetsGen/history/rebuilding/runs/downloads/
// deletingAssets are guarded by Service.mu; wake signals the run queue goroutine;
// reportSem caps concurrent report builds; exclusivityMu and presetsMu serialize
// their respective sidecar files; hostStatePath is immutable after New.
type workspaceRuntime struct {
	device           DeviceResponse
	deviceGeneration uint64
	assets           AssetsState
	assetsGen        uint64
	history          RunHistoryResponse
	rebuilding       bool
	runs             []*runEntry
	downloads        []*downloadEntry
	deletingAssets            int
	batchDeleteRefreshDepth   int
	batchDeleteRefreshPending bool
	batchDeletePublishUpdates bool
	wake             chan struct{}
	hostStatePath    string
	progressExecMu   sync.Mutex
	exclusivityMu    sync.Mutex
	reportSem        chan struct{}
	presetsMu        sync.Mutex
}

func newWorkspaceRuntime(hostStatePath string) workspaceRuntime {
	return workspaceRuntime{
		history:       RunHistoryResponse{ScannedAt: now(), Batches: []BatchSummary{}, StandaloneRuns: []RunSummary{}},
		wake:          make(chan struct{}, 1),
		hostStatePath: hostStatePath,
		reportSem:     make(chan struct{}, 1),
	}
}

// execRuntime owns registry scan hooks and shutdown waitgroups for tracked async work.
// registryRootsFn is guarded by execMu; execClosed is guarded by Service.mu alongside
// execWG.Add(1); speedPreparing and postSetupWG track in-flight async work drained
// during beginShutdown.
type execRuntime struct {
	execMu          sync.RWMutex
	registryRootsFn func(string) []string
	execClosed      bool
	execWG          sync.WaitGroup
	speedPreparing  sync.WaitGroup
	postSetupWG     sync.WaitGroup
}

// gatewayRuntime owns the built-in loopback OpenAI gateway attachment,
// startup bind failure state, and user-selected current route preference.
// All fields are guarded by Service.mu.
type gatewayRuntime struct {
	preferredCurrentTarget string
	localGateway           *LocalGateway
	localGatewayErr        string
}
