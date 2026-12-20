package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/supervisor/proctree"
)

// INF-696-supervisor-01: supervisor_env_key_safety_and_command_credential_rejection
func TestPropSupervisorEnvKeySafetyAndCommandCredentialRejection(t *testing.T) {
	secretFlagList := make([]string, 0, len(forbiddenSecretFlags))
	for f := range forbiddenSecretFlags {
		secretFlagList = append(secretFlagList, f)
	}
	credPrefixes := append([]string{}, forbiddenCredentialPrefixes...)
	delims := []string{"", "=", `"`, "'", ",", ";", " ", "\t"}
	headerNames := []string{"Authorization", "Proxy-Authorization", "X-API-Key", "apikey", "AUTHORIZATION", "x-api-key"}
	blockedEnvKeys := []string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "OPENAI_API_KEY", "HF_TOKEN", "MY_SECRET"}

	rapid.Check(t, func(rt *rapid.T) {
		// 1. isSafeEnvKeyValue and SanitizeProcessEnv must reject '=' or '\x00' in keys and '\x00' in values.
		badKey := rapid.SampledFrom([]string{
			"",
			"FOO=BAR",
			"A=LD_PRELOAD=/evil.so",
			"LD_PRELOAD=/evil.so",
			"KEY\x00NAME",
			"=LEADING",
			"TRAILING=",
		}).Draw(rt, "badKey")
		safeKey := rapid.StringMatching(`[A-Z]{2,5}_[A-Z]{2,5}`).Filter(func(k string) bool {
			return !proctree.IsBlockedEnv(k, "safeval")
		}).Draw(rt, "safeKey")
		badVal := "val\x00tail"

		if isSafeEnvKeyValue(badKey, "ok") {
			rt.Fatalf("isSafeEnvKeyValue(%q, \"ok\") = true, want false", badKey)
		}
		if isSafeEnvKeyValue(safeKey, badVal) {
			rt.Fatalf("isSafeEnvKeyValue(%q, NUL-val) = true, want false", safeKey)
		}
		if !isSafeEnvKeyValue(safeKey, "ok-value") {
			rt.Fatalf("isSafeEnvKeyValue(%q, \"ok-value\") = false, want true", safeKey)
		}

		overrides := map[string]string{
			badKey:               "injected",
			safeKey:              "safe-override",
			"NUL_VAL_KEY":        badVal,
			"LD_PRELOAD":         "/evil.so",
			"OPENAI_API_KEY":     "sk-123456",
			"INJECTED=LD_PRELOAD": "/evil2.so",
		}
		sanitized := SanitizeProcessEnv(EnvOptions{
			Base:               []string{"PATH=/usr/bin", "SAFE_BASE=1", "BAD\x00BASE=1", "MY_TOKEN=secret"},
			Overrides:          overrides,
			ExtraPairs:         []string{"EXTRA_SAFE=2", "EXTRA_NUL=a\x00b", "DYLD_INSERT_LIBRARIES=/x.dylib"},
			SkipLongTmpRewrite: true,
		})
		sawSafe := false
		for _, entry := range sanitized {
			k, v, ok := strings.Cut(entry, "=")
			if !ok || k == "" || strings.ContainsRune(k, '=') || strings.ContainsRune(k, 0) || strings.ContainsRune(v, 0) {
				rt.Fatalf("SanitizeProcessEnv emitted unsafe entry %q", entry)
			}
			if proctree.IsBlockedEnv(k, v) {
				rt.Fatalf("SanitizeProcessEnv leaked blocked env %q", entry)
			}
			if k == "INJECTED" || k == "NUL_VAL_KEY" || k == "EXTRA_NUL" || strings.Contains(v, "injected") {
				rt.Fatalf("SanitizeProcessEnv leaked unsafe override entry %q", entry)
			}
			if k == safeKey && v == "safe-override" {
				sawSafe = true
			}
		}
		if !sawSafe {
			rt.Fatalf("SanitizeProcessEnv dropped safe override %q", safeKey)
		}

		// 2. ValidateCommandCredentials rejects every credential-bearing cmd/arg vector.
		vectorKind := rapid.SampledFrom([]string{
			"secret_flag_sep",
			"secret_flag_eq",
			"attached_hft",
			"attached_k",
			"token_in_arg",
			"token_in_cmd",
			"header_in_arg",
			"header_in_cmd",
			"env_flag_eq",
			"env_flag_sep",
			"url_userinfo_arg",
			"url_userinfo_cmd",
		}).Draw(rt, "vectorKind")

		cmd := "/usr/local/bin/llama-server"
		args := []string{"--host", "127.0.0.1", "--port", "8080"}
		suffix := rapid.StringMatching(`[A-Za-z0-9]{4,12}`).Draw(rt, "tokSuffix")

		switch vectorKind {
		case "secret_flag_sep":
			fl := rapid.SampledFrom(secretFlagList).Draw(rt, "fl")
			if rapid.Bool().Draw(rt, "upperFl") {
				fl = strings.ToUpper(fl)
			}
			args = append(args, fl, "val-"+suffix)
		case "secret_flag_eq":
			fl := rapid.SampledFrom(secretFlagList).Draw(rt, "flEq")
			args = append(args, fl+"=val-"+suffix)
		case "attached_hft":
			prefix := rapid.SampledFrom([]string{"-hft", "-HFT", "-Hft"}).Draw(rt, "hftPre")
			args = append(args, prefix+suffix)
		case "attached_k":
			prefix := rapid.SampledFrom([]string{"-k", "-K"}).Draw(rt, "kPre")
			args = append(args, prefix+suffix)
		case "token_in_arg":
			pref := rapid.SampledFrom(credPrefixes).Draw(rt, "credPref")
			if rapid.Bool().Draw(rt, "upperPref") {
				pref = strings.ToUpper(pref)
			}
			d := rapid.SampledFrom(delims).Draw(rt, "delim")
			tok := pref + suffix
			if d != "" {
				args = append(args, "--opt"+d+tok+d)
			} else {
				args = append(args, tok)
			}
		case "token_in_cmd":
			pref := rapid.SampledFrom(credPrefixes).Draw(rt, "cmdPref")
			cmd = "/bin/run=" + pref + suffix
		case "header_in_arg":
			hdr := rapid.SampledFrom(headerNames).Draw(rt, "hdr")
			args = append(args, "-H", hdr+": Bearer "+suffix)
		case "header_in_cmd":
			hdr := rapid.SampledFrom(headerNames).Draw(rt, "cmdHdr")
			cmd = hdr + ": " + suffix
		case "env_flag_eq":
			flag := rapid.SampledFrom([]string{"--env", "-e", "--ENV", "-E"}).Draw(rt, "eFlag")
			bk := rapid.SampledFrom(blockedEnvKeys).Draw(rt, "bkEq")
			args = append(args, flag+"="+bk+"=secret-"+suffix)
		case "env_flag_sep":
			flag := rapid.SampledFrom([]string{"--env", "-e"}).Draw(rt, "eFlagSep")
			bk := rapid.SampledFrom(blockedEnvKeys).Draw(rt, "bkSep")
			args = append(args, flag, bk+"=secret-"+suffix)
		case "url_userinfo_arg":
			args = append(args, "--proxy", "https://alice:"+suffix+"@proxy.example:8443")
		case "url_userinfo_cmd":
			cmd = "http://user:" + suffix + "@127.0.0.1:8080/run"
		}

		err := ValidateCommandCredentials(cmd, args)
		if !errors.Is(err, ErrCredentialArgumentForbidden) {
			rt.Fatalf("ValidateCommandCredentials(%q, %v) [%s] = %v, want ErrCredentialArgumentForbidden", cmd, args, vectorKind, err)
		}

		// 3. Clean server commands & paths with benign substrings (e.g. /cache/hf_models/) must pass.
		cleanDir := rapid.StringMatching(`[a-z0-9_-]{2,8}`).Draw(rt, "cleanDir")
		cleanCmd := "/cache/hf_models/" + cleanDir + "/llama-server"
		cleanArgs := []string{
			"--model", "/cache/hf_models/" + cleanDir + "/qwen-sk-test.gguf",
			"--keep-alive", "30",
			"--kv-cache", "q8_0",
			"--host", "127.0.0.1",
			"--port", fmt.Sprintf("%d", rapid.IntRange(1024, 65000).Draw(rt, "port")),
			"--env", "OMP_NUM_THREADS=4",
		}
		if err := ValidateCommandCredentials(cleanCmd, cleanArgs); err != nil {
			rt.Fatalf("ValidateCommandCredentials rejected clean command (%q, %v): %v", cleanCmd, cleanArgs, err)
		}
	})
}

