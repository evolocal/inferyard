package community

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestPropBrowserURLValidationAndWindowsNoCmdInjection verifies INF-696-community-01:
// validateBrowserURL rejects every URL containing ASCII control characters (<0x20
// or 0x7f), non-http(s) schemes, or empty hosts; for every accepted URL on Windows,
// buildBrowserCommands never invokes cmd and passes the URL to PowerShell strictly
// via the INFERYARD_OPEN_URL environment variable (never interpolated in -Command).
func TestPropBrowserURLValidationAndWindowsNoCmdInjection(t *testing.T) {
	metacharGen := rapid.SampledFrom([]string{
		"a&calc", "x|whoami", "a^b", "%COMSPEC%", `"quoted"`, "a;b", "$(id)", "foo=1&bar=2", "safe",
	})
	ctrlGen := rapid.SampledFrom([]rune{
		0x00, 0x01, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1b, 0x1f, 0x7f,
	})

	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom([]string{"http", "https", "javascript", "file", "ftp", "data", ""}).Draw(t, "scheme")
		host := rapid.SampledFrom([]string{"example.com", "inferyard.dev", "localhost:8080", ""}).Draw(t, "host")
		query := metacharGen.Draw(t, "query")
		injectCtrl := rapid.Bool().Draw(t, "injectCtrl")

		var rawURL string
		if scheme == "" {
			rawURL = host + "/path?q=" + query
		} else {
			rawURL = scheme + "://" + host + "/path?q=" + query
		}
		if injectCtrl {
			c := ctrlGen.Draw(t, "ctrl")
			// Inject inside the URL body so strings.TrimSpace cannot strip it away.
			rawURL = rawURL + string(c) + "tail"
		}

		trimmed, err := validateBrowserURL(rawURL)
		hasCtrl := false
		for _, r := range strings.TrimSpace(rawURL) {
			if r < 0x20 || r == 0x7f {
				hasCtrl = true
				break
			}
		}
		if hasCtrl || (scheme != "http" && scheme != "https") || host == "" {
			if err == nil {
				t.Fatalf("validateBrowserURL(%q) accepted unsafe/invalid URL -> %q", rawURL, trimmed)
			}
			return
		}
		if err != nil {
			// Some metacharacters like raw '"' or '%' may fail net/url.Parse; only verify commands when accepted.
			return
		}

		for _, goos := range []string{"darwin", "linux", "windows"} {
			cmds := buildBrowserCommands(goos, trimmed)
			if len(cmds) == 0 {
				t.Fatalf("buildBrowserCommands(%s, %q) returned no commands", goos, trimmed)
			}
			if goos != "windows" {
				continue
			}
			sawPS := false
			for _, cmd := range cmds {
				exe := strings.ToLower(filepath.Base(cmd.Path))
				if exe == "cmd" || exe == "cmd.exe" {
					t.Fatalf("Windows buildBrowserCommands emitted forbidden cmd executable for %q: %v", trimmed, cmd.Args)
				}
				if exe == "powershell" || exe == "powershell.exe" {
					sawPS = true
					for _, arg := range cmd.Args {
						if strings.Contains(arg, trimmed) {
							t.Fatalf("PowerShell command interpolated raw URL into args: %v", cmd.Args)
						}
					}
					foundEnv := false
					wantEnv := "INFERYARD_OPEN_URL=" + trimmed
					for _, envKV := range cmd.Env {
						if envKV == wantEnv {
							foundEnv = true
							break
						}
					}
					if !foundEnv {
						t.Fatalf("PowerShell command missing %q in Env", wantEnv)
					}
				}
			}
			if !sawPS {
				t.Fatalf("Windows buildBrowserCommands missing powershell fallback for %q", trimmed)
			}
		}
	})
}

