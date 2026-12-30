package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPropCLIUpdateURLAndRedirectPolicyFailClosed(t *testing.T) {
	trustedList := make([]string, 0, len(trustedHosts))
	for h := range trustedHosts {
		trustedList = append(trustedList, h)
	}
	slices.Sort(trustedList)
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

		baseClient := &http.Client{Timeout: 3 * time.Second}
		wrapped := wrapUpdateHTTPClient(baseClient, 5*time.Second, policy)
		if baseClient.CheckRedirect != nil {
			rt.Fatalf("wrapUpdateHTTPClient mutated baseClient.CheckRedirect")
		}
		if wrapped.CheckRedirect == nil {
			rt.Fatalf("wrapUpdateHTTPClient left CheckRedirect nil")
		}

		check := wrapped.CheckRedirect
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
				rt.Fatalf("CheckRedirect(via=%d, url=%q) err=%v, wantErr=%v", viaLen, u.String(), err, wantErr)
			}
			if strings.EqualFold(u.Scheme, "http") && !isLoopbackHost(u.Hostname()) && err == nil {
				rt.Fatalf("CheckRedirect allowed downgrade to non-loopback HTTP %q", u.String())
			}
		}
		if err := check(&http.Request{Method: http.MethodGet, URL: nil}, nil); err == nil {
			rt.Fatalf("CheckRedirect accepted nil req.URL")
		}
	})
}

func TestPropCLISemverPrereleaseAndUpToDateOrdering(t *testing.T) {
	var (
		mu        sync.Mutex
		targetTag string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
		tMaj, tMin, tPat := cMaj, cMin, cPat
		switch rapid.IntRange(0, 2).Draw(rt, "relKind") {
		case 1:
			tPat = rapid.IntRange(0, 999).Draw(rt, "tPat")
		case 2:
			tMaj = rapid.IntRange(0, 999).Draw(rt, "tMaj")
			tMin = rapid.IntRange(0, 999).Draw(rt, "tMin")
			tPat = rapid.IntRange(0, 999).Draw(rt, "tPat")
		}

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

		corrupted := rapid.IntRange(0, 6).Draw(rt, "corruptChoice") == 0
		if corrupted {
			rawCur = rapid.SampledFrom([]string{"", "dev", "1.2", "1.2.3.4", "not-a-semver", "v"}).Draw(rt, "badCur")
			wantValid = false
			wantPre = false
		}

		strictVer, strictOK := parseStrictSemver(rawCur)
		wantStrict := !corrupted && preKind == "none" && buildKind == "none"
		if strictOK != wantStrict {
			rt.Fatalf("parseStrictSemver(%q)=%v, want %v", rawCur, strictOK, wantStrict)
		}
		svA := cliSemver{Major: cMaj, Minor: cMin, Patch: cPat}
		if strictOK && strictVer != svA {
			rt.Fatalf("parseStrictSemver(%q)=%v, want %v", rawCur, strictVer, svA)
		}

		svB := cliSemver{Major: tMaj, Minor: tMin, Patch: tPat}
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
		if !wantValid && !explicitVersion {
			if code != exitError || res.Status != "error" {
				rt.Fatalf("unparseable current %q without explicit target: got code=%d status=%q, want exitError/error", rawCur, code, res.Status)
			}
			return
		}
		if code != exitOK {
			rt.Fatalf("executeUpdate(cur=%q, tgt=%s, explicit=%v) code=%d err=%q", rawCur, svB.String(), explicitVersion, code, res.Error)
		}

		wantUpToDate := false
		if wantValid {
			c := cmp.Or(cmp.Compare(svB.Major, svA.Major), cmp.Compare(svB.Minor, svA.Minor), cmp.Compare(svB.Patch, svA.Patch))
			if explicitVersion {
				wantUpToDate = c == 0 && !wantPre
			} else if wantPre {
				wantUpToDate = c < 0
			} else {
				wantUpToDate = c <= 0
			}
			if c == 0 && wantPre && res.Status == "up_to_date" {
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

		if wantStrict && !explicitVersion {
			mu.Lock()
			targetTag = "v" + svA.String()
			mu.Unlock()
			revOpts := opts
			revOpts.CurrentVersion = svB.String()
			revRes, revCode := executeUpdate(context.Background(), revOpts)
			if revCode != exitOK {
				rt.Fatalf("reverse executeUpdate(cur=%s, tgt=%s) code=%d err=%q", svB.String(), svA.String(), revCode, revRes.Error)
			}
			if svA == svB {
				if res.Status != "up_to_date" || revRes.Status != "up_to_date" {
					rt.Fatalf("reflexivity violated for %s: fwd=%s rev=%s", svA.String(), res.Status, revRes.Status)
				}
			} else if res.UpdateAvailable == revRes.UpdateAvailable {
				rt.Fatalf("antisymmetry violated for %s vs %s: fwd=%v rev=%v", svA.String(), svB.String(), res.UpdateAvailable, revRes.UpdateAvailable)
			}
		}
	})
}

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
		}

		raw, _ := json.Marshal(m)
		return endpointBehavior{status: http.StatusOK, body: raw}, ver, state == "valid"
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

		_, pSV, pFetchErr := fetchUpdateManifest(context.Background(), client, opts.ManifestURL, opts.CurrentVersion, policy)
		if (pFetchErr == nil) != pValid {
			rt.Fatalf("fetchUpdateManifest(primary=%s) err=%v, wantValid=%v", pState, pFetchErr, pValid)
		}
		if pValid && pSV.String() != pVer {
			rt.Fatalf("fetchUpdateManifest(primary) ver=%s, want %s", pSV.String(), pVer)
		}
		_, fSV, fFetchErr := fetchUpdateManifest(context.Background(), client, opts.FallbackURL, opts.CurrentVersion, policy)
		if (fFetchErr == nil) != fValid {
			rt.Fatalf("fetchUpdateManifest(fallback=%s) err=%v, wantValid=%v", fState, fFetchErr, fValid)
		}
		if fValid && fSV.String() != fVer {
			rt.Fatalf("fetchUpdateManifest(fallback) ver=%s, want %s", fSV.String(), fVer)
		}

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

		for _, u := range []string{plan.AssetURL, plan.ChecksumsURL, plan.FallbackAssetURL, plan.FallbackChecksumsURL} {
			if u != "" && !policy.allowsURL(u) {
				rt.Fatalf("resolveUpdatePlan kept disallowed URL %q", u)
			}
		}
	})
}

