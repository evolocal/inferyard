package pages

import (
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestCatalogPreferredURLRoutesModelScopeOnlyEntries(t *testing.T) {
	rev := strings.Repeat("c", 40)
	msOnly := core.CatalogEntry{
		Kind: core.CatalogModel, Format: "gguf",
		MirrorURL: "https://modelscope.cn/org/repo/blob/" + rev + "/model.gguf",
	}
	if got := catalogPreferredURL(msOnly, "huggingface"); got != msOnly.MirrorURL {
		t.Fatalf("ModelScope-only entry must resolve to ModelScope, got %q", got)
	}

	both := core.CatalogEntry{
		Kind: core.CatalogModel, Format: "gguf",
		URL:       "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		MirrorURL: msOnly.MirrorURL,
	}
	if got := catalogPreferredURL(both, "huggingface"); got != both.URL {
		t.Fatalf("Hugging Face preference must keep the HF URL, got %q", got)
	}
	if got := catalogPreferredURL(both, "modelscope"); got != both.MirrorURL {
		t.Fatalf("ModelScope preference must use the mirror URL, got %q", got)
	}
}

func TestStarterModelURLUsesModelScopeOnlyEntry(t *testing.T) {
	rev := strings.Repeat("d", 40)
	msOnlyURL := "https://modelscope.cn/org/smol/blob/" + rev + "/smol.gguf"
	qwenHFURL := "https://huggingface.co/org/qwen/blob/" + rev + "/qwen.gguf"
	t.Cleanup(func() { core.SetLiveModelCatalogSnapshot(nil) })
	core.SetLiveModelCatalogSnapshot(&inferyard.ModelCatalogSnapshot{
		Families: []inferyard.ModelCatalogFamily{{
			ID: "fam-test",
			Variants: []inferyard.ModelCatalogVariant{
				{ID: "model-qwen3-0.6b-q8", Format: "gguf", URL: qwenHFURL},
				{ID: "model-smollm2-135m", Format: "gguf", MirrorURL: msOnlyURL},
			},
		}},
	})

	opt := starterOption{ModelID: "model-smollm2-135m"}
	if got := starterModelURLForOption(opt, "huggingface"); got != msOnlyURL {
		t.Fatalf("ModelScope-only starter option must resolve to its own MirrorURL under huggingface default, got %q", got)
	}

	// DefaultModelURL must also return MirrorURL if the selected default entry is ModelScope-only.
	core.SetLiveModelCatalogSnapshot(&inferyard.ModelCatalogSnapshot{
		Families: []inferyard.ModelCatalogFamily{{
			ID: "fam-ms-default",
			Variants: []inferyard.ModelCatalogVariant{
				{ID: "model-qwen3-0.6b-q8", Format: "gguf", MirrorURL: msOnlyURL},
			},
		}},
	})
	if got := core.DefaultModelURL(); got != msOnlyURL {
		t.Fatalf("DefaultModelURL must return MirrorURL for a ModelScope-only default entry, got %q", got)
	}
}

func fallbackTask(kind, cause string) core.DownloadTask {
	return core.DownloadTask{
		TaskId: "dl-fallback", Kind: kind, State: "done",
		Result: &core.DownloadResult{
			Bytes: 4096, Sha256: strings.Repeat("a", 64),
			MirrorFallback: true, MirrorFallbackCause: cause,
		},
	}
}

func TestModelMirrorFallbackNoticeRendersForCompletedTask(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("models")
	task := fallbackTask("model", "network_timeout")
	tt := renderThemed(func() { s.modelDownloadSourceGuidance(task) }, 720, 240)
	settleFrames(tt)

	joined := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(joined, "official Hugging Face source") {
		t.Fatalf("expected a visible fallback notice, got %q", joined)
	}
	if !strings.Contains(joined, "network timeout") {
		t.Fatalf("expected a phrase-level cause, got %q", joined)
	}
	if sentence, ok := humanKnown("network_timeout"); ok && strings.Contains(joined, sentence) {
		t.Fatalf("completed notice must not embed the retry-the-download failure sentence %q, got %q", sentence, joined)
	}

	plain := task
	plain.Result = &core.DownloadResult{Bytes: 4096, Sha256: strings.Repeat("a", 64)}
	tt = renderThemed(func() { s.modelDownloadSourceGuidance(plain) }, 720, 240)
	settleFrames(tt)
	if joined := strings.Join(tt.Texts(), "\n"); strings.Contains(joined, "official Hugging Face source") {
		t.Fatalf("no fallback notice without a fallback, got %q", joined)
	}
}

func TestModelMirrorFallbackNoticeRendersForPolyStrataTask(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("models")
	for _, tc := range []struct{ kind, cause, want string }{
		{"polystrata_model", "polystrata_setup_failed", "PolyStrata download failed"},
		{"polystrata", "timeout", "PolyStrata download timed out"},
		{"model", "totally_unknown_cause", "totally_unknown_cause"},
	} {
		tt := renderThemed(func() { s.modelDownloadSourceGuidance(fallbackTask(tc.kind, tc.cause)) }, 720, 240)
		settleFrames(tt)
		joined := strings.Join(tt.Texts(), "\n")
		if !strings.Contains(joined, tc.want) {
			t.Fatalf("kind=%s cause=%s: expected %q in notice, got %q", tc.kind, tc.cause, tc.want, joined)
		}
	}
}

func TestMirrorFallbackCauseLabelFallsBackToCode(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	if got := mirrorFallbackCauseLabel(""); got != "-" {
		t.Fatalf("empty cause must render a neutral placeholder, got %q", got)
	}
	if got := mirrorFallbackCauseLabel("totally_unknown_cause"); got != "totally_unknown_cause" {
		t.Fatalf("unknown cause must fall back to the short code, got %q", got)
	}
	if got := mirrorFallbackCauseLabel("connection_error"); got == "connection_error" || strings.TrimSpace(got) == "" {
		t.Fatalf("known cause must resolve to phrase-level copy, got %q", got)
	}
}
