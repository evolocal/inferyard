package pages

import (
	"math"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func resolveErrorBannerCopy(e *core.ApiError) (string, []string) {
	if e == nil {
		return "", nil
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	if strings.TrimSpace(stringDetail(e.Details, "detail")) == "" && detailText != "" {
		extraLines = append(extraLines, detailText)
	}
	return headline, extraLines
}

type errorRecoveryBannerSpec struct {
	title          string
	customHeadline string
	targetNodeID   string
	err            *core.ApiError
	actions        func()
	animate        bool
}

func errorRecoveryBanner(e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{err: e, actions: actions, animate: true})
}

func errorRecoveryBannerForNode(nodeID string, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{targetNodeID: nodeID, err: e, actions: actions, animate: true})
}

func errorRecoveryBannerInReveal(e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{err: e, actions: actions, animate: false})
}

func addDirectBannerToast(spec toastSpec) {
	c := ui.Current()
	if c == nil {
		return
	}
	timeout := spec.Duration
	if timeout == 0 {
		timeout = statusToastDuration(spec.Title)
	}
	setToastRenderData(spec.ID, toastRenderData{
		ID:        spec.ID,
		Kind:      spec.Kind,
		Phase:     1,
		CreatedAt: design.FrameNow(),
		Duration:  timeout,
	})
	idCopy := spec.ID
	c.AddToast(ui.Toast{
		ID:      spec.ID,
		Title:   spec.Title,
		Timeout: timeout,
		OnClose: func() { deleteToastRenderDataIfPhase(idCopy, 1) },
	})
}

func filterErrorRestDetails(details map[string]any) map[string]any {
	if len(details) == 0 {
		return nil
	}
	rest := make(map[string]any, len(details))
	for k, v := range details {
		if k == "detail" || k == "log_tail" || k == internalErrorScopeKey {
			continue
		}
		rest[k] = v
	}
	return rest
}

func distinctErrorLimitations(e *core.ApiError) []string {
	if e == nil || len(e.Limitations) == 0 {
		return nil
	}
	code := strings.TrimSpace(e.Code)
	seen := make(map[string]bool, len(e.Limitations))
	var out []string
	for _, item := range e.Limitations {
		v := strings.TrimSpace(item)
		if v == "" || v == code || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func buildErrorBannerDetails(e *core.ApiError, extraLines []string, detailText, logTailText string) func() {
	restDetails := filterErrorRestDetails(e.Details)
	hasDiagMeta := e.Code != "" || len(distinctErrorLimitations(e)) > 0 || len(restDetails) > 0
	if len(extraLines) == 0 && detailText == "" && logTailText == "" && !hasDiagMeta {
		return nil
	}
	return func() {
		t := design.TokensOf()
		scale := design.StateScale(design.StateDanger)
		if len(extraLines) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic)).Children(func() {
				for _, msg := range extraLines {
					prettyText(msg).Style(s.FontSize(t.Type.Caption), s.LineHeight(1.45), s.TextColor(scale.Fg))
				}
			})
		}
		if detailText != "" {
			if strings.Contains(detailText, "\n") {
				diagnosticLogBlock("error-detail-"+e.Code, "", detailText, false)
			} else {
				diagnosticCalloutLine(detailText, design.StateDanger)
			}
		}
		if logTailText != "" {
			diagnosticLogBlock("error-log-"+e.Code, tr("services.exited.log_tail"), logTailText, false)
		}
		if hasDiagMeta {
			diagnosticDetailsFold(e, restDetails)
		}
	}
}

func copyErrorDiagnostics(owner *viewState, diagText string) {
	c := ui.Current()
	copyFailedMsg := tr("common.error.diagnostics_copy_failed")
	copiedMsg := tr("common.error.diagnostics_copied")
	c.WriteClipboardThen(diagText, func(err error) {
		if owner != nil {
			if err != nil {
				owner.enqueueErrorToast(copyFailedMsg)
			} else {
				owner.enqueueStatusToast(copiedMsg)
			}
			owner.flushToasts()
			return
		}
		if err != nil {
			addDirectBannerToast(toastSpec{
				ID:       "studio-error-toast",
				Kind:     toastKindDanger,
				Title:    copyFailedMsg,
				Duration: 5 * time.Second,
			})
			return
		}
		addDirectBannerToast(toastSpec{
			ID:       "studio-status-toast",
			Kind:     toastKindStatus,
			Title:    copiedMsg,
			Duration: statusToastDuration(copiedMsg),
		})
	})
}

func errorRecoveryBannerWithHeadline(title, customHeadline string, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(errorRecoveryBannerSpec{
		title:          title,
		customHeadline: customHeadline,
		err:            e,
		actions:        actions,
		animate:        true,
	})
}

func renderErrorFeedbackActions(owner *viewState, targetNodeID string, e *core.ApiError, headline string) {
	renderErrorFeedbackActionsWithLogKey(owner, targetNodeID, e, headline, "")
}

func renderErrorFeedbackActionsWithLogKey(owner *viewState, targetNodeID string, e *core.ApiError, headline, pendingLogKey string) {
	if e == nil {
		return
	}
	if diagText := formatErrorDiagnostics(e, headline); diagText != "" {
		outlineIconButton(remixicon.Copy, tr("common.error.copy_diagnostics")).OnClick(func() {
			copyErrorDiagnostics(owner, diagText)
		})
	}
	if owner != nil {
		outlineIconButton(remixicon.MessageSquare, tr("feedback.action.report_issue")).OnClick(func() {
			owner.openFeedbackDialogFromErrorForNode(targetNodeID, e, headline)
			owner.attachPendingFeedbackLog(pendingLogKey, targetNodeID, e, headline)
			notifyActiveView()
		})
	}
}

