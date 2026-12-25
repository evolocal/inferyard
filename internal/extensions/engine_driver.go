package extensions

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
)

var (
	_ engine.Driver                = (*DeclarativeDriver)(nil)
	_ engine.DetectionSpecProvider = (*DeclarativeDriver)(nil)
	_ engine.HardwareSpecProvider  = (*DeclarativeDriver)(nil)
	_ engine.EnvHookProvider       = (*DeclarativeDriver)(nil)
	_ engine.LaunchArgBuilder      = (*DeclarativeDriver)(nil)
	_ engine.StartupEvidenceParser = (*DeclarativeDriver)(nil)

	declNonAlnumRe = regexp.MustCompile(`[^a-z0-9]+`)
)

// DeclarativeDriver adapts a validated EngineSpec into InferYard's engine driver interfaces.
type DeclarativeDriver struct {
	spec EngineSpec
}

// NewDeclarativeDriver validates a deep copy of spec and returns a DeclarativeDriver.
func NewDeclarativeDriver(spec *EngineSpec) (*DeclarativeDriver, error) {
	if spec == nil {
		return nil, fmt.Errorf("engine driver: nil spec")
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("engine driver: clone spec: %w", err)
	}
	var cloned EngineSpec
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil, fmt.Errorf("engine driver: clone spec: %w", err)
	}
	if err := cloned.Validate(); err != nil {
		return nil, err
	}
	return &DeclarativeDriver{spec: cloned}, nil
}

func (d *DeclarativeDriver) ID() string                 { return d.spec.ID }
func (d *DeclarativeDriver) Aliases() []string          { return slices.Clone(d.spec.Aliases) }
func (d *DeclarativeDriver) ContextFlags() []string     { return slices.Clone(d.spec.ContextFlags) }
func (d *DeclarativeDriver) ModelOptionFlags() []string { return slices.Clone(d.spec.ModelOptionFlags) }

func (d *DeclarativeDriver) Meta() engine.Metadata {
	formats := make([]engine.ModelFormat, len(d.spec.ModelFormats))
	for i, f := range d.spec.ModelFormats {
		formats[i] = engine.ModelFormat(f)
	}
	return engine.Metadata{
		ID: d.spec.ID, DisplayName: d.spec.DisplayName, Description: d.spec.Description,
		ModelFormats: formats, PrimaryFormat: engine.ModelFormat(d.spec.PrimaryFormat),
		HomepageURL: d.spec.HomepageURL, ReleasesURL: d.spec.ReleasesURL, Platforms: declCloneSliceMap(d.spec.Platforms),
	}
}

func (d *DeclarativeDriver) Capabilities() engine.Capabilities {
	c := d.spec.Capabilities
	return engine.Capabilities{
		DirectoryModel: c.DirectoryModel, RequiresRuntimeConfig: c.RequiresRuntimeConfig, SupportsDataDir: c.SupportsDataDir,
		SupportsLiveQueue: c.SupportsLiveQueue, SupportsAgentBench: c.SupportsAgentBench,
		SupportsNativeResponsesAPI: c.SupportsNativeResponsesAPI, ReportsCachedTokens: c.ReportsCachedTokens,
		SupportsExtraArgs: c.SupportsExtraArgs, SupportsFormalExtraArgs: c.SupportsFormalExtraArgs, SupportsFormalBenchmark: c.SupportsFormalBenchmark,
		SupportsParamTuning: c.SupportsParamTuning, SupportsContextTuning: c.SupportsContextTuning, SupportsServiceReuse: c.SupportsServiceReuse,
		OfflineHubEnv: c.OfflineHubEnv,
	}
}

