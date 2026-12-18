package config

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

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
	candidateDigestRe       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	candidateVarRe          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	candidateWinPathRe      = regexp.MustCompile(`^(?:[A-Za-z]:[\\/]|\\\\[^\\/]+[\\/][^\\/]+[\\/])`)
	legacyAdapters          = []string{"prism_llama_server_v1", "llama_cpp_b11146_v1", "kvmem", "ninfer"}
	localDescFamilies       = []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"}
)

// DescribeCandidateTyped loads and validates a candidate configuration and returns
// a strongly typed CandidateDescription directly in-process with zero JSON round-trips.
func DescribeCandidateTyped(ctx context.Context, candidatePath string, opts DescribeOptions) (CandidateDescription, error) {
	raw, err := DescribeCandidate(ctx, candidatePath, opts)
	if err != nil {
		return CandidateDescription{}, err
	}
	return CandidateDescriptionFromMap(raw)
}

// CandidateDescriptionFromMap validates and converts an in-process candidate description
// map (local-engine-description.v2 or engine-description.v1) into a typed struct.
func CandidateDescriptionFromMap(raw map[string]any) (CandidateDescription, error) {
	if raw == nil {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	def, _ := raw["definition"].(string)
	local := def == LocalDescriptionDefinition
	if !local && def != LegacyDescriptionDefinition {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	if !exactMapKeys(raw, candidateDescKeys(local), nil, false) {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	sv, okSV := descInt64(raw["schema_version"])
	reqSent, okReq := descInt64(raw["model_requests_sent"])
	if !okSV || sv != int64(SchemaVersion) || !okReq || reqSent != 0 {
		return CandidateDescription{}, errInvalidCandidateDesc
	}

	out := CandidateDescription{Definition: def}
	if local {
		fam, ok := raw["family"].(string)
		bound, okBound := raw["bound"].(bool)
		effReason, _ := raw["effective_unknown_reason"].(string)
		if !ok || !slices.Contains(localDescFamilies, fam) || !okBound ||
			raw["effective_parameters"] != nil || raw["effective_template"] != nil ||
			effReason != "requires_live_engine_observation" || !validDescSafety(raw["safety"]) {
			return CandidateDescription{}, errInvalidCandidateDesc
		}
		out.Family, out.Bound = fam, bound
	} else {
		adapter, ok := raw["adapter"].(string)
		if !ok || !slices.Contains(legacyAdapters, adapter) {
			return CandidateDescription{}, errInvalidCandidateDesc
		}
		out.Adapter = adapter
	}

	var ok bool
	if out.Launch, ok = parseDescLaunch(raw["launch"], local); !ok {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	if out.Assets, ok = parseDescAssets(raw["assets"], local); !ok {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	if !local && out.Launch.Argv[0] != out.Assets.Engine.Path {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	if out.Endpoint, ok = parseDescEndpoint(raw["endpoint"], local, out.Bound); !ok {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	if out.Conditions, out.Generation, ok = parseDescParams(raw["conditions"], raw["generation"], local, out.Family); !ok {
		return CandidateDescription{}, errInvalidCandidateDesc
	}
	return out, nil
}

func candidateDescKeys(local bool) []string {
	keys := []string{"schema_version", "definition", "launch", "assets", "generation", "conditions", "endpoint", "model_requests_sent"}
	if local {
		return append(keys, "family", "safety", "bound", "effective_parameters", "effective_template", "effective_unknown_reason")
	}
	return append(keys, "adapter")
}

func descText(v string) bool {
	return strings.TrimSpace(v) != "" && !strings.ContainsAny(v, "\x00\r\n")
}

func descPath(v string) bool {
	return descText(v) && (filepath.IsAbs(v) || strings.HasPrefix(v, "/") || candidateWinPathRe.MatchString(v))
}

func descHash(v string) bool { return candidateDigestRe.MatchString(v) }

func exactMapKeys(m map[string]any, required, optional []string, rejectNull bool) bool {
	if m == nil {
		return false
	}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	for k, v := range m {
		if !slices.Contains(required, k) && !slices.Contains(optional, k) {
			return false
		}
		if rejectNull && v == nil {
			return false
		}
	}
	return true
}

func descInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), true
		}
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && math.Trunc(x) == x && x >= math.MinInt64 && x <= math.MaxInt64 {
			return int64(x), true
		}
	}
	return 0, false
}

func descFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case float32:
		f := float64(x)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func descArgv(v any) ([]string, bool) {
	var out []string
	switch items := v.(type) {
	case []string:
		out = append([]string(nil), items...)
	case []any:
		out = make([]string, 0, len(items))
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
	default:
		return nil, false
	}
	if len(out) == 0 || !descPath(out[0]) {
		return nil, false
	}
	for _, arg := range out {
		if strings.ContainsRune(arg, '\x00') {
			return nil, false
		}
	}
	return out, true
}

func descEnvMap(v any) (map[string]string, bool) {
	switch m := v.(type) {
	case map[string]string:
		if m == nil {
			return nil, false
		}
		out := make(map[string]string, len(m))
		for k, val := range m {
			if !candidateVarRe.MatchString(k) || strings.ContainsRune(val, 0) {
				return nil, false
			}
			out[k] = val
		}
		return out, true
	case map[string]any:
		if m == nil {
			return nil, false
		}
		out := make(map[string]string, len(m))
		for k, rawVal := range m {
			s, ok := rawVal.(string)
			if !ok || !candidateVarRe.MatchString(k) || strings.ContainsRune(s, 0) {
				return nil, false
			}
			out[k] = s
		}
		return out, true
	default:
		return nil, false
	}
}

func parseDescLaunch(raw any, local bool) (CandidateLaunch, bool) {
	m, ok := raw.(map[string]any)
	if !ok || !exactMapKeys(m, []string{"kind", "argv", "working_directory", "environment", "ownership"}, nil, false) {
		return CandidateLaunch{}, false
	}
	kind, _ := m["kind"].(string)
	own, _ := m["ownership"].(string)
	if kind != "direct_process" || own != "operator" {
		return CandidateLaunch{}, false
	}
	argv, ok := descArgv(m["argv"])
	if !ok {
		return CandidateLaunch{}, false
	}
	out := CandidateLaunch{Kind: kind, Argv: argv, Ownership: own}
	if local {
		wd, okWD := m["working_directory"].(string)
		env, okEnv := descEnvMap(m["environment"])
		if !okWD || !descPath(wd) || !okEnv {
			return CandidateLaunch{}, false
		}
		out.WorkingDirectory = &wd
		out.Environment = env
	} else if m["working_directory"] != nil || m["environment"] != nil {
		return CandidateLaunch{}, false
	}
	return out, true
}

func parseDescAssets(raw any, local bool) (CandidateAssets, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return CandidateAssets{}, false
	}
	req := []string{"model", "template"}
	if local {
		req = append(req, "installation")
	} else {
		req = append(req, "engine")
	}
	if !exactMapKeys(m, req, nil, true) {
		return CandidateAssets{}, false
	}
	tmpl, okT := m["template"].(map[string]any)
	mod, okM := m["model"].(map[string]any)
	if !okT || !exactMapKeys(tmpl, []string{"path", "sha256"}, nil, true) ||
		!okM || !exactMapKeys(mod, []string{"path", "kind"}, nil, true) {
		return CandidateAssets{}, false
	}
	tPath, _ := tmpl["path"].(string)
	tSHA, _ := tmpl["sha256"].(string)
	mPath, _ := mod["path"].(string)
	mKind, _ := mod["kind"].(string)
	if !descPath(tPath) || !descHash(tSHA) || !descPath(mPath) {
		return CandidateAssets{}, false
	}
	out := CandidateAssets{
		Model:    CandidateModelAsset{Path: mPath, Kind: mKind},
		Template: CandidateFileAsset{Path: tPath, SHA256: tSHA},
	}
	if local {
		inst, okI := m["installation"].(map[string]any)
		if !okI || !exactMapKeys(inst, []string{"path", "sha256", "declaration_sha256"}, nil, true) {
			return CandidateAssets{}, false
		}
		iPath, _ := inst["path"].(string)
		iSHA, _ := inst["sha256"].(string)
		dSHA, _ := inst["declaration_sha256"].(string)
		if !descPath(iPath) || !descHash(iSHA) || !descHash(dSHA) || !slices.Contains([]string{"gguf", "directory", "strata"}, mKind) {
			return CandidateAssets{}, false
		}
		out.Installation = &CandidateInstallationAsset{Path: iPath, SHA256: iSHA, DeclarationSHA256: dSHA}
		return out, true
	}
	eng, okE := m["engine"].(map[string]any)
	if !okE || !exactMapKeys(eng, []string{"path", "sha256"}, nil, true) {
		return CandidateAssets{}, false
	}
	ePath, _ := eng["path"].(string)
	eSHA, _ := eng["sha256"].(string)
	if !descPath(ePath) || !descHash(eSHA) || !slices.Contains([]string{"gguf", "ninfer"}, mKind) {
		return CandidateAssets{}, false
	}
	out.Engine = &CandidateFileAsset{Path: ePath, SHA256: eSHA}
	return out, true
}

func parseDescEndpoint(raw any, local, bound bool) (CandidateEndpoint, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return CandidateEndpoint{}, false
	}
	opt := []string{"api_key_env"}
	if local {
		opt = append(opt, "binding_path", "binding_sha256")
	}
	if !exactMapKeys(m, []string{"url", "server_pid", "process_start_ticks"}, opt, true) {
		return CandidateEndpoint{}, false
	}
	rawURL, okU := m["url"].(string)
	pid, okPID := descInt64(m["server_pid"])
	ticks, okTicks := descInt64(m["process_start_ticks"])
	if !okU || !okPID || !okTicks || pid <= 0 || ticks <= 0 {
		return CandidateEndpoint{}, false
	}
	u, err := url.Parse(rawURL)
	if err != nil || !slices.Contains([]string{"http", "https"}, u.Scheme) ||
		(u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback()) ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || strings.ContainsAny(rawURL, "?#\r\n\t ") {
		return CandidateEndpoint{}, false
	}
	if u.Port() != "" {
		port, pErr := strconv.Atoi(u.Port())
		if pErr != nil || port < 1 || port > 65535 {
			return CandidateEndpoint{}, false
		}
	}
	out := CandidateEndpoint{URL: rawURL, ServerPID: pid, ProcessStartTicks: ticks}
	if rawKey, hasKey := m["api_key_env"]; hasKey {
		key, okKey := rawKey.(string)
		if !okKey || !candidateVarRe.MatchString(key) {
			return CandidateEndpoint{}, false
		}
		out.APIKeyEnv = key
	}
	rawBP, hasBP := m["binding_path"]
	rawBH, hasBH := m["binding_sha256"]
	if hasBP != hasBH || (local && bound != hasBP) {
		return CandidateEndpoint{}, false
	}
	if hasBP {
		bp, okBP := rawBP.(string)
		bh, okBH := rawBH.(string)
		if !okBP || !okBH || !descPath(bp) || !descHash(bh) {
			return CandidateEndpoint{}, false
		}
		out.BindingPath, out.BindingSHA256 = bp, bh
	}
	return out, true
}

func parseDescParams(rawCond, rawGen any, local bool, family string) (CandidateConditions, CandidateGeneration, bool) {
	cm, okC := rawCond.(map[string]any)
	gm, okG := rawGen.(map[string]any)
	if !okC || !okG {
		return CandidateConditions{}, CandidateGeneration{}, false
	}
	ctxSize, okCtx := descInt64(cm["context_size"])
	maxTok, okMax := descInt64(gm["max_tokens"])
	temp, okTemp := descFloat64(gm["temperature"])
	if !okCtx || ctxSize <= 0 || !okMax || maxTok <= 0 || maxTok > ctxSize || !okTemp || temp < 0 {
		return CandidateConditions{}, CandidateGeneration{}, false
	}
	gen := CandidateGeneration{MaxTokens: maxTok, Temperature: temp}
	if rm, okRM := gm["reasoning_mode"].(string); okRM {
		gen.ReasoningMode = rm
	}
	if local {
		maxCtx := int64(32768)
		if family == "polystrata" || family == "strata" {
			maxCtx = 524288
		}
		if temp != 0 || maxTok > 32768 || ctxSize > maxCtx {
			return CandidateConditions{}, CandidateGeneration{}, false
		}
		if !exactMapKeys(gm, []string{"temperature", "max_tokens"}, []string{"reasoning_mode"}, true) {
			return CandidateConditions{}, CandidateGeneration{}, false
		}
		if _, hasRM := gm["reasoning_mode"]; hasRM && !slices.Contains([]string{"off", "on"}, gen.ReasoningMode) {
			return CandidateConditions{}, CandidateGeneration{}, false
		}
	}
	return CandidateConditions{ContextSize: ctxSize}, gen, true
}

func validDescSafety(raw any) bool {
	m, ok := raw.(map[string]any)
	if !ok || !exactMapKeys(m, []string{"interval_seconds", "check_environment"}, nil, true) {
		return false
	}
	interval, okInt := descFloat64(m["interval_seconds"])
	_, okEnv := m["check_environment"].(bool)
	return okInt && okEnv && interval >= 0.1 && interval <= 5
}
