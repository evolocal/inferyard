package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// INF-696-cli-01: cli_update_url_and_redirect_policy_fail_closed
func TestPropCLIUpdateURLAndRedirectPolicyFailClosed(t *testing.T) {
	trustedList := make([]string, 0, len(trustedUpdateHosts))
	for h := range trustedUpdateHosts {
		trustedList = append(trustedList, h)
	}
	loopbackHosts := []string{"127.0.0.1", "localhost", "[::1]", "LOCALHOST", "127.0.0.2"}
	spoofedHosts := []string{
		"127.0.0.1.evil.example",
		"localhost.evil.example",
		"evil.example",
		"updates.evolocal.ai.evil.example",
		"api.github.com.attacker.test",
		"",
	}
	allHosts := append(append(append([]string{}, trustedList...), loopbackHosts...), spoofedHosts...)
	schemes := []string{"https", "http", "HTTPS", "HTTP", "ftp", "file", "javascript", ""}
	userinfos := []string{"", "user@", "user:pass@", "127.0.0.1@"}
	ports := []string{"", ":443", ":8080"}
	badChars := []string{"", " ", "\t", "\r", "\n", "\x00"}

	rapid.Check(t, func(rt *rapid.T) {
		allowLoopbackOpt := rapid.Bool().Draw(rt, "allowLoopbackOpt")
		extraTrustedHost := rapid.SampledFrom([]string{"", "mirror.example.org"}).Draw(rt, "extraTrustedHost")

		var opts updateOptions
		if allowLoopbackOpt {
			opts.ManifestURL = "http://127.0.0.1:9000/latest.json"
		} else {
			opts.ManifestURL = defaultUpdateManifestURL
		}
		if extraTrustedHost != "" {
			opts.DownloadBase = "https://" + extraTrustedHost + "/releases"
		}
		policy := updateURLPolicyForOptions(opts)
		if policy.allowLoopbackHTTP != allowLoopbackOpt {
			rt.Fatalf("policy.allowLoopbackHTTP=%v, want %v", policy.allowLoopbackHTTP, allowLoopbackOpt)
		}

		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		host := rapid.SampledFrom(allHosts).Draw(rt, "host")
		if host == "evil.example" && rapid.Bool().Draw(rt, "randomHost") {
			host = rapid.StringMatching(`[a-z]{3,8}\.[a-z]{2,5}`).Draw(rt, "randDomain")
		}
		userinfo := rapid.SampledFrom(userinfos).Draw(rt, "userinfo")
		port := rapid.SampledFrom(ports).Draw(rt, "port")
		badChar := rapid.SampledFrom(badChars).Draw(rt, "badChar")
		rawURL := fmt.Sprintf("%s://%s%s%s/releases/%sv1/bin", scheme, userinfo, host, port, badChar)

		// Verify parseValidUpdateURL & validateUpdateHTTPURL fail closed.
		parsed, validBase := parseValidUpdateURL(rawURL)
		if validBase {
			if badChar != "" {
				rt.Fatalf("parseValidUpdateURL accepted control/whitespace char %q in %q", badChar, rawURL)
			}
			if userinfo != "" || parsed.User != nil {
				rt.Fatalf("parseValidUpdateURL accepted userinfo in %q", rawURL)
			}
			ls := strings.ToLower(parsed.Scheme)
			if ls != "https" && ls != "http" {
				rt.Fatalf("parseValidUpdateURL accepted scheme %q in %q", ls, rawURL)
			}
		}

		gotValidate := validateUpdateHTTPURL(rawURL)
		wantValidate := validBase && (strings.EqualFold(parsed.Scheme, "https") || isLoopbackHost(parsed.Hostname()))
		if gotValidate != wantValidate {
			rt.Fatalf("validateUpdateHTTPURL(%q)=%v, want %v", rawURL, gotValidate, wantValidate)
		}

		gotAllowed := policy.allowsURL(rawURL)
		wantAllowed := false
		if validBase {
			lh := strings.ToLower(parsed.Hostname())
			ls := strings.ToLower(parsed.Scheme)
			schemeOK := ls == "https" || (ls == "http" && policy.allowLoopbackHTTP && isLoopbackHost(lh))
			wantAllowed = schemeOK && policy.hosts[lh]
		}
		if gotAllowed != wantAllowed {
			rt.Fatalf("policy.allowsURL(%q)=%v, want %v (allowLoopback=%v)", rawURL, gotAllowed, wantAllowed, policy.allowLoopbackHTTP)
		}
		if gotAllowed {
			lh := strings.ToLower(parsed.Hostname())
			for _, sp := range spoofedHosts {
				if sp != "" && lh == sp {
					rt.Fatalf("policy.allowsURL allowed spoofed host %q in %q", lh, rawURL)
				}
			}
		}

		// Verify updateRedirectCheck enforces hop limit (>=10), URL allowlist, and HTTPS downgrade refusal.
		check := updateRedirectCheck(policy, nil)
		viaLen := rapid.IntRange(0, 15).Draw(rt, "viaLen")
		via := make([]*http.Request, viaLen)
		for i := range via {
			via[i], _ = http.NewRequest(http.MethodGet, "https://updates.evolocal.ai/latest.json", nil)
		}
		u, uErr := url.Parse(rawURL)
		if uErr == nil {
			req := &http.Request{Method: http.MethodGet, URL: u}
			err := check(req, via)
			wantErr := viaLen >= 10 || !policy.allowsURL(u.String())
			if (err != nil) != wantErr {
				rt.Fatalf("updateRedirectCheck(via=%d, url=%q) err=%v, wantErr=%v", viaLen, u.String(), err, wantErr)
			}
			// HTTPS -> non-loopback HTTP downgrade must ALWAYS be refused.
			if strings.EqualFold(u.Scheme, "http") && !isLoopbackHost(u.Hostname()) && err == nil {
				rt.Fatalf("updateRedirectCheck allowed downgrade to non-loopback HTTP %q", u.String())
			}
		}
		// Nil URL must always be rejected.
		if err := check(&http.Request{Method: http.MethodGet, URL: nil}, nil); err == nil {
			rt.Fatalf("updateRedirectCheck accepted nil req.URL")
		}

		// wrapUpdateHTTPClient must install redirect check without mutating caller's client.
		baseClient := &http.Client{Timeout: 3 * time.Second}
		wrapped := wrapUpdateHTTPClient(baseClient, 5*time.Second, policy)
		if baseClient.CheckRedirect != nil {
			rt.Fatalf("wrapUpdateHTTPClient mutated baseClient.CheckRedirect")
		}
		if wrapped.CheckRedirect == nil {
			rt.Fatalf("wrapUpdateHTTPClient left CheckRedirect nil")
		}
	})
}

