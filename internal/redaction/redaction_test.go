package redaction

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestRedactSensitiveText(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"empty", "", ""},
		{
			"flags_and_api_keys",
			"invalid choice: '--token=secret123' hf_abcdef123456 ghp_1234567890ab Basic dXNlcjpwYXNz",
			"invalid choice: '--token=***' *** *** Basic ***",
		},
		{
			"lookbehind_avoids_suffix",
			"--top-k 40 --some-flag-k foo foo-k bar 密钥-k visible -k plainsecret99",
			"--top-k 40 --some-flag-k foo foo-k bar 密钥-k visible -k ***",
		},
		{
			"quoted_values",
			`--password "alpha bravo" --api-key='single word' -HFT "hf val" --secret=""`,
			`--password *** --api-key=*** -HFT *** --secret=***`,
		},
		{
			"url_credentials",
			"rejected https://alice:hunter2@127.0.0.1:8080/v1 and http+unix://u@sock",
			"rejected https://***@127.0.0.1:8080/v1 and http+unix://***@sock",
		},
		{
			"auth_headers",
			"Authorization: Bearer tok_abc123, authorization:Basic dXNlcjpwYXNz; Authorization: rawtok",
			"Authorization: Bearer ***, authorization:Basic ***; Authorization: ***",
		},
		{
			"key_prefixes_and_lengths",
			"sk-1234567 sk-12345678 hf_1234567 hf_12345678 gho_12345678 ghu_12345678 ghs_12345678 ghr_12345678 xsk-12345678",
			"sk-1234567 *** hf_1234567 *** *** *** *** *** xsk-12345678",
		},
		{
			"auth_header_extended_schemes_and_raw",
			`Authorization: Token mysecret123; Authorization: ApiKey mykey123; Authorization: Negotiate YII12345; Authorization: Digest username="alice", response="deadbeef"; Authorization: AWS4-HMAC-SHA256 Credential=AKIA/1, SignedHeaders=host, Signature=deadbeef; Authorization: CustomScheme sec456, next=ok; Proxy-Authorization: Token proxysec`,
			`Authorization: Token ***; Authorization: ApiKey ***; Authorization: Negotiate ***; Authorization: Digest ***; Authorization: AWS4-HMAC-SHA256 ***; Authorization: ***, next=ok; Proxy-Authorization: Token ***`,
		},
		{
			"non_auth_headers_and_query_secrets",
			`X-API-Key: sec_key_123, x-api-key: 'quoted secret'; apikey: pk-test-123 https://api.example.com/v1?access_token=sec123&ok=1 https://api.example.com/v1?a=1&api_key=sec456#frag https://api.example.com/v1?token=sec789, https://api.example.com/v1?max_tokens=100`,
			`X-API-Key: ***, x-api-key: ***; apikey: *** https://api.example.com/v1?access_token=***&ok=1 https://api.example.com/v1?a=1&api_key=***#frag https://api.example.com/v1?token=***, https://api.example.com/v1?max_tokens=100`,
		},
		{
			"url_password_with_at_and_underscore_token_boundaries",
			`https://alice:p@ss@word@127.0.0.1:8080/v1?email=a@b.com github_pat_11ABCDEF0_xyz12345 MY_sk-12345678 MY_hf_12345678 hf_12345678_extra ghp_12345678_extra foo_github_pat_12345678_90abcdef hf_mirror_mode`,
			`https://***@127.0.0.1:8080/v1?email=a@b.com *** MY_*** MY_*** *** *** foo_*** hf_mirror_mode`,
		},
		{
			"quoted_auth_schemes",
			`Authorization: Bearer "supersecret_bearer_99"; Authorization: Token 'supersecret_tok_99'; Authorization: ApiKey "supersecret_apikey_99"; Proxy-Authorization: Basic "dXNlcjpwYXNz"`,
			`Authorization: Bearer ***; Authorization: Token ***; Authorization: ApiKey ***; Proxy-Authorization: Basic ***`,
		},
		{
			"json_escaped_flag_and_headers",
			`{"cmd":"--api-key=\"supersecret_flag_99\"","a":"Authorization: Bearer \"supersecret_jsonbearer_99\"","b":"X-API-Key: \"supersecret_jsonxapi_99\"","c":"Authorization: \"supersecret_jsonraw_99\""}`,
			`{"cmd":"--api-key=***","a":"Authorization: Bearer ***","b":"X-API-Key: ***","c":"Authorization: ***"}`,
		},
		{
			"json_object_and_dict_secret_headers",
			`{"X-API-Key": "supersecret_objxapi_99", "Authorization": "Token supersecret_objtok_99", "Proxy-Authorization": "Bearer supersecret_proxy_99"} {'apikey': 'supersecret_dict_99'} {"nested":"{\"X-API-Key\": \"supersecret_nested_99\"}"}`,
			`{"X-API-Key": "***", "Authorization": "***", "Proxy-Authorization": "***"} {'apikey': '***'} {"nested":"{\"X-API-Key\": \"***\"}"}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactSensitiveText(tc.in); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRedactBoundaryAndLinearTimeEdgeCases(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{
			"adjacent_quoted_flags",
			`--token="abc"--password='def'-k="ghi"`,
			`--token=***--password=***-k=***`,
		},
		{
			"unicode_word_lookbehind_blocks_flag_and_apikey_and_auth",
			`密钥--token=keep 密钥X-API-Key: keep 密钥Authorization: Token keep 密钥Authorization: rawkeep 密钥Bearer keep foo-X-API-Key: keep _apikey: keep`,
			`密钥--token=keep 密钥X-API-Key: keep 密钥Authorization: Token keep 密钥Authorization: rawkeep 密钥Bearer keep foo-X-API-Key: keep _apikey: keep`,
		},
		{
			"non_word_delimiters_allow_redaction",
			`foo=--token=sec1 X-API-Key:"sec2"apikey:'sec3' foo-Authorization: rawsec;Authorization: Bearer tok1 Authorization: rawtok2`,
			`foo=--token=*** X-API-Key:***apikey:*** foo-Authorization: ***;Authorization: Bearer *** Authorization: ***`,
		},
		{
			"auth_fallback_unclosed_quote_and_empty_value",
			`Authorization: "unclosed` + "\n" + `Authorization: , next=ok; Authorization: Bearer`,
			`Authorization: "unclosed` + "\n" + `Authorization: , next=ok; Authorization: ***`,
		},
		{
			"hf_and_gh_suffix_digit_upper_positions",
			"hf_lowercaseonly hf_1abcdefg hf_a1bcdefg hf_ab1cdefg hf_abc1defg hf_abcd1efg hf_abcde1fg hf_abcdef1g hf_abcdefg1 hf_abcdefghA hf_foo_bar_sk-12345678 hf_12345678-sk-87654321",
			"hf_lowercaseonly *** *** *** *** *** *** *** *** *** hf_foo_bar_*** ***-***",
		},
		{
			"token_alnum_boundaries",
			"1hf_12345678 ahf_12345678 _hf_12345678 密钥sk-12345678 !ghp_12345678!gho_87654321",
			"1hf_12345678 ahf_12345678 _*** 密钥*** !***!***",
		},
		{
			"unicode_mc_allows_boundary_while_zwj_zwnj_block",
			"त्रुटिBearer secret1 त्रुटि--token=secret2 \u200CBearer keep1 \u200D--token=keep2",
			"त्रुटिBearer *** त्रुटि--token=*** \u200CBearer keep1 \u200D--token=keep2",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactSensitiveText(tc.in); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	// Adversarial inputs that would trigger catastrophic backtracking or O(n^2) scanning.
	adversarial := strings.Repeat("a-k=", 10000) +
		" " + strings.Repeat("Authorization: Bearer x ", 5000) +
		" " + strings.Repeat("hf_aaaaaaaa", 5000) +
		" " + strings.Repeat("https://u@", 5000) +
		" --token=final_secret"
	got := RedactSensitiveText(adversarial)
	if strings.Contains(got, "final_secret") || !strings.HasSuffix(got, " --token=***") {
		t.Fatalf("adversarial input failed redaction (len=%d)", len(got))
	}
}

