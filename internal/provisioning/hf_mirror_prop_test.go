package provisioning

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Bug ID: INF-696-provisioning-01
// Property: hf_mirror_fallback_requires_matching_mirror_origin_and_unwraps_error
func TestPropHFMirrorFallbackOriginMatchAndErrorUnwrap(t *testing.T) {
	retryableCauses := []string{
		"network_timeout", "connection_error", "rate_limited",
		"upstream_http_error", "not_found", "auth_required",
	}
	nonRetryableCauses := []string{
		"sha256_mismatch", "disk_full", "cancelled", "invalid_model_source",
	}

	rapid.Check(t, func(rt *rapid.T) {
		hfEndpoint := rapid.SampledFrom([]string{
			"",
			"https://huggingface.co",
			"https://hf-mirror.com",
			"https://hf-mirror.com/",
			"https://custom-mirror.example.org",
		}).Draw(rt, "hfEndpoint")

		sourceURL := rapid.SampledFrom([]string{
			"https://huggingface.co/org/repo/blob/0123456789abcdef0123456789abcdef01234567/m.gguf",
			"https://hf-mirror.com/org/repo/blob/0123456789abcdef0123456789abcdef01234567/m.gguf",
			"https://modelscope.cn/org/repo/blob/0123456789abcdef0123456789abcdef01234567/m.gguf",
			"https://custom-mirror.example.org/org/repo/blob/0123456789abcdef0123456789abcdef01234567/m.gguf",
		}).Draw(rt, "sourceURL")

		fromHF := rapid.Bool().Draw(rt, "fromHF")
		isRetryable := rapid.Bool().Draw(rt, "isRetryable")
		cause := rapid.SampledFrom(nonRetryableCauses).Draw(rt, "nonRetryCause")
		if isRetryable {
			cause = rapid.SampledFrom(retryableCauses).Draw(rt, "retryCause")
		}
		baseErr := NewPrepError(modelAcquireIncomplete, 2, FailureDetails("download", cause))

		wrapOrigin := rapid.SampledFrom([]string{
			"",
			"https://hf-mirror.com/org/repo/resolve/abc/file.gguf",
			"https://modelscope.cn/api/v1/models/org/repo/repo?FilePath=ple.gguf",
			"https://custom-mirror.example.org/org/repo/resolve/abc/file.gguf",
			"https://huggingface.co/org/repo/resolve/abc/file.gguf",
		}).Draw(rt, "wrapOrigin")

		var err error = baseErr
		if wrapOrigin != "" {
			err = wrapDownloadOriginError(wrapOrigin, baseErr)
			// 1. wrapDownloadOriginError is idempotent on already-wrapped errors.
			rewrapped := wrapDownloadOriginError("https://other.invalid/x", err)
			if rewrapped != err {
				rt.Fatalf("wrapDownloadOriginError was not idempotent")
			}
		}

		// 2. unwrapDownloadOriginError always strips *downloadOriginError while preserving errors.As.
		unwrapped := unwrapDownloadOriginError(err)
		var leaked *downloadOriginError
		if errors.As(unwrapped, &leaked) {
			rt.Fatalf("unwrapDownloadOriginError leaked *downloadOriginError: %#v", leaked)
		}
		var prep *PreparationError
		if !errors.As(unwrapped, &prep) || prep != baseErr {
			rt.Fatalf("unwrapDownloadOriginError lost underlying *PreparationError identity")
		}

		// 3. shouldFallbackToOfficial exact origin-matching policy.
		opts := ModelAcquireOptions{HFEndpoint: hfEndpoint}
		gotCause, gotOK := shouldFallbackToOfficial(context.Background(), opts, sourceURL, fromHF, err)

		wantOK := fromHF && isFallbackMirrorEndpoint(hfEndpoint) && canRepointToOfficial(sourceURL) && isRetryable
		if wantOK && wrapOrigin != "" {
			gotOrigin := OriginOf(wrapOrigin)
			wantOrigin := OriginOf(effectiveHFEndpoint(hfEndpoint))
			if gotOrigin.Host == "" || gotOrigin != wantOrigin {
				wantOK = false
			}
		}
		if gotOK != wantOK {
			rt.Fatalf("shouldFallbackToOfficial(ep=%q src=%q fromHF=%v wrap=%q cause=%q) = (%q, %v), want ok=%v",
				hfEndpoint, sourceURL, fromHF, wrapOrigin, cause, gotCause, gotOK, wantOK)
		}
		if wantOK && gotCause != cause {
			rt.Fatalf("shouldFallbackToOfficial cause=%q, want %q", gotCause, cause)
		}
	})
}

