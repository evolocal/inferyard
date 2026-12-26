package agentbench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/logging"
	"inferyard/internal/platforms"
	"inferyard/internal/proxy"
)

const (
	defaultRunTimeout          = 20 * time.Minute
	defaultTelemetryIntervalMS = 500
)

// ErrRunDirOccupied is returned when opts.RunDir already contains run artifacts.
var ErrRunDirOccupied = errors.New("run directory already contains run artifacts")

var existingRunArtifacts = []string{
	"manifest.json",
	"run.json",
	"result.json",
	"turns.jsonl",
	"agent-events.jsonl",
	"telemetry.jsonl",
	"verification.json",
	"workspace.diff",
	"workspace",
}

func checkRunDirAvailable(runDir string) error {
	info, err := os.Stat(runDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat run dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("agentbench: run directory %q is not a directory", runDir)
	}
	for _, name := range existingRunArtifacts {
		if _, err := os.Lstat(filepath.Join(runDir, name)); err == nil {
			return fmt.Errorf("agentbench: run directory %q %w (%s); choose an empty directory", runDir, ErrRunDirOccupied, name)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("stat run artifact %q: %w", name, err)
		}
	}
	return nil
}

type manifestFileEntry struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type runManifestDoc struct {
	SchemaVersion         int                          `json:"schema_version"`
	EvidenceLayoutVersion int                          `json:"evidence_layout_version"`
	Kind                  string                       `json:"kind"`
	RunID                 string                       `json:"run_id"`
	Sealed                bool                         `json:"sealed"`
	SealedAt              string                       `json:"sealed_at"`
	Files                 map[string]manifestFileEntry `json:"files"`
}

type runMetadataDoc struct {
	SchemaVersion             int               `json:"schema_version"`
	RunID                     string            `json:"run_id"`
	Suite                     string            `json:"suite"`
	Profile                   string            `json:"profile"`
	StartedAt                 string            `json:"started_at"`
	FinishedAt                string            `json:"finished_at"`
	WallTimeS                 float64           `json:"wall_time_s"`
	Model                     ModelInfo         `json:"model"`
	Engine                    EngineInfo        `json:"engine"`
	Agent                     AgentInfo         `json:"agent"`
	Scenario                  ScenarioInfo      `json:"scenario"`
	Calibration               CalibrationResult `json:"calibration"`
	Execution                 ExecutionSummary  `json:"execution"`
	TargetStartOverrideTokens int64             `json:"target_start_override_tokens,omitempty"`
}

