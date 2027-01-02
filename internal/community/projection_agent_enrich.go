package community

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/fileio"
	"inferyard/internal/toml"
)

type agentRunEnrichment struct {
	diagnostic         bool
	hardwareLabel      string
	machineGPU         string
	machineCPU         string
	machineRAMLabel    string
	machineMemBytes    *int64
	engineFamily       string
	engineAdapter      string
	backend            string
	reasoningMode      string
	command            []string
	startupArgs        []string
	polystrataCfgPath  string
	tuning             map[string]any
	env                map[string]string
	requestParams      map[string]any
	launchConfig       *LaunchConfig
	configSnapshotJSON string
	memoryOverride     bool
	extraModelCands    []string
	modelPaths         []string
	modelRepo          string
	modelDisplayName   string
}

type agentEnvPayloadDoc struct {
	fallbackEnvPayload
	GPUModel      string              `json:"gpu_model"`
	GPUName       string              `json:"gpu_name"`
	MemTotalBytes *int64              `json:"mem_total_bytes"`
	HardwareLabel string              `json:"hardware_label"`
	Hardware      *agentEnvPayloadDoc `json:"hardware"`
	Environment   *agentEnvPayloadDoc `json:"environment"`
	Snapshot      *agentEnvPayloadDoc `json:"snapshot"`
	Payload       *agentEnvPayloadDoc `json:"payload"`
}

type agentMetadataJSONDoc struct {
	HardwareLabel string              `json:"hardware_label"`
	Backend       string              `json:"backend"`
	ReasoningMode string              `json:"reasoning_mode"`
	Hardware      *agentEnvPayloadDoc `json:"hardware"`
	Environment   *agentEnvPayloadDoc `json:"environment"`
	LaunchConfig  *LaunchConfig       `json:"launch_config"`
	Command       []string            `json:"command"`
	Argv          []string            `json:"argv"`
	StartupArgs   []string            `json:"startup_args"`
	Env           map[string]string   `json:"env"`
	RequestParams map[string]any      `json:"request_params"`
	Family        string              `json:"family"`
	EngineFamily  string              `json:"engine_family"`
	Generation    struct {
		ReasoningMode string `json:"reasoning_mode"`
	} `json:"generation"`
	Engine struct {
		Family               string            `json:"family"`
		Name                 string            `json:"name"`
		Adapter              string            `json:"adapter"`
		Backend              string            `json:"backend"`
		PolystrataConfigPath string            `json:"polystrata_config_path"`
		Command              []string          `json:"command"`
		Argv                 []string          `json:"argv"`
		StartupArgs          []string          `json:"startup_args"`
		Tuning               map[string]any    `json:"tuning"`
		Env                  map[string]string `json:"env"`
		RequestParams        map[string]any    `json:"request_params"`
	} `json:"engine"`
}

type agentCandidateTOMLDoc struct {
	Generation struct {
		ReasoningMode string `toml:"reasoning_mode"`
	} `toml:"generation"`
	Model struct {
		ArtifactID  string `toml:"artifact_id"`
		LocalPath   string `toml:"local_path"`
		Path        string `toml:"path"`
		Repo        string `toml:"repo"`
		DisplayName string `toml:"display_name"`
	} `toml:"model"`
	Engine struct {
		Family               string            `toml:"family"`
		Name                 string            `toml:"name"`
		Adapter              string            `toml:"adapter"`
		Backend              string            `toml:"backend"`
		PolystrataConfigPath string            `toml:"polystrata_config_path"`
		Command              []string          `toml:"command"`
		StartupArgs          []string          `toml:"startup_args"`
		Tuning               map[string]any    `toml:"tuning"`
		Env                  map[string]string `toml:"env"`
		RequestParams        map[string]any    `toml:"request_params"`
	} `toml:"engine"`
}