func TestPropInstallSourceOSPathHelpersGOOSParity(t *testing.T) {
	segGen := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._-]{0,11}`)
	driveGen := rapid.SampledFrom([]string{"C", "D", "E", "Z"})

	rapid.Check(t, func(rt *rapid.T) {
		segs := rapid.SliceOfN(segGen, 1, 6).Draw(rt, "segs")
		goos := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "goos")
		base := segs[len(segs)-1]

		if goos != "windows" {
			p := "/" + strings.Join(segs, "/")
			dir := osDirName(p, goos)
			joined := joinOSPath(dir, base, goos)

			if dir != path.Dir(p) {
				rt.Fatalf("osDirName(%q, %q)=%q, want %q", p, goos, dir, path.Dir(p))
			}
			if joined != path.Join(dir, base) || joined != p {
				rt.Fatalf("joinOSPath(%q, %q, %q)=%q, want %q", dir, base, goos, joined, p)
			}
			if strings.Contains(dir, `\`) || strings.Contains(joined, `\`) {
				rt.Fatalf("POSIX helper emitted backslash for goos=%q: dir=%q joined=%q", goos, dir, joined)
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
		reconstructed := joinOSPath(dir, base, "windows")

		if reconstructed != canonical {
			rt.Fatalf("windows roundtrip(%q): dir=%q base=%q joined=%q, want %q", input, dir, base, reconstructed, canonical)
		}
		if strings.Contains(dir, "/") || strings.Contains(reconstructed, "/") {
			rt.Fatalf("windows helper emitted forward slash: dir=%q joined=%q", dir, reconstructed)
		}
	})
}
