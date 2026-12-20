package platforms

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

type stubDiscoveryRoundTripper func(*http.Request) (*http.Response, error)

func (f stubDiscoveryRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// Bug ID: INF-CORE-7e3d32d7-01
// Property: service_discovery_envelope_details_and_status_contract
func TestPropServiceDiscoveryEnvelopeDetailsAndStatusContract(t *testing.T) {
	allKnownLimits := []string{
		"listener_table_incomplete",
		"listener_ownership_incomplete",
		"process_identity_unavailable",
		"listener_enumeration_failed",
		"service_discovery_unsupported_platform",
		"service_discovery_error",
	}

	rapid.Check(t, func(rt *rapid.T) {
		outcome := rapid.SampledFrom([]string{
			"cancelled_before",
			"empty_ok",
			"empty_partial",
			"probed_services",
			"collect_discovery_err",
			"collect_unknown_err",
		}).Draw(rt, "outcome")

		// Check direct helpers as well.
		intExec := interruptedDiscoveryExecution()
		if intExec.Status != "interrupted" || intExec.ExitCode != 130 || intExec.Completeness != "incomplete" ||
			intExec.Details != nil || !slices.Equal(intExec.Limitations, []string{"cancelled"}) {
			rt.Fatalf("interruptedDiscoveryExecution violated contract: %+v", intExec)
		}
		rawCode := rapid.SampledFrom(append([]string{"unknown_code_xyz", ""}, allKnownLimits...)).Draw(rt, "rawErrCode")
		errExec := errorDiscoveryExecution(rawCode)
		if errExec.Status != "error" || errExec.ExitCode != 4 || errExec.Completeness != "incomplete" || errExec.Details == nil {
			rt.Fatalf("errorDiscoveryExecution(%q) violated contract: %+v", rawCode, errExec)
		}
		if len(errExec.Limitations) != 1 || !validDiscoveryLimitation(errExec.Limitations[0]) {
			rt.Fatalf("errorDiscoveryExecution(%q) emitted invalid limitation %v", rawCode, errExec.Limitations)
		}

		ctx := context.Background()
		var collectFn func(context.Context) ([]listenerProcess, map[string]struct{}, error)
		mockClientFactory := func() (*http.Client, func()) {
			return &http.Client{
				Transport: stubDiscoveryRoundTripper(func(req *http.Request) (*http.Response, error) {
					body := `{"status":"ok"}`
					if strings.HasSuffix(req.URL.Path, "/v1/models") {
						body = `{"data":[{"id":"demo-model"}]}`
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				}),
			}, func() {}
		}

		switch outcome {
		case "cancelled_before":
			cctx, cancel := context.WithCancel(context.Background())
			cancel()
			ctx = cctx
			collectFn = func(context.Context) ([]listenerProcess, map[string]struct{}, error) {
				return nil, nil, nil
			}
		case "empty_ok":
			collectFn = func(context.Context) ([]listenerProcess, map[string]struct{}, error) {
				return []listenerProcess{}, map[string]struct{}{}, nil
			}
		case "empty_partial":
			lim := rapid.SampledFrom(allKnownLimits).Draw(rt, "partialLim")
			collectFn = func(context.Context) ([]listenerProcess, map[string]struct{}, error) {
				return []listenerProcess{}, map[string]struct{}{
					lim:               {},
					"bogus_should_go": {},
				}, nil
			}
		case "probed_services":
			nProcs := rapid.IntRange(1, 3).Draw(rt, "nProcs")
			procs := make([]listenerProcess, 0, nProcs)
			for i := 0; i < nProcs; i++ {
				procs = append(procs, buildListenerProcess(
					1000+i,
					"llama-server",
					int64(5000+i),
					[]listenerEndpoint{{Host: "127.0.0.1", Port: 8080 + i}},
					"/usr/local/bin/llama-server_"+strconv.Itoa(i),
				))
			}
			limSet := map[string]struct{}{}
			if rapid.Bool().Draw(rt, "withLim") {
				limSet[rapid.SampledFrom(allKnownLimits).Draw(rt, "svcLim")] = struct{}{}
			}
			collectFn = func(context.Context) ([]listenerProcess, map[string]struct{}, error) {
				return procs, limSet, nil
			}
		case "collect_discovery_err":
			code := rapid.SampledFrom(append([]string{"not_allowed_code"}, allKnownLimits...)).Draw(rt, "discErrCode")
			collectFn = func(context.Context) ([]listenerProcess, map[string]struct{}, error) {
				return nil, nil, &discoveryError{code: code}
			}
		case "collect_unknown_err":
			collectFn = func(context.Context) ([]listenerProcess, map[string]struct{}, error) {
				return nil, nil, errors.New("boom")
			}
		}

		res, _ := discoverServicesWith(ctx, collectFn, mockClientFactory)
		if res == nil {
			rt.Fatalf("discoverServicesWith returned nil result")
		}

		// Universal envelope invariants:
		if res.Status == "interrupted" {
			if res.Details != nil {
				rt.Fatalf("interrupted must have nil Details, got %+v", res.Details)
			}
			if res.ExitCode != 130 || res.Completeness != "incomplete" || !slices.Equal(res.Limitations, []string{"cancelled"}) {
				rt.Fatalf("interrupted contract mismatch: %+v", res)
			}
			return
		}

		// Non-interrupted status must be in {discovered, partial, error} with non-nil Details.
		if !slices.Contains([]string{"discovered", "partial", "error"}, res.Status) {
			rt.Fatalf("unexpected non-interrupted status %q", res.Status)
		}
		if res.Details == nil {
			rt.Fatalf("status=%q must have non-nil Details", res.Status)
		}
		if res.Details["model_requests_sent"] != 0 {
			rt.Fatalf("model_requests_sent=%v, want 0", res.Details["model_requests_sent"])
		}
		if res.Details["services"] == nil {
			rt.Fatalf("Details[services] must be non-nil for status=%q", res.Status)
		}
		for _, lim := range res.Limitations {
			if !validDiscoveryLimitation(lim) {
				rt.Fatalf("invalid limitation %q emitted for status=%q", lim, res.Status)
			}
		}
		if res.Status == "discovered" && (res.ExitCode != 0 || res.Completeness != "complete" || len(res.Limitations) != 0) {
			rt.Fatalf("discovered status envelope mismatch: %+v", res)
		}
		if res.Status == "partial" && (res.ExitCode != 3 || res.Completeness != "incomplete" || len(res.Limitations) == 0) {
			rt.Fatalf("partial status envelope mismatch: %+v", res)
		}
		if res.Status == "error" && (res.ExitCode != 4 || res.Completeness != "incomplete" || len(res.Limitations) == 0) {
			rt.Fatalf("error status envelope mismatch: %+v", res)
		}
	})
}
