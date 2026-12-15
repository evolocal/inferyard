package core

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// LocalGatewayDefaultPort is the default loopback port for Studio's unified OpenAI gateway.
	LocalGatewayDefaultPort = 11435
	localGatewayMaxPort     = 11445
	// LocalGatewayCurrentModel is the virtual stable model ID routed to the active service.
	LocalGatewayCurrentModel = "current"
)

// GatewayRoute describes one running local or remote-tunneled model service exposed by the local gateway.
type GatewayRoute struct {
	ModelID       string `json:"model_id"`
	TargetKey     string `json:"target_key"`
	Scope         string `json:"scope"` // "local" or "remote"
	ServiceID     string `json:"service_id"`
	NodeID        string `json:"node_id,omitempty"`
	NodeName      string `json:"node_name,omitempty"`
	DisplayName   string `json:"display_name"`
	EngineName    string `json:"engine_name,omitempty"`
	BaseURL       string `json:"base_url"`       // normalized loopback http://127.0.0.1:<port>/v1
	UpstreamModel string `json:"upstream_model"` // model ID sent upstream in request JSON
	StartedAt     string `json:"started_at,omitempty"`
	IsCurrent     bool   `json:"is_current"`
}

// GatewayStatus reports the live status and route table of Studio's built-in local OpenAI gateway.
type GatewayStatus struct {
	Running       bool           `json:"running"`
	Port          int            `json:"port"`
	BaseURL       string         `json:"base_url"`
	CurrentModel  string         `json:"current_model"`
	CurrentTarget *GatewayRoute  `json:"current_target,omitempty"`
	Routes        []GatewayRoute `json:"routes"`
	Error         string         `json:"error,omitempty"`
}

// GatewayTargetKeyLocal builds the stable gateway target key for a local managed service.
func GatewayTargetKeyLocal(serviceID string, port int) string {
	if id := strings.TrimSpace(serviceID); id != "" {
		return "local:" + id
	}
	return fmt.Sprintf("local:port-%d", port)
}

// GatewayTargetKeyTunnel builds the stable gateway target key for a tunneled remote service.
func GatewayTargetKeyTunnel(nodeID, serviceID string) string {
	return fmt.Sprintf("tunnel:%s:%s", strings.TrimSpace(nodeID), strings.TrimSpace(serviceID))
}

func isStrictLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func normalizeLoopbackHTTPBaseURL(raw string, allowWildcard bool) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if allowWildcard && (host == "0.0.0.0" || host == "::") {
		host = "127.0.0.1"
	}
	if !isStrictLoopbackHost(host) {
		return "", false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", false
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/v1") {
		path += "/v1"
	}
	u.Scheme = "http"
	u.Host = net.JoinHostPort(host, strconv.Itoa(port))
	u.Path = path
	u.RawPath = ""
	return u.String(), true
}

func normalizeGatewayBaseURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else {
		u.Host = host
	}
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/v1") {
		path += "/v1"
	}
	u.Path = path
	u.RawPath = ""
	return u.String()
}

func defaultGatewayBaseURL(raw string) string {
	if norm := normalizeGatewayBaseURL(raw); norm != "" {
		return norm
	}
	return fmt.Sprintf("http://127.0.0.1:%d/v1", LocalGatewayDefaultPort)
}

func localServiceGatewayBaseURL(st EngineState) (string, int, bool) {
	if strings.TrimSpace(st.Endpoint) != "" {
		base, ok := normalizeLoopbackHTTPBaseURL(st.Endpoint, true)
		if !ok {
			return "", 0, false
		}
		port := st.Port
		if port <= 0 {
			port = portFromEndpoint(base)
		}
		return base, port, true
	}
	if st.Port >= 1 && st.Port <= 65535 {
		return fmt.Sprintf("http://127.0.0.1:%d/v1", st.Port), st.Port, true
	}
	return "", 0, false
}

