package pages

import (
	"strings"
	"testing"

	"inferyard/studio/internal/core"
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

func TestModelMirrorFallbackNoticeRendersForCompletedTask(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("models")
	task := core.DownloadTask{
		TaskId: "dl-fallback", Kind: "model", State: "done",
		Result: &core.DownloadResult{
			Bytes: 4096, Sha256: strings.Repeat("a", 64),
			MirrorFallback: true, MirrorFallbackCause: "network_timeout",
		},
	}
	tt := renderThemed(func() { s.modelDownloadSourceGuidance(task) }, 720, 240)
	settleFrames(tt)

	joined := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(joined, "official Hugging Face source") {
		t.Fatalf("expected a visible fallback notice, got %q", joined)
	}

	plain := task
	plain.Result = &core.DownloadResult{Bytes: 4096, Sha256: strings.Repeat("a", 64)}
	tt = renderThemed(func() { s.modelDownloadSourceGuidance(plain) }, 720, 240)
	settleFrames(tt)
	if joined := strings.Join(tt.Texts(), "\n"); strings.Contains(joined, "official Hugging Face source") {
		t.Fatalf("no fallback notice without a fallback, got %q", joined)
	}
}