// INF-696-cli-02: cli_semver_prerelease_and_up_to_date_ordering
func TestPropCLISemverPrereleaseAndUpToDateOrdering(t *testing.T) {
	var (
		mu        sync.Mutex
		targetTag string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tag := targetTag
		mu.Unlock()
		manifest := updateManifest{
			TagName: tag,
			Name:    tag,
			Assets:  []updateReleaseAsset{},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(manifest)
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		cMaj := rapid.IntRange(0, 999).Draw(rt, "cMaj")
		cMin := rapid.IntRange(0, 999).Draw(rt, "cMin")
		cPat := rapid.IntRange(0, 999).Draw(rt, "cPat")
		tMaj := rapid.IntRange(0, 999).Draw(rt, "tMaj")
		tMin := rapid.IntRange(0, 999).Draw(rt, "tMin")
		tPat := rapid.IntRange(0, 999).Draw(rt, "tPat")

		vPrefix := rapid.SampledFrom([]string{"", "v"}).Draw(rt, "vPrefix")
		preKind := rapid.SampledFrom([]string{"none", "valid", "empty", "space"}).Draw(rt, "preKind")
		buildKind := rapid.SampledFrom([]string{"none", "valid", "empty", "space"}).Draw(rt, "buildKind")

		rawCur := fmt.Sprintf("%s%d.%d.%d", vPrefix, cMaj, cMin, cPat)
		wantValid := true
		wantPre := false
		switch preKind {
		case "valid":
			pre := rapid.StringMatching(`[a-z0-9]+(\.[a-z0-9]+)?`).Draw(rt, "pre")
			rawCur += "-" + pre
			wantPre = true
		case "empty":
			rawCur += "-"
			wantValid = false
		case "space":
			rawCur += "-rc 1"
			wantValid = false
		}
		switch buildKind {
		case "valid":
			bld := rapid.StringMatching(`[a-z0-9]+(\.[a-z0-9]+)?`).Draw(rt, "build")
			rawCur += "+" + bld
		case "empty":
			rawCur += "+"
			wantValid = false
		case "space":
			rawCur += "+meta\t1"
			wantValid = false
		}

		// Optionally replace with completely unparseable current version.
		if rapid.IntRange(0, 6).Draw(rt, "corruptChoice") == 0 {
			rawCur = rapid.SampledFrom([]string{"", "dev", "1.2", "1.2.3.4", "not-a-semver", "v"}).Draw(rt, "badCur")
			wantValid = false
			wantPre = false
		}

		gotVer, gotPre, gotOK := parseCurrentCLISemver(rawCur)
		if gotOK != wantValid {
			rt.Fatalf("parseCurrentCLISemver(%q) ok=%v, want %v", rawCur, gotOK, wantValid)
		}
		if gotOK {
			wantSV := cliSemver{Major: cMaj, Minor: cMin, Patch: cPat}
			if gotVer != wantSV || gotPre != wantPre {
				rt.Fatalf("parseCurrentCLISemver(%q)=(%v, pre=%v), want (%v, pre=%v)", rawCur, gotVer, gotPre, wantSV, wantPre)
			}
			// parseStrictSemver must accept ONLY when neither prerelease nor build metadata is present.
			_, strictOK := parseStrictSemver(rawCur)
			if strictOK != (preKind == "none" && buildKind == "none") {
				rt.Fatalf("parseStrictSemver(%q)=%v, want %v", rawCur, strictOK, preKind == "none" && buildKind == "none")
			}
		}

		// Algebraic order checks on compareCLISemver.
		svA := cliSemver{Major: cMaj, Minor: cMin, Patch: cPat}
		svB := cliSemver{Major: tMaj, Minor: tMin, Patch: tPat}
		cmpAB := compareCLISemver(svA, svB)
		cmpBA := compareCLISemver(svB, svA)
		if cmpAB != -cmpBA || compareCLISemver(svA, svA) != 0 {
			rt.Fatalf("compareCLISemver antisymmetry/reflexivity violated for %v vs %v", svA, svB)
		}

		// Verify executeUpdate check-only decision.
		explicitVersion := rapid.Bool().Draw(rt, "explicitVersion")
		mu.Lock()
		targetTag = "v" + svB.String()
		mu.Unlock()

		opts := updateOptions{
			Check:          true,
			ManifestURL:    srv.URL + "/latest.json",
			GOOS:           "linux",
			GOARCH:         "amd64",
			CurrentVersion: rawCur,
			Info:           installInfo{ManagedBy: installOwnershipStandalone},
			HTTPClient:     srv.Client(),
		}
		if explicitVersion {
			opts.TargetVersion = svB.String()
		}

		res, code := executeUpdate(context.Background(), opts)
		if !gotOK && !explicitVersion {
			if code != exitError || res.Status != "error" {
				rt.Fatalf("unparseable current %q without explicit target: got code=%d status=%q, want exitError/error", rawCur, code, res.Status)
			}
			return
		}
		if code != exitOK {
			rt.Fatalf("executeUpdate(cur=%q, tgt=%s, explicit=%v) code=%d err=%q", rawCur, svB.String(), explicitVersion, code, res.Error)
		}

		wantUpToDate := false
		if gotOK {
			c := compareCLISemver(svB, gotVer)
			if explicitVersion {
				wantUpToDate = c == 0 && !gotPre
			} else if gotPre {
				wantUpToDate = c < 0
			} else {
				wantUpToDate = c <= 0
			}
			if c == 0 && gotPre && res.Status == "up_to_date" {
				rt.Fatalf("prerelease %q was treated as up_to_date against release %s", rawCur, svB.String())
			}
		}
		if wantUpToDate {
			if res.Status != "up_to_date" || res.UpdateAvailable {
				rt.Fatalf("cur=%q tgt=%s explicit=%v: got status=%q avail=%v, want up_to_date/false", rawCur, svB.String(), explicitVersion, res.Status, res.UpdateAvailable)
			}
		} else {
			if res.Status != "update_available" || !res.UpdateAvailable {
				rt.Fatalf("cur=%q tgt=%s explicit=%v: got status=%q avail=%v, want update_available/true", rawCur, svB.String(), explicitVersion, res.Status, res.UpdateAvailable)
			}
		}
	})
}

