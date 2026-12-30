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
)

func TestPropSupervisorProbeHealthMalformedJSONAndModelsFallback(t *testing.T) {
	var (
		mu          sync.Mutex
		healthCode  int
		healthBody  []byte
		modelsCode  int
		modelsBody  []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hc, hb := healthCode, append([]byte(nil), healthBody...)
		mc, mb := modelsCode, append([]byte(nil), modelsBody...)
		mu.Unlock()
		if r.URL.Path == "/v1/models" {
			w.WriteHeader(mc)
			_, _ = w.Write(mb)
			return
		}
		w.WriteHeader(hc)
		_, _ = w.Write(hb)
	}))
	defer srv.Close()

	rapid.Check(t, func(rt *rapid.T) {
		caseKind := rapid.SampledFrom([]string{
			"health_malformed_obj",
			"health_malformed_arr",
			"strict_truncated",
			"mlxvlm_truncated",
			"models_truncated",
			"models_non_object",
			"models_missing_data",
			"models_non_array_data",
			"models_malformed_json",
			"models_valid",
		}).Draw(rt, "caseKind")

		extra := rapid.IntRange(1, 2048).Draw(rt, "extra")
		modelID := "model-" + rapid.StringMatching(`[a-z0-9-]{3,12}`).Draw(rt, "modelID")
		noise := rapid.StringMatching(`[a-z0-9]{1,16}`).Draw(rt, "noise")

		opts := HealthProbeOptions{
			Endpoint: srv.URL,
			Timeout:  2 * time.Second,
		}
		wantReady := false
		wantReason := ""
		wantModel := ""

		mu.Lock()
		healthCode = http.StatusOK
		healthBody = nil
		modelsCode = http.StatusOK
		modelsBody = nil

		switch caseKind {
		case "health_malformed_obj":
			healthBody = []byte(`{"status":"` + noise)
			wantReason = "invalid_json"
		case "health_malformed_arr":
			healthBody = []byte(`["` + noise)
			wantReason = "invalid_json"
		case "strict_truncated":
			opts.RequireJSONFields = map[string]any{"status": "ok"}
			healthBody = []byte(`{"status":"ok","pad":"` + strings.Repeat("a", maxProbeBodyBytes+extra) + `"}`)
			wantReason = "body_truncated"
		case "mlxvlm_truncated":
			opts.RequireMLXVLM = true
			healthBody = []byte(`{"model_ready":true,"pad":"` + strings.Repeat("b", maxProbeBodyBytes+extra) + `"}`)
			wantReason = "body_truncated"
		case "models_truncated":
			healthCode = http.StatusNotFound
			opts.AllowModelsFallback = true
			modelsBody = []byte(`{"data":[{"id":"` + modelID + `"}],"pad":"` + strings.Repeat("c", maxProbeBodyBytes+extra) + `"}`)
			wantReason = "body_truncated"
		case "models_non_object":
			healthCode = http.StatusNotFound
			opts.AllowModelsFallback = true
			modelsBody = []byte(rapid.SampledFrom([]string{"[]", "null", `"ok"`, "123", "plain text " + noise}).Draw(rt, "nonObj"))
			wantReason = "invalid_json"
		case "models_missing_data":
			healthCode = http.StatusNotFound
			opts.AllowModelsFallback = true
			modelsBody = []byte(`{"object":"list","note":"` + noise + `"}`)
			wantReason = "invalid_json"
		case "models_non_array_data":
			healthCode = http.StatusNotFound
			opts.AllowModelsFallback = true
			modelsBody = []byte(rapid.SampledFrom([]string{`{"data":null}`, `{"data":{}}`, `{"data":"bad"}`, `{"data":42}`}).Draw(rt, "badData"))
			wantReason = "invalid_json"
		case "models_malformed_json":
			healthCode = http.StatusNotFound
			opts.AllowModelsFallback = true
			modelsBody = []byte(`{"data":[{"id":"` + modelID)
			wantReason = "invalid_json"
		case "models_valid":
			healthCode = http.StatusNotFound
			opts.AllowModelsFallback = true
			raw, _ := json.Marshal(map[string]any{"data": []map[string]any{{"id": modelID}}})
			modelsBody = raw
			wantReady = true
			wantModel = modelID
		}
		mu.Unlock()

		res := ProbeHealth(context.Background(), srv.Client(), opts)
		if res.Ready != wantReady {
			rt.Fatalf("%s: ProbeHealth Ready=%v (reason=%q detail=%q), want %v", caseKind, res.Ready, res.FailureReason, res.Detail, wantReady)
		}
		if wantReason != "" && res.FailureReason != wantReason {
			rt.Fatalf("%s: FailureReason=%q, want %q", caseKind, res.FailureReason, wantReason)
		}
		if wantModel != "" && res.ServedModel != wantModel {
			rt.Fatalf("%s: ServedModel=%q, want %q", caseKind, res.ServedModel, wantModel)
		}
	})
}