func TestSanitizeTextAndBytes(t *testing.T) {
	raw := "\x1b[31merr\x1b[0m\r\nline\x00\x0b\x7f\u0085\t2\rline 3"
	if got := SanitizeText(raw, 512, false); got != "err\nline\t2\nline 3" {
		t.Fatalf("multiline mismatch: %q", got)
	}
	if got := SanitizeText(raw, 9, true); got != "err line " {
		t.Fatalf("singleline mismatch: %q", got)
	}

	// Redact credentials before truncation.
	long := strings.Repeat("a", 505) + " https://user:pass123@hub.local:8080 --api-key=mysecret999 Bearer sk-abcdefgh1234"
	single := SanitizeText(long, 535, true)
	for _, leaked := range []string{"pass123", "mysecret999", "sk-abcdefgh1234"} {
		if strings.Contains(single, leaked) {
			t.Fatalf("leaked %q in %q", leaked, single)
		}
	}
	if !strings.Contains(single, "https://***@hub.local:8080") {
		t.Fatalf("expected redacted url in %q", single)
	}

	// Rune-based head/tail truncation and default limit <= 0.
	if got := SanitizeText("你好世界和平", 4, true); got != "你好世界" {
		t.Fatalf("head rune mismatch: %q", got)
	}
	if got := SanitizeText("  你好世界和平  ", 4, false); got != "世界和平" {
		t.Fatalf("tail rune mismatch: %q", got)
	}
	if got := SanitizeText(strings.Repeat("x", 600), 0, false); len(got) != 512 {
		t.Fatalf("default limit = %d, want 512", len(got))
	}

	// Invalid UTF-8 maximal subpart replacement.
	bad := []byte{'A', 0xff, 0xfe, 'B', 0xe2, 0x82, 'C', 0xf0, 0x9f, 0x98, 'D', 0xed, 0xa0, 0x80, 'E'}
	wantBad := "A\ufffd\ufffdB\ufffdC\ufffdD\ufffd\ufffd\ufffdE"
	if got := SanitizeBytes(bad, 512, false); got != wantBad {
		t.Fatalf("SanitizeBytes got %q, want %q", got, wantBad)
	}
	if SanitizeBytes(nil, 512, false) != "" {
		t.Fatal("SanitizeBytes(nil) must be empty")
	}
}