// Run executes a complete end-to-end Agent Interaction benchmark run, seals forensic
// evidence into runDir/manifest.json, projects result.json offline via AnalyzeRun, and returns it.
func Run(ctx context.Context, opts RunOptions) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.UpstreamBaseURL) == "" {
		return nil, fmt.Errorf("upstream base URL is required")
	}
	if strings.TrimSpace(opts.ServedModel) == "" {
		return nil, fmt.Errorf("served model is required")
	}

	driver, err := LookupDriver(opts.AgentID)
	if err != nil {
		return nil, err
	}
	scenarioID, err := ValidateScenarioID(opts.ScenarioID)
	if err != nil {
		return nil, err
	}

	contextTier := opts.ContextTier
	if contextTier == 0 {
		contextTier = Tier200K
	}
	tier, ok := LookupTierSpec(contextTier)
	if !ok {
		return nil, fmt.Errorf("unsupported context tier %d (supported: %d, %d, %d)", contextTier, Tier128K, Tier200K, Tier256K)
	}

	runDir := strings.TrimSpace(opts.RunDir)
	if runDir != "" {
		if err := checkRunDirAvailable(runDir); err != nil {
			return nil, err
		}
	}

	driverInfo := driver.Detect(ctx, opts.AgentBinary)
	if !driverInfo.Available {
		return nil, fmt.Errorf("agent driver %q unavailable: %s", driver.ID(), driverInfo.DetectError)
	}

	runID := strings.TrimSpace(opts.RunID)
	if runID == "" {
		runID = generateRunID(driver.ID())
	}
	if runDir == "" {
		dir, mkErr := os.MkdirTemp("", "inferyard-agent-*")
		if mkErr != nil {
			return nil, fmt.Errorf("create temp run dir: %w", mkErr)
		}
		runDir = dir
	} else if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}

	emitProgress := func(kind, stage, msg string, turn *proxy.TurnRecord) {
		if opts.OnProgress == nil {
			return
		}
		opts.OnProgress(ProgressEvent{
			Kind:      kind,
			Stage:     stage,
			Message:   msg,
			Turn:      turn,
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		})
	}

	effectiveTargetStart := tier.TargetStart
	if opts.TargetStartOverrideTokens > 0 {
		effectiveTargetStart = opts.TargetStartOverrideTokens
	}

	emitProgress("stage", "starting_proxy", "Starting loopback observing proxy", nil)
	turnsPath := filepath.Join(runDir, "turns.jsonl")
	proxySrv, err := proxy.Start(ctx, proxy.Config{
		UpstreamBaseURL:           opts.UpstreamBaseURL,
		ServedModel:               opts.ServedModel,
		UpstreamSupportsResponses: opts.UpstreamSupportsResponses,
		TargetFloorTokens:         effectiveTargetStart,
		ExpectTools:               true,
		TurnsLogPath:              turnsPath,
		HTTPClient:                opts.HTTPClient,
		OnTurn: func(rec proxy.TurnRecord) {
			cp := rec
			emitProgress("turn", "running_agent", "", &cp)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("start observing proxy: %w", err)
	}
	abLog := logging.Component("agentbench").With("run_id", runID)
	var proxyCloseOnce sync.Once
	closeProxy := func() {
		proxyCloseOnce.Do(func() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer closeCancel()
			if cErr := proxySrv.Close(closeCtx); cErr != nil {
				abLog.Warn("agentbench_proxy_close_failed", "error", cErr)
			}
		})
	}
	defer closeProxy()

	emitProgress("stage", "calibrating", "Calibrating tokenizer bytes-per-token", nil)
	cal := CalibrateTokenizer(ctx, opts.UpstreamBaseURL, "", opts.ServedModel, opts.HTTPClient)
	cal.DriverBaseOverheadBytes = driver.BaseOverheadBytes()
	cal.SeedPromptBytes = ComputeSeedPromptBytes(effectiveTargetStart, tier.ContextTier, driver.BaseOverheadBytes(), cal.BytesPerToken)

	emitProgress("stage", "materializing_workspace", "Materializing deterministic scenario workspace", nil)
	workspaceDir := filepath.Join(runDir, "workspace")
	mat, err := MaterializeScenario(workspaceDir, scenarioID, tier, cal, driver.BaseOverheadBytes())
	if err != nil {
		return nil, fmt.Errorf("materialize scenario: %w", err)
	}

	telemetryPath := filepath.Join(runDir, "telemetry.jsonl")
	if err := ensureEmptyFile(telemetryPath); err != nil {
		return nil, fmt.Errorf("initialize telemetry log: %w", err)
	}

	var sampler platforms.LiveSampler
	if opts.ServerPID > 0 {
		if ticks, tErr := platforms.ProcessStartTicks(opts.ServerPID); tErr != nil || ticks <= 0 {
			abLog.Warn("agentbench_telemetry_ticks_failed", "server_pid", opts.ServerPID, "ticks", ticks, "error", tErr)
		} else {
			sink := newTelemetryJSONLSink(telemetryPath)
			sampler = platforms.NewMemorySampler(platforms.LiveSamplerOptions{
				Sink:              sink,
				ServerPID:         opts.ServerPID,
				ProcessStartTicks: ticks,
				IntervalMS:        defaultTelemetryIntervalMS,
				DisableSensors:    true,
			})
			if sErr := sampler.Start(ctx); sErr != nil {
				abLog.Warn("agentbench_telemetry_start_failed", "server_pid", opts.ServerPID, "error", sErr)
				sampler = nil
			} else {
				sampler.SetPhase("agent_run")
			}
		}
	}
	stopSampler := func() {
		if sampler != nil {
			if sErr := sampler.Stop(); sErr != nil {
				abLog.Warn("agentbench_telemetry_stop_failed", "error", sErr)
			}
			sampler = nil
		}
	}
	defer stopSampler()

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultRunTimeout
	}

	driverOpts := maps.Clone(opts.DriverOptions)
	if pk := strings.TrimSpace(opts.DimaProviderKind); pk != "" && strings.TrimSpace(driverOpts["provider_kind"]) == "" {
		if driverOpts == nil {
			driverOpts = map[string]string{}
		}
		driverOpts["provider_kind"] = pk
	}

	emitProgress("stage", "running_agent", fmt.Sprintf("Running %s agent driver", driver.DisplayName()), nil)
	startedAt := time.Now().UTC()
	monoStart := time.Now()
	outcome, drvErr := driver.Run(ctx, DriverRunRequest{
		WorkspaceDir:     workspaceDir,
		RunDir:           runDir,
		ProxyBaseURL:     proxySrv.BaseURL(),
		ProxyAuthToken:   proxySrv.AuthToken(),
		ServedModel:      opts.ServedModel,
		ContextTier:      tier.ContextTier,
		CompactLimit:     tier.CompactLimit,
		DimaProviderKind: opts.DimaProviderKind,
		DriverOptions:    driverOpts,
		InitialPrompt:    mat.InitialPrompt,
		BinaryPath:       driverInfo.BinaryPath,
		Timeout:          timeout,
	})
	wallTimeS := max(time.Since(monoStart).Seconds(), 0)
	finishedAt := time.Now().UTC()

	stopSampler()
	closeProxy()

	if turnsLogErr := proxySrv.LastTurnsLogError(); turnsLogErr != nil {
		return nil, fmt.Errorf("persist turns log (%d write error(s)): %w", proxySrv.TurnsLogErrorCount(), turnsLogErr)
	}

	if drvErr != nil && outcome.ErrorMessage == "" {
		outcome.ErrorMessage = drvErr.Error()
	}

	emitProgress("stage", "verifying", "Running deterministic workspace verification", nil)
	verif, diffText, err := VerifyWorkspace(workspaceDir)
	if err != nil {
		return nil, fmt.Errorf("verify workspace: %w", err)
	}

	if err := ensureEmptyFile(turnsPath); err != nil {
		return nil, fmt.Errorf("ensure turns log: %w", err)
	}
	if err := evidence.AtomicBytes(filepath.Join(runDir, "workspace.diff"), []byte(diffText)); err != nil {
		return nil, fmt.Errorf("write workspace.diff: %w", err)
	}
	if err := writeIndentedJSON(filepath.Join(runDir, "verification.json"), verif); err != nil {
		return nil, fmt.Errorf("write verification.json: %w", err)
	}

	observedModes := proxySrv.ProtocolModes()
	defaultMode := driver.DefaultProtocolMode(driverOpts)
	primaryMode := defaultMode
	if len(observedModes) > 0 {
		primaryMode = observedModes[0]
	} else {
		observedModes = []proxy.ProtocolMode{defaultMode}
	}

	modelDisplay := strings.TrimSpace(opts.ModelDisplayName)
	if modelDisplay == "" {
		modelDisplay = opts.ServedModel
	}
	engineAdapter := strings.TrimSpace(opts.EngineAdapter)
	if engineAdapter == "" {
		engineAdapter = "local_openai_v1"
	}
	engineRelease := strings.TrimSpace(opts.EngineRelease)
	if engineRelease == "" {
		engineRelease = "unknown"
	}

	var stopReason *string
	switch {
	case outcome.Cancelled:
		stopReason = stringPtr("user_cancelled")
	case outcome.TimedOut:
		stopReason = stringPtr("timeout")
	case outcome.ExitCode != 0:
		stopReason = stringPtr("driver_nonzero_exit")
	}
	var errMsgPtr *string
	if strings.TrimSpace(outcome.ErrorMessage) != "" {
		errMsgPtr = stringPtr(strings.TrimSpace(outcome.ErrorMessage))
	}
	var sessionIDPtr *string
	if strings.TrimSpace(outcome.SessionID) != "" {
		sessionIDPtr = stringPtr(strings.TrimSpace(outcome.SessionID))
	}

	runMeta := runMetadataDoc{
		SchemaVersion: SchemaVersion,
		RunID:         runID,
		Suite:         SuiteID,
		Profile:       ProfileID,
		StartedAt:     startedAt.Format(time.RFC3339Nano),
		FinishedAt:    finishedAt.Format(time.RFC3339Nano),
		WallTimeS:     wallTimeS,
		Model: ModelInfo{
			DisplayName: modelDisplay,
			ServedModel: opts.ServedModel,
		},
		Engine: EngineInfo{
			Adapter: engineAdapter,
			Release: engineRelease,
			BaseURL: opts.UpstreamBaseURL,
		},
		Agent: AgentInfo{
			ID:                    driver.ID(),
			DisplayName:           driver.DisplayName(),
			Version:               normalizeVersion(driverInfo.Version),
			BinarySHA256:          cloneStringPtr(driverInfo.BinarySHA256),
			ProtocolMode:          primaryMode,
			ProtocolModesObserved: observedModes,
		},
		Scenario: ScenarioInfo{
			ID:                     mat.ScenarioID,
			Version:                mat.ScenarioVersion,
			ContextTier:            tier.ContextTier,
			TargetStartTokens:      tier.TargetStart,
			TargetMaxTokens:        tier.TargetMax,
			SweetSpotMinPeakTokens: tier.SweetSpotMinPeak,
		},
		Calibration: cal,
		Execution: ExecutionSummary{
			DriverExitCode: outcome.ExitCode,
			TimedOut:       outcome.TimedOut,
			Cancelled:      outcome.Cancelled,
			StopReason:     stopReason,
			ErrorMessage:   errMsgPtr,
			SessionID:      sessionIDPtr,
		},
		TargetStartOverrideTokens: opts.TargetStartOverrideTokens,
	}
	if err := writeIndentedJSON(filepath.Join(runDir, "run.json"), runMeta); err != nil {
		return nil, fmt.Errorf("write run.json: %w", err)
	}

	emitProgress("stage", "sealing", "Sealing forensic evidence manifest", nil)
	evidenceCandidates := []string{
		"run.json",
		"turns.jsonl",
		"verification.json",
		"workspace.diff",
		"telemetry.jsonl",
	}
	for _, optFile := range []string{outcome.EventsFile, outcome.SessionExportFile, outcome.LastMessageFile, outcome.StderrFile} {
		if strings.TrimSpace(optFile) != "" {
			evidenceCandidates = append(evidenceCandidates, optFile)
		}
	}
	if err := sealRunManifest(runDir, runID, evidenceCandidates); err != nil {
		return nil, fmt.Errorf("seal manifest.json: %w", err)
	}

	emitProgress("stage", "analyzing", "Computing offline benchmark projection", nil)
	res, err := AnalyzeRun(runDir)
	if err != nil {
		return nil, fmt.Errorf("analyze sealed run: %w", err)
	}
	if err := writeIndentedJSON(filepath.Join(runDir, "result.json"), res); err != nil {
		return nil, fmt.Errorf("write result.json: %w", err)
	}

	emitProgress("done", "done", "Benchmark run completed", nil)
	return res, nil
}