// Bug ID: INF-CORE-26edf993-01
// Property: hf_mirror_direct_proxy_bypass_and_html_rejection
func TestPropHFMirrorDirectProxyBypassAndHTMLRejection(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	t.Run("endpoint_classification_and_setup_env_proxy_bypass", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			seq++
			root := filepath.Join(baseTmp, "env_"+strconv.Itoa(seq))
			if err := os.MkdirAll(root, 0o755); err != nil {
				rt.Fatalf("mkdir: %v", err)
			}

			epKind := rapid.SampledFrom([]string{"blank", "origin_hf", "origin_sub", "mirror_default", "mirror_custom_port"}).Draw(rt, "epKind")
			var ep string
			var wantIsMirror bool
			var mirrorHost string
			switch epKind {
			case "blank":
				ep = ""
				wantIsMirror = false
			case "origin_hf":
				ep = "https://huggingface.co"
				wantIsMirror = false
			case "origin_sub":
				ep = "https://cdn-lfs.hf.co"
				wantIsMirror = false
			case "mirror_default":
				ep = "https://hf-mirror.com"
				wantIsMirror = true
				mirrorHost = "hf-mirror.com"
			case "mirror_custom_port":
				port := rapid.IntRange(8000, 9999).Draw(rt, "port")
				ep = "https://mirror.local:" + strconv.Itoa(port)
				wantIsMirror = true
				mirrorHost = "mirror.local"
			}

			// 1. isHFMirrorEndpoint matches non-empty non-origin host iff mirror.
			if got := isHFMirrorEndpoint(ep); got != wantIsMirror {
				rt.Fatalf("isHFMirrorEndpoint(%q) = %v, want %v", ep, got, wantIsMirror)
			}

			sourceArg := rapid.SampledFrom([]string{"", "hf", "modelscope", "ms"}).Draw(rt, "sourceArg")
			inheritedSource := rapid.SampledFrom([]string{"", "hf", "modelscope", "ms"}).Draw(rt, "inheritedSource")
			mode := rapid.SampledFrom([]string{"jsonl", "text"}).Draw(rt, "mode")
			proxyOrigin := rapid.SampledFrom([]string{"", "http://127.0.0.1:7890"}).Draw(rt, "proxyOrigin")

			override := map[string]string{
				"HTTP_PROXY":  "http://127.0.0.1:8118",
				"https_proxy": "http://127.0.0.1:8118",
				"NO_PROXY":    "localhost",
			}
			if ep != "" {
				override["HF_ENDPOINT"] = ep
			}
			if inheritedSource != "" {
				override["STRATA_SOURCE"] = inheritedSource
			}

			runEnv, err := psPrepareSetupEnv(root, sourceArg, proxyOrigin, mode, override)
			if err != nil {
				rt.Fatalf("psPrepareSetupEnv failed: %v", err)
			}

			effSrc := inheritedSource
			if sourceArg != "" {
				effSrc = sourceArg
			}
			isMS := strings.EqualFold(effSrc, "modelscope") || strings.EqualFold(effSrc, "ms")
			activeMirror := !isMS && wantIsMirror

			envMap := map[string]string{}
			var noProxyVals []string
			for _, kv := range runEnv {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					continue
				}
				envMap[k] = v
				if strings.EqualFold(k, "no_proxy") {
					noProxyVals = append(noProxyVals, k+"="+v)
				}
			}

			if activeMirror && mode == "jsonl" {
				// 2. All HTTP_PROXY / HTTPS_PROXY (any case) stripped and NO_PROXY=* / no_proxy=*.
				for _, kv := range runEnv {
					k, _, _ := strings.Cut(kv, "=")
					if strings.EqualFold(k, "http_proxy") || strings.EqualFold(k, "https_proxy") || strings.EqualFold(k, "all_proxy") {
						rt.Fatalf("active mirror jsonl mode leaked proxy var %q", kv)
					}
				}
				if envMap["NO_PROXY"] != "*" || envMap["no_proxy"] != "*" {
					rt.Fatalf("active mirror jsonl mode expected NO_PROXY=* and no_proxy=*, got %v", noProxyVals)
				}
			} else if activeMirror {
				// 3. Non-jsonl mirror mode includes mirrorHost, .mirrorHost, and HF origin hosts in NO_PROXY.
				tokens := strings.Split(envMap["NO_PROXY"], ",")
				for _, req := range []string{mirrorHost, "." + mirrorHost, "hf.co", ".hf.co", "huggingface.co", ".huggingface.co"} {
					if !slices.Contains(tokens, req) {
						rt.Fatalf("non-jsonl mirror NO_PROXY=%q missing %q", envMap["NO_PROXY"], req)
					}
				}
			} else if isMS && proxyOrigin != "" {
				// ModelScope keeps proxy routing when proxyOrigin is configured.
				if envMap["HTTPS_PROXY"] == "" && envMap["https_proxy"] == "" {
					rt.Fatalf("ModelScope with proxyOrigin=%q unexpectedly stripped proxy", proxyOrigin)
				}
			}
		})
	})

	t.Run("probe_hf_mirror_redirect_and_html_rejection", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/case/200_json", "/redirected":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"sha":"0123456789abcdef0123456789abcdef01234567"}`))
			case "/case/302_to_200_json":
				http.Redirect(w, r, "/redirected", http.StatusFound)
			case "/case/200_html_ct":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"looks":"json"}`))
			case "/case/200_html_body":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("  <!DOCTYPE html><html>blocked</html>"))
			case "/case/500_err":
				w.WriteHeader(http.StatusInternalServerError)
			case "/case/503_err":
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		hc, err := NewHTTPClientWithTransport("", 5*time.Second, srv.Client().Transport)
		if err != nil {
			t.Fatalf("NewHTTPClientWithTransport: %v", err)
		}
		defer hc.CloseIdleConnections()

		rapid.Check(t, func(rt *rapid.T) {
			respKind := rapid.SampledFrom([]string{
				"200_json", "302_to_200_json", "200_html_ct", "200_html_body", "500_err", "503_err",
			}).Draw(rt, "respKind")

			res := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{
				Endpoint:  srv.URL,
				Timeout:   5 * time.Second,
				ProbePath: "/case/" + respKind,
				Client:    hc,
			})

			switch respKind {
			case "200_json", "302_to_200_json":
				if res.Status != HFMirrorProbeActive {
					rt.Fatalf("%s: got status=%q cause=%q, want active", respKind, res.Status, res.Cause)
				}
			case "200_html_ct", "200_html_body":
				if res.Status != HFMirrorProbeUnreachable || res.Cause != "unexpected_content" {
					rt.Fatalf("%s: got status=%q cause=%q, want unreachable/unexpected_content", respKind, res.Status, res.Cause)
				}
			default:
				if res.Status != HFMirrorProbeUnreachable {
					rt.Fatalf("%s: got status=%q, want unreachable", respKind, res.Status)
				}
			}

			// Direct looksLikeHTMLResponse boundary check.
			if !looksLikeHTMLResponse("TEXT/HTML; charset=utf-8", []byte("ok")) {
				rt.Fatalf("looksLikeHTMLResponse missed text/html content-type")
			}
			if !looksLikeHTMLResponse("application/json", []byte(" \t<html>")) {
				rt.Fatalf("looksLikeHTMLResponse missed '<'-prefixed body")
			}
			if looksLikeHTMLResponse("application/json", []byte(`{"id":"ok"}`)) {
				rt.Fatalf("looksLikeHTMLResponse wrongly flagged JSON")
			}
		})
	})
}

// Bug ID: INF-CORE-138f8d46-01
// Property: hf_origin_host_boundary_and_mirror_disable_xet_env
func TestPropHFOriginHostBoundaryAndMirrorDisableXetEnv(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		// 1. isHFOriginHost strict dot-bounded host boundary.
		sub := rapid.StringMatching(`[a-z0-9-]{1,10}`).Draw(rt, "sub")
		baseDomain := rapid.SampledFrom([]string{"huggingface.co", "hf.co"}).Draw(rt, "baseDomain")
		trailingDot := ""
		if rapid.Bool().Draw(rt, "trailingDot") {
			trailingDot = "."
		}
		upperCase := rapid.Bool().Draw(rt, "upperCase")
		formatHost := func(h string) string {
			if upperCase {
				h = strings.ToUpper(h)
			}
			return " " + h + trailingDot + " "
		}

		// Exact and strict subdomains MUST return true.
		if !isHFOriginHost(formatHost(baseDomain)) {
			rt.Fatalf("isHFOriginHost rejected exact origin %q", formatHost(baseDomain))
		}
		if !isHFOriginHost(formatHost(sub + "." + baseDomain)) {
			rt.Fatalf("isHFOriginHost rejected subdomain %q", formatHost(sub+"."+baseDomain))
		}
		// Lookalikes without dot boundary and mirror hosts MUST return false.
		for _, bad := range []string{
			sub + baseDomain,
			"evil-" + baseDomain,
			"hf-mirror.com",
			baseDomain + ".evil.com",
			"",
		} {
			if isHFOriginHost(formatHost(bad)) {
				rt.Fatalf("isHFOriginHost wrongly accepted lookalike/non-origin %q", bad)
			}
		}

		// 2 & 3. psPrepareSetupEnv HF_HUB_DISABLE_XET injection and caller map immutability.
		root := filepath.Join(baseTmp, "xet_"+strconv.Itoa(seq))
		if err := os.MkdirAll(root, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}
		epKind := rapid.SampledFrom([]string{"mirror", "official", "blank"}).Draw(rt, "epKind")
		source := rapid.SampledFrom([]string{"", "hf", "modelscope", "ms"}).Draw(rt, "source")
		xetKind := rapid.SampledFrom([]string{"unset", "blank_upper", "blank_lower", "explicit_0", "explicit_lower_0"}).Draw(rt, "xetKind")

		override := map[string]string{}
		switch epKind {
		case "mirror":
			override["HF_ENDPOINT"] = "https://hf-mirror.com"
		case "official":
			override["HF_ENDPOINT"] = "https://huggingface.co"
		}
		switch xetKind {
		case "blank_upper":
			override["HF_HUB_DISABLE_XET"] = "   "
		case "blank_lower":
			override["hf_hub_disable_xet"] = ""
		case "explicit_0":
			override["HF_HUB_DISABLE_XET"] = "0"
		case "explicit_lower_0":
			override["hf_hub_disable_xet"] = "0"
		}
		origSnapshot := maps.Clone(override)

		runEnv, err := psPrepareSetupEnv(root, source, "", "text", override)
		if err != nil {
			rt.Fatalf("psPrepareSetupEnv failed: %v", err)
		}

		// Caller override map must NEVER be mutated.
		if !maps.Equal(override, origSnapshot) {
			rt.Fatalf("psPrepareSetupEnv mutated caller overrideEnv: got %+v, want %+v", override, origSnapshot)
		}

		isMS := source == "modelscope" || source == "ms"
		activeMirror := epKind == "mirror" && !isMS

		var xetEntries []string
		for _, kv := range runEnv {
			k, v, ok := strings.Cut(kv, "=")
			if ok && strings.EqualFold(k, "HF_HUB_DISABLE_XET") {
				xetEntries = append(xetEntries, k+"="+v)
			}
		}

		switch xetKind {
		case "explicit_0":
			if !slices.Equal(xetEntries, []string{"HF_HUB_DISABLE_XET=0"}) {
				rt.Fatalf("explicit HF_HUB_DISABLE_XET=0 altered: got %v", xetEntries)
			}
		case "explicit_lower_0":
			if !slices.Equal(xetEntries, []string{"hf_hub_disable_xet=0"}) {
				rt.Fatalf("explicit hf_hub_disable_xet=0 altered: got %v", xetEntries)
			}
		default:
			if activeMirror {
				if !slices.Equal(xetEntries, []string{"HF_HUB_DISABLE_XET=1"}) {
					rt.Fatalf("active mirror expected exactly [HF_HUB_DISABLE_XET=1], got %v", xetEntries)
				}
			} else {
				for _, entry := range xetEntries {
					if strings.HasSuffix(entry, "=1") {
						rt.Fatalf("non-mirror/ModelScope (ep=%s src=%s) wrongly injected %q", epKind, source, entry)
					}
				}
			}
		}
	})
}
