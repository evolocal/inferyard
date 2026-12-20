package redaction

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func drawFoldEnrichedString(t *rapid.T, label string, minLen, maxLen int) string {
	n := rapid.IntRange(minLen, maxLen).Draw(t, label+"_len")
	special := []rune{'Ⱥ', 'ⱥ', 'İ', 'i', 'I', 'ſ', 's', 'S', 'K', 'k', 'K', '/', '\\', ':', ' ', '-', '_', '.', 'a', 'A', 'z', 'Z', '0', '9', '中'}
	var b strings.Builder
	for i := 0; i < n; i++ {
		if rapid.Bool().Draw(t, label+"_sp") {
			b.WriteRune(rapid.SampledFrom(special).Draw(t, label+"_sr"))
		} else {
			b.WriteRune(rapid.Rune().Draw(t, label+"_r"))
		}
	}
	return b.String()
}

func swapCaseFoldRune(r rune, toggle bool) rune {
	if !toggle {
		return r
	}
	if f := unicode.SimpleFold(r); f != r {
		return f
	}
	return r
}

// TestPropRedactionPathsUnicodeCaseFoldAndRootBoundary covers INF-696-redaction-01.
func TestPropRedactionPathsUnicodeCaseFoldAndRootBoundary(t *testing.T) {
	t.Run("replacePathToken_utf8_fold_and_idempotence", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			text := drawFoldEnrichedString(rt, "text", 0, 32)
			// Build a realistic non-empty home-style target (no '~' inside target itself).
			targetKind := rapid.IntRange(0, 2).Draw(rt, "target_kind")
			var target string
			switch targetKind {
			case 0:
				user := rapid.SampledFrom([]string{"Alice", "ⱥlice", "Ⱥdmin", "ſmith", "Kim", "İvan"}).Draw(rt, "win_user")
				target = `C:\Users\` + user
			case 1:
				seg := rapid.SampledFrom([]string{"root", "opt/xd", "Users/alice", "home/ⱥ"}).Draw(rt, "unix_seg")
				target = "/" + seg
			default:
				raw := strings.ReplaceAll(drawFoldEnrichedString(rt, "raw_target", 1, 10), "~", "x")
				target = raw
			}
			foldCase := rapid.Bool().Draw(rt, "fold_case")

			// Also embed case-folded boundary-aligned (and repeated) copies of target.
			var foldedTarget strings.Builder
			for _, r := range target {
				foldedTarget.WriteRune(swapCaseFoldRune(r, foldCase && rapid.Bool().Draw(rt, "flip")))
			}
			ft := foldedTarget.String()
			sepL := rapid.SampledFrom([]string{"", " ", "=", ":", `"`, "'", "\n", "Ⱥ"}).Draw(rt, "sep_l")
			sepR := rapid.SampledFrom([]string{"", " ", "/", `\`, ":", `"`, "'", "\n", "ⱥ"}).Draw(rt, "sep_r")
			repeatCount := rapid.IntRange(1, 2).Draw(rt, "repeat_count")
			padded := text + sepL + strings.Repeat(ft, repeatCount) + sepR + text

			for _, sample := range []string{text, padded} {
				out := replacePathToken(sample, target, foldCase)
				if !utf8.ValidString(out) {
					rt.Fatalf("replacePathToken produced invalid UTF-8 for text=%q target=%q fold=%v: %q", sample, target, foldCase, out)
				}
				// Idempotence on path-shaped targets (not containing '~').
				if targetKind != 2 {
					out2 := replacePathToken(out, target, foldCase)
					if out2 != out {
						rt.Fatalf("replacePathToken is not idempotent for target=%q fold=%v:\n  in  =%q\n  out1=%q\n  out2=%q", target, foldCase, sample, out, out2)
					}
				}
			}

			// Boundary-aligned standalone path token must fold to "~".
			if targetKind != 2 {
				standalone := sepL + ft + sepR
				if (sepL == "" || !isPathNameChar(sepL[len(sepL)-1])) &&
					(sepR == "" || !isPathNameChar(sepR[0])) {
					got := replacePathToken(standalone, target, foldCase)
					want := sepL + "~" + sepR
					if got != want {
						rt.Fatalf("boundary-aligned replacePathToken(%q, %q, %v) = %q, want %q", standalone, target, foldCase, got, want)
					}
				}
			}
		})
	})

	t.Run("redactLocalPathsWithHome_root_boundary_and_unicode_home", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			home := rapid.SampledFrom([]string{
				"/Users/alice",
				"/home/runner",
				`C:\Users\Alice`,
				`C:\Users\ⱥ`,
				"/opt/accounts/xd",
			}).Draw(rt, "home")
			sub := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}`).Draw(rt, "sub")
			host := rapid.StringMatching(`[a-z]{3,8}\.example\.com`).Draw(rt, "host")
			prefix := drawFoldEnrichedString(rt, "prefix", 0, 8)
			// Keep prefix separated from /root by space so boundary is deterministic.
			in := fmt.Sprintf("%s ws=/root/%s bare=/root keep1=/rootfs/%s keep2=/root-dir/%s url=https://%s/root/%s",
				prefix, sub, sub, sub, host, sub)

			out := redactLocalPathsWithHome(in, home)
			if !utf8.ValidString(out) {
				rt.Fatalf("redactLocalPathsWithHome produced invalid UTF-8: %q", out)
			}
			if !strings.Contains(out, "ws=~/"+sub) {
				rt.Fatalf("expected /root/%s redacted to ~/%s, got %q", sub, sub, out)
			}
			if !strings.Contains(out, "bare=~") {
				rt.Fatalf("expected bare /root redacted to ~, got %q", out)
			}
			if !strings.Contains(out, "keep1=/rootfs/"+sub) {
				rt.Fatalf("/rootfs/%s was unexpectedly modified in %q", sub, out)
			}
			if !strings.Contains(out, "keep2=/root-dir/"+sub) {
				rt.Fatalf("/root-dir/%s was unexpectedly modified in %q", sub, out)
			}
			if !strings.Contains(out, "url=https://"+host+"/root/"+sub) {
				rt.Fatalf("web URL /root path was unexpectedly modified in %q", out)
			}
			if out2 := redactLocalPathsWithHome(out, home); out2 != out {
				rt.Fatalf("redactLocalPathsWithHome not idempotent:\n  in =%q\n  out1=%q\n  out2=%q", in, out, out2)
			}
		})
	})
}

// TestPropRedactSensitiveTextHeadersQueriesTokensAndBenign covers INF-696-redaction-02.
func TestPropRedactSensitiveTextHeadersQueriesTokensAndBenign(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Distinct secret payloads containing digits + uppercase so API key lookaheads match too.
		secAuth := "SEC" + rapid.StringMatching(`[A-Za-z0-9_]{8,16}`).Draw(rt, "sec_auth") + "9"
		secAPIKey := "KEY" + rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "sec_apikey") + "7"
		secQuery := "QRY" + rapid.StringMatching(`[A-Za-z0-9_-]{8,16}`).Draw(rt, "sec_query") + "5"
		secURLPass := rapid.StringMatching(`[a-z]{3,6}`).Draw(rt, "u_p1") + "@" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "u_p2") + "9"
		tokTail := rapid.StringMatching(`[a-z]{4,8}`).Draw(rt, "t1") + rapid.StringMatching(`[0-9A-Z]`).Draw(rt, "t2") + rapid.StringMatching(`[a-z0-9_]{4,8}`).Draw(rt, "t3")

		authHeader := rapid.SampledFrom([]string{"Authorization", "Proxy-Authorization", "authorization", "proxy-authorization"}).Draw(rt, "auth_hdr")
		authScheme := rapid.SampledFrom([]string{"Bearer", "Basic", "Token", "ApiKey", "Negotiate", "Digest", "AWS4-HMAC-SHA256", "CustomScheme"}).Draw(rt, "auth_scheme")
		var authLine string
		switch authScheme {
		case "Digest":
			authLine = fmt.Sprintf(`%s: Digest username="u", response="%s"`, authHeader, secAuth)
		case "AWS4-HMAC-SHA256":
			authLine = fmt.Sprintf(`%s: AWS4-HMAC-SHA256 Credential=AKIA/%s, Signature=%s`, authHeader, secAuth, secAuth)
		default:
			authLine = fmt.Sprintf(`%s: %s %s`, authHeader, authScheme, secAuth)
		}

		apiHdr := rapid.SampledFrom([]string{"X-API-Key", "x-api-key", "apikey", "APIKEY"}).Draw(rt, "api_hdr")
		quotedAPI := rapid.Bool().Draw(rt, "quoted_api")
		apiLine := fmt.Sprintf("%s: %s", apiHdr, secAPIKey)
		if quotedAPI {
			apiLine = fmt.Sprintf(`%s: "%s"`, apiHdr, secAPIKey)
		}

		qParam := rapid.SampledFrom([]string{"access_token", "api_key", "token"}).Draw(rt, "q_param")
		urlLine := fmt.Sprintf("https://alice:%s@api.example.com/v1?email=a@b.com&%s=%s&max_tokens=100", secURLPass, qParam, secQuery)

		tokPrefix := rapid.SampledFrom([]string{"sk-", "hf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}).Draw(rt, "tok_prefix")
		apiToken := tokPrefix + tokTail

		// Benign lowercase-only hf_<lower_snake> identifier must NOT be redacted.
		benignHF := "hf_" + rapid.StringMatching(`[a-z]{4,8}_[a-z]{4,8}`).Draw(rt, "benign_hf")

		text := strings.Join([]string{authLine, apiLine, urlLine, apiToken, benignHF}, "\n")
		out := RedactSensitiveText(text)

		for label, secret := range map[string]string{
			"auth_secret": secAuth,
			"api_key":     secAPIKey,
			"query_token": secQuery,
			"url_pass":    secURLPass,
			"api_token":   apiToken,
		} {
			if strings.Contains(out, secret) {
				rt.Fatalf("secret %s (%q) leaked in RedactSensitiveText output:\n  in =%q\n  out=%q", label, secret, text, out)
			}
		}
		if !strings.Contains(out, "***") {
			rt.Fatalf("expected '***' replacement in %q", out)
		}
		if !strings.Contains(out, benignHF) {
			rt.Fatalf("benign lowercase identifier %q was falsely redacted in %q", benignHF, out)
		}
		if !strings.Contains(out, "email=a@b.com") {
			rt.Fatalf("non-secret query email=a@b.com was corrupted in %q", out)
		}
		if !strings.Contains(out, "max_tokens=100") {
			rt.Fatalf("non-secret query max_tokens=100 was corrupted in %q", out)
		}
		if out2 := RedactSensitiveText(out); out2 != out {
			rt.Fatalf("RedactSensitiveText is not idempotent:\n  out1=%q\n  out2=%q", out, out2)
		}
	})
}

// TestPropRedactArgvSecretsAndDeterministicSort covers INF-696-redaction-03.
func TestPropRedactArgvSecretsAndDeterministicSort(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hftFlag := rapid.SampledFrom([]string{"-hft", "-HFT", "-Hft", "-hFt"}).Draw(rt, "hft_flag")
		kFlag := rapid.SampledFrom([]string{"-k", "-K"}).Draw(rt, "k_flag")
		sepFlag := rapid.SampledFrom([]string{"--api-key", "--token", "--password", "--API-KEY"}).Draw(rt, "sep_flag")
		dashPrefix := rapid.SampledFrom([]string{"", "-", "--"}).Draw(rt, "dash_prefix")

		secHFT := "HFTVAL_" + rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "sec_hft")
		secK := "KVAL_" + rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "sec_k")
		secSep := dashPrefix + "SEPVAL_" + rapid.StringMatching(`[A-Za-z0-9]{6,12}`).Draw(rt, "sec_sep")

		argv := []string{
			"inferyard",
			hftFlag + secHFT,
			kFlag + secK,
			sepFlag, secSep,
		}
		text := fmt.Sprintf("cmd: %s%s bare1=%s %s%s bare2=%s %s %s bare3=%s",
			hftFlag, secHFT, secHFT, kFlag, secK, secK, sepFlag, secSep, secSep)

		out := RedactArgvSecrets(text, argv)
		for _, leaked := range []string{secHFT, secK, secSep, hftFlag + secHFT, kFlag + secK} {
			if strings.Contains(out, leaked) {
				rt.Fatalf("argv secret %q leaked in %q (argv=%q)", leaked, out, argv)
			}
		}

		// Verify sortSecretsLongestFirst ordering: rune count DESC, byte length DESC, lexicographical ASC,
		// and permutation invariance.
		pool := []string{
			"a", "b", "ab", "é", "éé", "中", "中文", "abc", "\xc3", "\xc3\xa9",
			"ab1", "z", "🎉", "🎉a", "xyz",
		}
		n := rapid.IntRange(2, 10).Draw(rt, "sort_n")
		base := make([]string, n)
		for i := 0; i < n; i++ {
			base[i] = rapid.SampledFrom(pool).Draw(rt, fmt.Sprintf("s_%d", i))
		}
		perm := rapid.Permutation(append([]string(nil), base...)).Draw(rt, "perm")
		sortedBase := append([]string(nil), base...)
		sortedPerm := append([]string(nil), perm...)
		sortSecretsLongestFirst(sortedBase)
		sortSecretsLongestFirst(sortedPerm)

		if !reflect.DeepEqual(sortedBase, sortedPerm) {
			rt.Fatalf("sortSecretsLongestFirst not permutation invariant: %q vs %q", sortedBase, sortedPerm)
		}
		for i := 1; i < len(sortedBase); i++ {
			prev, cur := sortedBase[i-1], sortedBase[i]
			rp, rc := utf8.RuneCountInString(prev), utf8.RuneCountInString(cur)
			if rp < rc {
				rt.Fatalf("rune order violated: %q (%d) before %q (%d)", prev, rp, cur, rc)
			}
			if rp == rc && len(prev) < len(cur) {
				rt.Fatalf("byte length tie-break violated: %q (%d) before %q (%d)", prev, len(prev), cur, len(cur))
			}
			if rp == rc && len(prev) == len(cur) && prev > cur {
				rt.Fatalf("lexicographical tie-break violated: %q before %q", prev, cur)
			}
		}
	})
}

func assertNoSecretDeep(t *rapid.T, v any, secret string) {
	t.Helper()
	if v == nil {
		return
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		if strings.Contains(rv.String(), secret) {
			t.Fatalf("secret %q leaked in string value %q", secret, rv.String())
		}
	case reflect.Ptr:
		if !rv.IsNil() {
			assertNoSecretDeep(t, rv.Elem().Interface(), secret)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			assertNoSecretDeep(t, rv.Index(i).Interface(), secret)
		}
	case reflect.Map:
		iter := rv.MapRange()
		for iter.Next() {
			assertNoSecretDeep(t, iter.Key().Interface(), secret)
			assertNoSecretDeep(t, iter.Value().Interface(), secret)
		}
	}
}

// TestPropRedactorCleanTypedContainersNonMutatingAndNaNSafe covers INF-696-redaction-04.
func TestPropRedactorCleanTypedContainersNonMutatingAndNaNSafe(t *testing.T) {
	type propNamedString string

	rapid.Check(t, func(rt *rapid.T) {
		secret := "TOPSEC_" + rapid.StringMatching(`[A-Za-z0-9]{6,10}`).Draw(rt, "secret")
		embed := rapid.Bool().Draw(rt, "embed_secret")
		injectLoc := rapid.IntRange(0, 6).Draw(rt, "inject_loc")

		maybe := func(loc int, base string) string {
			if embed && injectLoc == loc {
				return base + "-" + secret + "-tail"
			}
			return base
		}

		ptrVal := maybe(0, "ptr")
		origPtrVal := ptrVal
		namedVal := propNamedString(maybe(1, "named"))
		strSlice := []string{"ok", maybe(2, "slice")}
		grid := [][]string{{"a", maybe(3, "grid")}}
		sliceOfMaps := []map[string]string{{maybe(4, "mk"): maybe(4, "mv")}}
		mapOfSlices := map[string][]string{maybe(5, "ms_k"): {"clean", maybe(5, "ms_v")}}
		anyMap := map[string]any{
			"nan":         math.NaN(),
			"pos_inf":     math.Inf(1),
			"neg_inf":     math.Inf(-1),
			"named":       namedVal,
			"ptr":         &ptrVal,
			"slice":       strSlice,
			"grid":        grid,
			"slice_maps":  sliceOfMaps,
			"map_slices":  mapOfSlices,
			maybe(6, "k"): maybe(6, "leaf"),
		}

		// Snapshot original keys/values for non-mutation checks.
		origSliceItem := strSlice[1]
		origGridItem := grid[0][1]
		origMapKey := maybe(4, "mk")
		origMapVal := sliceOfMaps[0][origMapKey]

		rClean := NewRedactor(secret)
		cleaned := rClean.Clean(anyMap)
		assertNoSecretDeep(rt, cleaned, secret)

		// Original pointed-to string, slices, and maps must never be mutated in place.
		if ptrVal != origPtrVal {
			rt.Fatalf("Clean mutated *string in place: got %q want %q", ptrVal, origPtrVal)
		}
		if strSlice[1] != origSliceItem || grid[0][1] != origGridItem {
			rt.Fatalf("Clean mutated original slices in place")
		}
		if got, exists := sliceOfMaps[0][origMapKey]; !exists || got != origMapVal {
			rt.Fatalf("Clean mutated original map in place")
		}

		// ContainsSecret must agree with embed and never false-positive on math.NaN() / ±Inf.
		rCheck := NewRedactor(secret)
		has := rCheck.ContainsSecret(anyMap)
		if has != embed {
			rt.Fatalf("ContainsSecret = %v, want %v (injectLoc=%d, secret=%q)", has, embed, injectLoc, secret)
		}
		if rCheck.Changed() != embed {
			rt.Fatalf("Redactor.Changed() = %v, want %v", rCheck.Changed(), embed)
		}
	})
}