func sealRunManifest(runDir, runID string, relPaths []string) error {
	files := make(map[string]manifestFileEntry, len(relPaths))
	for _, rel := range relPaths {
		abs, err := evidence.LocalFile(runDir, rel)
		if err != nil {
			return fmt.Errorf("invalid evidence path %q: %w", rel, err)
		}
		info, statErr := os.Lstat(abs)
		if os.IsNotExist(statErr) {
			continue
		}
		if statErr != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("evidence file %q is not a regular file", rel)
		}
		sha, size, err := evidence.SHA256File(abs)
		if err != nil {
			return fmt.Errorf("hash evidence file %q: %w", rel, err)
		}
		files[rel] = manifestFileEntry{SHA256: sha, Bytes: size}
	}
	manifest := runManifestDoc{
		SchemaVersion:         SchemaVersion,
		EvidenceLayoutVersion: 2,
		Kind:                  ManifestKind,
		RunID:                 runID,
		Sealed:                true,
		SealedAt:              time.Now().UTC().Format(time.RFC3339Nano),
		Files:                 files,
	}
	return writeIndentedJSON(filepath.Join(runDir, "manifest.json"), manifest)
}

func writeIndentedJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return evidence.AtomicBytes(path, append(raw, '\n'))
}

func ensureEmptyFile(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	return evidence.AtomicBytes(path, nil)
}

func generateRunID(agentID string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	ts := time.Now().UTC().Format("20060102T150405Z")
	return fmt.Sprintf("agent-%s-%s-%s", agentID, ts, hex.EncodeToString(b[:]))
}

type telemetryJSONLSink struct {
	mu      sync.Mutex
	path    string
	started time.Time
}

func newTelemetryJSONLSink(path string) *telemetryJSONLSink {
	return &telemetryJSONLSink{path: path, started: time.Now()}
}

func (s *telemetryJSONLSink) RecordSample(row map[string]any) error {
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

func (s *telemetryJSONLSink) RecordObservationLog(_ string, _ map[string]any) error { return nil }
func (s *telemetryJSONLSink) RecordObservation(_, _ string, _ map[string]any) error { return nil }
func (s *telemetryJSONLSink) FlushDue() error                                       { return nil }
func (s *telemetryJSONLSink) ClockNS() int64                                        { return max(time.Since(s.started).Nanoseconds(), 0) }