func (d *DeclarativeDriver) Protocol() engine.ProtocolSpec {
	p := d.spec.Protocol
	return engine.ProtocolSpec{
		DefaultAdapterID: p.DefaultAdapterID, FormalAdapterID: p.FormalAdapterID, VersionPath: p.VersionPath,
		Health: engine.HealthProbeSpec{
			Path: p.Health.Path, AllowModelsFallback: p.Health.AllowModelsFallback,
			StatusEndpoint: p.Health.StatusEndpoint, UnloadEndpoint: p.Health.UnloadEndpoint, UnloadTimeoutMS: p.Health.UnloadTimeoutMS,
		},
		Queue: engine.QueueMetricsSpec{
			PrometheusPath: p.Queue.PrometheusPath, StatusFallback: p.Queue.StatusFallback,
			MetricPrefixes: slices.Clone(p.Queue.MetricPrefixes), RequiredMetrics: slices.Clone(p.Queue.RequiredMetrics),
			OptionalMetrics: slices.Clone(p.Queue.OptionalMetrics), LoadedGaugeName: p.Queue.LoadedGaugeName, UsesJSONStatus: p.Queue.UsesJSONStatus,
		},
		Reasoning: engine.ReasoningStyle(p.Reasoning), TimingContract: p.TimingContract, ServeBinaryHint: p.ServeBinaryHint,
	}
}

func (d *DeclarativeDriver) DetectionSpec() engine.DetectionSpec {
	det := d.spec.Detection
	return engine.DetectionSpec{
		ServeBinaryNames: slices.Clone(det.ServeBinaryNames), StandardPaths: declCloneSliceMap(det.StandardPaths),
		PythonSiteMarkers: slices.Clone(det.PythonSiteMarkers), PythonEntrypointModules: slices.Clone(det.PythonEntrypointModules),
		AllowsPositionalModel: det.AllowsPositionalModel, CommandPreviewPrefix: slices.Clone(det.CommandPreviewPrefix),
	}
}

func (d *DeclarativeDriver) HardwareSpec() engine.HardwareSpec {
	hw := d.spec.Hardware
	return engine.HardwareSpec{AppleSiliconOnly: hw.AppleSiliconOnly, MinMacOSVersion: hw.MinMacOSVersion, MinVRAMMiB: hw.MinVRAMMiB, DefaultBackend: hw.DefaultBackend}
}

func (d *DeclarativeDriver) DefaultLaunchEnv() map[string]string {
	env := make(map[string]string, len(d.spec.DefaultEnv)+3)
	if d.spec.Capabilities.OfflineHubEnv {
		env["HF_HUB_OFFLINE"], env["TRANSFORMERS_OFFLINE"], env["HF_HUB_DISABLE_TELEMETRY"] = "1", "1", "1"
	}
	maps.Copy(env, d.spec.DefaultEnv)
	return env
}

// BuildLaunchArgs materializes argv tokens via single-pass placeholder substitution without shell splitting:
// selects StandaloneArgs when req.Standalone && len(StandaloneArgs) > 0, extracts --host/--port from
// req.NetworkArgs, drops empty placeholder tokens together with an immediately preceding literal CLI flag,
// and appends req.NetworkArgs verbatim when the template references neither {host} nor {port}.
func (d *DeclarativeDriver) BuildLaunchArgs(req engine.LaunchArgRequest) ([]string, error) {
	tmpl := d.spec.LaunchArgs
	if req.Standalone && len(d.spec.StandaloneArgs) > 0 {
		tmpl = d.spec.StandaloneArgs
	}
	host, port := declExtractNetworkHostPort(req.NetworkArgs)
	ctxStr := ""
	if req.ContextSize > 0 {
		ctxStr = strconv.Itoa(req.ContextSize)
	}
	replacer := strings.NewReplacer(
		"{model_path}", req.ModelPath, "{served_model}", req.ServedModel, "{context_size}", ctxStr,
		"{host}", host, "{port}", port, "{runtime_config}", req.RuntimeConfig, "{working_dir}", req.WorkingDirectory,
	)
	args := make([]string, 0, len(tmpl)+len(req.NetworkArgs))
	usesNet, prevLiteralFlag := false, false
	for _, tok := range tmpl {
		if strings.Contains(tok, "{host}") || strings.Contains(tok, "{port}") {
			usesNet = true
		}
		if strings.Contains(tok, "{") {
			if val := replacer.Replace(tok); val != "" {
				args = append(args, val)
			} else if prevLiteralFlag && len(args) > 0 {
				args = args[:len(args)-1]
			}
			prevLiteralFlag = false
			continue
		}
		args = append(args, tok)
		prevLiteralFlag = len(tok) >= 2 && tok[0] == '-' && tok != "--" && !strings.Contains(tok, "=")
	}
	if !usesNet && len(req.NetworkArgs) > 0 {
		args = append(args, req.NetworkArgs...)
	}
	return args, nil
}

