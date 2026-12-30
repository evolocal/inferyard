package platforms

import (
	"bytes"
	"cmp"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"inferyard/internal/clientconnect"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
)

const (
	discoveryHealthMaxBytes, discoveryModelsMaxBytes                = 16 * 1024, 1024 * 1024
	discoveryProbeTimeout                                           = 2 * time.Second
	discoveryProbeConcurrency                                       = 16
	TCPSocketListen                                  TCPSocketState = iota + 1
	TCPSocketEstablished
)

type (
	TCPSocketState uint8
	TCPSocket      struct {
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
	probeTask struct {
		url       string
		ambiguous bool
	}
	probeGetResult struct {
		cat, reason string
		raw         []byte
		oversized   bool
		err         error
	}
	discoveryError struct{ code string }
)

func (e *discoveryError) Error() string { return e.code }

var (
	errInvalidServiceDiscovery  = errors.New("invalid service discovery result")
	allowedDiscoveryLimitations = stringSet("listener_table_incomplete", "listener_ownership_incomplete", "process_identity_unavailable", "listener_enumeration_failed", "service_discovery_unsupported_platform", "service_discovery_error")
	discoveryReasons            = []string{"models_timeout", "models_unreachable", "models_http_1xx", "models_http_3xx", "models_http_4xx", "models_http_5xx", "models_invalid_response", "models_empty", "models_response_too_large", "health_timeout", "health_unreachable"}
)

func IsLoopbackAddr(addr netip.Addr) bool { return addr.IsValid() && addr.Unmap().IsLoopback() }
func ListProcessTreeEstablishedTCP(pids []int) ([]TCPSocket, error) {
	all, err := ListProcessTreeTCPSockets(pids)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(s TCPSocket) bool { return s.State != TCPSocketEstablished }), nil
}
func validDiscoveryEndpoint(e DiscoveredEndpoint) bool {
	u, err := url.Parse(e.URL)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(e.Health != nil && !slices.Contains([]string{"1xx", "2xx", "3xx", "4xx", "5xx"}, *e.Health)) ||
		(e.Reason != nil && !slices.Contains(discoveryReasons, *e.Reason)) ||
		(e.EngineFamily != nil && !engine.Has(*e.EngineFamily)) ||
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
func (e *ServiceDiscoveryExecution) TypedResult() (ServiceDiscovery, error) {
	if e == nil {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	if e.ExitCode == 2 || e.ExitCode == 130 {
		status := pick(e.ExitCode == 130, "interrupted", "blocked")
		if e.Status != status || e.Completeness != "incomplete" || len(e.Limitations) == 0 || (e.ExitCode == 130 && (len(e.Limitations) != 1 || e.Limitations[0] != "cancelled")) {
			return ServiceDiscovery{}, errInvalidServiceDiscovery
		}
		return ServiceDiscovery{[]DiscoveredService{}, slices.Clone(e.Limitations), status}, nil
	}
	status := map[int]string{0: "discovered", 3: "partial", 4: "error"}[e.ExitCode]
	if status == "" || e.Status != status || e.Completeness != pick(e.ExitCode == 0, "complete", "incomplete") || (e.ExitCode == 0) != (len(e.Limitations) == 0) ||
		slices.ContainsFunc(e.Limitations, func(c string) bool { return !allowedDiscoveryLimitations[c] }) {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	if e.Result != nil {
		return *e.Result, nil
	}
	reqs, ok := strictInt(e.Details["model_requests_sent"])
	var doc struct {
		Services []DiscoveredService `json:"services"`
	}
	if raw, err := json.Marshal(e.Details); e.Details == nil || e.Details["services"] == nil || !ok || reqs != 0 || err != nil || json.Unmarshal(raw, &doc) != nil || doc.Services == nil ||
		slices.ContainsFunc(doc.Services, func(s DiscoveredService) bool {
			return s.PID <= 0 || strings.TrimSpace(s.ProcessName) == "" || s.ProcessStartTicks <= 0 || len(s.Endpoints) == 0 ||
				slices.ContainsFunc(s.Endpoints, func(ep DiscoveredEndpoint) bool { return !validDiscoveryEndpoint(ep) })
		}) {
		return ServiceDiscovery{}, errInvalidServiceDiscovery
	}
	return ServiceDiscovery{doc.Services, slices.Clone(e.Limitations), status}, nil
}
func DiscoverServices(ctx context.Context) (*ServiceDiscoveryExecution, error) {
	return discoverServicesWith(ctx, collectListenersPlatform, newDiscoveryHTTPClient)
}
func discoverServicesWith(ctx context.Context, collectFn func(context.Context) ([]listenerProcess, map[string]struct{}, error), clientFactory func() (*http.Client, func())) (*ServiceDiscoveryExecution, error) {
	ctx = ctxOrBg(ctx)
	interrupted := func() *ServiceDiscoveryExecution {
		return &ServiceDiscoveryExecution{ExitCode: 130, Status: "interrupted", Completeness: "incomplete", Limitations: []string{"cancelled"}}
	}
	errExec := func(code string) *ServiceDiscoveryExecution {
		return &ServiceDiscoveryExecution{ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{pick(allowedDiscoveryLimitations[code], code, "service_discovery_error")}, Details: map[string]any{"services": []any{}, "model_requests_sent": 0}}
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
		visible = appendIf(visible, !isExcludedLocalService(proc.ProcessName, proc.Executable), proc)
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
		limitations = appendIf(limitations, allowedDiscoveryLimitations[code], code)
	}
	slices.Sort(limitations)
	partial := len(limitations) > 0
	status, completeness, exitCode := pick(partial, "partial", "discovered"), pick(partial, "incomplete", "complete"), pick(partial, 3, 0)
	if details, err := structToMap(struct {
		Services          []DiscoveredService `json:"services"`
		ModelRequestsSent int                 `json:"model_requests_sent"`
	}{Services: services}); err != nil {
		return errExec("service_discovery_error"), nil
	} else {
		details["model_requests_sent"] = 0
		return &ServiceDiscoveryExecution{exitCode, status, completeness, limitations, details, &ServiceDiscovery{services, slices.Clone(limitations), status}}, nil
	}
}
func isExcludedLocalService(processName, executable string) bool {
	return clientconnect.IsExcludedProcess(processName, executable)
}
func newDiscoveryHTTPClient() (*http.Client, func()) {
	tr := &http.Transport{Proxy: nil, ForceAttemptHTTP2: false, MaxIdleConns: 32, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: discoveryProbeTimeout, ExpectContinueTimeout: 1 * time.Second, DialContext: (&net.Dialer{Timeout: discoveryProbeTimeout, KeepAlive: 30 * time.Second}).DialContext}
	return &http.Client{Transport: tr, Timeout: discoveryProbeTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, tr.CloseIdleConnections
}
func doProbeGet(ctx context.Context, client *http.Client, targetURL, prefix string, maxBytes int) (cat string, raw []byte, oversized bool, failReason string, err error) {
	classify := func(e error) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var netErr net.Error
		return prefix + pick(errors.Is(e, context.DeadlineExceeded) || (errors.As(e, &netErr) && netErr.Timeout()), "_timeout", "_unreachable"), nil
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
	if c := resp.StatusCode / 100; c < 1 || c > 5 {
		return "", nil, false, prefix + "_unreachable", nil
	} else if cat = fmt.Sprintf("%dxx", c); cat != "2xx" {
		return cat, nil, false, "", nil
	}
	if body, rErr := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1)); rErr != nil {
		r, cErr := classify(rErr)
		return "", nil, false, r, cErr
	} else {
		return cat, body, len(body) > maxBytes, "", nil
	}
}
func probeEndpoint(ctx context.Context, client *http.Client, baseURL string, ambiguous bool) (DiscoveredEndpoint, error) {
	if err := ctx.Err(); err != nil {
		return DiscoveredEndpoint{}, err
	}
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mRes probeGetResult
	done := make(chan struct{})
	go func() {
		defer close(done)
		mRes.cat, mRes.raw, mRes.oversized, mRes.reason, mRes.err = doProbeGet(probeCtx, client, baseURL+"/v1/models", "models", discoveryModelsMaxBytes)
		if mRes.err != nil {
			cancel()
		}
	}()
	hCat, hRaw, hOver, hReason, hErr := doProbeGet(probeCtx, client, baseURL+"/health", "health", discoveryHealthMaxBytes)
	if hErr != nil {
		cancel()
	}
	<-done
	if hErr != nil || mRes.err != nil {
		return DiscoveredEndpoint{}, cmp.Or(ctx.Err(), hErr, mRes.err)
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
	mReason := mRes.reason
	switch {
	case mReason != "":
	case mRes.cat != "2xx":
		mReason = "models_http_" + mRes.cat
	case mRes.oversized:
		mReason = "models_response_too_large"
	default:
		ep.Models, mReason = parseModelsPayload(mRes.raw)
	}
	if r := firstNonBlankText(mReason, hReason); r != "" {
		ep.Reason = strPtr(r)
	}
	return ep, nil
}
func parseModelsPayload(raw []byte) ([]string, string) {
	val, err := canonicaljson.ParseStrict(raw)
	entries, ok := asMap(val)["data"].([]any)
	if !utf8.Valid(raw) || err != nil || !ok {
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
		models, seen[id] = appendIf(models, !seen[id], id), true
	}
	return models, ""
}
func probeProcesses(ctx context.Context, processes []listenerProcess, owners map[int]map[int]struct{}, clientFactory func() (*http.Client, func())) ([]DiscoveredService, error) {
	if len(processes) == 0 {
		return []DiscoveredService{}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sorted := slices.Clone(processes)
	slices.SortFunc(sorted, func(a, b listenerProcess) int { return cmp.Compare(a.PID, b.PID) })
	taskIndex := make(map[string]int, len(sorted))
	tasks := make([]probeTask, 0, len(sorted))
	procTaskIdx := make([][]int, len(sorted))
	for i, proc := range sorted {
		idxs := make([]int, len(proc.Listeners))
		for j, ep := range proc.Listeners {
			u := fmt.Sprintf(pick(strings.Contains(ep.Host, ":"), "http://[%s]:%d", "http://%s:%d"), ep.Host, ep.Port)
			idx, ok := taskIndex[u]
			if !ok {
				idx = len(tasks)
				taskIndex[u] = idx
				tasks = append(tasks, probeTask{url: u, ambiguous: len(owners[ep.Port]) > 1})
			}
			idxs[j] = idx
		}
		procTaskIdx[i] = idxs
	}
	results := make([]DiscoveredEndpoint, len(tasks))
	if len(tasks) > 0 {
		client, cleanup := clientFactory()
		if cleanup != nil {
			defer cleanup()
		}
		probeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		workers := min(len(tasks), discoveryProbeConcurrency)
		var (
			next     atomic.Int64
			errOnce  sync.Once
			firstErr error
			wg       sync.WaitGroup
		)
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for {
					idx := int(next.Add(1) - 1)
					if idx >= len(tasks) || probeCtx.Err() != nil {
						return
					}
					probed, err := probeEndpoint(probeCtx, client, tasks[idx].url, tasks[idx].ambiguous)
					if err != nil {
						errOnce.Do(func() { firstErr = cmp.Or(ctx.Err(), err) })
						cancel()
						return
					}
					results[idx] = probed
				}
			}()
		}
		wg.Wait()
		if err := cmp.Or(firstErr, ctx.Err()); err != nil {
			return nil, err
		}
	}
	services := make([]DiscoveredService, len(sorted))
	for i, proc := range sorted {
		idxs := procTaskIdx[i]
		eps := make([]DiscoveredEndpoint, len(idxs))
		for j, idx := range idxs {
			eps[j] = results[idx]
		}
		services[i] = DiscoveredService{int64(proc.PID), proc.ProcessName, proc.ProcessStartTicks, eps}
	}
	return services, nil
}
func loopbackHostAddr(addr netip.Addr) (string, bool) {
	if !addr.IsValid() {
		return "", false
	}
	if addr.IsUnspecified() || (addr.Is4In6() && addr.Unmap().IsUnspecified()) {
		return pick(addr.Is6(), "::1", "127.0.0.1"), true
	}
	if addr.IsLoopback() || (addr.Is4In6() && addr.Unmap().IsLoopback()) {
		return addr.String(), true
	}
	return "", false
}
func executableBaseName(exe string) string {
	base := filepath.Base(exe)
	return pick(exe != "" && base != "." && base != "/" && base != `\` && strings.TrimSpace(base) != "", base, "")
}
func buildListenerProcess(pid int, name string, ticks int64, listeners []listenerEndpoint, exe string) listenerProcess {
	seen, unique := make(map[listenerEndpoint]bool, len(listeners)), make([]listenerEndpoint, 0, len(listeners))
	for _, ep := range listeners {
		if !seen[ep] {
			seen[ep], unique = true, append(unique, ep)
		}
	}
	slices.SortFunc(unique, func(a, b listenerEndpoint) int {
		return cmp.Or(cmp.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port))
	})
	return listenerProcess{pid, name, ticks, unique, exe}
}
func decodeLinuxSocketAddress(encoded string, ipv6 bool) (netip.Addr, error) {
	if len(encoded) != pick(ipv6, 32, 8) {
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
func parseLinuxHexEndpoint(token string, ipv6 bool) (netip.Addr, int, bool) {
	ipHex, portHex, ok := strings.Cut(token, ":")
	p64, e1 := strconv.ParseUint(portHex, 16, 16)
	addr, e2 := decodeLinuxSocketAddress(ipHex, ipv6)
	return addr, int(p64), ok && !strings.Contains(portHex, ":") && e1 == nil && p64 != 0 && e2 == nil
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
		} else if f[3] == "0A" {
			if addr, p, ok := parseLinuxHexEndpoint(f[1], ipv6); len(f) < 10 || !ok {
				limitations["listener_table_incomplete"] = struct{}{}
			} else if host, isLB := loopbackHostAddr(addr); isLB {
				sockets[f[9]] = listenerEndpoint{host, p}
			}
		}
	}
	return true
}