func TestPropSupervisorValidateCommandCredentialsExtendedTokens(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tokenKind := rapid.SampledFrom([]string{
			"tskey", "sb_publishable", "sb_secret", "aws_akia", "jwt", "bearer", "gh_pat", "hf_underscore_flag",
		}).Draw(rt, "tokenKind")
		tail := rapid.StringMatching(`[A-Za-z0-9]{10,20}`).Draw(rt, "tail")

		var tok string
		switch tokenKind {
		case "tskey":
			tok = "tskey-auth-" + tail
		case "sb_publishable":
			tok = "sb_publishable_" + tail
		case "sb_secret":
			tok = "sb_secret_" + tail
		case "aws_akia":
			tok = "AKIA" + rapid.StringMatching(`[A-Z0-9]{16}`).Draw(rt, "awsTail")
		case "jwt":
			s1 := rapid.StringMatching(`[A-Za-z0-9_-]{8,14}`).Draw(rt, "j1")
			s2 := rapid.StringMatching(`[A-Za-z0-9_-]{8,14}`).Draw(rt, "j2")
			s3 := rapid.StringMatching(`[A-Za-z0-9_-]{8,14}`).Draw(rt, "j3")
			tok = "eyJ" + s1 + ".eyJ" + s2 + "." + s3
		case "bearer":
			tok = "Bearer " + tail
		case "gh_pat":
			tok = "github_pat_" + tail
		case "hf_underscore_flag":
			tok = "--hf_token=" + tail
		}

		placement := rapid.SampledFrom([]string{"arg", "flag_eq", "env_eq", "env_sep", "cmd"}).Draw(rt, "placement")
		cmd := "/usr/local/bin/llama-server"
		args := []string{"--host", "127.0.0.1", "--port", "8080"}

		if tokenKind == "hf_underscore_flag" {
			args = append(args, tok)
		} else {
			switch placement {
			case "arg":
				args = append(args, tok)
			case "flag_eq":
				args = append(args, "--custom-opt="+tok)
			case "env_eq":
				args = append(args, "--env=CUSTOM_APP_VAR="+tok)
			case "env_sep":
				args = append(args, "-e", "CUSTOM_APP_VAR="+tok)
			case "cmd":
				cmd = "/bin/run=" + tok
			}
		}

		if err := ValidateCommandCredentials(cmd, args); !errors.Is(err, ErrCredentialArgumentForbidden) {
			rt.Fatalf("ValidateCommandCredentials(%q, %v) [%s/%s] = %v, want ErrCredentialArgumentForbidden", cmd, args, tokenKind, placement, err)
		}

		safeArgs := []string{"--host", "127.0.0.1", "--b64", "eyJhbGciOiJIUzI1NiJ9", "--env", "CUSTOM_APP_VAR=safe-" + tail}
		if err := ValidateCommandCredentials("/usr/local/bin/llama-server", safeArgs); err != nil {
			rt.Fatalf("ValidateCommandCredentials rejected clean args %v: %v", safeArgs, err)
		}
	})
}