func TestRedactArgvSecrets(t *testing.T) {
	got := RedactArgvSecrets(
		"err: -kExampleValue42== -k=ExplicitEq88== --top-k 40 --password alpha bravo -hftTokenPad99== -HFTUpperSecret99 -KUpperKey88 bare=UpperSecret99 bare2=TokenPad99== --api-key -dashsecret55 --token --double-dash-secret",
		[]string{
			"-kExampleValue42==", "-k=ExplicitEq88==", "--top-k", "40", "--password", "alpha bravo",
			"-hftTokenPad99==", "-HFTUpperSecret99", "-KUpperKey88", "--api-key", "-dashsecret55", "--token", "--double-dash-secret",
		},
	)
	want := "err: -k*** -k=*** --top-k 40 --password *** -hft*** -HFT*** -K*** bare=*** bare2=*** --api-key *** --token ***"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if RedactArgvSecrets("", []string{"-kSecret"}) != "" {
		t.Fatal("empty text must return empty")
	}
}

func TestRedactor(t *testing.T) {
	r := NewRedactor("", "éé", "secret", "secret-long", "secret", "abc")
	wantSecrets := []string{"secret-long", "secret", "abc", "éé"}
	if got := r.Secrets(); !reflect.DeepEqual(got, wantSecrets) {
		t.Fatalf("Secrets() = %v, want %v", got, wantSecrets)
	}
	copied := r.Secrets()
	copied[0] = "mutated"
	if r.Secrets()[0] != "secret-long" {
		t.Fatal("Secrets() aliased internal slice")
	}
	if r.Changed() {
		t.Fatal("fresh redactor must not be Changed")
	}
	if got := r.Text("use secret-long and secret and abc"); got != "use [REDACTED] and [REDACTED] and [REDACTED]" || !r.Changed() {
		t.Fatalf("Text() = %q, changed=%v", got, r.Changed())
	}

	r2 := NewRedactor("tok123")
	input := map[string]any{
		"hdr-tok123": []any{"val-tok123", 42, true, nil, []string{"tok123-item"}},
		"nested":     map[string]string{"k-tok123": "v-tok123"},
		"rows":       []map[string]any{{"a": "tok123"}},
	}
	cleaned := r2.Clean(input).(map[string]any)
	if _, exists := cleaned["hdr-tok123"]; exists {
		t.Fatal("map key not redacted")
	}
	if _, exists := input["hdr-tok123"]; !exists {
		t.Fatal("Clean mutated original map")
	}
	if cleaned["hdr-[REDACTED]"].([]any)[0] != "val-[REDACTED]" ||
		cleaned["hdr-[REDACTED]"].([]any)[4].([]string)[0] != "[REDACTED]-item" ||
		cleaned["nested"].(map[string]string)["k-[REDACTED]"] != "v-[REDACTED]" ||
		cleaned["rows"].([]map[string]any)[0]["a"] != "[REDACTED]" {
		t.Fatalf("unexpected Clean output: %#v", cleaned)
	}

	r3 := NewRedactor("mysecret")
	if r3.ContainsSecret(map[string]any{"clean": []any{"ok", 1, nil}}) || r3.Changed() {
		t.Fatal("false positive ContainsSecret")
	}
	if !r3.ContainsSecret(map[string]any{"key-mysecret": 1}) || !r3.Changed() {
		t.Fatal("ContainsSecret missed map key or failed to mark Changed")
	}

	var nilR *Redactor
	if nilR.Text("x") != "x" || nilR.Clean("x") != "x" || nilR.ContainsSecret("x") || nilR.Changed() || nilR.Secrets() != nil {
		t.Fatal("nil Redactor failed safety check")
	}
	if nilR.Stream().Feed("x", true) != "x" || nilR.Stream().Changed() {
		t.Fatal("nil StreamRedactor failed safety check")
	}

	emptyR := NewRedactor()
	if emptyR.HasSecrets() {
		t.Fatal("empty Redactor must report HasSecrets() == false")
	}
	if !r.HasSecrets() {
		t.Fatal("non-empty Redactor must report HasSecrets() == true")
	}
	sample := map[string]any{"k": "v", "nested": []any{"a", int64(1)}}
	allocs := testing.AllocsPerRun(100, func() {
		out := emptyR.Clean(sample)
		if out == nil {
			t.Fatal("unexpected nil")
		}
	})
	if allocs != 0 {
		t.Fatalf("empty Redactor.Clean allocated %.1f allocs/op, want 0", allocs)
	}

	// Additional container types, NaN safety in ContainsSecret, and equal-rune byte-length ordering.
	type namedStr string
	ptrSecret := "val-mysecret"
	complexIn := map[string]any{
		"slice_map":  []map[string]string{{"k-mysecret": "v-mysecret"}},
		"map_slice":  map[string][]string{"args": {"--ok", "mysecret"}},
		"nested_2d":  [][]string{{"x-mysecret"}},
		"named_str":  namedStr("n-mysecret"),
		"ptr_str":    &ptrSecret,
		"map_nested": map[string]map[string]any{"h": {"a": "mysecret"}},
	}
	r4 := NewRedactor("mysecret")
	complexOut := r4.Clean(complexIn).(map[string]any)
	if complexOut["slice_map"].([]map[string]string)[0]["k-[REDACTED]"] != "v-[REDACTED]" ||
		complexOut["map_slice"].(map[string][]string)["args"][1] != "[REDACTED]" ||
		complexOut["nested_2d"].([][]string)[0][0] != "x-[REDACTED]" ||
		complexOut["named_str"].(namedStr) != "n-[REDACTED]" ||
		*complexOut["ptr_str"].(*string) != "val-[REDACTED]" ||
		complexOut["map_nested"].(map[string]map[string]any)["h"]["a"] != "[REDACTED]" {
		t.Fatalf("unexpected cleaned complex container: %#v", complexOut)
	}
	if ptrSecret != "val-mysecret" {
		t.Fatal("Clean mutated original *string target")
	}

	rNaN := NewRedactor("mysecret")
	if rNaN.ContainsSecret(map[string]any{"score": math.NaN()}) || rNaN.Changed() {
		t.Fatal("ContainsSecret false positive on math.NaN()")
	}

	rTie := NewRedactor("\xc3", "\xc3\xa9")
	if got := rTie.Secrets(); !reflect.DeepEqual(got, []string{"\xc3\xa9", "\xc3"}) {
		t.Fatalf("equal-rune byte-length ordering mismatch: %q", got)
	}
}