// INF-696-supervisor-02: supervisor_health_probe_fails_closed_on_truncated_and_invalid_fields
func TestPropSupervisorHealthProbeFailsClosedOnTruncatedAndInvalidFields(t *testing.T) {
	var (
		mu       sync.Mutex
		respBody []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body := append([]byte(nil), respBody...)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	boolishPool := []any{nil, true, false, 0, 1, "true", "false", map[string]any{}, []any{}}
	emptyFailureItems := []any{nil, "", "   ", map[string]any{}}

	rapid.Check(t, func(rt *rapid.T) {
		// (a) InspectHealthPayload fails closed on non-bool/null/true preload_in_progress or non-bool/null/false model_ready.
		hasPIP := rapid.Bool().Draw(rt, "hasPIP")
		hasMR := rapid.Bool().Draw(rt, "hasMR")
		hasPF := rapid.Bool().Draw(rt, "hasPF")
		if !hasPIP && !hasMR && !hasPF {
			hasPIP = true
		}

		obj := map[string]any{"loaded_model": "demo-model"}
		pipBlocks := false
		if hasPIP {
			v := rapid.SampledFrom(boolishPool).Draw(rt, "pipVal")
			obj["preload_in_progress"] = v
			b, isBool := v.(bool)
			pipBlocks = !isBool || b
		}
		mrBlocks := false
		if hasMR {
			v := rapid.SampledFrom(boolishPool).Draw(rt, "mrVal")
			obj["model_ready"] = v
			b, isBool := v.(bool)
			mrBlocks = !isBool || !b
		}
		pfHasErr := false
		if hasPF {
			pfKind := rapid.SampledFrom([]string{"zero", "false", "null", "empty_slice", "nonempty_err"}).Draw(rt, "pfKind")
			switch pfKind {
			case "zero":
				obj["preload_failures"] = 0
			case "false":
				obj["preload_failures"] = false
			case "null":
				obj["preload_failures"] = nil
			case "empty_slice":
				n := rapid.IntRange(0, 4).Draw(rt, "emptySliceLen")
				sl := make([]any, n)
				for i := 0; i < n; i++ {
					sl[i] = rapid.SampledFrom(emptyFailureItems).Draw(rt, fmt.Sprintf("empItem_%d", i))
				}
				obj["preload_failures"] = sl
			case "nonempty_err":
				obj["preload_failures"] = []any{map[string]any{"model": "m1", "error": "out of memory"}}
				pfHasErr = true
			}
		}

		rawObj, err := json.Marshal(obj)
		if err != nil {
			rt.Fatalf("json.Marshal: %v", err)
		}
		handled, ready, _, preloadErr := InspectHealthPayload(rawObj)
		if !handled {
			rt.Fatalf("InspectHealthPayload(%s) handled=false, want true", rawObj)
		}
		switch {
		case pfHasErr:
			if ready || preloadErr == "" {
				rt.Fatalf("preload_failures non-empty (%s): got ready=%v err=%q", rawObj, ready, preloadErr)
			}
		case pipBlocks || mrBlocks:
			if ready || preloadErr != "" {
				rt.Fatalf("blocking fields (%s): got ready=%v err=%q, want false/empty", rawObj, ready, preloadErr)
			}
		default:
			if !ready || preloadErr != "" {
				rt.Fatalf("ready payload (%s): got ready=%v err=%q, want true/empty", rawObj, ready, preloadErr)
			}
		}

		// (b) FormatPreloadFailures returns "" for 0 and slices of only null/empty-string/empty-map items.
		if got := FormatPreloadFailures(json.RawMessage("0"), 200); got != "" {
			rt.Fatalf("FormatPreloadFailures(0)=%q, want empty", got)
		}
		nEmpty := rapid.IntRange(0, 6).Draw(rt, "nEmpty")
		emptySl := make([]any, nEmpty)
		for i := 0; i < nEmpty; i++ {
			emptySl[i] = rapid.SampledFrom(emptyFailureItems).Draw(rt, fmt.Sprintf("fItem_%d", i))
		}
		if got := formatPreloadFailureSlice(emptySl, 200); got != "" {
			rt.Fatalf("formatPreloadFailureSlice(%+v)=%q, want empty", emptySl, got)
		}
		rawEmptySl, _ := json.Marshal(emptySl)
		if got := FormatPreloadFailures(rawEmptySl, 200); got != "" {
			rt.Fatalf("FormatPreloadFailures(%s)=%q, want empty", rawEmptySl, got)
		}

		// (c) ProbeHealth fails closed on oversized (>maxProbeBodyBytes) JSON or error-indicator bodies,
		// while accepting oversized plain healthy text.
		extraBytes := rapid.IntRange(1, 2048).Draw(rt, "extraBytes")
		bodyKind := rapid.SampledFrom([]string{
			"oversized_json_obj", "oversized_json_arr", "oversized_indicator_text", "oversized_plain_ok",
		}).Draw(rt, "bodyKind")

		var body []byte
		wantReady := false
		switch bodyKind {
		case "oversized_json_obj":
			pad := strings.Repeat("x", maxProbeBodyBytes+extraBytes)
			body = []byte(`{"status":"ok","pad":"` + pad + `"}`)
		case "oversized_json_arr":
			pad := strings.Repeat("a", maxProbeBodyBytes+extraBytes)
			body = []byte(`["ok","` + pad + `"]`)
		case "oversized_indicator_text":
			ind := rapid.SampledFrom([]string{"error", "preload_failures", "preload_in_progress", "model_ready"}).Draw(rt, "ind")
			pad := strings.Repeat("z", maxProbeBodyBytes+extraBytes)
			body = []byte("status: " + ind + " " + pad)
		case "oversized_plain_ok":
			body = []byte("healthy " + strings.Repeat("y", maxProbeBodyBytes+extraBytes))
			wantReady = true
		}

		mu.Lock()
		respBody = body
		mu.Unlock()

		res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
			Endpoint: srv.URL,
			Timeout:  2 * time.Second,
		})
		if res.Ready != wantReady {
			rt.Fatalf("ProbeHealth(%s, len=%d) Ready=%v, want %v", bodyKind, len(body), res.Ready, wantReady)
		}
	})
}
