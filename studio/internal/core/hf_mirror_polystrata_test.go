package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"inferyard/internal/provisioning"
)

func TestDefaultModelDownloadSourceIsHuggingFace(t *testing.T) {
	if got := NormalizeDownloadSource(""); got != DownloadSourceHuggingFace {
		t.Fatalf("unset model download source = %q, want %q", got, DownloadSourceHuggingFace)
	}
	if got := NormalizeDownloadSource("modelscope"); got != DownloadSourceModelScope {
		t.Fatalf("explicit modelscope = %q, want %q", got, DownloadSourceModelScope)
	}

	s := newNoCLIW3aService(t, t.TempDir())
	if got := s.DownloadSource(); got != DownloadSourceHuggingFace {
		t.Fatalf("service default download source = %q, want %q", got, DownloadSourceHuggingFace)
	}
	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{"download_source": json.RawMessage(`"modelscope"`)})
	mustAPI(t, apiErr)
	if got := s.DownloadSource(); got != DownloadSourceModelScope {
		t.Fatalf("explicitly chosen modelscope = %q, want %q", got, DownloadSourceModelScope)
	}
}

// The uv/PyPI package mirror keeps its own "unset means ModelScope" default so changing the
// model download source never silently drops the domestic package mirror.
func TestInstallMirrorEnvKeepsUnsetModelScopeDefault(t *testing.T) {
	const mirrorIndex = "https://mirror.example/simple/"
	env := applyInstallMirrorEnvWithIndex([]string{"PATH=/usr/bin"}, "", "", mirrorIndex)
	if !strings.Contains(strings.Join(env, "\n"), "UV_INDEX="+mirrorIndex) {
		t.Fatalf("unset source must still use the CN PyPI mirror, got %v", env)
	}
	env = applyInstallMirrorEnvWithIndex([]string{"PATH=/usr/bin"}, "huggingface", "", mirrorIndex)
	if strings.Contains(strings.Join(env, "\n"), "UV_INDEX=") {
		t.Fatalf("explicit huggingface must not add the CN PyPI mirror, got %v", env)
	}
}

func TestPolystrataProvisionEnvWithholdsHFTokenFromMirror(t *testing.T) {
	const tokenPath = "/tmp/hf-token-file"
	t.Setenv("HF_ENDPOINT", "")
	t.Setenv("HF_TOKEN", "hf-secret")
	t.Setenv("HUGGING_FACE_HUB_TOKEN", "hf-secret-2")
	t.Setenv("HF_TOKEN_PATH", tokenPath)
	t.Setenv(provisioning.HFImplicitTokenDisableKey, "")
	s := newNoCLIW3aService(t, t.TempDir())

	env := s.polystrataProvisionEnv("")
	if env["HF_ENDPOINT"] != HFMirrorEndpoint {
		t.Fatalf("expected the mirror endpoint by default, got %q", env["HF_ENDPOINT"])
	}
	for _, key := range []string{"HF_TOKEN", "HUGGING_FACE_HUB_TOKEN", "HF_TOKEN_PATH"} {
		if v, ok := env[key]; ok {
			t.Fatalf("%s must never reach a mirror child process, got %q", key, v)
		}
	}
	if env[provisioning.HFImplicitTokenDisableKey] != "1" {
		t.Fatalf("mirror runs must block the implicit on-disk token, got %q", env[provisioning.HFImplicitTokenDisableKey])
	}

	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	env = s.polystrataProvisionEnv("")
	if env["HF_ENDPOINT"] != provisioning.DefaultHFEndpoint {
		t.Fatalf("expected the pinned official endpoint, got %q", env["HF_ENDPOINT"])
	}
	if env["HF_TOKEN"] != "hf-secret" {
		t.Fatalf("the official endpoint must keep credentials, got %q", env["HF_TOKEN"])
	}
	if env["HF_TOKEN_PATH"] != tokenPath {
		t.Fatalf("the official endpoint must keep the on-disk token path, got %q", env["HF_TOKEN_PATH"])
	}
	if env[provisioning.HFImplicitTokenDisableKey] == "1" {
		t.Fatalf("the official endpoint must not block the implicit on-disk token, got %q", env[provisioning.HFImplicitTokenDisableKey])
	}

	t.Setenv("HF_ENDPOINT", "https://mirror.corp.example")
	retry := s.polystrataOfficialRetryEnv("")
	if retry["HF_ENDPOINT"] != provisioning.DefaultHFEndpoint || retry["HF_TOKEN"] != "hf-secret" {
		t.Fatalf("official retry env must pin the official endpoint and restore credentials, got %+v", retry)
	}
	if retry["HF_TOKEN_PATH"] != tokenPath {
		t.Fatalf("official retry env must restore the on-disk token path, got %q", retry["HF_TOKEN_PATH"])
	}
	if retry[provisioning.HFImplicitTokenDisableKey] == "1" {
		t.Fatalf("official retry env must not block the implicit on-disk token, got %q", retry[provisioning.HFImplicitTokenDisableKey])
	}
}