func enrichAgentInteractionRun(runDir, runID string, opts ProjectOptions) agentRunEnrichment {
	var e agentRunEnrichment
	if _, rec, closeFn, found := findSealedStoreRun(context.Background(), opts.WorkspaceDB, runDir, cmp.Or(opts.RunID, runID)); found {
		defer closeFn()
		e.diagnostic = rec.Diagnostic
		e.memoryOverride = rec.MemoryOverride
		e.configSnapshotJSON = rec.ConfigSnapshotJSON
		e.engineFamily = cmp.Or(e.engineFamily, strings.TrimSpace(rec.EngineFamily))
		e.engineAdapter = cmp.Or(e.engineAdapter, strings.TrimSpace(rec.EngineName))
		e.backend = cmp.Or(e.backend, strings.TrimSpace(rec.Backend))
		if m := normalizeReasoningOption(rec.ReasoningMode); m != "" && strings.TrimSpace(rec.ConfigSnapshotJSON) != "" {
			e.reasoningMode = cmp.Or(e.reasoningMode, m)
		}
		e.extraModelCands = append(e.extraModelCands, collectNonEmpty(rec.ModelPath, rec.ModelName)...)
		e.modelPaths = appendUniqueNonEmpty(e.modelPaths, rec.ModelPath)
		e.modelDisplayName = cmp.Or(e.modelDisplayName, strings.TrimSpace(rec.ModelName))
		if strings.TrimSpace(rec.EnvSnapshotJSON) != "" {
			e.applyEnvJSON([]byte(rec.EnvSnapshotJSON))
		}
		if strings.TrimSpace(rec.ConfigSnapshotJSON) != "" {
			e.applyFrozenConfigJSON([]byte(rec.ConfigSnapshotJSON))
		}
		if m := normalizeReasoningOption(rec.ReasoningMode); m != "" && m != "off" {
			e.reasoningMode = cmp.Or(e.reasoningMode, m)
		}
	}

	if strings.TrimSpace(runDir) == "" {
		return e
	}

	for _, name := range []string{"agent_run.json", "run.json", "serve_record.json", "serve-plan.json", "serve-plan-formal.json"} {
		if raw := readOptionalAgentFile(runDir, name); len(raw) > 0 {
			e.applyMetadataJSON(raw)
		}
	}
	for _, name := range []string{"hardware_snapshot.json", "environment.json"} {
		if raw := readOptionalAgentFile(runDir, name); len(raw) > 0 {
			e.applyEnvJSON(raw)
		}
	}
	if raw := readInputsDoc(runDir, "config"); len(raw) > 0 {
		e.applyFrozenConfigJSON(raw)
	}
	if raw := readOptionalAgentFile(runDir, "config.json"); len(raw) > 0 {
		e.applyFrozenConfigJSON(raw)
	}
	for _, name := range []string{"candidate.toml", "config.toml"} {
		e.applyCandidateTOML(runDir, name)
	}
	if raw := readOptionalAgentFile(runDir, "manifest.json"); len(raw) > 0 {
		e.applyMetadataJSON(raw)
	}
	if !e.hasHardware() {
		var tmp StudioRunInput
		backfillStudioRunHardware(runDir, &tmp)
		e.machineGPU = cmp.Or(e.machineGPU, strings.TrimSpace(tmp.MachineGPU))
		e.machineCPU = cmp.Or(e.machineCPU, strings.TrimSpace(tmp.MachineCPU))
		e.machineRAMLabel = cmp.Or(e.machineRAMLabel, strings.TrimSpace(tmp.MachineRAMLabel))
		if e.machineMemBytes == nil && tmp.MachineMemoryTotalBytes != nil && *tmp.MachineMemoryTotalBytes > 0 {
			v := *tmp.MachineMemoryTotalBytes
			e.machineMemBytes = &v
		}
	}
	return e
}

func readOptionalAgentFile(runDir, name string) []byte {
	p := filepath.Join(runDir, name)
	if !fileio.IsRegularFile(p) {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	return raw
}

func normalizeReasoningOption(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on":
		return "on"
	case "off":
		return "off"
	default:
		return ""
	}
}