func TestPropSupervisorClassifyStartFailureAndReadyTimeout(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := rapid.Int64Range(1, 64*gibBytes).Draw(rt, "modelBytesA")
		b := rapid.Int64Range(a, 64*gibBytes).Draw(rt, "modelBytesB")
		ta := RecommendedReadyTimeout(a)
		tb := RecommendedReadyTimeout(b)
		if ta > tb {
			rt.Fatalf("RecommendedReadyTimeout not monotonic: f(%d)=%v > f(%d)=%v", a, ta, b, tb)
		}
		nonPos := rapid.Int64Range(-1000, 0).Draw(rt, "nonPos")
		if got := RecommendedReadyTimeout(nonPos); got != 180*time.Second {
			rt.Fatalf("RecommendedReadyTimeout(%d) = %v, want 180s", nonPos, got)
		}

		noiseCount := rapid.IntRange(0, 5).Draw(rt, "noiseCount")
		noiseLines := make([]string, noiseCount)
		for i := 0; i < noiseCount; i++ {
			noiseLines[i] = fmt.Sprintf("info step %d loading tensor %s", i, rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, fmt.Sprintf("n_%d", i)))
		}

		scenario := rapid.SampledFrom([]string{
			"cancelled", "preload_plain", "preload_oom", "oom_log", "metal_oom_log", "sigkill_exit", "sigkill_sig", "timeout_lowmem", "timeout_normal", "generic",
		}).Draw(rt, "scenario")

		in := StartFailureInput{LogTail: append([]string(nil), noiseLines...)}
		var wantCode FailureCode
		wantOOM := false

		switch scenario {
		case "cancelled":
			in.Cancelled = true
			in.ExitCode = 137
			in.TimedOut = true
			in.LogTail = append(in.LogTail, "cuda out of memory")
			wantCode = FailureCancelled
		case "preload_plain":
			in.PreloadDetail = "tokenizer missing " + rapid.StringMatching(`[a-z]{3,8}`).Draw(rt, "pDetail")
			in.LowMemPressure = rapid.Bool().Draw(rt, "pLowMem")
			wantCode = FailurePreload
			wantOOM = in.LowMemPressure
		case "preload_oom":
			in.PreloadDetail = "failed to allocate kv cache"
			wantCode = FailurePreload
			wantOOM = true
		case "oom_log":
			sub := rapid.SampledFrom(oomSubstrings).Draw(rt, "oomSub")
			insertAt := rapid.IntRange(0, len(in.LogTail)).Draw(rt, "insertAt")
			in.LogTail = append(in.LogTail[:insertAt], append([]string{"error: " + sub}, in.LogTail[insertAt:]...)...)
			in.ExitCode = rapid.IntRange(1, 126).Draw(rt, "oomExit")
			wantCode = FailureOOM
			wantOOM = true
		case "metal_oom_log":
			tok := rapid.SampledFrom(metalOOMTokens).Draw(rt, "metalTok")
			in.LogTail = append(in.LogTail, "Metal backend failed: "+tok)
			in.ExitCode = 1
			wantCode = FailureOOM
			wantOOM = true
		case "sigkill_exit":
			in.ExitCode = 137
			wantCode = FailureOOM
			wantOOM = true
		case "sigkill_sig":
			in.Signal = rapid.SampledFrom([]string{"killed", "SIGKILL", "signal: killed", "9"}).Draw(rt, "killSig")
			wantCode = FailureOOM
			wantOOM = true
		case "timeout_lowmem":
			in.TimedOut = true
			in.LowMemPressure = true
			wantCode = FailureTimeout
			wantOOM = true
		case "timeout_normal":
			in.TimedOut = true
			in.LowMemPressure = false
			wantCode = FailureTimeout
			wantOOM = false
		case "generic":
			in.ExitCode = rapid.IntRange(1, 125).Draw(rt, "genExit")
			wantCode = FailureStartFailed
			wantOOM = false
		}

		got := ClassifyStartFailure(in)
		if got.Code != wantCode || got.IsOOM != wantOOM {
			rt.Fatalf("ClassifyStartFailure(%s) = %+v, want code=%q isOOM=%v", scenario, got, wantCode, wantOOM)
		}
		if extracted := ExtractFailureCode(got.Error()); extracted != got.Code {
			rt.Fatalf("ExtractFailureCode(%q) = %q, want %q", got.Error(), extracted, got.Code)
		}
	})
}
