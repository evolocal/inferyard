package config

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
)

// DescribeOptions configures optional runtime paths for DescribeCandidate.
type DescribeOptions struct {
	StateDir string
}

// CandidateDescription is the typed representation of engine-description.v1 and
// local-engine-description.v2 candidate descriptors.
type CandidateDescription struct {
	Definition string              `json:"definition"`
	Family     string              `json:"family"`
	Adapter    string              `json:"adapter"`
	Launch     CandidateLaunch     `json:"launch"`
	Assets     CandidateAssets     `json:"assets"`
	Endpoint   CandidateEndpoint   `json:"endpoint"`
	Conditions CandidateConditions `json:"conditions"`
	Generation CandidateGeneration `json:"generation"`
	Bound      bool                `json:"bound"`
}

type CandidateLaunch struct {
	Kind             string            `json:"kind"`
	Argv             []string          `json:"argv"`
	WorkingDirectory *string           `json:"working_directory"`
	Environment      map[string]string `json:"environment"`
	Ownership        string            `json:"ownership"`
}

type CandidateFileAsset struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type CandidateInstallationAsset struct {
	Path              string `json:"path"`
	SHA256            string `json:"sha256"`
	DeclarationSHA256 string `json:"declaration_sha256"`
}

type CandidateModelAsset struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

type CandidateAssets struct {
	Installation *CandidateInstallationAsset `json:"installation"`
	Engine       *CandidateFileAsset         `json:"engine"`
	Model        CandidateModelAsset         `json:"model"`
	Template     CandidateFileAsset          `json:"template"`
}

type CandidateEndpoint struct {
	URL               string `json:"url"`
	ServerPID         int64  `json:"server_pid"`
	ProcessStartTicks int64  `json:"process_start_ticks"`
	APIKeyEnv         string `json:"api_key_env"`
	BindingPath       string `json:"binding_path"`
	BindingSHA256     string `json:"binding_sha256"`
}

type CandidateConditions struct {
	ContextSize int64 `json:"context_size"`
}

type CandidateGeneration struct {
	MaxTokens     int64   `json:"max_tokens"`
	Temperature   float64 `json:"temperature"`
	ReasoningMode string  `json:"reasoning_mode,omitempty"`
}

var (
	errInvalidCandidateDesc = errors.New("invalid candidate description")
	localDescFamilies       = []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"}
	pythonInterpreterFlags  = map[string]bool{"-u": true, "-B": true, "-E": true, "-I": true, "-s": true, "-S": true, "-P": true, "-O": true, "-OO": true}
)

func materializeMLXForDescribe(stateDir string) (embedded.MLXMaterialized, error) {
	resolvedDir := strings.TrimSpace(stateDir)
	if resolvedDir == "" {
		var err error
		if resolvedDir, err = resolveDefaultStateDir(); err != nil {
			return embedded.MLXMaterialized{}, err
		}
	}
	return embedded.MaterializeMLX(resolvedDir)
}

