package pages

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

func TestCodeBlockWrapToggleCopyOriginalHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	longCmd := "curl 'http://127.0.0.1:8080/v1/chat/completions' -H 'Content-Type: application/json' -H 'Authorization: Bearer " + strings.Repeat("x", 120) + "' -d '{\"model\":\"long-model-name\"}'"
	copied := ""
	var st *ui.ScrollState
	tt := renderThemed(func() {
		renderStudioCodeBlock(studioCodeBlockOptions{
			Key: "wrap-unit-test", Title: "curl", Lang: "sh", Code: longCmd,
			CopyLabel: tr("common.copy"), OnCopy: func(s string) { copied = s },
			MinHeight: 120, MaxHeight: 160, Wrap: true, AllowWrapToggle: true, ResetToken: 1,
		})
		st = studioCodeBlockScrollState("wrap-unit-test")
	}, 420, 260)
	defer tt.Close()
	settleFrames(tt)

	requireTexts(t, tt, tr("common.codeblock.wrap_mode"))
	requireRole(t, tt, ui.RoleButton, tr("common.codeblock.switch_to_single_line"))
	t2Assert(t, st.MaxX() <= 0.5, "default wrap should avoid horizontal overflow, maxX=%.1f", st.MaxX())

	overlayClickSettle(t, tt, tr("common.codeblock.switch_to_single_line"))
	requireTexts(t, tt, tr("common.codeblock.single_line_mode"))
	requireRole(t, tt, ui.RoleButton, tr("common.codeblock.switch_to_wrap"))
	t2Assert(t, st.MaxX() > 0.5, "single-line mode should expose horizontal overflow, maxX=%.1f", st.MaxX())

	overlayClickSettle(t, tt, tr("common.copy"))
	t2Assert(t, copied == longCmd, "copy must keep original un-wrapped command, copied=%q", copied)

	overlayClickSettle(t, tt, tr("common.codeblock.switch_to_wrap"))
	requireTexts(t, tt, tr("common.codeblock.wrap_mode"))
	t2Assert(t, st.MaxX() <= 0.5, "toggling back to wrap should clear horizontal overflow, maxX=%.1f", st.MaxX())
}