func TestPolystrataMirrorRetryEligible(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	s := newNoCLIW3aService(t, t.TempDir())
	ctx := context.Background()

	modelFail := provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("downloading_model", "polystrata_setup_failed"))
	if !s.polystrataMirrorRetryEligible(ctx, modelFail, DownloadSourceHuggingFace, false) {
		t.Fatal("a mirror model-download failure must be retried once against the official hub")
	}
	if !s.polystrataMirrorRetryEligible(ctx, modelFail, "", false) {
		t.Fatal("an unset model source must still fall back")
	}
	if s.polystrataMirrorRetryEligible(ctx, modelFail, DownloadSourceModelScope, false) {
		t.Fatal("an explicit ModelScope download must never be retried against the Hugging Face hub")
	}
	if s.polystrataMirrorRetryEligible(ctx, modelFail, " ModelScope ", false) {
		t.Fatal("model source matching must ignore case and padding")
	}
	if s.polystrataMirrorRetryEligible(ctx, modelFail, "ms", false) {
		t.Fatal("the ms alias must never be retried against the Hugging Face hub")
	}
	if s.polystrataMirrorRetryEligible(ctx, modelFail, DownloadSourceHuggingFace, true) {
		t.Fatal("engine-only setup has no model download to retry")
	}
	if s.polystrataMirrorRetryEligible(ctx, provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("setup_engine", "polystrata_setup_failed")), "", false) {
		t.Fatal("engine setup failures must not be retried against the official hub")
	}
	if s.polystrataMirrorRetryEligible(ctx, provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("preflight", "blocked")), "", false) {
		t.Fatal("preflight failures must not be retried")
	}
	if s.polystrataMirrorRetryEligible(ctx, provisioning.NewPrepError("polystrata_preflight_blocked", 2, provisioning.FailureDetails("downloading_model", "blocked")), "", false) {
		t.Fatal("blocker reasons must not be retried")
	}
	if s.polystrataMirrorRetryEligible(ctx, nil, "", false) {
		t.Fatal("a successful attempt must not be retried")
	}
	for _, kind := range []string{"no_space", "interrupted", "refused"} {
		d := provisioning.FailureDetails("downloading_model", "polystrata_setup_failed")
		d["error_kind"] = kind
		if s.polystrataMirrorRetryEligible(ctx, provisioning.NewPrepError("polystrata_setup_failed", 2, d), "", false) {
			t.Fatalf("structured error_kind=%q must not trigger mirror fallback", kind)
		}
	}
	diskMeta := provisioning.FailureDetails("downloading_model", "polystrata_setup_failed")
	diskMeta["free_bytes"] = int64(1024)
	if s.polystrataMirrorRetryEligible(ctx, provisioning.NewPrepError("polystrata_setup_failed", 2, diskMeta), "", false) {
		t.Fatal("disk-space metadata error must not trigger mirror fallback")
	}
	if s.polystrataMirrorRetryEligible(ctx, provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("downloading_model", "disk_full")), "", false) {
		t.Fatal("local OS disk_full cause must not trigger mirror fallback")
	}

	t.Setenv("HF_ENDPOINT", "https://mirror.corp.example")
	if s.polystrataMirrorRetryEligible(ctx, modelFail, "", false) {
		t.Fatal("a custom HF_ENDPOINT must never be re-pointed at the official hub")
	}

	t.Setenv("HF_ENDPOINT", "")
	_, apiErr := s.UpdateSettings(map[string]json.RawMessage{"use_hf_mirror": json.RawMessage("false")})
	mustAPI(t, apiErr)
	if s.polystrataMirrorRetryEligible(ctx, modelFail, "", false) {
		t.Fatal("an explicit official setting must not retry")
	}
}