func normalizeStartupArgsForDescribe(family string, args []string, stateDir string) ([]string, error) {
	out := slices.Clone(args)
	if family != "mlx-lm" && family != "vllm" {
		return out, nil
	}
	skip := 0
	for skip < len(out) && pythonInterpreterFlags[out[skip]] {
		skip++
	}
	rest := out[skip:]
	if len(rest) >= 2 && strings.HasSuffix(strings.ReplaceAll(rest[0], `\`, "/"), "/data/local_engine/bootstrap.py") && rest[1] == family {
		if family == "vllm" {
			return append([]string{"-m", "vllm.entrypoints.openai.api_server"}, rest[2:]...), nil
		}
		mat, err := materializeMLXForDescribe(stateDir)
		if err != nil {
			return nil, err
		}
		return append([]string{mat.FormalPath}, rest[2:]...), nil
	}
	if family == "mlx-lm" && len(rest) >= 1 && strings.HasSuffix(strings.ReplaceAll(rest[0], `\`, "/"), "mlx_server.py") {
		if info, err := os.Stat(rest[0]); err == nil && !info.IsDir() {
			return out, nil
		}
		if _, managed := embedded.RemapManagedMLXScript(rest[0], embedded.MLXMaterialized{}); managed {
			mat, err := materializeMLXForDescribe(stateDir)
			if err != nil {
				return nil, err
			}
			if remapped, ok := embedded.RemapManagedMLXScript(rest[0], mat); ok {
				out[skip] = remapped
			}
		}
	}
	return out, nil
}

func buildDescribedCandidate(ctx context.Context, candidatePath string, opts DescribeOptions) (CandidateDescription, map[string]any, error) {
	if ctx != nil && ctx.Err() != nil {
		return CandidateDescription{}, nil, ctx.Err()
	}
	loaded, err := LoadConfigWithBundle(candidatePath)
	if err != nil {
		return CandidateDescription{}, nil, err
	}
	if ctx != nil && ctx.Err() != nil {
		return CandidateDescription{}, nil, ctx.Err()
	}
	cfg := loaded.Config
	model, eng, ep, cond, gen := asMapOrEmpty(cfg["model"]), asMapOrEmpty(cfg["engine"]), asMapOrEmpty(cfg["endpoint"]), asMapOrEmpty(cfg["conditions"]), asMapOrEmpty(cfg["generation"])
	ctxSize, _ := asInt64(cond["context_size"])
	maxTok, _ := asInt64(gen["max_tokens"])
	temp, _ := asFloat64(gen["temperature"])
	pid, _ := asInt64(ep["server_pid"])
	ticks, _ := asInt64(ep["process_start_ticks"])
	startupArgs, _ := stringSlice(eng["startup_args"])

	base := CandidateDescription{
		Endpoint: CandidateEndpoint{
			URL: stringVal(ep["url"]), ServerPID: pid, ProcessStartTicks: ticks,
			APIKeyEnv: stringVal(ep["api_key_env"]), BindingPath: stringVal(ep["binding_path"]), BindingSHA256: stringVal(ep["binding_sha256"]),
		},
		Conditions: CandidateConditions{ContextSize: ctxSize},
		Generation: CandidateGeneration{MaxTokens: maxTok, Temperature: temp, ReasoningMode: stringVal(gen["reasoning_mode"])},
	}
	if !IsLocalConfig(cfg) {
		modelKind := stringVal(model["kind"])
		if modelKind == "" {
			modelKind = "gguf"
		}
		binPath := stringVal(eng["binary_path"])
		base.Definition, base.Adapter = LegacyDescriptionDefinition, stringVal(eng["adapter"])
		base.Launch = CandidateLaunch{Kind: "direct_process", Argv: append([]string{binPath}, startupArgs...), Ownership: "operator"}
		base.Assets = CandidateAssets{
			Engine:   &CandidateFileAsset{Path: binPath, SHA256: stringVal(eng["binary_sha256"])},
			Model:    CandidateModelAsset{Path: stringVal(model["local_path"]), Kind: modelKind},
			Template: CandidateFileAsset{Path: stringVal(model["template_path"]), SHA256: stringVal(model["template_sha256"])},
		}
		return base, cfg, nil
	}

	runtimeDoc, _, _, err := InspectLocalAssets(ctx, cfg)
	if err != nil {
		return CandidateDescription{}, nil, err
	}
	if ctx != nil && ctx.Err() != nil {
		return CandidateDescription{}, nil, ctx.Err()
	}
	inst := asMapOrEmpty(runtimeDoc["installation"])
	declBytes, err := canonicaljson.MarshalCompact(inst)
	if err != nil {
		return CandidateDescription{}, nil, err
	}
	normArgs, err := normalizeStartupArgsForDescribe(stringVal(eng["family"]), startupArgs, opts.StateDir)
	if err != nil {
		return CandidateDescription{}, nil, err
	}
	wd := stringVal(eng["working_directory"])
	envMap := map[string]string{}
	for k, v := range asMapOrEmpty(eng["environment"]) {
		envMap[k] = stringVal(v)
	}
	_, bound := ep["binding_path"]
	base.Definition, base.Family, base.Bound = LocalDescriptionDefinition, stringVal(eng["family"]), bound
	base.Launch = CandidateLaunch{Kind: "direct_process", Argv: append([]string{stringVal(inst["executable"])}, normArgs...), WorkingDirectory: &wd, Environment: envMap, Ownership: "operator"}
	base.Assets = CandidateAssets{
		Installation: &CandidateInstallationAsset{Path: stringVal(eng["installation_path"]), SHA256: stringVal(eng["installation_sha256"]), DeclarationSHA256: evidence.SHA256Bytes(declBytes)},
		Model:        CandidateModelAsset{Path: stringVal(model["local_path"]), Kind: stringVal(model["kind"])},
		Template:     CandidateFileAsset{Path: stringVal(model["template_path"]), SHA256: stringVal(model["template_sha256"])},
	}
	return base, cfg, nil
}

// DescribeCandidateTyped loads and validates a candidate configuration into a CandidateDescription.
func DescribeCandidateTyped(ctx context.Context, candidatePath string, opts DescribeOptions) (CandidateDescription, error) {
	desc, _, err := buildDescribedCandidate(ctx, candidatePath, opts)
	if err != nil {
		return CandidateDescription{}, err
	}
	if err := desc.validate(); err != nil {
		return CandidateDescription{}, err
	}
	return desc, nil
}

// DescribeLegacyConfig builds the exact 9-key engine-description.v1 payload.
func DescribeLegacyConfig(cfg map[string]any) map[string]any {
	model, eng := asMapOrEmpty(cfg["model"]), asMapOrEmpty(cfg["engine"])
	startupArgs, _ := stringSlice(eng["startup_args"])
	modelKind := stringVal(model["kind"])
	if modelKind == "" {
		modelKind = "gguf"
	}
	return map[string]any{
		"schema_version": int64(SchemaVersion), "definition": LegacyDescriptionDefinition, "adapter": eng["adapter"],
		"launch": map[string]any{"kind": "direct_process", "argv": stringSliceToAny(append([]string{stringVal(eng["binary_path"])}, startupArgs...)), "working_directory": nil, "environment": nil, "ownership": "operator"},
		"assets": map[string]any{
			"engine":   map[string]any{"path": eng["binary_path"], "sha256": eng["binary_sha256"]},
			"model":    map[string]any{"path": model["local_path"], "kind": modelKind},
			"template": map[string]any{"path": model["template_path"], "sha256": model["template_sha256"]},
		},
		"generation": deepCopyValue(cfg["generation"]), "conditions": deepCopyValue(cfg["conditions"]),
		"endpoint": deepCopyValue(cfg["endpoint"]), "model_requests_sent": int64(0),
	}
}

// DescribeCandidate returns the exact 14-key local-engine-description.v2 or 9-key engine-description.v1 payload.
func DescribeCandidate(ctx context.Context, candidatePath string, opts DescribeOptions) (map[string]any, error) {
	desc, cfg, err := buildDescribedCandidate(ctx, candidatePath, opts)
	if err != nil {
		return nil, err
	}
	if desc.Definition == LegacyDescriptionDefinition {
		return DescribeLegacyConfig(cfg), nil
	}
	return map[string]any{
		"schema_version": int64(SchemaVersion), "definition": LocalDescriptionDefinition, "family": desc.Family,
		"launch": map[string]any{
			"kind": "direct_process", "working_directory": *desc.Launch.WorkingDirectory,
			"environment": deepCopyValue(asMapOrEmpty(cfg["engine"])["environment"]),
			"ownership":   "operator", "argv": stringSliceToAny(desc.Launch.Argv),
		},
		"assets": map[string]any{
			"installation": map[string]any{"path": desc.Assets.Installation.Path, "sha256": desc.Assets.Installation.SHA256, "declaration_sha256": desc.Assets.Installation.DeclarationSHA256},
			"model":        map[string]any{"path": desc.Assets.Model.Path, "kind": desc.Assets.Model.Kind},
			"template":     map[string]any{"path": desc.Assets.Template.Path, "sha256": desc.Assets.Template.SHA256},
		},
		"generation": deepCopyValue(cfg["generation"]), "conditions": deepCopyValue(cfg["conditions"]),
		"safety": deepCopyValue(cfg["safety"]), "endpoint": deepCopyValue(cfg["endpoint"]),
		"bound": desc.Bound, "effective_parameters": nil, "effective_template": nil,
		"effective_unknown_reason": "requires_live_engine_observation", "model_requests_sent": int64(0),
	}, nil
}

// CandidateDescriptionFromMap converts a serialized candidate description map into a validated CandidateDescription.
func CandidateDescriptionFromMap(raw map[string]any) (CandidateDescription, error) {
	sv, okSV := asInt64(raw["schema_version"])
	reqSent, okReq := asInt64(raw["model_requests_sent"])
	if raw == nil || !okSV || sv != SchemaVersion || !okReq || reqSent != 0 {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	buf, err := json.Marshal(raw)
	var out CandidateDescription
	if err != nil || json.Unmarshal(buf, &out) != nil {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	if out.Definition == LocalDescriptionDefinition {
		sm, okSM := raw["safety"].(map[string]any)
		iv, okIV := asFloat64(sm["interval_seconds"])
		_, okEnv := sm["check_environment"].(bool)
		if raw["effective_parameters"] != nil || raw["effective_template"] != nil ||
			stringVal(raw["effective_unknown_reason"]) != "requires_live_engine_observation" || !okSM || !okIV || iv < 0.1 || iv > 5 || !okEnv {
			return CandidateDescription{}, errInvalidCandidateDesc
		}
	}
	if err := out.validate(); err != nil {
		return CandidateDescription{}, err
	}
	return out, nil
}

func (d CandidateDescription) validate() error {
	local := d.Definition == LocalDescriptionDefinition
	if (!local && d.Definition != LegacyDescriptionDefinition) || d.Launch.Kind != "direct_process" ||
		d.Launch.Ownership != "operator" || len(d.Launch.Argv) == 0 || !descPath(d.Launch.Argv[0]) ||
		!descPath(d.Assets.Model.Path) || !descPath(d.Assets.Template.Path) || !hex64Re.MatchString(d.Assets.Template.SHA256) {
		return errInvalidCandidateDesc
	}
	for _, a := range d.Launch.Argv {
		if strings.ContainsRune(a, 0) {
			return errInvalidCandidateDesc
		}
	}
	if local {
		if !slices.Contains(localDescFamilies, d.Family) || d.Launch.WorkingDirectory == nil || !descPath(*d.Launch.WorkingDirectory) || d.Launch.Environment == nil ||
			d.Assets.Installation == nil || !descPath(d.Assets.Installation.Path) ||
			!hex64Re.MatchString(d.Assets.Installation.SHA256) || !hex64Re.MatchString(d.Assets.Installation.DeclarationSHA256) ||
			!slices.Contains([]string{"gguf", "directory", "strata"}, d.Assets.Model.Kind) {
			return errInvalidCandidateDesc
		}
		for k, v := range d.Launch.Environment {
			if !envNameRe.MatchString(k) || strings.ContainsRune(v, 0) {
				return errInvalidCandidateDesc
			}
		}
	} else if !slices.Contains([]string{"prism_llama_server_v1", "llama_cpp_b11146_v1", "kvmem", "ninfer"}, d.Adapter) ||
		d.Launch.WorkingDirectory != nil || d.Launch.Environment != nil ||
		d.Assets.Engine == nil || !descPath(d.Assets.Engine.Path) || !hex64Re.MatchString(d.Assets.Engine.SHA256) ||
		d.Launch.Argv[0] != d.Assets.Engine.Path || !slices.Contains([]string{"gguf", "ninfer"}, d.Assets.Model.Kind) {
		return errInvalidCandidateDesc
	}
	if !validDescEndpoint(d.Endpoint, local, d.Bound) || d.Conditions.ContextSize <= 0 || d.Generation.MaxTokens <= 0 || d.Generation.MaxTokens > d.Conditions.ContextSize || d.Generation.Temperature < 0 {
		return errInvalidCandidateDesc
	}
	if local {
		maxCtx := int64(32768)
		if isStrataFamily(d.Family) {
			maxCtx = 524288
		}
		if d.Generation.Temperature != 0 || d.Generation.MaxTokens > 32768 || d.Conditions.ContextSize > maxCtx ||
			(d.Generation.ReasoningMode != "" && d.Generation.ReasoningMode != "off" && d.Generation.ReasoningMode != "on") {
			return errInvalidCandidateDesc
		}
	}
	return nil
}

func validDescEndpoint(ep CandidateEndpoint, local, bound bool) bool {
	if ep.ServerPID <= 0 || ep.ProcessStartTicks <= 0 {
		return false
	}
	u, err := url.Parse(ep.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		(u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback()) ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || strings.ContainsAny(ep.URL, "?#\r\n\t ") {
		return false
	}
	if u.Port() != "" {
		if port, err := strconv.Atoi(u.Port()); err != nil || port < 1 || port > 65535 {
			return false
		}
	}
	if ep.APIKeyEnv != "" && !envNameRe.MatchString(ep.APIKeyEnv) {
		return false
	}
	hasB := ep.BindingPath != "" || ep.BindingSHA256 != ""
	return (!local || bound == hasB) && (!hasB || (descPath(ep.BindingPath) && hex64Re.MatchString(ep.BindingSHA256)))
}

func descPath(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.ContainsAny(v, "\x00\r\n") && (filepath.IsAbs(v) || strings.HasPrefix(v, "/") || isWindowsAbsPath(v))
}