// INF-696-cli-03: cli_manifest_validation_triggers_fallback
func TestPropCLIManifestValidationTriggersFallback(t *testing.T) {
	type endpointBehavior struct {
		status int
		body   []byte
	}
	var (
		mu       sync.Mutex
		primary  endpointBehavior
		fallback endpointBehavior
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		var beh endpointBehavior
		switch r.URL.Path {
		case "/primary":
			beh = primary
		case "/fallback":
			beh = fallback
		default:
			beh = endpointBehavior{status: http.StatusNotFound}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(beh.status)
		_, _ = w.Write(beh.body)
	}))
	defer srv.Close()

	buildEndpoint := func(rt *rapid.T, label, state string) (endpointBehavior, string, bool) {
		maj := rapid.IntRange(0, 99).Draw(rt, label+"_maj")
		min := rapid.IntRange(0, 99).Draw(rt, label+"_min")
		pat := rapid.IntRange(0, 99).Draw(rt, label+"_pat")
		ver := fmt.Sprintf("%d.%d.%d", maj, min, pat)
		asset := cliReleaseAssetName(ver, "linux", "amd64")

		trustedAsset := rapid.Bool().Draw(rt, label+"_trustedAsset")
		trustedSums := rapid.Bool().Draw(rt, label+"_trustedSums")
		assetURL := "https://evil.example/" + asset
		if trustedAsset {
			assetURL = srv.URL + "/" + asset
		}
		sumsURL := "http://evil.example/SHA256SUMS"
		if trustedSums {
			sumsURL = "https://updates.evolocal.ai/releases/v" + ver + "/SHA256SUMS"
		}
		fbAssetURL := "ftp://updates.evolocal.ai/" + asset
		if rapid.Bool().Draw(rt, label+"_trustedFBAsset") {
			fbAssetURL = "https://github.com/evolocal/inferyard/releases/download/v" + ver + "/" + asset
		}

		m := updateManifest{
			TagName: "v" + ver,
			Assets: []updateReleaseAsset{
				{Name: asset, BrowserDownloadURL: assetURL, FallbackDownloadURL: fbAssetURL},
				{Name: "SHA256SUMS", BrowserDownloadURL: sumsURL},
			},
		}
		switch state {
		case "http500":
			return endpointBehavior{status: http.StatusInternalServerError, body: []byte("boom")}, "", false
		case "malformed":
			return endpointBehavior{status: http.StatusOK, body: []byte("{not-json")}, "", false
		case "draft":
			m.Draft = true
		case "prerelease":
			m.Prerelease = true
		case "invalid_tag":
			m.TagName = rapid.SampledFrom([]string{"", "v1.2", "v" + ver + "-rc.1", "latest"}).Draw(rt, label+"_badtag")
		case "valid":
			// valid manifest
		}

		_, vErr := validateUpdateManifest(m)
		wantValid := state == "valid"
		if (vErr == nil) != wantValid {
			rt.Fatalf("validateUpdateManifest(%+v) err=%v, wantValid=%v", m, vErr, wantValid)
		}
		raw, _ := json.Marshal(m)
		return endpointBehavior{status: http.StatusOK, body: raw}, ver, wantValid
	}

	states := []string{"http500", "malformed", "draft", "prerelease", "invalid_tag", "valid"}
	rapid.Check(t, func(rt *rapid.T) {
		pState := rapid.SampledFrom(states).Draw(rt, "primaryState")
		fState := rapid.SampledFrom(states).Draw(rt, "fallbackState")
		pBeh, pVer, pValid := buildEndpoint(rt, "p", pState)
		fBeh, fVer, fValid := buildEndpoint(rt, "f", fState)

		mu.Lock()
		primary, fallback = pBeh, fBeh
		mu.Unlock()

		opts := updateOptions{
			ManifestURL:    srv.URL + "/primary",
			FallbackURL:    srv.URL + "/fallback",
			GOOS:           "linux",
			GOARCH:         "amd64",
			CurrentVersion: "0.0.1",
			HTTPClient:     srv.Client(),
		}
		policy := updateURLPolicyForOptions(opts)
		client := wrapUpdateHTTPClient(srv.Client(), updateCheckTimeout, policy)

		plan, err := resolveUpdatePlan(context.Background(), client, opts)
		switch {
		case pValid:
			if err != nil || plan.TargetVersion != pVer {
				rt.Fatalf("primary valid (%s) failed: plan=%+v err=%v", pVer, plan, err)
			}
		case fValid:
			if err != nil || plan.TargetVersion != fVer {
				rt.Fatalf("primary=%s fallback valid (%s) did not fall back: plan=%+v err=%v", pState, fVer, plan, err)
			}
		default:
			if err == nil {
				rt.Fatalf("both primary=%s and fallback=%s invalid, yet resolveUpdatePlan succeeded: %+v", pState, fState, plan)
			}
			return
		}

		// Every kept URL must satisfy policy.allowsURL.
		for _, u := range []string{plan.AssetURL, plan.ChecksumsURL, plan.FallbackAssetURL, plan.FallbackChecksumsURL} {
			if u != "" && !policy.allowsURL(u) {
				rt.Fatalf("resolveUpdatePlan kept disallowed URL %q", u)
			}
		}
	})
}