func genFeedbackValue(t *rapid.T, depth int) any {
	if depth >= 4 {
		return rapid.OneOf(
			rapid.Just[any](nil),
			rapid.Just[any](math.NaN()),
			rapid.Just[any](math.Inf(1)),
			rapid.Just[any](math.Inf(-1)),
			rapid.Just[any](float32(math.NaN())),
			rapid.Just[any](float32(math.Inf(1))),
			rapid.Just[any](float32(math.Inf(-1))),
			rapid.Map(rapid.Float64Range(-1e6, 1e6), func(f float64) any { return f }),
			rapid.Map(rapid.Float32Range(-1e4, 1e4), func(f float32) any { return f }),
			rapid.Map(rapid.IntRange(-1000, 1000), func(i int) any { return i }),
			rapid.Map(rapid.Bool(), func(b bool) any { return b }),
			rapid.Map(rapid.StringMatching(`[a-zA-Z0-9 <>&_-]{0,16}`), func(s string) any { return s }),
		).Draw(t, "leaf")
	}
	kind := rapid.IntRange(0, 7).Draw(t, "valKind")
	switch kind {
	case 0:
		return rapid.SampledFrom([]any{
			math.NaN(), math.Inf(1), math.Inf(-1),
			float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)),
		}).Draw(t, "nonFinite")
	case 1:
		return rapid.Float64Range(-1e6, 1e6).Draw(t, "f64")
	case 2:
		return rapid.Float32Range(-1e4, 1e4).Draw(t, "f32")
	case 3:
		return rapid.StringMatching(`[a-zA-Z0-9 <>&_-]{0,16}`).Draw(t, "str")
	case 4:
		return rapid.IntRange(-100, 100).Draw(t, "int")
	case 5:
		return rapid.Bool().Draw(t, "bool")
	case 6:
		n := rapid.IntRange(0, 4).Draw(t, "sliceLen")
		sl := make([]any, n)
		for i := range n {
			sl[i] = genFeedbackValue(t, depth+1)
		}
		return sl
	default:
		n := rapid.IntRange(0, 4).Draw(t, "mapLen")
		m := make(map[string]any, n)
		for range n {
			k := rapid.StringMatching(`[a-z]{1,6}`).Draw(t, "key")
			m[k] = genFeedbackValue(t, depth+1)
		}
		return m
	}
}

func assertNoNonFiniteFloats(t *rapid.T, v any) {
	switch x := v.(type) {
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			t.Fatalf("non-finite float32 survived sanitization: %v", x)
		}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			t.Fatalf("non-finite float64 survived sanitization: %v", x)
		}
	case []any:
		for _, item := range x {
			assertNoNonFiniteFloats(t, item)
		}
	case map[string]any:
		for _, val := range x {
			assertNoNonFiniteFloats(t, val)
		}
	}
}

// TestPropSanitizeFeedbackValueDropsNonFiniteFloatsAndMarshals verifies INF-696-community-02:
// sanitizeFeedbackValue drops NaN and ±Inf float32/float64 values at every nesting
// depth so every accepted value unconditionally succeeds with json.Marshal.
func TestPropSanitizeFeedbackValueDropsNonFiniteFloatsAndMarshals(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		v := genFeedbackValue(t, 0)
		sanitized, ok := sanitizeFeedbackValue(v, 0)

		switch f := v.(type) {
		case float32:
			if (math.IsNaN(float64(f)) || math.IsInf(float64(f), 0)) && ok {
				t.Fatalf("sanitizeFeedbackValue accepted top-level non-finite float32 %v", f)
			}
		case float64:
			if (math.IsNaN(f) || math.IsInf(f, 0)) && ok {
				t.Fatalf("sanitizeFeedbackValue accepted top-level non-finite float64 %v", f)
			}
		}

		if !ok {
			return
		}
		assertNoNonFiniteFloats(t, sanitized)
		if _, err := json.Marshal(sanitized); err != nil {
			t.Fatalf("json.Marshal(sanitized) failed: %v (val=%#v)", err, sanitized)
		}
	})
}