func TestRecordMirrorFallbackMarksTaskResult(t *testing.T) {
	s := newNoCLIW3aService(t, t.TempDir())
	d := &downloadEntry{Task: DownloadTask{TaskId: "t1", Kind: "polystrata_model", State: "done"}}
	s.recordMirrorFallback(d, HFMirrorEndpoint, "network_timeout")
	res := d.Task.Result
	if res == nil || !res.MirrorFallback || res.MirrorFallbackCause != "network_timeout" || res.MirrorFallbackFrom != HFMirrorEndpoint {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
}

func TestRunPolystrataSetupRetryEnablesResume(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	t.Setenv("HF_TOKEN", "hf-setup-secret")
	s := newNoCLIW3aService(t, t.TempDir())

	var calls []provisioning.PolystrataPrepareOptions
	prevPrepare, prevMocked := preparePolystrata, preparePolystrataMocked
	preparePolystrataMocked = true
	preparePolystrata = func(_ context.Context, opts provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		calls = append(calls, opts)
		if len(calls) == 1 {
			return nil, provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("downloading_model", "polystrata_setup_failed"))
		}
		return nil, provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("downloading_model", "upstream_http_error"))
	}
	t.Cleanup(func() {
		preparePolystrata = prevPrepare
		preparePolystrataMocked = prevMocked
	})

	ctx, cancel := context.WithCancel(context.Background())
	d := &downloadEntry{
		Task: DownloadTask{
			TaskId: "ps-fresh-retry", Kind: "polystrata", State: "downloading",
			OutDir: t.TempDir(),
		},
		cancel: cancel,
		resume: false,
		polystrata: &PolystrataSetupRequest{
			Family:      "qwen",
			Model:       "4b",
			ModelSource: DownloadSourceHuggingFace,
		},
	}
	s.runPolystrataSetup(ctx, d)
	if len(calls) != 2 {
		t.Fatalf("expected mirror attempt + one official retry, got %d calls", len(calls))
	}
	if calls[0].Resume {
		t.Fatal("first attempt for a fresh setup must keep Resume=false")
	}
	if calls[0].Env["HF_ENDPOINT"] != HFMirrorEndpoint {
		t.Fatalf("first attempt must target hf-mirror, got %q", calls[0].Env["HF_ENDPOINT"])
	}
	if _, leaked := calls[0].Env["HF_TOKEN"]; leaked {
		t.Fatal("first mirror attempt must not receive HF_TOKEN")
	}
	if !calls[1].Resume {
		t.Fatal("official retry after fresh setup created the runtime must set Resume=true to avoid output_exists")
	}
	if calls[1].Env["HF_ENDPOINT"] != provisioning.DefaultHFEndpoint || calls[1].Env["HF_TOKEN"] != "hf-setup-secret" {
		t.Fatalf("official retry must target official hub with credentials restored, got endpoint=%q token=%q", calls[1].Env["HF_ENDPOINT"], calls[1].Env["HF_TOKEN"])
	}
}