func (e *agentRunEnrichment) hasHardware() bool {
	return e.machineGPU != "" || e.machineCPU != "" || e.machineRAMLabel != "" || (e.machineMemBytes != nil && *e.machineMemBytes > 0) || e.hardwareLabel != ""
}

func (e *agentRunEnrichment) applyEnvDoc(doc *agentEnvPayloadDoc, depth int) {
	if doc == nil || depth > 3 {
		return
	}
	gpu := cmp.Or(extractEnvironmentGPU(doc.GPU), strings.TrimSpace(doc.GPUModel), strings.TrimSpace(doc.GPUName))
	e.machineGPU = cmp.Or(e.machineGPU, gpu)
	e.machineCPU = cmp.Or(e.machineCPU, strings.TrimSpace(doc.CPUModel))
	e.machineRAMLabel = cmp.Or(e.machineRAMLabel, strings.TrimSpace(doc.RAMLabel))
	if e.machineMemBytes == nil {
		if mem := cmp.Or(doc.MemoryTotalBytes, doc.MemTotalBytes); mem != nil && *mem > 0 {
			v := *mem
			e.machineMemBytes = &v
		}
	}
	e.hardwareLabel = cmp.Or(e.hardwareLabel, strings.TrimSpace(doc.HardwareLabel))
	for _, nested := range []*agentEnvPayloadDoc{doc.Hardware, doc.Environment, doc.Snapshot, doc.Payload} {
		if nested != nil {
			e.applyEnvDoc(nested, depth+1)
		}
	}
}

func (e *agentRunEnrichment) applyEnvJSON(raw []byte) {
	var doc agentEnvPayloadDoc
	if json.Unmarshal(raw, &doc) == nil {
		e.applyEnvDoc(&doc, 0)
	}
}

func (e *agentRunEnrichment) applyFrozenConfigJSON(raw []byte) {
	var cfg frozenConfigPayload
	if json.Unmarshal(raw, &cfg) != nil {
		return
	}
	e.engineFamily = cmp.Or(e.engineFamily, strings.TrimSpace(cfg.Engine.Family))
	e.engineAdapter = cmp.Or(e.engineAdapter, strings.TrimSpace(cfg.Engine.Adapter))
	e.backend = cmp.Or(e.backend, strings.TrimSpace(cfg.Engine.Backend))
	if m := normalizeReasoningOption(cfg.Generation.ReasoningMode); m != "" {
		e.reasoningMode = cmp.Or(e.reasoningMode, m)
	}
	if len(e.command) == 0 && len(cfg.Engine.Command) > 0 {
		e.command = append([]string(nil), cfg.Engine.Command...)
	}
	if len(e.startupArgs) == 0 && len(cfg.Engine.StartupArgs) > 0 {
		e.startupArgs = append([]string(nil), cfg.Engine.StartupArgs...)
	}
	e.polystrataCfgPath = cmp.Or(e.polystrataCfgPath, strings.TrimSpace(cfg.Engine.PolystrataConfigPath))
	if len(e.tuning) == 0 && len(cfg.Engine.Tuning) > 0 {
		e.tuning = maps.Clone(cfg.Engine.Tuning)
	}
	e.extraModelCands = append(e.extraModelCands, collectNonEmpty(cfg.Model.ArtifactID, cfg.Model.LocalPath, cfg.Model.Path, cfg.Model.Repo, cfg.Model.DisplayName)...)
	e.modelPaths = appendUniqueNonEmpty(e.modelPaths, cfg.Model.LocalPath, cfg.Model.Path)
	e.modelRepo = cmp.Or(e.modelRepo, strings.TrimSpace(cfg.Model.Repo))
	e.modelDisplayName = cmp.Or(e.modelDisplayName, strings.TrimSpace(cfg.Model.DisplayName))
}