func TestStreamRedactorChunkingAndEdgeCases(t *testing.T) {
	// Raw 1/2/3/5-byte chunking including multi-byte UTF-8 secret split mid-rune.
	secret := "密钥-secret-7f39"
	full := "前导 " + secret + " 尾部"
	for _, step := range []int{1, 2, 3, 5} {
		r := NewRedactor(secret)
		sr := r.Stream()
		var out strings.Builder
		for i := 0; i < len(full); i += step {
			out.WriteString(sr.Feed(full[i:min(i+step, len(full))], false))
		}
		out.WriteString(sr.Feed("", true))
		if out.String() != "前导 [REDACTED] 尾部" || !sr.Changed() || !r.Changed() {
			t.Fatalf("step=%d got %q changed=(%v,%v)", step, out.String(), sr.Changed(), r.Changed())
		}
	}

	// Partial prefix rollback mid-stream and on final=true.
	r := NewRedactor("abcdef")
	sr := r.Stream()
	if got := sr.Feed("hi abc", false); got != "hi " {
		t.Fatalf("chunk1 = %q", got)
	}
	if got := sr.Feed("xyz ab", false); got != "abcxyz " {
		t.Fatalf("chunk2 = %q", got)
	}
	if got := sr.Feed("", true); got != "ab" || sr.Changed() || r.Changed() {
		t.Fatalf("final = %q changed=(%v,%v)", got, sr.Changed(), r.Changed())
	}

	// Overlapping secrets: rollback to inner match vs shorter complete match.
	r2 := NewRedactor("abcdef", "bcd")
	sr2 := r2.Stream()
	if got := sr2.Feed("abc", false) + sr2.Feed("dx", false) + sr2.Feed("", true); got != "a[REDACTED]x" {
		t.Fatalf("overlap rollback = %q", got)
	}
	r3 := NewRedactor("abcdef", "abc")
	sr3 := r3.Stream()
	if got := sr3.Feed("abc", false) + sr3.Feed("def", true); got != "[REDACTED]" {
		t.Fatalf("prefix overlap long match = %q, want [REDACTED]", got)
	}
	sr3Short := r3.Stream()
	if got := sr3Short.Feed("abc", false) + sr3Short.Feed("xyz", true); got != "[REDACTED]xyz" {
		t.Fatalf("prefix overlap short match = %q, want [REDACTED]xyz", got)
	}
	sr3Final := r3.Stream()
	if got := sr3Final.Feed("abc", false) + sr3Final.Feed("", true); got != "[REDACTED]" {
		t.Fatalf("prefix overlap final flush = %q, want [REDACTED]", got)
	}
}

