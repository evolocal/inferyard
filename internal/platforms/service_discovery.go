package platforms

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"path/filepath"
	"sort"
	"strings"
)

// ServiceDiscoveryExecution holds the structured command result for service discover.
type ServiceDiscoveryExecution struct {
	ExitCode     int
	Status       string            // "discovered" | "partial" | "error" | "interrupted"
	Completeness string            // "complete" | "incomplete"
	Limitations  []string          // sorted, non-nil; strictly from discovery enum
	Details      map[string]any    // {"services": [...], "model_requests_sent": 0} (nil on interrupted)
	Result       *ServiceDiscovery // populated directly by DiscoverServices
}

type listenerEndpoint struct {
	Host string
	Port int
}

type listenerProcess struct {
	PID               int
	ProcessName       string
	ProcessStartTicks int64
	Listeners         []listenerEndpoint
	Executable        string
}

type discoveryError struct {
	code string
}

func (e *discoveryError) Error() string {
	return e.code
}

var allowedDiscoveryLimitations = map[string]struct{}{
	"listener_table_incomplete":              {},
	"listener_ownership_incomplete":          {},
	"process_identity_unavailable":           {},
	"listener_enumeration_failed":            {},
	"service_discovery_unsupported_platform": {},
	"service_discovery_error":                {},
}

func validDiscoveryLimitation(code string) bool {
	_, ok := allowedDiscoveryLimitations[code]
	return ok
}

func emptyDiscoveryDetails() map[string]any {
	return map[string]any{
		"services":            []map[string]any{},
		"model_requests_sent": 0,
	}
}

func interruptedDiscoveryExecution() *ServiceDiscoveryExecution {
	return &ServiceDiscoveryExecution{
		ExitCode:     130,
		Status:       "interrupted",
		Completeness: "incomplete",
		Limitations:  []string{"cancelled"},
		Details:      nil,
	}
}

func errorDiscoveryExecution(code string) *ServiceDiscoveryExecution {
	if !validDiscoveryLimitation(code) {
		code = "service_discovery_error"
	}
	return &ServiceDiscoveryExecution{
		ExitCode:     4,
		Status:       "error",
		Completeness: "incomplete",
		Limitations:  []string{code},
		Details:      emptyDiscoveryDetails(),
	}
}

// DiscoverServices enumerates loopback TCP listeners natively and probes only
// /health and /v1/models with bounded 2s requests matching Python service discover.
func DiscoverServices(ctx context.Context) (*ServiceDiscoveryExecution, error) {
	return discoverServicesWith(ctx, collectListenersPlatform, newDiscoveryHTTPClient)
}

func discoverServicesWith(
	ctx context.Context,
	collectFn func(context.Context) ([]listenerProcess, map[string]struct{}, error),
	clientFactory func() (*http.Client, func()),
) (*ServiceDiscoveryExecution, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return interruptedDiscoveryExecution(), err
	}
	processes, limSet, err := collectFn(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return interruptedDiscoveryExecution(), ctx.Err()
		}
		var dErr *discoveryError
		if errors.As(err, &dErr) {
			return errorDiscoveryExecution(dErr.code), nil
		}
		return errorDiscoveryExecution("service_discovery_error"), nil
	}
	if err := ctx.Err(); err != nil {
		return interruptedDiscoveryExecution(), err
	}

	owners := portOwners(processes)
	visible := make([]listenerProcess, 0, len(processes))
	for _, proc := range processes {
		if !isExcludedLocalService(proc.ProcessName, proc.Executable) {
			visible = append(visible, proc)
		}
	}

	services, err := probeProcesses(ctx, visible, owners, clientFactory)
	if err != nil {
		if ctx.Err() != nil {
			return interruptedDiscoveryExecution(), ctx.Err()
		}
		return errorDiscoveryExecution("service_discovery_error"), nil
	}

	details := emptyDiscoveryDetails()
	details["services"] = services

	limitations := sortedValidLimitations(limSet)
	status, completeness, exitCode := "discovered", "complete", 0
	if len(limitations) > 0 {
		status, completeness, exitCode = "partial", "incomplete", 3
	}
	execRes := &ServiceDiscoveryExecution{
		ExitCode:     exitCode,
		Status:       status,
		Completeness: completeness,
		Limitations:  limitations,
		Details:      details,
	}
	if typed, tErr := discoveredServicesFromDetails(details); tErr == nil {
		execRes.Result = &ServiceDiscovery{
			Services:    typed,
			Limitations: append([]string(nil), limitations...),
			Status:      status,
		}
	}
	return execRes, nil
}

func sortedValidLimitations(set map[string]struct{}) []string {
	if len(set) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(set))
	for code := range set {
		if validDiscoveryLimitation(code) {
			out = append(out, code)
		}
	}
	sort.Strings(out)
	return out
}

func loopbackHost(address string) (string, bool, error) {
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return "", false, err
	}
	if addr.Zone() != "" {
		addr = addr.WithZone("")
	}
	host, ok := loopbackHostAddr(addr)
	return host, ok, nil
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

func endpointURL(host string, port int) string {
	if strings.Contains(host, ":") {
		return fmt.Sprintf("http://[%s]:%d", host, port)
	}
	return fmt.Sprintf("http://%s:%d", host, port)
}

func executableBaseName(exe string) string {
	if exe == "" {
		return ""
	}
	base := filepath.Base(exe)
	if base == "" || base == "." || base == "/" || base == `\` || strings.TrimSpace(base) == "" {
		return ""
	}
	return base
}

func buildListenerProcess(
	pid int,
	name string,
	ticks int64,
	listeners []listenerEndpoint,
	executable string,
) listenerProcess {
	seen := make(map[listenerEndpoint]struct{}, len(listeners))
	unique := make([]listenerEndpoint, 0, len(listeners))
	for _, ep := range listeners {
		if _, exists := seen[ep]; exists {
			continue
		}
		seen[ep] = struct{}{}
		unique = append(unique, ep)
	}
	sort.Slice(unique, func(i, j int) bool {
		if unique[i].Host != unique[j].Host {
			return unique[i].Host < unique[j].Host
		}
		return unique[i].Port < unique[j].Port
	})
	return listenerProcess{
		PID:               pid,
		ProcessName:       name,
		ProcessStartTicks: ticks,
		Listeners:         unique,
		Executable:        executable,
	}
}

func portOwners(processes []listenerProcess) map[int]map[int]struct{} {
	owners := make(map[int]map[int]struct{})
	for _, proc := range processes {
		for _, ep := range proc.Listeners {
			pids, exists := owners[ep.Port]
			if !exists {
				pids = make(map[int]struct{})
				owners[ep.Port] = pids
			}
			pids[proc.PID] = struct{}{}
		}
	}
	return owners
}
