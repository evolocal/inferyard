package platforms

import (
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// DiscoveredEndpoint describes a probed loopback inference HTTP endpoint.
type DiscoveredEndpoint struct {
	URL               string   `json:"url"`
	Health            *string  `json:"health"`
	Models            []string `json:"models" strict:"nullable,trim"`
	Reason            *string  `json:"reason"`
	AmbiguousListener bool     `json:"ambiguous_listener"`
	EngineFamily      *string  `json:"engine_family,omitempty"`
	Loaded            *bool    `json:"loaded,omitempty"`
	MaxContext        *int64   `json:"max_context,omitempty" strict:"pos"`
}

// DiscoveredService groups loopback inference endpoints owned by one process.
type DiscoveredService struct {
	PID               int64                `json:"pid" strict:"pos"`
	ProcessName       string               `json:"process_name" strict:"trim"`
	ProcessStartTicks int64                `json:"process_start_ticks" strict:"pos"`
	Endpoints         []DiscoveredEndpoint `json:"endpoints" strict:"nonempty"`
}

// ServiceDiscovery is the strongly typed result of `service discover`.
type ServiceDiscovery struct {
	Services    []DiscoveredService
	Limitations []string
	Status      string
}

var (
	errInvalidServiceDiscovery = errors.New("invalid service discovery result")
	discoveryReasons           = []string{
		"models_timeout", "models_unreachable", "models_http_1xx", "models_http_3xx",
		"models_http_4xx", "models_http_5xx", "models_invalid_response", "models_empty",
		"models_response_too_large", "health_timeout", "health_unreachable",
	}
	discoveryFamilies = []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"}
)

// TypedResult returns the validated typed ServiceDiscovery result directly in-process
// without wrapping/unwrapping a CLI JSON envelope.
func (e *ServiceDiscoveryExecution) TypedResult() (ServiceDiscovery, error) {
	if e == nil {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	if e.ExitCode == 2 || e.ExitCode == 130 {
		status := "blocked"
		if e.ExitCode == 130 {
			status = "interrupted"
		}
		if e.Status != status || e.Completeness != "incomplete" || len(e.Limitations) == 0 {
			return ServiceDiscovery{}, errInvalidServiceDiscovery
		}
		if e.ExitCode == 130 && (len(e.Limitations) != 1 || e.Limitations[0] != "cancelled") {
			return ServiceDiscovery{}, errInvalidServiceDiscovery
		}
		return ServiceDiscovery{Services: []DiscoveredService{}, Limitations: append([]string(nil), e.Limitations...), Status: status}, nil
	}
	status, complete := "", "incomplete"
	switch e.ExitCode {
	case 0:
		status, complete = "discovered", "complete"
	case 3:
		status = "partial"
	case 4:
		status = "error"
	default:
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	if e.Status != status || e.Completeness != complete || (e.ExitCode == 0) != (len(e.Limitations) == 0) {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	for _, code := range e.Limitations {
		if !validDiscoveryLimitation(code) {
			return ServiceDiscovery{}, errInvalidServiceDiscovery
		}
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	services, err := discoveredServicesFromDetails(e.Details)
	if err != nil {
		return ServiceDiscovery{}, err
	}
	return ServiceDiscovery{
		Services:    services,
		Limitations: append([]string(nil), e.Limitations...),
		Status:      status,
	}, nil
}

func discoveredServicesFromDetails(details map[string]any) ([]DiscoveredService, error) {
	if details == nil {
		return nil, errInvalidServiceDiscovery
	}
	if reqs, ok := strictDiscoveryInt(details["model_requests_sent"]); !ok || reqs != 0 {
		return nil, errInvalidServiceDiscovery
	}
	rawServices, ok := discoveryMapSlice(details["services"])
	if !ok {
		return nil, errInvalidServiceDiscovery
	}
	out := make([]DiscoveredService, 0, len(rawServices))
	for _, item := range rawServices {
		svc, err := discoveredServiceFromMap(item)
		if err != nil {
			return nil, err
		}
		out = append(out, svc)
	}
	return out, nil
}

func discoveryMapSlice(raw any) ([]map[string]any, bool) {
	switch items := raw.(type) {
	case []map[string]any:
		if items == nil {
			return nil, false
		}
		return items, true
	case []any:
		if items == nil {
			return nil, false
		}
		out := make([]map[string]any, 0, len(items))
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	default:
		return nil, false
	}
}

func strictDiscoveryInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil
	case float64:
		if float64(int64(x)) == x {
			return int64(x), true
		}
	default:
		return 0, false
	}
	return 0, false
}

func discoveredServiceFromMap(m map[string]any) (DiscoveredService, error) {
	pid, okPID := strictDiscoveryInt(m["pid"])
	name, okName := m["process_name"].(string)
	ticks, okTicks := strictDiscoveryInt(m["process_start_ticks"])
	rawEps, okEps := discoveryMapSlice(m["endpoints"])
	if !okPID || pid <= 0 || !okName || strings.TrimSpace(name) == "" || !okTicks || ticks <= 0 || !okEps || len(rawEps) == 0 {
		return DiscoveredService{}, errInvalidServiceDiscovery
	}
	eps := make([]DiscoveredEndpoint, 0, len(rawEps))
	for _, rawEp := range rawEps {
		ep, ok := discoveredEndpointFromMap(rawEp)
		if !ok {
			return DiscoveredService{}, errInvalidServiceDiscovery
		}
		eps = append(eps, ep)
	}
	return DiscoveredService{
		PID:               pid,
		ProcessName:       name,
		ProcessStartTicks: ticks,
		Endpoints:         eps,
	}, nil
}

func optNonEmptyString(v any) (*string, bool) {
	if v == nil {
		return nil, true
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return nil, false
	}
	return &s, true
}

func discoveryModelsSlice(raw any) ([]string, bool) {
	if raw == nil {
		return nil, true
	}
	switch items := raw.(type) {
	case []string:
		if items == nil {
			return nil, true
		}
		out := make([]string, len(items))
		for i, s := range items {
			if strings.TrimSpace(s) == "" {
				return nil, false
			}
			out[i] = s
		}
		return out, true
	case []any:
		out := make([]string, 0, len(items))
		for _, item := range items {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func discoveredEndpointFromMap(m map[string]any) (DiscoveredEndpoint, bool) {
	rawURL, okU := m["url"].(string)
	ambig, okA := m["ambiguous_listener"].(bool)
	health, okH := optNonEmptyString(m["health"])
	reason, okR := optNonEmptyString(m["reason"])
	models, okM := discoveryModelsSlice(m["models"])
	if !okU || !okA || !okH || !okR || !okM {
		return DiscoveredEndpoint{}, false
	}
	ep := DiscoveredEndpoint{
		URL:               rawURL,
		Health:            health,
		Models:            models,
		Reason:            reason,
		AmbiguousListener: ambig,
	}
	if v, exists := m["engine_family"]; exists && v != nil {
		fam, ok := optNonEmptyString(v)
		if !ok {
			return DiscoveredEndpoint{}, false
		}
		ep.EngineFamily = fam
	}
	if v, exists := m["loaded"]; exists && v != nil {
		b, ok := v.(bool)
		if !ok {
			return DiscoveredEndpoint{}, false
		}
		ep.Loaded = &b
	}
	if v, exists := m["max_context"]; exists && v != nil {
		n, ok := strictDiscoveryInt(v)
		if !ok || n <= 0 {
			return DiscoveredEndpoint{}, false
		}
		ep.MaxContext = &n
	}
	return ep, validDiscoveryEndpoint(ep)
}

func validDiscoveryEndpoint(e DiscoveredEndpoint) bool {
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if e.Health != nil && !slices.Contains([]string{"1xx", "2xx", "3xx", "4xx", "5xx"}, *e.Health) {
		return false
	}
	if e.Reason != nil && !slices.Contains(discoveryReasons, *e.Reason) {
		return false
	}
	if e.EngineFamily != nil && !slices.Contains(discoveryFamilies, *e.EngineFamily) {
		return false
	}
	if e.Models == nil {
		return e.Reason != nil && strings.HasPrefix(*e.Reason, "models_")
	}
	if len(e.Models) == 0 || (e.Reason != nil && !strings.HasPrefix(*e.Reason, "health_")) {
		return false
	}
	seen := make(map[string]bool, len(e.Models))
	for _, name := range e.Models {
		if seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}