// INF-CORE-84ced742-01: install_source_os_path_helpers_goos_parity
func TestPropInstallSourceOSPathHelpersGOOSParity(t *testing.T) {
	segGen := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._-]{0,11}`)
	driveGen := rapid.SampledFrom([]string{"C", "D", "E", "Z"})

	rapid.Check(t, func(rt *rapid.T) {
		segs := rapid.SliceOfN(segGen, 1, 6).Draw(rt, "segs")
		goos := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "goos")

		if goos != "windows" {
			p := "/" + strings.Join(segs, "/")
			dir := osDirName(p, goos)
			base := osBaseName(p, goos)
			joined := joinOSPath(dir, base, goos)

			if dir != path.Dir(p) {
				rt.Fatalf("osDirName(%q, %q)=%q, want %q", p, goos, dir, path.Dir(p))
			}
			if base != path.Base(p) {
				rt.Fatalf("osBaseName(%q, %q)=%q, want %q", p, goos, base, path.Base(p))
			}
			if joined != path.Join(dir, base) || joined != p {
				rt.Fatalf("joinOSPath(%q, %q, %q)=%q, want %q", dir, base, goos, joined, p)
			}
			if strings.Contains(dir, `\`) || strings.Contains(base, `\`) || strings.Contains(joined, `\`) {
				rt.Fatalf("POSIX helper emitted backslash for goos=%q: dir=%q base=%q joined=%q", goos, dir, base, joined)
			}
			return
		}

		drive := driveGen.Draw(rt, "drive")
		canonical := drive + `:\` + strings.Join(segs, `\`)
		input := canonical
		if rapid.Bool().Draw(rt, "slashInput") {
			input = drive + ":/" + strings.Join(segs, "/")
		}
		dir := osDirName(input, "windows")
		base := osBaseName(input, "windows")
		reconstructed := joinOSPath(dir, base, "windows")

		if reconstructed != canonical {
			rt.Fatalf("windows roundtrip(%q): dir=%q base=%q joined=%q, want %q", input, dir, base, reconstructed, canonical)
		}
		if strings.Contains(dir, "/") || strings.Contains(base, "/") || strings.Contains(reconstructed, "/") {
			rt.Fatalf("windows helper emitted forward slash: dir=%q base=%q joined=%q", dir, base, reconstructed)
		}
	})
}