func (d *DeclarativeDriver) ExtractRequestedParams(in engine.RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	for i := 0; i < len(in.Args); i++ {
		flag, inline, hasEq := strings.Cut(strings.TrimSpace(in.Args[i]), "=")
		if !slices.Contains(d.spec.ContextFlags, flag) {
			continue
		}
		var val string
		if hasEq {
			val = inline
		} else if i+1 < len(in.Args) && (!strings.HasPrefix(in.Args[i+1], "-") || (len(in.Args[i+1]) >= 2 && in.Args[i+1][1] >= '0' && in.Args[i+1][1] <= '9')) {
			i++
			val = in.Args[i]
		}
		if v := strings.TrimSpace(val); v != "" {
			out["context_size"] = v
		}
	}
	return out
}

func (d *DeclarativeDriver) ExtractHTTPObservedParams(in engine.HTTPObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	for key, rule := range d.spec.HTTPObserved {
		payload, ok := declDecodeEndpointPayload(in.Endpoints[rule.Endpoint])
		if !ok {
			continue
		}
		if rawVal, ok := declLookupDotPath(payload, rule.Path); ok {
			if val, ok := declScalarString(rawVal); ok {
				out[key] = engine.ObservedParam{Value: val, Source: cmp.Or(strings.TrimSpace(rule.Source), declDefaultHTTPSource(rule.Endpoint))}
			}
		}
	}
	return out
}

func (d *DeclarativeDriver) ExtractLogObservedParams(in engine.LogObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	for key, re := range d.spec.compiledLogObserved {
		if m := re.FindAllStringSubmatch(in.RawLog, -1); len(m) > 0 && len(m[len(m)-1]) >= 2 {
			if v := strings.TrimSpace(m[len(m)-1][1]); v != "" {
				out[key] = engine.ObservedParam{Value: v, Source: cmp.Or(strings.TrimSpace(d.spec.LogObserved[key].Source), "startup_log")}
			}
		}
	}
	return out
}

func declExtractNetworkHostPort(args []string) (host, port string) {
	for i := 0; i < len(args); i++ {
		flag, val, hasEq := strings.Cut(strings.TrimSpace(args[i]), "=")
		if (flag != "--host" && flag != "--port") || (!hasEq && i+1 >= len(args)) {
			continue
		}
		if !hasEq {
			i++
			val = args[i]
		}
		if flag == "--host" {
			host = val
		} else {
			port = val
		}
	}
	return host, port
}

func declDecodeEndpointPayload(raw any) (any, bool) {
	if m, ok := raw.(map[string]any); ok {
		avail, hasAvail := m["available"]
		if body, hasBody := m["body"]; hasAvail && hasBody {
			if avail != true {
				return nil, false
			}
			raw = body
		}
	}
	if s, ok := raw.(string); ok {
		var parsed any
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		if err := dec.Decode(&parsed); err != nil || parsed == nil {
			return nil, false
		}
		return parsed, true
	}
	return raw, raw != nil
}

func declLookupDotPath(root any, path string) (any, bool) {
	cur := root
	for _, seg := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			var ok bool
			if cur, ok = node[seg]; !ok {
				return nil, false
			}
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func declScalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		return s, s != ""
	case json.Number:
		s := strings.TrimSpace(x.String())
		return s, s != ""
	case bool, int, int32, int64, uint, uint32, uint64:
		return fmt.Sprint(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", false
		}
		if float64(int64(x)) == x {
			return strconv.FormatInt(int64(x), 10), true
		}
		return strconv.FormatFloat(x, 'f', -1, 64), true
	default:
		return "", false
	}
}

func declDefaultHTTPSource(endpoint string) string {
	if s := strings.Trim(declNonAlnumRe.ReplaceAllString(strings.ToLower(endpoint), "_"), "_"); s != "" {
		return "http_" + s
	}
	return "http"
}

func declCloneSliceMap(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}
	return out
}
