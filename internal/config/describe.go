package config

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

type DescribeOptions struct {
	StateDir string
}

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
	localDescFamilies       = engine.IDs()
	pythonInterpreterFlags  = wordSet("-u -B -E -I -s -S -P -O -OO")
)

func materializeMLXForDescribe(stateDir string) (embedded.MLXMaterialized, error) {
	dir := strings.TrimSpace(stateDir)
	if dir == "" {
		expanded, err := expandHomePath(cmp.Or(strings.TrimSpace(os.Getenv(stateDirEnvVar)), "~/.inferyard/node"))
		if err != nil {
			return embedded.MLXMaterialized{}, fmt.Errorf("resolve user home dir: %w", err)
		}
		if dir, err = filepath.Abs(expanded); err != nil {
			return embedded.MLXMaterialized{}, fmt.Errorf("resolve absolute state dir: %w", err)
		}
		dir = filepath.Clean(dir)
	}
	return embedded.MaterializeMLX(dir)
}

func normalizeStartupArgsForDescribe(family string, args []string, stateDir string) ([]string, error) {
	out := slices.Clone(args)
	det, hasDet := engine.DetectionOf(family)
	caps, _ := engine.CapabilitiesOf(family)
	if !caps.SupportsFormalMode && (!hasDet || len(det.PythonEntrypointModules) == 0) {
		return out, nil
	}
	skip := 0
	for skip < len(out) && pythonInterpreterFlags[out[skip]] {
		skip++
	}
	rest := out[skip:]
	if len(rest) >= 2 && strings.HasSuffix(strings.ReplaceAll(rest[0], `\`, "/"), "/data/local_engine/bootstrap.py") && rest[1] == family {
		if caps.SupportsFormalMode {
			mat, err := materializeMLXForDescribe(stateDir)
			return append([]string{mat.FormalPath}, rest[2:]...), err
		}
		if hasDet && len(det.PythonEntrypointModules) > 0 {
			return append([]string{"-m", det.PythonEntrypointModules[0]}, rest[2:]...), nil
		}
	}
	if caps.SupportsFormalMode && len(rest) >= 1 && strings.HasSuffix(strings.ReplaceAll(rest[0], `\`, "/"), "mlx_server.py") && !fileio.IsRegularFile(rest[0]) {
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

func legacyCandidateDesc(cfg map[string]any) CandidateDescription {
	model, eng, ep, cond, gen := mapAt(cfg, "model"), mapAt(cfg, "engine"), mapAt(cfg, "endpoint"), mapAt(cfg, "conditions"), mapAt(cfg, "generation")
	startupArgs, _ := stringSlice(eng["startup_args"])
	binPath := strAt(eng, "binary_path")
	return CandidateDescription{
		Definition: LegacyDescriptionDefinition, Adapter: strAt(eng, "adapter"),
		Launch: CandidateLaunch{Kind: "direct_process", Argv: append([]string{binPath}, startupArgs...), Ownership: "operator"},
		Assets: CandidateAssets{
			Engine:   &CandidateFileAsset{binPath, strAt(eng, "binary_sha256")},
			Model:    CandidateModelAsset{strAt(model, "local_path"), cmp.Or(strAt(model, "kind"), "gguf")},
			Template: CandidateFileAsset{strAt(model, "template_path"), strAt(model, "template_sha256")},
		},
		Endpoint:   CandidateEndpoint{strAt(ep, "url"), intAt(ep, "server_pid"), intAt(ep, "process_start_ticks"), strAt(ep, "api_key_env"), strAt(ep, "binding_path"), strAt(ep, "binding_sha256")},
		Conditions: CandidateConditions{intAt(cond, "context_size")},
		Generation: CandidateGeneration{intAt(gen, "max_tokens"), floatAt(gen, "temperature"), strAt(gen, "reasoning_mode")},
	}
}

func describeToMap(desc CandidateDescription, cfg map[string]any) map[string]any {
	out := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": desc.Definition,
		"generation": deepCopyValue(cfg["generation"]), "conditions": deepCopyValue(cfg["conditions"]),
		"endpoint": deepCopyValue(cfg["endpoint"]), "model_requests_sent": int64(0),
	}
	assets := map[string]any{
		"model":    map[string]any{"path": desc.Assets.Model.Path, "kind": desc.Assets.Model.Kind},
		"template": map[string]any{"path": desc.Assets.Template.Path, "sha256": desc.Assets.Template.SHA256},
	}
	launch := map[string]any{"kind": "direct_process", "argv": stringSliceToAny(desc.Launch.Argv), "working_directory": nil, "environment": nil, "ownership": "operator"}
	if desc.Definition == LegacyDescriptionDefinition {
		out["adapter"], assets["engine"] = mapAt(cfg, "engine")["adapter"], map[string]any{"path": desc.Assets.Engine.Path, "sha256": desc.Assets.Engine.SHA256}
	} else {
		out["family"], out["safety"], out["bound"] = desc.Family, deepCopyValue(cfg["safety"]), desc.Bound
		out["effective_parameters"], out["effective_template"], out["effective_unknown_reason"] = nil, nil, "requires_live_engine_observation"
		launch["working_directory"], launch["environment"] = *desc.Launch.WorkingDirectory, deepCopyValue(mapAt(cfg, "engine")["environment"])
		assets["installation"] = map[string]any{"path": desc.Assets.Installation.Path, "sha256": desc.Assets.Installation.SHA256, "declaration_sha256": desc.Assets.Installation.DeclarationSHA256}
	}
	out["launch"], out["assets"] = launch, assets
	return out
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
	base := legacyCandidateDesc(cfg)
	if !IsLocalConfig(cfg) {
		return base, cfg, nil
	}
	runtimeDoc, _, _, err := InspectLocalAssets(ctx, cfg)
	if err != nil {
		return CandidateDescription{}, nil, err
	}
	eng, model, ep, inst := mapAt(cfg, "engine"), mapAt(cfg, "model"), mapAt(cfg, "endpoint"), mapAt(runtimeDoc, "installation")
	declBytes, e1 := canonicaljson.MarshalCompact(inst)
	startupArgs, _ := stringSlice(eng["startup_args"])
	normArgs, e2 := normalizeStartupArgsForDescribe(strAt(eng, "family"), startupArgs, opts.StateDir)
	if err := firstErr(e1, e2); err != nil {
		return CandidateDescription{}, nil, err
	}
	wd := strAt(eng, "working_directory")
	envMap, _ := asStringMap(eng["environment"])
	if envMap == nil {
		envMap = map[string]string{}
	}
	_, bound := ep["binding_path"]
	base.Definition, base.Family, base.Adapter, base.Bound = LocalDescriptionDefinition, strAt(eng, "family"), "", bound
	base.Launch = CandidateLaunch{"direct_process", append([]string{strAt(inst, "executable")}, normArgs...), &wd, envMap, "operator"}
	base.Assets = CandidateAssets{
		Installation: &CandidateInstallationAsset{strAt(eng, "installation_path"), strAt(eng, "installation_sha256"), evidence.SHA256Bytes(declBytes)},
		Model:        CandidateModelAsset{strAt(model, "local_path"), strAt(model, "kind")},
		Template:     base.Assets.Template,
	}
	return base, cfg, nil
}

func DescribeCandidateTyped(ctx context.Context, candidatePath string, opts DescribeOptions) (CandidateDescription, error) {
	desc, _, err := buildDescribedCandidate(ctx, candidatePath, opts)
	if err != nil {
		return CandidateDescription{}, err
	}
	return desc, desc.validate()
}

func DescribeLegacyConfig(cfg map[string]any) map[string]any {
	return describeToMap(legacyCandidateDesc(cfg), cfg)
}

func DescribeCandidate(ctx context.Context, candidatePath string, opts DescribeOptions) (map[string]any, error) {
	desc, cfg, err := buildDescribedCandidate(ctx, candidatePath, opts)
	if err != nil {
		return nil, err
	}
	return describeToMap(desc, cfg), nil
}

func CandidateDescriptionFromMap(raw map[string]any) (CandidateDescription, error) {
	sv, okSV := asInt64(raw["schema_version"])
	reqSent, okReq := asInt64(raw["model_requests_sent"])
	var out CandidateDescription
	buf, err := json.Marshal(raw)
	if raw == nil || !okSV || sv != SchemaVersion || !okReq || reqSent != 0 || err != nil || json.Unmarshal(buf, &out) != nil {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	if out.Definition == LocalDescriptionDefinition {
		sm, okSM := asMap(raw["safety"])
		iv, okIV := asFloat64(sm["interval_seconds"])
		if raw["effective_parameters"] != nil || raw["effective_template"] != nil ||
			strAt(raw, "effective_unknown_reason") != "requires_live_engine_observation" || !okSM || !okIV || iv < 0.1 || iv > 5 || !isBoolVal(sm["check_environment"]) {
			return CandidateDescription{}, errInvalidCandidateDesc
		}
	}
	return out, out.validate()
}

func (d CandidateDescription) validate() error {
	local := d.Definition == LocalDescriptionDefinition
	if (!local && d.Definition != LegacyDescriptionDefinition) || d.Launch.Kind != "direct_process" || d.Launch.Ownership != "operator" ||
		len(d.Launch.Argv) == 0 || !descPath(d.Launch.Argv[0]) || !descPath(d.Assets.Model.Path) || !descPath(d.Assets.Template.Path) ||
		!hex64Re.MatchString(d.Assets.Template.SHA256) || slices.ContainsFunc(d.Launch.Argv, func(a string) bool { return strings.ContainsRune(a, 0) }) {
		return errInvalidCandidateDesc
	}
	if local {
		if !slices.Contains(localDescFamilies, d.Family) || d.Launch.WorkingDirectory == nil || !descPath(*d.Launch.WorkingDirectory) || d.Launch.Environment == nil ||
			d.Assets.Installation == nil || !descPath(d.Assets.Installation.Path) || !hex64Re.MatchString(d.Assets.Installation.SHA256) || !hex64Re.MatchString(d.Assets.Installation.DeclarationSHA256) ||
			!slices.Contains([]string{"gguf", "directory", "strata", "ninfer"}, d.Assets.Model.Kind) {
			return errInvalidCandidateDesc
		}
		for k, v := range d.Launch.Environment {
			if !envNameRe.MatchString(k) || strings.ContainsRune(v, 0) {
				return errInvalidCandidateDesc
			}
		}
	} else if !slices.Contains([]string{"prism_llama_server_v1", "llama_cpp_b11146_v1", "kvmem", "ninfer"}, d.Adapter) ||
		d.Launch.WorkingDirectory != nil || d.Launch.Environment != nil || d.Assets.Engine == nil || !descPath(d.Assets.Engine.Path) ||
		!hex64Re.MatchString(d.Assets.Engine.SHA256) || d.Launch.Argv[0] != d.Assets.Engine.Path || !slices.Contains([]string{"gguf", "ninfer"}, d.Assets.Model.Kind) {
		return errInvalidCandidateDesc
	}
	ep := d.Endpoint
	u, uErr := url.Parse(ep.URL)
	hasB := ep.BindingPath != "" || ep.BindingSHA256 != ""
	if ep.ServerPID <= 0 || ep.ProcessStartTicks <= 0 || ValidateEndpoint(ep.URL) != nil || uErr != nil ||
		(u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback()) || (ep.APIKeyEnv != "" && !envNameRe.MatchString(ep.APIKeyEnv)) ||
		(local && d.Bound != hasB) || (hasB && (!descPath(ep.BindingPath) || !hex64Re.MatchString(ep.BindingSHA256))) ||
		d.Conditions.ContextSize <= 0 || d.Generation.MaxTokens <= 0 || d.Generation.MaxTokens > d.Conditions.ContextSize || d.Generation.Temperature < 0 {
		return errInvalidCandidateDesc
	}
	if local {
		maxCtx := int64(32768)
		if isStrataFamily(d.Family) {
			maxCtx = 524288
		} else if caps, ok := engine.CapabilitiesOf(d.Family); ok && caps.SupportsContextSpeed {
			maxCtx = 524288
		}
		if d.Generation.Temperature != 0 || d.Generation.MaxTokens > 32768 || d.Conditions.ContextSize > maxCtx ||
			(d.Generation.ReasoningMode != "" && d.Generation.ReasoningMode != "off" && d.Generation.ReasoningMode != "on") {
			return errInvalidCandidateDesc
		}
	}
	return nil
}

func descPath(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.ContainsAny(v, "\x00\r\n") && (filepath.IsAbs(v) || strings.HasPrefix(v, "/") || isWindowsAbsPath(v))
}