func TestStreamRedactorPrefixOverlapSplitsMatchBatch(t *testing.T) {
	cases := []struct {
		name    string
		secrets []string
		inputs  []string
	}{
		{
			name:    "api_key_prefix_overlap",
			secrets: []string{"sk-1234567890abcdef", "sk-1234"},
			inputs: []string{
				"header=sk-1234567890abcdef tail",
				"header=sk-123456XYZ tail",
				"header=sk-1234 tail",
				"hdr sk-123456sk-1234567890abcdef!",
				"sk-1234567890abcdef",
				"sk-1234",
			},
		},
		{
			name:    "three_level_prefix_chain",
			secrets: []string{"ab", "abcd", "abcdef"},
			inputs: []string{
				"xabcdefy",
				"xabcdXy",
				"xabcXy",
				"xabXy",
				"xabcababcdef",
			},
		},
		{
			name:    "utf8_prefix_overlap",
			secrets: []string{"密钥-secret-7f39", "密钥-sec"},
			inputs: []string{
				"前导 密钥-secret-7f39 尾部",
				"前导 密钥-secX 尾部",
				"密钥-secret-7f39密钥-sec",
			},
		},
		{
			name:    "single_byte_and_repeated_prefix",
			secrets: []string{"a", "abcd", "aaab", "aaa"},
			inputs: []string{
				"xabcdy",
				"xabXy",
				"aaabaaab",
				"xaaay",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRedactor(tc.secrets...)
			for _, input := range tc.inputs {
				want := r.Text(input)

				// Every 2-way split index across the full input.
				for split := 0; split <= len(input); split++ {
					sr := r.Stream()
					got := sr.Feed(input[:split], false) + sr.Feed(input[split:], true)
					if got != want {
						t.Fatalf("input=%q split=%d: got %q, want %q", input, split, got, want)
					}
				}

				// Byte-by-byte and multi-byte chunking with separate final flush.
				for _, step := range []int{1, 2, 3, 5} {
					sr := r.Stream()
					var b strings.Builder
					for i := 0; i < len(input); i += step {
						b.WriteString(sr.Feed(input[i:min(i+step, len(input))], false))
					}
					b.WriteString(sr.Feed("", true))
					if got := b.String(); got != want {
						t.Fatalf("input=%q step=%d: got %q, want %q", input, step, got, want)
					}
				}
			}
		})
	}
}