func renderErrorRecoveryBanner(spec errorRecoveryBannerSpec) {
	if spec.err == nil {
		return
	}
	e := spec.err
	message, extraLines, detailText, logTailText := resolveErrorBannerParts(e)
	if strings.TrimSpace(spec.customHeadline) != "" {
		message = spec.customHeadline
	}
	host := ui.Column().Key("error-banner-" + e.Code).Style(s.Width(s.Fill))
	if spec.animate {
		host.Style(collapseTransition())
	}
	owner := activeFrameViewState()
	detailsFn := buildErrorBannerDetails(e, extraLines, detailText, logTailText)
	host.Children(func() {
		noticeBanner(noticeBannerOptions{
			Key:          "error-notice-" + e.Code + "-" + spec.title,
			Kind:         design.StateDanger,
			Icon:         remixicon.CircleAlert,
			Title:        spec.title,
			Message:      message,
			NoTransition: true,
			Actions: func() {
				renderErrorFeedbackActions(owner, spec.targetNodeID, e, message)
				if spec.actions != nil {
					spec.actions()
				}
			},
			Details: detailsFn,
		})
	})
}

func diagnosticCalloutLine(text string, kind design.StateKind) {
	c := ui.Current()
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t := design.TokensOf()
	scale := design.StateScale(kind)
	accent := scale.Border
	if c.Preferences().HighContrast {
		accent = scale.Solid
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Stretch), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
		ui.Box().Style(s.Width(2), s.NoShrink(true), s.Radius(t.Radius.Full), s.Background(accent))
		ui.Text(text).Style(s.FontSize(t.Type.Caption), s.LineHeight(1.45), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0)).Selectable()
	})
}

func diagnosticLogBlock(key, title, body string, onSunken bool) {
	c := ui.Current()
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	t := design.TokensOf()
	bg := t.Color.Sunken
	if onSunken {
		bg = t.Color.Surface
	}
	border := t.Color.BorderDefault
	if c.Theme().Dark && !c.Preferences().HighContrast {
		border = t.Color.BorderSubtle
	}
	box := ui.Column().Key(key).Style(s.Width(s.Fill), s.MinWidth(0), s.Radius(t.Radius.Control), s.Background(bg), s.BorderWidth(1), s.BorderColor(border))
	box.Children(func() {
		if title != "" {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
				design.Icon(remixicon.Code).Style(s.Width(12), s.Height(12), s.NoShrink(true), s.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				ui.Text(title).Style(s.FontSize(t.Type.ShellLabel), s.FontWeight(500), s.TextColor(t.Color.FgSecondary), s.SingleLine(true))
			})
			cardDivider()
		}
		scrollHost := ui.Column().Key("err-diag-scroll-host-"+key).Style(s.Width(s.Fill), s.MaxHeight(180))
		scrollSt := ui.NewScrollState()
		scrollHost.Children(func() {
			sc := design.ScrollView(design.ScrollViewOptions{}).Key("err-diag-scroll-"+key).
				Style(s.Width(s.Fill), s.MaxHeight(180)).TrackScroll(scrollSt).Scrollbars(false)
			sc.Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
					ui.Text(body).
						Style(s.Font("monospace"), s.FontSize(currentTheme().Rem(0.86)), s.LineHeight(1.5), s.TextColor(t.Color.FgPrimary)).
						Selectable()
				})
			})
			design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{
				Key:          "err-diag-" + key,
				Scroll:       scrollSt,
				Vertical:     true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: bg,
			})
		})
	})
}

func diagnosticCodeChip(code string) {
	t := design.TokensOf()
	border := t.Color.BorderDefault
	if currentTheme().Dark && !currentPreferences().HighContrast {
		border = t.Color.BorderSubtle
	}
	ui.Box().Style(s.NoShrink(true), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.XS), s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(border)).Children(func() {
		ui.Text(code).
			Style(s.Font("monospace"), s.FontSize(currentTheme().Rem(0.84)), s.TextColor(t.Color.FgPrimary), s.SingleLine(true)).Selectable()
	})
}

func diagnosticMetaLabelMinWidth() float32 {
	c := ui.Current()
	t := design.TokensOf()
	minW := max(float32(76), currentTheme().Rem(6.2))
	for _, key := range []string{"common.error.code_label", "common.error.limitations_label"} {
		w := c.ShapeText(tr(key), s.FontSize(t.Type.Caption), 0).Width
		if ceilW := float32(math.Ceil(float64(w))) + 2; ceilW > minW {
			minW = ceilW
		}
	}
	return minW
}

func diagnosticMetaRow(label string, content func()) {
	t := design.TokensOf()
	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgTertiary), s.MinWidth(diagnosticMetaLabelMinWidth()), s.SingleLine(true))
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(content)
	})
}

func diagnosticDetailsFold(e *core.ApiError, restDetails map[string]any) {
	design.FoldKeyedWith("error-details-"+e.Code, tr("common.error.details"), true, true, func() {
		if e.Code != "" {
			diagnosticMetaRow(tr("common.error.code_label"), func() {
				diagnosticCodeChip(e.Code)
			})
		}
		if lims := distinctErrorLimitations(e); len(lims) > 0 {
			diagnosticMetaRow(tr("common.error.limitations_label"), func() {
				for _, item := range lims {
					diagnosticCodeChip(item)
				}
			})
		}
		if len(restDetails) > 0 {
			kvview("kv-error-details", restDetails)
		}
	})
}