// TestPropFeedbackPayloadAndDiagnosticsRespectByteBound verifies INF-696-community-03:
// boundDiagnosticsBytes and FitFeedbackPayload clear overflow fields including
// Limitations, GPUs, and ErrorHeadline (even under JSON HTML-escaping expansion
// of '<', '>', '&') so marshaled JSON stays strictly <= budget whenever the
// cleared envelope fits.
func TestPropFeedbackPayloadAndDiagnosticsRespectByteBound(t *testing.T) {
	chunkGen := rapid.SampledFrom([]string{
		"<script>&error>", "A&B<C>D", "NVIDIA <RTX> & 5090", "limit&<code>", "中文错误<&>", "logline_0123456789",
	})

	rapid.Check(t, func(t *rapid.T) {
		makeBigStr := func(label string, repMin, repMax int) string {
			chunk := chunkGen.Draw(t, label+"Chunk")
			rep := rapid.IntRange(repMin, repMax).Draw(t, label+"Rep")
			return strings.Repeat(chunk, rep)
		}

		makeHeavyDiag := func() *FeedbackDiagnostics {
			nEvents := rapid.IntRange(2, 12).Draw(t, "nEvents")
			events := make([]string, nEvents)
			for i := range nEvents {
				events[i] = makeBigStr("ev", 10, 40)
			}
			nLims := rapid.IntRange(2, 12).Draw(t, "nLims")
			lims := make([]string, nLims)
			for i := range nLims {
				lims[i] = makeBigStr("lim", 20, 80)
			}
			nGPUs := rapid.IntRange(2, 10).Draw(t, "nGPUs")
			gpus := make([]string, nGPUs)
			for i := range nGPUs {
				gpus[i] = makeBigStr("gpu", 20, 80)
			}
			return &FeedbackDiagnostics{
				SchemaVersion: FeedbackDiagnosticsSchemaVersion,
				Client:        FeedbackSourceStudio,
				OS:            "darwin",
				Arch:          "arm64",
				ErrorCode:     "runtime_failed",
				ErrorHeadline: makeBigStr("headline", 40, 200),
				Limitations:   lims,
				GPUs:          gpus,
				LogTail:       makeBigStr("logtail", 50, 250),
				RecentEvents:  events,
				ErrorDetails: map[string]any{
					"stderr": makeBigStr("det1", 40, 200),
					"trace":  makeBigStr("det2", 40, 200),
				},
				Context: map[string]any{
					"page":  makeBigStr("ctx1", 40, 200),
					"state": makeBigStr("ctx2", 40, 200),
				},
			}
		}

		// 1. boundDiagnosticsBytes respects arbitrary budget >= cleared baseline size.
		diag := makeHeavyDiag()
		clearedCopy := *diag
		clearedCopy.LogTail = ""
		clearedCopy.RecentEvents = nil
		clearedCopy.ErrorDetails = nil
		clearedCopy.Context = nil
		clearedCopy.Limitations = nil
		clearedCopy.GPUs = nil
		clearedCopy.ErrorHeadline = ""
		baseRaw, err := json.Marshal(&clearedCopy)
		if err != nil {
			t.Fatalf("marshal cleared diagnostics: %v", err)
		}
		budget := rapid.IntRange(len(baseRaw), len(baseRaw)+4096).Draw(t, "diagBudget")
		boundDiagnosticsBytes(diag, budget)
		gotDiagRaw, err := json.Marshal(diag)
		if err != nil {
			t.Fatalf("marshal bounded diagnostics: %v", err)
		}
		if len(gotDiagRaw) > budget {
			t.Fatalf("boundDiagnosticsBytes exceeded budget: got %d bytes > %d", len(gotDiagRaw), budget)
		}

		// 2. FitFeedbackPayload bounds full payload <= MaxFeedbackBodyBytes even when
		//    Limitations/GPUs/ErrorHeadline alone push the body past 64 KiB.
		payload := FeedbackPayload{
			SchemaVersion: FeedbackSchemaVersion,
			Source:        FeedbackSourceCLI,
			Category:      FeedbackCategoryBug,
			Title:         "Property test bug report",
			Description:   strings.Repeat("desc<>&", 200),
			Diagnostics: &FeedbackDiagnostics{
				SchemaVersion: FeedbackDiagnosticsSchemaVersion,
				Client:        FeedbackSourceCLI,
				ErrorHeadline: strings.Repeat("<headline&>", 1500),
				Limitations:   []string{strings.Repeat("<lim&>", 2500), strings.Repeat("<lim2&>", 2500)},
				GPUs:          []string{strings.Repeat("<gpu&>", 2500), strings.Repeat("<gpu2&>", 2500)},
				LogTail:       strings.Repeat("<log&>", 2000),
				RecentEvents:  []string{strings.Repeat("<ev&>", 1500)},
				ErrorDetails:  map[string]any{"detail": strings.Repeat("<d&>", 1500)},
				Context:       map[string]any{"ctx": strings.Repeat("<c&>", 1500)},
			},
		}
		FitFeedbackPayload(&payload)
		gotPayloadRaw, err := json.Marshal(&payload)
		if err != nil {
			t.Fatalf("marshal fitted payload: %v", err)
		}
		if len(gotPayloadRaw) > MaxFeedbackBodyBytes {
			t.Fatalf("FitFeedbackPayload exceeded MaxFeedbackBodyBytes: got %d > %d", len(gotPayloadRaw), MaxFeedbackBodyBytes)
		}
	})
}
