package pages

import (
	"cmp"
	"runtime"
	"strings"

	"github.com/egoist/mygo/style"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func cliLinkConflictPath(st core.CLILinkStatus) string {
	if len(st.Conflicts) > 0 && strings.TrimSpace(st.Conflicts[0].Path) != "" {
		return st.Conflicts[0].Path
	}
	return cmp.Or(strings.TrimSpace(st.ActivePath), strings.TrimSpace(st.LinkPath))
}

func cliConflictInspectCommand() string {
	if runtime.GOOS == "windows" {
		return "where inferyard"
	}
	return "which inferyard"
}

func (s *viewState) renderCLIConflictRecoveryHint(st core.CLILinkStatus) {
	if st.State != core.CLILinkConflict {
		return
	}
	t := design.TokensOf()
	cmd := cliConflictInspectCommand()
	hWrapCenter(t.Space.Rel.Tight, func() {
		capTxt(trf("settings.cli.status.conflict_recovery", "cmd", cmd), t.Color.FgSecondary, style.Pretty(true), style.Font("monospace"), growMin0)
		inlineButton(design.ButtonGhost, tr("settings.cli.action.copy_inspect")).
			Key("settings-cli-copy-inspect").
			OnClick(func() {
				s.copyToClipboardKeys(cmd, "settings.cli.toast.inspect_copied", "settings.cli.toast.inspect_copy_failed")
			})
	}).Key("settings-cli-conflict-recovery").Style(fillMin0)
}