func compareGatewayStartedAtDesc(a, b GatewayRoute) int {
	ta, errA := time.Parse(time.RFC3339Nano, a.StartedAt)
	tb, errB := time.Parse(time.RFC3339Nano, b.StartedAt)
	if errA == nil && errB == nil {
		if ta.After(tb) {
			return -1
		}
		if tb.After(ta) {
			return 1
		}
	} else if a.StartedAt != b.StartedAt {
		if a.StartedAt == "" || (b.StartedAt != "" && b.StartedAt > a.StartedAt) {
			return 1
		}
		return -1
	}
	if c := cmp.Compare(a.ServiceID, b.ServiceID); c != 0 {
		return c
	}
	return cmp.Compare(a.TargetKey, b.TargetKey)
}

func assignGatewayModelIDs(routes []GatewayRoute) {
	baseIDs := make([]string, len(routes))
	counts := make(map[string]int, len(routes))
	for i, r := range routes {
		base := strings.TrimSpace(r.UpstreamModel)
		if strings.EqualFold(base, LocalGatewayCurrentModel) {
			base = "model-current"
		}
		baseIDs[i] = base
		counts[strings.ToLower(base)]++
	}

	used := map[string]bool{strings.ToLower(LocalGatewayCurrentModel): true}
	for i, base := range baseIDs {
		key := strings.ToLower(base)
		if counts[key] == 1 && !used[key] {
			routes[i].ModelID = base
			used[key] = true
		}
	}
	for i, base := range baseIDs {
		if routes[i].ModelID != "" {
			continue
		}
		candidate := base
		if routes[i].Scope == "remote" && routes[i].NodeName != "" {
			candidate = fmt.Sprintf("%s (%s)", base, routes[i].NodeName)
		} else if routes[i].EngineName != "" {
			candidate = fmt.Sprintf("%s (%s)", base, routes[i].EngineName)
		}
		finalID := candidate
		if used[strings.ToLower(finalID)] {
			for n := 2; ; n++ {
				alt := fmt.Sprintf("%s #%d", candidate, n)
				if !used[strings.ToLower(alt)] {
					finalID = alt
					break
				}
			}
		}
		routes[i].ModelID = finalID
		used[strings.ToLower(finalID)] = true
	}
}

