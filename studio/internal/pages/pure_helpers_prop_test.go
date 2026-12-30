package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

func TestPropG11ShareSourceSubmitClassifiesServerErrors(t *testing.T) {
	var mu sync.Mutex
	serverStatus, serverCode := http.StatusBadRequest, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/functions/v1/inferyard-submit" {
			mu.Lock()
			st, code := serverStatus, serverCode
			mu.Unlock()
			w.WriteHeader(st)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"error":%q}`, code)))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	rawCreds, _ := json.Marshal(community.Credentials{SchemaVersion: 1, SupabaseURL: community.SupabaseURL(), UserID: "id-prop", GitHubLogin: "prop", AccessToken: "test-prop"})
	writeTestFile(t, community.AuthCredentialsPath(), rawCreds)
	invalidateCommunityAuthDiskCache()

	manifest := strings.Repeat("a", 64)
	src := &shareSource{
		manifest: manifest,
		projectFn: func(vis, note string) (csPay, error) {
			return csPay{
				SchemaVersion: community.SubmissionSchemaVersion, SourceManifestSHA256: manifest, ArtifactID: "qwen3-8b-q4",
				Engine: "llama-cpp", Backend: "metal", Suite: "zh-core", BundleVersion: "3.1.0", ScorerVersion: "phase2.v3",
				ReasoningMode: "off", SpeedMetric: "decode_tps", HardwareLabel: "Apple M4 Max 64GB", HardwareClass: "apple-m4-max-64gb",
				Visibility: vis, Note: note,
			}, nil
		},
	}
	key := shareKey{project: srv.URL, userID: "id-prop", manifest: manifest}
	cases := []struct {
		status int
		code   string
		want   string
	}{
		{http.StatusBadRequest, "blocked_model_security", "reports.community.error_security"},
		{http.StatusBadRequest, "security_override_not_allowed", "reports.community.error_security_override"},
		{http.StatusBadRequest, "launch_config_credentials_forbidden", "reports.community.error_credentials"},
		{http.StatusForbidden, "github_profile_sync_failed", "reports.community.error_account"},
		{http.StatusUnauthorized, "missing_bearer_token", "reports.community.error_auth"},
		{http.StatusUnauthorized, "empty_bearer_token", "reports.community.error_auth"},
		{http.StatusUnauthorized, "invalid_or_expired_token", "reports.community.error_auth"},
		{http.StatusTooManyRequests, "rate_limit_exceeded", "reports.community.error_limit"},
		{http.StatusBadRequest, "unknown_code_400", "reports.community.error_rejected"},
	}
	rapid.Check(t, func(rt *rapid.T) {
		tc := rapid.SampledFrom(cases).Draw(rt, "tc")
		mu.Lock()
		serverStatus, serverCode = tc.status, tc.code
		mu.Unlock()
		_, got := src.submit(context.Background(), key, "public", "")
		if got != tc.want {
			rt.Fatalf("submit(%d, %q) = %q, want %q", tc.status, tc.code, got, tc.want)
		}
		for _, lang := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
			if msg := l10n.T(lang, got); strings.TrimSpace(msg) == "" || msg == got {
				rt.Fatalf("missing translation for %q in %s", got, lang)
			}
		}
	})
}

func TestPropG11ClassifyCommunityShareErrorDirect(t *testing.T) {
	mapped := []struct{ code, want string }{
		{"unsupported_suite_or_bundle_version", "reports.community.error_suite"},
		{"unsupported_scorer_version", "reports.community.error_suite"},
		{"payload_too_large", "reports.community.error_size"},
		{"rate_limit_exceeded", "reports.community.error_limit"},
		{"already_withdrawn", "reports.community.error_withdrawn"},
		{"account_blocked", "reports.community.error_account"},
		{"profile_unavailable", "reports.community.error_account"},
		{"github_profile_sync_failed", "reports.community.error_account"},
		{"invalid_or_expired_token", "reports.community.error_auth"},
		{"github_identity_required", "reports.community.error_auth"},
		{"missing_bearer_token", "reports.community.error_auth"},
		{"empty_bearer_token", "reports.community.error_auth"},
		{"blocked_model_security", "reports.community.error_security"},
		{"security_override_not_allowed", "reports.community.error_security_override"},
		{"launch_config_credentials_forbidden", "reports.community.error_credentials"},
	}
	sentinels := []struct {
		err  error
		want string
	}{
		{community.ErrInvalidSubmissionResponse, "reports.community.error_response"},
		{community.ErrAuthExpired, "reports.community.error_auth"},
		{community.ErrNotAuthenticated, "reports.community.error_auth"},
		{community.ErrAccountChanged, "reports.community.error_auth"},
		{community.ErrAccountBlocked, "reports.community.error_account"},
		{community.ErrRateLimited, "reports.community.error_limit"},
		{community.ErrPayloadTooLarge, "reports.community.error_size"},
	}
	rapid.Check(t, func(rt *rapid.T) {
		wsL, wsR := rapid.StringMatching(`[ \t\n]{0,3}`).Draw(rt, "wsL"), rapid.StringMatching(`[ \t\n]{0,3}`).Draw(rt, "wsR")
		switch rapid.IntRange(0, 3).Draw(rt, "branch") {
		case 0:
			mc := rapid.SampledFrom(mapped).Draw(rt, "mc")
			if got := classifyCommunityShareError(community.SubmitResult{Error: wsL + mc.code + wsR}, errors.New("submit_failed (400)")); got != mc.want {
				rt.Fatalf("code=%q got=%q want=%q", mc.code, got, mc.want)
			}
		case 1:
			sc := rapid.SampledFrom(sentinels).Draw(rt, "sc")
			if got := classifyCommunityShareError(community.SubmitResult{}, fmt.Errorf("ctx: %w", sc.err)); got != sc.want {
				rt.Fatalf("sentinel %v got=%q want=%q", sc.err, got, sc.want)
			}
		case 2:
			pref := rapid.SampledFrom([]struct{ p, w string }{
				{"blocked_model_security", "reports.community.error_security"},
				{"security_override_not_allowed", "reports.community.error_security_override"},
				{"launch_config_credentials_forbidden", "reports.community.error_credentials"},
			}).Draw(rt, "pref")
			detail := rapid.StringMatching(`[a-z0-9 _-]{0,16}`).Draw(rt, "detail")
			msg := wsL + pref.p + pick(detail != "", ": "+detail, "") + wsR
			if got := classifyCommunityShareError(community.SubmitResult{}, errors.New(msg)); got != pref.w {
				rt.Fatalf("local msg=%q got=%q want=%q", msg, got, pref.w)
			}
		default:
			if got := classifyCommunityShareError(community.SubmitResult{}, nil); got != "" {
				rt.Fatalf("nil err got %q, want empty", got)
			}
		}
	})
}

func TestPropG12URLEvalDrawerAsyncOutcomeBumpsRev(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		slug := rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "slug")
		src := "https://hf.co/org-" + slug + "/model-" + slug + "-GGUF"
		matchOutcome := rapid.Bool().Draw(rt, "matchOutcome")
		reqID := uint64(rapid.IntRange(1, 500).Draw(rt, "reqID"))

		s := testState()
		st := s.ensureDownloadsUI()
		st.urlEvalDrawer.open = true
		st.customModelURL = src
		outReqID := pick(matchOutcome, reqID, reqID+1)
		ins := inferyard.ModelInspectResult{Repository: "org-" + slug + "/model-" + slug}
		st.customModelResolve = &modelResolveState{
			reqID: reqID, resolving: true, source: src,
			mailbox: &modelResolveMailbox{latest: reqID, pending: &modelResolveOutcome{reqID: outReqID, source: src, inspect: &ins}},
		}
		st.urlEval = urlEvalPanelState{source: src}

		before := s.revSig().Peek()
		tt := ui.NewTesterWith(func() { s.renderURLEvalDrawer() }, 900, 600, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		after := s.revSig().Peek()
		if matchOutcome {
			if after != before+1 || st.urlEval.inspect == nil || st.customModelResolve.resolving {
				rt.Fatalf("matching outcome failed to bump rev once: before=%d after=%d inspect=%v", before, after, st.urlEval.inspect != nil)
			}
			tt.Frame()
			if again := s.revSig().Peek(); again != after {
				rt.Fatalf("repeat frame bumped rev: %d -> %d", after, again)
			}
		} else if after != before || st.urlEval.inspect != nil {
			rt.Fatalf("stale outcome mutated state/rev: before=%d after=%d", before, after)
		}
	})
}

func TestPropG12URLEvalSyncDirect(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := testState()
		slug := rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "slug")
		trm := "https://hf.co/org/" + slug
		raw := rapid.StringMatching(`[ \t]{0,2}`).Draw(rt, "wsL") + trm + rapid.StringMatching(`[ \t]{0,2}`).Draw(rt, "wsR")
		tok := rapid.SampledFrom([]string{"", "HF_TOKEN", "MY_TOKEN"}).Draw(rt, "tok")
		nid := rapid.SampledFrom([]string{"", "node-1"}).Draw(rt, "nid")
		reqID := uint64(rapid.IntRange(1, 200).Draw(rt, "reqID"))
		matchReq, matchSrc, matchTok, hasPending := rapid.Bool().Draw(rt, "mReq"), rapid.Bool().Draw(rt, "mSrc"), rapid.Bool().Draw(rt, "mTok"), rapid.Bool().Draw(rt, "hasP")

		res := &modelResolveState{reqID: reqID, resolving: true, source: trm, tokenEnv: tok, mailbox: &modelResolveMailbox{latest: reqID}}
		panel := &urlEvalPanelState{source: trm, tokenEnv: tok, nodeID: nid}
		if hasPending {
			ins := inferyard.ModelInspectResult{Repository: "org/" + slug, RecommendedVariant: "v2", Variants: []inferyard.ModelInspectVariant{{ID: "v1"}, {ID: "v2", Recommended: true}}}
			res.mailbox.pending = &modelResolveOutcome{
				reqID: pick(matchReq, reqID, reqID+1), source: pick(matchSrc, trm, trm+"/other"), tokenEnv: pick(matchTok, tok, tok+"_DIFF"), inspect: &ins,
			}
		}
		urlPtr, tokPtr := "", ""
		before := s.revSig().Peek()
		gotURL, gotTok := s.urlEvalSync(res, panel, &urlPtr, &tokPtr, raw, tok, nid)
		if gotURL != trm || gotTok != tok || urlPtr != raw || tokPtr != tok {
			rt.Fatalf("sync return mismatch: (%q,%q) ptrs=(%q,%q)", gotURL, gotTok, urlPtr, tokPtr)
		}
		shouldApply := hasPending && matchReq && matchSrc && matchTok
		after := s.revSig().Peek()
		if shouldApply && (after != before+1 || res.resolving || panel.inspect == nil || panel.variantID != "v2") {
			rt.Fatalf("applied outcome mismatch: before=%d after=%d variant=%q", before, after, panel.variantID)
		}
		if !shouldApply && after != before {
			rt.Fatalf("unmatched outcome bumped rev: before=%d after=%d", before, after)
		}
		s.urlEvalSync(res, panel, &urlPtr, &tokPtr, raw, tok, nid)
		if repeat := s.revSig().Peek(); repeat != after {
			rt.Fatalf("repeat sync bumped rev: %d -> %d", after, repeat)
		}
	})
}

func TestPropG26CLILinkDisplayProfilePrefersLinkPathHome(t *testing.T) {
	userHome, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(userHome) == "" {
		t.Skip("UserHomeDir unavailable")
	}
	userHome = filepath.Clean(userHome)
	rapid.Check(t, func(rt *rapid.T) {
		nestedHome := filepath.Join(userHome, "sub-"+rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, "s1"), "home-"+rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, "s2"))
		relParts := rapid.SliceOfN(rapid.StringMatching(`\.?[a-z0-9][a-z0-9_-]{1,9}`), 1, 3).Draw(rt, "rel")
		relPath := filepath.Join(relParts...)
		ws := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "ws")
		want := "~/" + filepath.ToSlash(relPath)

		if got := cliLinkDisplayProfileFile(core.CLILinkStatus{LinkPath: ws + filepath.Join(nestedHome, ".local", "bin", "inferyard") + ws, PathConfigFile: ws + filepath.Join(nestedHome, relPath) + ws}); got != want {
			rt.Fatalf("nested LinkPath home: got %q, want %q", got, want)
		}
		if exact := cliLinkDisplayProfileFile(core.CLILinkStatus{LinkPath: filepath.Join(nestedHome, ".local", "bin", "inferyard"), PathConfigFile: nestedHome}); exact != "~" {
			rt.Fatalf("exact nested home = %q, want ~", exact)
		}
		if fb := cliLinkDisplayProfileFile(core.CLILinkStatus{LinkPath: filepath.Join(string(filepath.Separator), "usr", "local", "bin", "inferyard"), PathConfigFile: filepath.Join(userHome, relPath)}); fb != want {
			rt.Fatalf("fallback UserHomeDir: got %q, want %q", fb, want)
		}
		if blank := cliLinkDisplayProfileFile(core.CLILinkStatus{PathConfigFile: " \t "}); blank != "" {
			rt.Fatalf("blank PathConfigFile = %q", blank)
		}
	})
}

func TestPropG40OfficialLlamaPriorityAndInkling2Gate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nOff, nPrism, nOther := rapid.IntRange(1, 3).Draw(rt, "nOff"), rapid.IntRange(1, 3).Draw(rt, "nPrism"), rapid.IntRange(0, 3).Draw(rt, "nOther")
		var all []core.EngineAsset
		for i := range nPrism {
			b := rapid.IntRange(12000, 14000).Draw(rt, fmt.Sprintf("pb%d", i))
			all = append(all, core.EngineAsset{Name: fmt.Sprintf("llama.cpp · PrismML · b%d-%d", b, i), Family: "llama-cpp", Version: fmt.Sprintf("prism-b%d-abcdef1", b), Distribution: "PrismML", Backend: "metal", IsDefault: i == 0})
		}
		for i := range nOther {
			fam := rapid.SampledFrom([]string{"mlx-lm", "strata", "vllm"}).Draw(rt, fmt.Sprintf("of%d", i))
			all = append(all, core.EngineAsset{Name: fmt.Sprintf("%s · 1.%d.0", fam, i), Family: fam, Version: fmt.Sprintf("1.%d.0", i), Backend: "metal", IsDefault: i == 0})
		}
		for i := range nOff {
			b := rapid.IntRange(12800, 14500).Draw(rt, fmt.Sprintf("ob%d", i))
			all = append(all, core.EngineAsset{Name: fmt.Sprintf("llama.cpp · b%d-%d", b, i), Family: "llama-cpp", Version: fmt.Sprintf("b%d", b), Distribution: "ggml-org", Backend: "metal", IsDefault: i == 0})
		}
		perm := rapid.Permutation(all).Draw(rt, "perm")
		ordered := orderEnginesWithinTracks(perm)
		if len(ordered) != len(perm) {
			rt.Fatalf("len changed: %d vs %d", len(ordered), len(perm))
		}
		maxOfficial, minPrism := -1, len(ordered)
		for idx, e := range ordered {
			if e.Family == "llama-cpp" {
				if core.IsPrismLlamaEngine(e.Name, e.Version, e.Distribution) {
					minPrism = min(minPrism, idx)
				} else {
					maxOfficial = max(maxOfficial, idx)
				}
			}
		}
		if maxOfficial >= minPrism {
			rt.Fatalf("official llama-cpp (maxIdx=%d) must precede PrismML (minIdx=%d)", maxOfficial, minPrism)
		}

		prism, official := all[0], all[nPrism+nOther]
		qwen := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen3", Available: true}
		vs := &viewState{
			registry: core.Registry{Engines: []core.EngineAsset{prism, official}, Models: []core.ModelAsset{qwen}},
			checks: core.EngineCheckOverview{Engines: map[string]core.EngineEligibility{
				prism.Name: {State: core.EngineCheckEligible, Family: "llama-cpp"}, official.Name: {State: core.EngineCheckEligible, Family: "llama-cpp"},
			}},
		}
		opts := []selectOpt{svcOpt(prism.Name, prism.Name), svcOpt(official.Name, official.Name)}
		if rapid.Bool().Draw(rt, "swapOpts") {
			slices.Reverse(opts)
		}
		if got := vs.svcDefEngChoice(opts); got != official.Name {
			rt.Fatalf("svcDefEngChoice = %q, want official %q", got, official.Name)
		}

		inklingModel := core.ModelAsset{
			Name: rapid.SampledFrom([]string{"Muse-Glimmer-1.5-30B-Q4_K_M.gguf", "Inkling-2-Mini-Q4_K_M.gguf"}).Draw(rt, "inkName"), Format: "gguf",
			Architecture: rapid.SampledFrom([]string{"muse-glimmer", "inkling2", ""}).Draw(rt, "inkArch"), Available: true,
		}
		oldBuild := rapid.IntRange(9000, 12773).Draw(rt, "oldBuild")
		oldOff := core.EngineAsset{Name: fmt.Sprintf("llama.cpp · b%d", oldBuild), Family: "llama-cpp", Version: fmt.Sprintf("b%d", oldBuild), Distribution: "ggml-org"}
		if compatibleBenchmarkEngine(inklingModel, prism) || compatibleBenchmarkEngine(inklingModel, oldOff) || !compatibleBenchmarkEngine(inklingModel, official) {
			rt.Fatalf("Inkling2 benchmark gate failed for prism/old/official")
		}
	})
}

func TestPropG55ModelIdentityOrgPreservationAndStrictIcons(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		title := "Model-" + rapid.StringMatching(`[A-Za-z0-9]{3,10}`).Draw(rt, "title")
		modelPub := "OriginOrg-" + rapid.StringMatching(`[A-Za-z0-9]{3,8}`).Draw(rt, "mPub")
		artPub := rapid.SampledFrom([]string{"", "Community", "unsloth", "Packager-" + rapid.StringMatching(`[A-Za-z0-9]{3,8}`).Draw(rt, "aPub")}).Draw(rt, "artPub")
		urlOwner := "UrlOrg-" + rapid.StringMatching(`[A-Za-z0-9]{3,8}`).Draw(rt, "uOwner")
		srcURL := pick(rapid.Bool().Draw(rt, "useMS"), "https://modelscope.cn/models/"+urlOwner+"/"+title+"/resolve/master/m.gguf", "https://huggingface.co/"+urlOwner+"/"+title+"/resolve/main/m.gguf")
		if gotOwner := extractRepoOwnerFromURL(srcURL); gotOwner != urlOwner {
			rt.Fatalf("extractRepoOwnerFromURL(%q) = %q, want %q", srcURL, gotOwner, urlOwner)
		}
		baseModel := rapid.SampledFrom([]string{"", "Qwen4-35B-A3B", "Gemma-4-31B"}).Draw(rt, "base")
		id := resolveModelIdentityFromMeta(title, modelPub, artPub, baseModel, srcURL)

		wantOrg := pick(!isGenericPublisher(artPub), canonicalOrgDisplayName(artPub), urlOwner)
		if id.Org != wantOrg {
			rt.Fatalf("Org = %q, want %q", id.Org, wantOrg)
		}
		if baseModel != "" && (id.Derived == nil || id.Derived.ModelName != baseModel) {
			rt.Fatalf("expected Derived=%q, got %+v", baseModel, id.Derived)
		}
		if baseModel == "" && !strings.EqualFold(id.Org, modelPub) && (id.Derived == nil || id.Derived.ModelName != title || id.Derived.Publisher != modelPub) {
			rt.Fatalf("expected Derived=(%q,%q), got %+v", title, modelPub, id.Derived)
		}
		if fp := resolveModelIdentityFromMeta(title, modelPub, modelPub, "", ""); fp.Org != modelPub || fp.Derived != nil {
			rt.Fatalf("first-party identity = %+v", fp)
		}

		explicitOrg := "CustomPack-" + rapid.StringMatching(`[A-Za-z0-9]{3,8}`).Draw(rt, "expOrg")
		overridden := resolveCatalogEntryWithExplicitOrg(core.CatalogEntry{Kind: core.CatalogModel, ModelTitle: title, ModelPublisher: modelPub, Publisher: "Unsloth"}, explicitOrg)
		if overridden.Org != explicitOrg || overridden.Derived == nil || overridden.Derived.ModelName != title {
			rt.Fatalf("resolveCatalogEntryWithExplicitOrg = %+v", overridden)
		}

		fakeHandle := rapid.SampledFrom([]string{"qwen", "unsloth", "liquid", "meta", "gemma", "google", "openai", "mistral"}).Draw(rt, "pref") + "-" + rapid.StringMatching(`[0-9a-z]{3,8}`).Draw(rt, "suf")
		if _, isKnown := brandOrgIconByAlias[strings.ToLower(fakeHandle)]; !isKnown {
			if _, _, ok := resolveBrandOrgIcon(fakeHandle); ok {
				rt.Fatalf("resolveBrandOrgIcon(%q) false-matched official org icon", fakeHandle)
			}
		}
		mono := []rune(orgMonogram(explicitOrg))
		if len(mono) < 1 || len(mono) > 2 {
			rt.Fatalf("orgMonogram(%q) invalid length %d", explicitOrg, len(mono))
		}
		for _, r := range mono {
			if !(unicode.IsUpper(r) || unicode.IsDigit(r)) {
				rt.Fatalf("orgMonogram(%q) non-upper/alnum rune %q", explicitOrg, r)
			}
		}
	})
}

func TestPropG72MagpiePhaseOfStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st := core.MagpieStatus{
			Installed: rapid.Bool().Draw(rt, "installed"), Running: rapid.Bool().Draw(rt, "running"),
			ViaPlugin: rapid.Bool().Draw(rt, "viaPlugin"), PluginOff: rapid.Bool().Draw(rt, "pluginOff"),
			PluginSignedIn: rapid.Bool().Draw(rt, "pluginSignedIn"), ProviderConfigured: rapid.Bool().Draw(rt, "configured"),
			ProviderEnabled: rapid.Bool().Draw(rt, "enabled"), ProviderURLMatches: rapid.Bool().Draw(rt, "urlMatches"),
			ProviderCurrentExposed: rapid.Bool().Draw(rt, "currentExposed"),
			GatewayError:           rapid.SampledFrom([]string{"", "   ", "port in use", "bind failed"}).Draw(rt, "gwErr"),
			ShownModels:            rapid.SliceOfN(rapid.SampledFrom([]string{"qwen3-8b", "smollm2", "gemma-4"}), 0, 3).Draw(rt, "shown"),
		}
		nRoutes := rapid.IntRange(0, 2).Draw(rt, "nRoutes")
		routes := make([]core.GatewayRoute, nRoutes)
		for i := range nRoutes {
			routes[i] = core.GatewayRoute{UpstreamModel: rapid.SampledFrom([]string{"qwen3-8b", "smollm2", "gemma-4"}).Draw(rt, fmt.Sprintf("rm%d", i)), Scope: "local"}
		}

		got := magpiePhaseOf(st, routes)
		view, ok := magpiePhaseViews[got]
		if got == "" || !ok || view.badge == "" || view.text == "" {
			rt.Fatalf("magpiePhaseOf returned unmapped phase %q", got)
		}
		flags := pick(got.connected(), 1, 0) + pick(got.needsRepair(), 1, 0) + pick(got.introducesMagpie(), 1, 0)
		if flags > 1 {
			rt.Fatalf("phase %q matched multiple exclusive predicates", got)
		}
		if st.ViaPlugin && (got == magpieGatewayDown || got == magpieUpdate) {
			rt.Fatalf("plugin user routed to gateway phase %q for %+v", got, st)
		}

		var want magpiePhase
		switch {
		case !st.Installed && !st.Running:
			want = magpieMissing
		case st.PluginOff:
			want = magpiePluginDisabled
		case st.ViaPlugin && !st.PluginSignedIn:
			want = magpiePluginSignIn
		case !st.ViaPlugin && strings.TrimSpace(st.GatewayError) != "":
			want = magpieGatewayDown
		case !st.ProviderConfigured:
			want = magpieConnect
		case !st.ProviderEnabled:
			want = magpieDisabled
		case !st.ViaPlugin && (!st.ProviderURLMatches || !st.ProviderCurrentExposed):
			want = magpieUpdate
		case !st.Running:
			want = magpieNotRunning
		case len(routes) == 0:
			want = magpieNoModel
		case st.ProviderCurrentExposed:
			want = magpieReady
		case len(st.PluginModels(routes).Missing) > 0:
			want = magpiePluginStale
		default:
			want = magpiePluginReady
		}
		if got != want {
			rt.Fatalf("magpiePhaseOf(%+v, %+v) = %q, want %q", st, routes, got, want)
		}
	})
}