func (e *agentRunEnrichment) applyMetadataJSON(raw []byte) {
	var doc agentMetadataJSONDoc
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	e.hardwareLabel = cmp.Or(e.hardwareLabel, strings.TrimSpace(doc.HardwareLabel))
	e.applyEnvDoc(doc.Hardware, 0)
	e.applyEnvDoc(doc.Environment, 0)
	e.engineFamily = cmp.Or(e.engineFamily, strings.TrimSpace(doc.Engine.Family), strings.TrimSpace(doc.EngineFamily), strings.TrimSpace(doc.Family))
	e.engineAdapter = cmp.Or(e.engineAdapter, strings.TrimSpace(doc.Engine.Adapter), strings.TrimSpace(doc.Engine.Name))
	e.backend = cmp.Or(e.backend, strings.TrimSpace(doc.Backend), strings.TrimSpace(doc.Engine.Backend))
	if m := cmp.Or(normalizeReasoningOption(doc.ReasoningMode), normalizeReasoningOption(doc.Generation.ReasoningMode)); m != "" {
		e.reasoningMode = cmp.Or(e.reasoningMode, m)
	}
	if e.launchConfig == nil && doc.LaunchConfig != nil {
		e.launchConfig = doc.LaunchConfig
	}
	if len(e.command) == 0 {
		switch {
		case len(doc.Engine.Command) > 0:
			e.command = append([]string(nil), doc.Engine.Command...)
		case len(doc.Engine.Argv) > 0:
			e.command = append([]string(nil), doc.Engine.Argv...)
		case len(doc.Command) > 0:
			e.command = append([]string(nil), doc.Command...)
		case len(doc.Argv) > 0:
			e.command = append([]string(nil), doc.Argv...)
		}
	}
	if len(e.startupArgs) == 0 {
		if len(doc.Engine.StartupArgs) > 0 {
			e.startupArgs = append([]string(nil), doc.Engine.StartupArgs...)
		} else if len(doc.StartupArgs) > 0 {
			e.startupArgs = append([]string(nil), doc.StartupArgs...)
		}
	}
	e.polystrataCfgPath = cmp.Or(e.polystrataCfgPath, strings.TrimSpace(doc.Engine.PolystrataConfigPath))
	if len(e.tuning) == 0 && len(doc.Engine.Tuning) > 0 {
		e.tuning = maps.Clone(doc.Engine.Tuning)
	}
	e.mergeEnv(doc.Engine.Env)
	e.mergeEnv(doc.Env)
	e.mergeRequestParams(doc.Engine.RequestParams)
	e.mergeRequestParams(doc.RequestParams)
}

func (e *agentRunEnrichment) applyCandidateTOML(runDir, name string) {
	p := filepath.Join(runDir, name)
	if !fileio.IsRegularFile(p) {
		return
	}
	var doc agentCandidateTOMLDoc
	if _, err := toml.DecodeFile(p, &doc); err != nil {
		return
	}
	e.engineFamily = cmp.Or(e.engineFamily, strings.TrimSpace(doc.Engine.Family))
	e.engineAdapter = cmp.Or(e.engineAdapter, strings.TrimSpace(doc.Engine.Adapter), strings.TrimSpace(doc.Engine.Name))
	e.backend = cmp.Or(e.backend, strings.TrimSpace(doc.Engine.Backend))
	if m := normalizeReasoningOption(doc.Generation.ReasoningMode); m != "" {
		e.reasoningMode = cmp.Or(e.reasoningMode, m)
	}
	if len(e.command) == 0 && len(doc.Engine.Command) > 0 {
		e.command = append([]string(nil), doc.Engine.Command...)
	}
	if len(e.startupArgs) == 0 && len(doc.Engine.StartupArgs) > 0 {
		e.startupArgs = append([]string(nil), doc.Engine.StartupArgs...)
	}
	e.polystrataCfgPath = cmp.Or(e.polystrataCfgPath, strings.TrimSpace(doc.Engine.PolystrataConfigPath))
	if len(e.tuning) == 0 && len(doc.Engine.Tuning) > 0 {
		e.tuning = maps.Clone(doc.Engine.Tuning)
	}
	e.mergeEnv(doc.Engine.Env)
	e.mergeRequestParams(doc.Engine.RequestParams)
	e.extraModelCands = append(e.extraModelCands, collectNonEmpty(doc.Model.ArtifactID, doc.Model.LocalPath, doc.Model.Path, doc.Model.Repo, doc.Model.DisplayName)...)
	e.modelPaths = appendUniqueNonEmpty(e.modelPaths, doc.Model.LocalPath, doc.Model.Path)
	e.modelRepo = cmp.Or(e.modelRepo, strings.TrimSpace(doc.Model.Repo))
	e.modelDisplayName = cmp.Or(e.modelDisplayName, strings.TrimSpace(doc.Model.DisplayName))
}