func (s *Service) remoteGatewayRoutes() []GatewayRoute {
	tunnels := s.Tunnels()
	if len(tunnels) == 0 || s.nodes == nil {
		return nil
	}
	type remoteNodeView struct {
		online   bool
		nodeName string
		services map[string]EngineState
	}
	nodeViews := make(map[string]remoteNodeView, len(tunnels))
	s.nodes.mu.RLock()
	for _, t := range tunnels {
		if _, seen := nodeViews[t.NodeID]; seen || t.NodeID == "" || t.NodeID == LocalNodeID {
			continue
		}
		rec := s.nodes.records[t.NodeID]
		rt := s.nodes.runtimes[t.NodeID]
		if rec.Revoked || rt == nil {
			continue
		}
		rt.mu.RLock()
		online := rt.Online
		svcs := make(map[string]EngineState, len(rt.Services))
		for _, svc := range rt.Services {
			if svc.ServiceID != "" {
				svcs[svc.ServiceID] = svc
			}
		}
		rt.mu.RUnlock()
		nodeViews[t.NodeID] = remoteNodeView{
			online:   online,
			nodeName: cmp.Or(strings.TrimSpace(rec.DisplayName), strings.TrimSpace(t.NodeName), strings.TrimSpace(rec.Hostname), t.NodeID),
			services: svcs,
		}
	}
	s.nodes.mu.RUnlock()

	seenTargets := make(map[string]bool, len(tunnels))
	out := make([]GatewayRoute, 0, len(tunnels))
	for _, tunnel := range tunnels {
		baseURL, ok := normalizeLoopbackHTTPBaseURL(tunnel.LocalURL, false)
		if !ok {
			continue
		}
		view, ok := nodeViews[tunnel.NodeID]
		if !ok || !view.online {
			continue
		}
		svc, ok := view.services[tunnel.ServiceID]
		if !ok || svc.State != "running" {
			continue
		}
		upstreamModel := cmp.Or(strings.TrimSpace(svc.ServedModel), strings.TrimSpace(svc.ModelName), strings.TrimSpace(svc.Model))
		if upstreamModel == "" {
			continue
		}
		targetKey := GatewayTargetKeyTunnel(tunnel.NodeID, tunnel.ServiceID)
		if seenTargets[targetKey] {
			continue
		}
		seenTargets[targetKey] = true
		startedAt := strings.TrimSpace(svc.StartedAt)
		if startedAt == "" && !tunnel.CreatedAt.IsZero() {
			startedAt = tunnel.CreatedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, GatewayRoute{
			TargetKey:     targetKey,
			Scope:         "remote",
			ServiceID:     tunnel.ServiceID,
			NodeID:        tunnel.NodeID,
			NodeName:      view.nodeName,
			DisplayName:   cmp.Or(strings.TrimSpace(svc.ModelName), strings.TrimSpace(tunnel.ModelName), upstreamModel),
			EngineName:    cmp.Or(strings.TrimSpace(svc.EngineName), strings.TrimSpace(tunnel.EngineName)),
			BaseURL:       baseURL,
			UpstreamModel: upstreamModel,
			StartedAt:     startedAt,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if c := cmp.Compare(out[i].NodeID, out[j].NodeID); c != 0 {
			return c < 0
		}
		if c := cmp.Compare(out[i].ServiceID, out[j].ServiceID); c != 0 {
			return c < 0
		}
		return out[i].TargetKey < out[j].TargetKey
	})
	return out
}

// GatewayRoutes returns all currently routable local and remote-tunneled model services,
// with deterministic ModelID disambiguation and current-target resolution.
func (s *Service) GatewayRoutes() []GatewayRoute {
	if s == nil {
		return []GatewayRoute{}
	}
	localSvcs := s.ManagedServices()
	routes := make([]GatewayRoute, 0, len(localSvcs))
	seenTargets := make(map[string]bool, len(localSvcs))
	for _, st := range localSvcs {
		if st.State != "running" {
			continue
		}
		baseURL, port, ok := localServiceGatewayBaseURL(st)
		if !ok {
			continue
		}
		upstreamModel := cmp.Or(strings.TrimSpace(st.ServedModel), strings.TrimSpace(st.ModelName), strings.TrimSpace(st.Model))
		if upstreamModel == "" {
			continue
		}
		targetKey := GatewayTargetKeyLocal(st.ServiceID, port)
		if seenTargets[targetKey] {
			continue
		}
		seenTargets[targetKey] = true
		routes = append(routes, GatewayRoute{
			TargetKey:     targetKey,
			Scope:         "local",
			ServiceID:     strings.TrimSpace(st.ServiceID),
			DisplayName:   cmp.Or(strings.TrimSpace(st.ModelName), upstreamModel),
			EngineName:    strings.TrimSpace(st.EngineName),
			BaseURL:       baseURL,
			UpstreamModel: upstreamModel,
			StartedAt:     strings.TrimSpace(st.StartedAt),
		})
	}
	routes = append(routes, s.remoteGatewayRoutes()...)
	if len(routes) == 0 {
		return []GatewayRoute{}
	}
	assignGatewayModelIDs(routes)

	s.mu.Lock()
	preferred := s.preferredCurrentTarget
	s.mu.Unlock()

	currentIdx := -1
	if preferred != "" {
		for i := range routes {
			if routes[i].TargetKey == preferred {
				currentIdx = i
				break
			}
		}
	}
	if currentIdx < 0 {
		for i := range routes {
			if routes[i].Scope != "local" {
				continue
			}
			if currentIdx < 0 || compareGatewayStartedAtDesc(routes[i], routes[currentIdx]) < 0 {
				currentIdx = i
			}
		}
	}
	if currentIdx < 0 {
		currentIdx = 0
	}
	routes[currentIdx].IsCurrent = true
	return routes
}

// SetCurrentGatewayTarget pins the virtual "current" model to a specific running target key.
// Passing an empty targetKey clears the manual override and restores automatic selection.
func (s *Service) SetCurrentGatewayTarget(targetKey string) bool {
	if s == nil {
		return false
	}
	trimmed := strings.TrimSpace(targetKey)
	if trimmed == "" {
		s.mu.Lock()
		s.preferredCurrentTarget = ""
		s.mu.Unlock()
		s.publishGatewayState()
		return true
	}
	matched := false
	for _, r := range s.GatewayRoutes() {
		if r.TargetKey == trimmed {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	s.mu.Lock()
	s.preferredCurrentTarget = trimmed
	s.mu.Unlock()
	s.publishGatewayState()
	return true
}

// ResolveGatewayRoute resolves an incoming OpenAI request model ID to its active target route.
// Concrete model requests match strictly and never fall back to another model.
func (s *Service) ResolveGatewayRoute(requestedModel string) (GatewayRoute, bool) {
	if s == nil {
		return GatewayRoute{}, false
	}
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		return GatewayRoute{}, false
	}
	routes := s.GatewayRoutes()
	if model == LocalGatewayCurrentModel {
		for _, r := range routes {
			if r.IsCurrent {
				return r, true
			}
		}
		return GatewayRoute{}, false
	}
	for _, r := range routes {
		if r.ModelID == model {
			return r, true
		}
	}
	return GatewayRoute{}, false
}

// GatewayStatus returns the live local gateway status, active endpoint, and routable models.
func (s *Service) GatewayStatus() GatewayStatus {
	status := GatewayStatus{
		Port:         LocalGatewayDefaultPort,
		BaseURL:      fmt.Sprintf("http://127.0.0.1:%d/v1", LocalGatewayDefaultPort),
		CurrentModel: LocalGatewayCurrentModel,
		Routes:       []GatewayRoute{},
	}
	if s == nil {
		return status
	}
	routes := s.GatewayRoutes()
	status.Routes = routes
	for i := range routes {
		if routes[i].IsCurrent {
			cp := routes[i]
			status.CurrentTarget = &cp
			break
		}
	}
	s.mu.Lock()
	gw := s.localGateway
	gwErr := s.localGatewayErr
	s.mu.Unlock()
	if gw != nil && gw.Running() {
		status.Running = true
		status.Port = gw.Port()
		status.BaseURL = gw.BaseURL()
		status.Error = ""
		return status
	}
	if gwErr != "" {
		status.Running = false
		status.Port = 0
		status.BaseURL = ""
		status.Error = gwErr
	}
	return status
}

// RecordLocalGatewayError records or clears a startup bind failure for the local gateway.
func (s *Service) RecordLocalGatewayError(err error) {
	if s == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = strings.TrimSpace(err.Error())
	}
	s.mu.Lock()
	s.localGatewayErr = msg
	s.mu.Unlock()
	s.publishGatewayState()
}

func (s *Service) activeLocalGatewayBaseURL() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	gw := s.localGateway
	s.mu.Unlock()
	if gw == nil || !gw.Running() {
		return ""
	}
	return normalizeGatewayBaseURL(gw.BaseURL())
}

func (s *Service) activeLocalGatewayPort() int {
	if gwBase := s.activeLocalGatewayBaseURL(); gwBase != "" {
		return portFromEndpoint(gwBase)
	}
	return 0
}

func (s *Service) attachLocalGateway(gw *LocalGateway) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.localGateway = gw
	s.localGatewayErr = ""
	s.mu.Unlock()
	s.publishGatewayState()
}

func (s *Service) detachLocalGateway(gw *LocalGateway) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.localGateway == gw {
		s.localGateway = nil
	}
	s.mu.Unlock()
	s.publishGatewayState()
}

func (s *Service) publishGatewayState() {
	if s != nil && s.Bus != nil {
		_ = s.Bus.Publish("gateway.state", s.GatewayStatus())
	}
}
