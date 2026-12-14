package pages

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestShareCardBlocksStaleExportAndRetries(t *testing.T) {
	s := readyState("reports")
	sink := &stubShareCardSink{}
	s.shareCardSink = sink
	s.openShareCard(nil, buildSingleRunShareCard(l10n.CurrentLocale(), sampleBatchRuns()[0], ""))
	st := s.shareCard
	updates := make(chan func(), 1)
	s.updateWindow = func(cb func()) { updates <- cb }
	st.opts.ThemeMode = core.ThemeDark
	s.triggerShareCardRender()
	s.copyShareCardImage(nil)
	s.saveShareCardImage(nil)
	if st.canExport() || len(sink.copied) != 0 || len(sink.saved) != 0 {
		t.Fatal("cannot export the previous image while rendering")
	}
	(<-updates)()
	if !st.canExport() {
		t.Fatal("new preview not ready")
	}
	s.updateWindow = nil
	entries := st.spec.Entries
	st.spec.Entries = nil
	s.triggerShareCardRender()
	tt := renderThemed(s.shareCardDialog, 900, 670)
	if st.canExport() || st.preview != nil || !requireRole(t, tt, ui.RoleButton, l10n.TR("share_card.dialog.copy")).Disabled {
		t.Fatal("failed render must not expose old PNG")
	}
	st.spec.Entries = entries
	click(t, tt, l10n.TR("common.retry"))
	if !st.canExport() || st.renderErr != "" {
		t.Fatal("retry did not restore export")
	}
}