func (e *agentRunEnrichment) mergeEnv(src map[string]string) {
	if len(src) == 0 {
		return
	}
	if e.env == nil {
		e.env = make(map[string]string, len(src))
	}
	for k, v := range src {
		if _, exists := e.env[k]; !exists {
			e.env[k] = v
		}
	}
}

func (e *agentRunEnrichment) mergeRequestParams(src map[string]any) {
	if len(src) == 0 {
		return
	}
	if e.requestParams == nil {
		e.requestParams = make(map[string]any, len(src))
	}
	for k, v := range src {
		if _, exists := e.requestParams[k]; !exists {
			e.requestParams[k] = v
		}
	}
}

func (e agentRunEnrichment) resolveHardwareLabel(explicit string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return formatHardwareLabel("", "", "", nil, trimmed)
	}
	return formatHardwareLabel(e.machineGPU, e.machineCPU, e.machineRAMLabel, e.machineMemBytes, e.hardwareLabel)
}

func (e agentRunEnrichment) buildLaunchConfig(engineName string, ctxSize *int64, runDir string, manifestMemOverride bool) *LaunchConfig {
	hasEvidence := e.launchConfig != nil || len(e.command) > 0 || len(e.startupArgs) > 0 ||
		strings.TrimSpace(e.polystrataCfgPath) != "" || len(e.tuning) > 0 || len(e.env) > 0 || len(e.requestParams) > 0
	var cfg *LaunchConfig
	if e.launchConfig != nil {
		cp := *e.launchConfig
		cfg = &cp
	} else if hasEvidence {
		if len(e.command) > 0 || len(e.startupArgs) > 0 || strings.TrimSpace(e.polystrataCfgPath) != "" || len(e.tuning) > 0 {
			cfg = BuildLaunchConfigFromRunEngineWithTuning(engineName, e.command, e.startupArgs, e.polystrataCfgPath, ctxSize, e.tuning)
		}
		if cfg == nil && (len(e.env) > 0 || len(e.requestParams) > 0) {
			cfg = &LaunchConfig{ContextSize: ctxSize}
		}
	}
	if cfg != nil {
		if len(e.env) > 0 {
			if cfg.Env == nil {
				cfg.Env = maps.Clone(e.env)
			} else {
				for k, v := range e.env {
					if _, exists := cfg.Env[k]; !exists {
						cfg.Env[k] = v
					}
				}
			}
		}
		if len(e.requestParams) > 0 {
			if cfg.RequestParams == nil {
				cfg.RequestParams = maps.Clone(e.requestParams)
			} else {
				for k, v := range e.requestParams {
					if _, exists := cfg.RequestParams[k]; !exists {
						cfg.RequestParams[k] = v
					}
				}
			}
		}
		cfg = SanitizeLaunchConfig(cfg)
	}
	memOverride := e.memoryOverride || manifestMemOverride || (cfg != nil && cfg.MemoryOverride) || detectRunMemoryOverride(runDir, e.configSnapshotJSON)
	return applyMemoryOverrideToLaunchConfig(cfg, memOverride)
}
