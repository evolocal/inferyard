package platforms

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

const (
	discoveryHealthMaxBytes = 16 * 1024
	discoveryModelsMaxBytes = 1024 * 1024
	discoveryProbeTimeout   = 2 * time.Second
)

type TCPSocketState uint8

const (
	TCPSocketListen TCPSocketState = iota + 1
	TCPSocketEstablished
)

type (
	TCPSocket struct {
		PID                   int
		State                 TCPSocketState
		LocalIP, RemoteIP     netip.Addr
		LocalPort, RemotePort int
	}
	LoopbackClientOwner struct {
		PID                   int
		Command               string
		LocalIP, RemoteIP     netip.Addr
		LocalPort, RemotePort int
	}
	DiscoveredEndpoint struct {
		URL               string   `json:"url"`
		Health            *string  `json:"health"`
		Models            []string `json:"models"`
		Reason            *string  `json:"reason"`
		AmbiguousListener bool     `json:"ambiguous_listener"`
		EngineFamily      *string  `json:"engine_family,omitempty"`
		Loaded            *bool    `json:"loaded,omitempty"`
		MaxContext        *int64   `json:"max_context,omitempty"`
	}
	DiscoveredService struct {
		PID               int64                `json:"pid"`
		ProcessName       string               `json:"process_name"`
		ProcessStartTicks int64                `json:"process_start_ticks"`
		Endpoints         []DiscoveredEndpoint `json:"endpoints"`
	}
	ServiceDiscovery struct {
		Services    []DiscoveredService
		Limitations []string
		Status      string
	}
	ServiceDiscoveryExecution struct {
		ExitCode             int
		Status, Completeness string
		Limitations          []string
		Details              map[string]any
		Result               *ServiceDiscovery
	}
	listenerEndpoint struct {
		Host string
		Port int
	}
	listenerProcess struct {
		PID               int
		ProcessName       string
		ProcessStartTicks int64
		Listeners         []listenerEndpoint
		Executable        string
	}
	discoveryError struct{ code string }
)

func (e *discoveryError) Error() string { return e.code }

var (
	errInvalidServiceDiscovery  = errors.New("invalid service discovery result")
	allowedDiscoveryLimitations = stringSet("listener_table_incomplete", "listener_ownership_incomplete", "process_identity_unavailable", "listener_enumeration_failed", "service_discovery_unsupported_platform", "service_discovery_error")
	discoveryReasons            = []string{"models_timeout", "models_unreachable", "models_http_1xx", "models_http_3xx", "models_http_4xx", "models_http_5xx", "models_invalid_response", "models_empty", "models_response_too_large", "health_timeout", "health_unreachable"}
	discoveryFamilies           = []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "polystrata", "strata", "ninfer"}
)

func IsLoopbackAddr(addr netip.Addr) bool { return addr.IsValid() && addr.Unmap().IsLoopback() }

func ListProcessTreeEstablishedTCP(pids []int) ([]TCPSocket, error) {
	all, err := ListProcessTreeTCPSockets(pids)
	if err != nil {
		return nil, err
	}
	out := make([]TCPSocket, 0, len(all))
	for _, s := range all {
		if s.State == TCPSocketEstablished {
			out = append(out, s)
		}
	}
	return out, nil
}

func isAllASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func validDiscoveryEndpoint(e DiscoveredEndpoint) bool {
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(e.Health != nil && !slices.Contains([]string{"1xx", "2xx", "3xx", "4xx", "5xx"}, *e.Health)) ||
		(e.Reason != nil && !slices.Contains(discoveryReasons, *e.Reason)) ||
		(e.EngineFamily != nil && !slices.Contains(discoveryFamilies, *e.EngineFamily)) ||
		(e.MaxContext != nil && *e.MaxContext <= 0) {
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
		if strings.TrimSpace(name) == "" || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

// TypedResult returns the validated ServiceDiscovery result directly in-process.
func (e *ServiceDiscoveryExecution) TypedResult() (ServiceDiscovery, error) {
	if e == nil {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	if e.ExitCode == 2 || e.ExitCode == 130 {
		status := "blocked"
		if e.ExitCode == 130 {
			status = "interrupted"
		}
		if e.Status != status || e.Completeness != "incomplete" || len(e.Limitations) == 0 || (e.ExitCode == 130 && (len(e.Limitations) != 1 || e.Limitations[0] != "cancelled")) {
			return ServiceDiscovery{}, errInvalidServiceDiscovery
		}
		return ServiceDiscovery{[]DiscoveredService{}, append([]string(nil), e.Limitations...), status}, nil
	}
	status, complete := map[int]string{0: "discovered", 3: "partial", 4: "error"}[e.ExitCode], "incomplete"
	if e.ExitCode == 0 {
		complete = "complete"
	}
	if status == "" || e.Status != status || e.Completeness != complete || (e.ExitCode == 0) != (len(e.Limitations) == 0) ||
		slices.ContainsFunc(e.Limitations, func(c string) bool { return !allowedDiscoveryLimitations[c] }) {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	if reqs, ok := strictInt(e.Details["model_requests_sent"]); e.Details == nil || e.Details["services"] == nil || !ok || reqs != 0 {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	raw, err := json.Marshal(e.Details)
	var doc struct {
		Services []DiscoveredService `json:"services"`
	}
	if err != nil || json.Unmarshal(raw, &doc) != nil || doc.Services == nil {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	for _, svc := range doc.Services {
		if svc.PID <= 0 || strings.TrimSpace(svc.ProcessName) == "" || svc.ProcessStartTicks <= 0 || len(svc.Endpoints) == 0 ||
			slices.ContainsFunc(svc.Endpoints, func(ep DiscoveredEndpoint) bool { return !validDiscoveryEndpoint(ep) }) {
			return ServiceDiscovery{}, errInvalidServiceDiscovery
		}
	}
	return ServiceDiscovery{doc.Services, append([]string(nil), e.Limitations...), status}, nil
}

// DiscoverServices enumerates loopback TCP listeners natively and probes /health and /v1/models.
func DiscoverServices(ctx context.Context) (*ServiceDiscoveryExecution, error) {
	return discoverServicesWith(ctx, collectListenersPlatform, newDiscoveryHTTPClient)
}

func discoverServicesWith(ctx context.Context, collectFn func(context.Context) ([]listenerProcess, map[string]struct{}, error), clientFactory func() (*http.Client, func())) (*ServiceDiscoveryExecution, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	interrupted := func() *ServiceDiscoveryExecution {
		return &ServiceDiscoveryExecution{ExitCode: 130, Status: "interrupted", Completeness: "incomplete", Limitations: []string{"cancelled"}}
	}
	errExec := func(code string) *ServiceDiscoveryExecution {
		if !allowedDiscoveryLimitations[code] {
			code = "service_discovery_error"
		}
		return &ServiceDiscoveryExecution{ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{code}, Details: map[string]any{"services": []any{}, "model_requests_sent": 0}}
	}
	if err := ctx.Err(); err != nil {
		return interrupted(), err
	}
	processes, limSet, err := collectFn(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return interrupted(), ctx.Err()
		}
		var dErr *discoveryError
		if errors.As(err, &dErr) {
			return errExec(dErr.code), nil
		}
		return errExec("service_discovery_error"), nil
	}
	if err := ctx.Err(); err != nil {
		return interrupted(), err
	}
	owners, visible := map[int]map[int]struct{}{}, make([]listenerProcess, 0, len(processes))
	for _, proc := range processes {
		for _, ep := range proc.Listeners {
			if owners[ep.Port] == nil {
				owners[ep.Port] = map[int]struct{}{}
			}
			owners[ep.Port][proc.PID] = struct{}{}
		}
		if !isExcludedLocalService(proc.ProcessName, proc.Executable) {
			visible = append(visible, proc)
		}
	}
	services, err := probeProcesses(ctx, visible, owners, clientFactory)
	if err != nil {
		if ctx.Err() != nil {
			return interrupted(), ctx.Err()
		}
		return errExec("service_discovery_error"), nil
	}
	limitations := make([]string, 0, len(limSet))
	for code := range limSet {
		if allowedDiscoveryLimitations[code] {
			limitations = append(limitations, code)
		}
	}
	sort.Strings(limitations)
	status, completeness, exitCode := "discovered", "complete", 0
	if len(limitations) > 0 {
		status, completeness, exitCode = "partial", "incomplete", 3
	}
	details, err := structToMap(struct {
		Services          []DiscoveredService `json:"services"`
		ModelRequestsSent int                 `json:"model_requests_sent"`
	}{Services: services})
	if err != nil {
		return errExec("service_discovery_error"), nil
	}
	details["model_requests_sent"] = 0
	return &ServiceDiscoveryExecution{exitCode, status, completeness, limitations, details, &ServiceDiscovery{services, append([]string(nil), limitations...), status}}, nil
}

func isExcludedLocalService(processName, executable string) bool {
	stem := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(processName)), ".exe")
	if stem == "magpie" || strings.HasPrefix(stem, "magpie-") || strings.HasPrefix(stem, "magpie_") || strings.HasPrefix(stem, "magpie ") {
		return true
	}
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(executable)), func(r rune) bool { return r == '/' || r == '\\' })
	for i, part := range parts {
		if part == "magpie.app" || (i > 0 && part == "magpie" && (parts[i-1] == ".cache" || parts[i-1] == "application support")) {
			return true
		}
	}
	return false
}

func newDiscoveryHTTPClient() (*http.Client, func()) {
	tr := &http.Transport{
		Proxy: nil, ForceAttemptHTTP2: false, MaxIdleConns: 16, IdleConnTimeout: 30 * time.Second,
		TLSHandshakeTimeout: discoveryProbeTimeout, ExpectContinueTimeout: 1 * time.Second,
		DialContext: (&net.Dialer{Timeout: discoveryProbeTimeout, KeepAlive: 30 * time.Second}).DialContext,
	}
	return &http.Client{Transport: tr, Timeout: discoveryProbeTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, tr.CloseIdleConnections
}

func doProbeGet(ctx context.Context, client *http.Client, targetURL, prefix string, maxBytes int) (cat string, raw []byte, oversized bool, failReason string, err error) {
	classify := func(e error) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var netErr net.Error
		if errors.Is(e, context.DeadlineExceeded) || (errors.As(e, &netErr) && netErr.Timeout()) {
			return prefix + "_timeout", nil
		}
		return prefix + "_unreachable", nil
	}
	req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if reqErr != nil {
		return "", nil, false, prefix + "_unreachable", nil
	}
	resp, doErr := client.Do(req)
	if doErr != nil {
		r, cErr := classify(doErr)
		return "", nil, false, r, cErr
	}
	defer resp.Body.Close()
	c := resp.StatusCode / 100
	if c < 1 || c > 5 {
		return "", nil, false, prefix + "_unreachable", nil
	}
	if cat = fmt.Sprintf("%dxx", c); cat != "2xx" {
		return cat, nil, false, "", nil
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if rErr != nil {
		r, cErr := classify(rErr)
		return "", nil, false, r, cErr
	}
	return cat, body, len(body) > maxBytes, "", nil
}

func probeEndpoint(ctx context.Context, client *http.Client, baseURL string, ambiguous bool) (DiscoveredEndpoint, error) {
	hCat, hRaw, hOver, hReason, err := doProbeGet(ctx, client, baseURL+"/health", "health", discoveryHealthMaxBytes)
	if err != nil {
		return DiscoveredEndpoint{}, err
	}
	ep := DiscoveredEndpoint{URL: baseURL, AmbiguousListener: ambiguous}
	if hReason == "" && hCat != "" {
		ep.Health = strPtr(hCat)
		if hCat == "2xx" && !hOver && len(bytes.TrimSpace(hRaw)) > 0 && utf8.Valid(hRaw) {
			if val, pErr := canonicaljson.ParseStrict(hRaw); pErr == nil {
				if obj := asMap(val); obj != nil {
					ep.Loaded, ep.MaxContext = asBoolPtr(obj["loaded"]), optPosInt64Ptr(obj["max_context"])
				}
			}
		}
	}
	mCat, mRaw, mOver, mReason, err := doProbeGet(ctx, client, baseURL+"/v1/models", "models", discoveryModelsMaxBytes)
	if err != nil {
		return DiscoveredEndpoint{}, err
	}
	switch {
	case mReason != "":
	case mCat != "2xx":
		mReason = "models_http_" + mCat
	case mOver:
		mReason = "models_response_too_large"
	default:
		ep.Models, mReason = parseModelsPayload(mRaw)
	}
	if mReason != "" {
		ep.Reason = strPtr(mReason)
	} else if hReason != "" {
		ep.Reason = strPtr(hReason)
	}
	return ep, nil
}

func parseModelsPayload(raw []byte) ([]string, string) {
	if !utf8.Valid(raw) {
		return nil, "models_invalid_response"
	}
	val, err := canonicaljson.ParseStrict(raw)
	entries, ok := asMap(val)["data"].([]any)
	if err != nil || !ok {
		return nil, "models_invalid_response"
	}
	if len(entries) == 0 {
		return nil, "models_empty"
	}
	seen, models := map[string]bool{}, make([]string, 0, len(entries))
	for _, entry := range entries {
		item, isObj := entry.(map[string]any)
		id, isStr := item["id"].(string)
		if !isObj || !isStr || strings.TrimSpace(id) == "" {
			return nil, "models_invalid_response"
		}
		if !seen[id] {
			seen[id], models = true, append(models, id)
		}
	}
	return models, ""
}

func probeProcesses(ctx context.Context, processes []listenerProcess, owners map[int]map[int]struct{}, clientFactory func() (*http.Client, func())) ([]DiscoveredService, error) {
	if len(processes) == 0 {
		return []DiscoveredService{}, nil
	}
	sorted := append([]listenerProcess(nil), processes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PID < sorted[j].PID })
	client, cleanup := clientFactory()
	if cleanup != nil {
		defer cleanup()
	}
	probes, services := map[string]DiscoveredEndpoint{}, make([]DiscoveredService, 0, len(sorted))
	for _, proc := range sorted {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		eps := make([]DiscoveredEndpoint, 0, len(proc.Listeners))
		for _, ep := range proc.Listeners {
			u := fmt.Sprintf("http://%s:%d", ep.Host, ep.Port)
			if strings.Contains(ep.Host, ":") {
				u = fmt.Sprintf("http://[%s]:%d", ep.Host, ep.Port)
			}
			cached, ok := probes[u]
			if !ok {
				probed, err := probeEndpoint(ctx, client, u, len(owners[ep.Port]) > 1)
				if err != nil {
					return nil, err
				}
				probes[u], cached = probed, probed
			}
			eps = append(eps, cached)
		}
		services = append(services, DiscoveredService{int64(proc.PID), proc.ProcessName, proc.ProcessStartTicks, eps})
	}
	return services, nil
}

func loopbackHostAddr(addr netip.Addr) (string, bool) {
	if !addr.IsValid() {
		return "", false
	}
	if addr.IsUnspecified() || (addr.Is4In6() && addr.Unmap().IsUnspecified()) {
		if addr.Is6() {
			return "::1", true
		}
		return "127.0.0.1", true
	}
	if addr.IsLoopback() || (addr.Is4In6() && addr.Unmap().IsLoopback()) {
		return addr.String(), true
	}
	return "", false
}

func executableBaseName(exe string) string {
	if base := filepath.Base(exe); exe != "" && base != "." && base != "/" && base != `\` && strings.TrimSpace(base) != "" {
		return base
	}
	return ""
}

func buildListenerProcess(pid int, name string, ticks int64, listeners []listenerEndpoint, exe string) listenerProcess {
	seen, unique := make(map[listenerEndpoint]bool, len(listeners)), make([]listenerEndpoint, 0, len(listeners))
	for _, ep := range listeners {
		if !seen[ep] {
			seen[ep], unique = true, append(unique, ep)
		}
	}
	sort.Slice(unique, func(i, j int) bool {
		return unique[i].Host < unique[j].Host || (unique[i].Host == unique[j].Host && unique[i].Port < unique[j].Port)
	})
	return listenerProcess{pid, name, ticks, unique, exe}
}

func decodeLinuxSocketAddress(encoded string, ipv6 bool) (netip.Addr, error) {
	want := 8
	if ipv6 {
		want = 32
	}
	if len(encoded) != want {
		return netip.Addr{}, errors.New("invalid_hex_address_length")
	}
	raw, err := hex.DecodeString(encoded)
	if err != nil {
		return netip.Addr{}, err
	}
	if !ipv6 {
		return netip.AddrFrom4([4]byte{raw[3], raw[2], raw[1], raw[0]}), nil
	}
	var out [16]byte
	for i := 0; i < 16; i += 4 {
		out[i], out[i+1], out[i+2], out[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	return netip.AddrFrom16(out), nil
}

func parseLinuxTCPTable(raw []byte, ipv6 bool, sockets map[string]listenerEndpoint, limitations map[string]struct{}) bool {
	if !utf8.Valid(raw) {
		limitations["listener_table_incomplete"] = struct{}{}
		return false
	}
	text := strings.TrimRight(string(raw), "\r\n")
	if text == "" {
		return true
	}
	for _, line := range strings.Split(text, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 4 {
			limitations["listener_table_incomplete"] = struct{}{}
			continue
		}
		if f[3] != "0A" {
			continue
		}
		if len(f) < 10 {
			limitations["listener_table_incomplete"] = struct{}{}
			continue
		}
		enc, portHex, ok := strings.Cut(f[1], ":")
		addr, aErr := decodeLinuxSocketAddress(enc, ipv6)
		p, pErr := strconv.ParseUint(portHex, 16, 32)
		if !ok || strings.Contains(portHex, ":") || aErr != nil || pErr != nil || p < 1 || p > 65535 {
			limitations["listener_table_incomplete"] = struct{}{}
			continue
		}
		if host, isLB := loopbackHostAddr(addr); isLB {
			sockets[f[9]] = listenerEndpoint{host, int(p)}
		}
	}
	return true
}
