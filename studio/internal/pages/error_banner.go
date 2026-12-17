package pages

import (
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func errorRecoveryBanner(c *ui.Context, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(c, errorRecoveryBannerSpec{err: e, actions: actions, animate: true})
}

func errorRecoveryBannerForNode(c *ui.Context, nodeID string, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(c, errorRecoveryBannerSpec{targetNodeID: nodeID, err: e, actions: actions, animate: true})
}

func errorRecoveryBannerInReveal(c *ui.Context, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(c, errorRecoveryBannerSpec{err: e, actions: actions, animate: false})
}

func flushPendingBannerToast(c *ui.Context, pendingToast **toastSpec) {
	if *pendingToast == nil {
		return
	}
	spec := **pendingToast
	*pendingToast = nil
	timeout := spec.Duration
	if timeout == 0 {
		timeout = statusToastDuration(spec.Title)
	}
	c.AddToast(ui.Toast{
		ID:      spec.ID,
		Title:   spec.Title,
		Timeout: timeout,
		Data: toastRenderData{
			Kind:      spec.Kind,
			Phase:     1,
			CreatedAt: frameNow(c),
			Duration:  timeout,
		},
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

func buildErrorBannerDetails(c *ui.Context, e *core.ApiError, extraLines []string, detailText, logTailText string) func() {
	restDetails := filterErrorRestDetails(e.Details)
	hasDiagMeta := e.Code != "" || len(distinctErrorLimitations(e)) > 0 || len(restDetails) > 0
	if len(extraLines) == 0 && detailText == "" && logTailText == "" && !hasDiagMeta {
		return nil
	}
	return func() {
		t := tokens(c)
		scale := stateScale(c, stateDanger)
		if len(extraLines) > 0 {
			ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
				for _, msg := range extraLines {
					prettyText(c, msg).FontSize(t.Type.Caption).LineHeight(1.45).TextColor(scale.Fg)
				}
			})
		}
		if detailText != "" {
			if strings.Contains(detailText, "\n") {
				diagnosticLogBlock(c, "error-detail-"+e.Code, "", detailText, false)
			} else {
				diagnosticCalloutLine(c, detailText, stateDanger)
			}
		}
		if logTailText != "" {
			diagnosticLogBlock(c, "error-log-"+e.Code, tr(c, "services.exited.log_tail"), logTailText, false)
		}
		if hasDiagMeta {
			diagnosticDetailsFold(c, e, restDetails)
		}
	}
}

func copyErrorDiagnostics(c *ui.Context, owner *viewState, pendingToast **toastSpec, diagText string) {
	copyFailedMsg := tr(c, "common.error.diagnostics_copy_failed")
	copiedMsg := tr(c, "common.error.diagnostics_copied")
	c.WriteClipboardThen(diagText, func(err error) {
		if owner != nil {
			if err != nil {
				owner.enqueueErrorToast(copyFailedMsg)
				return
			}
			owner.enqueueStatusToast(copiedMsg)
			return
		}
		if err != nil {
			*pendingToast = &toastSpec{
				ID:       "studio-error-toast",
				Kind:     toastKindDanger,
				Title:    copyFailedMsg,
				Duration: 5 * time.Second,
			}
			return
		}
		*pendingToast = &toastSpec{
			ID:       "studio-status-toast",
			Kind:     toastKindStatus,
			Title:    copiedMsg,
			Duration: statusToastDuration(copiedMsg),
		}
	})
}

func errorRecoveryBannerWithHeadline(c *ui.Context, title, customHeadline string, e *core.ApiError, actions func()) {
	renderErrorRecoveryBanner(c, errorRecoveryBannerSpec{
		title:          title,
		customHeadline: customHeadline,
		err:            e,
		actions:        actions,
		animate:        true,
	})
}

func renderErrorRecoveryBanner(c *ui.Context, spec errorRecoveryBannerSpec) {
	if spec.err == nil {
		return
	}
	e := spec.err
	message, extraLines, detailText, logTailText := resolveErrorBannerParts(e)
	if strings.TrimSpace(spec.customHeadline) != "" {
		message = spec.customHeadline
	}
	diagText := formatErrorDiagnostics(e, message)
	host := ui.Column(c.Key("error-banner-" + e.Code)).FillWidth()
	if spec.animate {
		host.Transition(collapseTransition(c))
	}
	pendingToast := ui.Local(host, "copy-diag-toast", func() *toastSpec { return nil })
	flushPendingBannerToast(c, pendingToast)
	owner := activeFrameViewState(c)
	detailsFn := buildErrorBannerDetails(c, e, extraLines, detailText, logTailText)
	host.Children(func() {
		noticeBanner(c, noticeBannerOptions{
			Key:          "error-notice-" + e.Code + "-" + spec.title,
			Kind:         stateDanger,
			Icon:         remixicon.CircleAlert,
			Title:        spec.title,
			Message:      message,
			NoTransition: true,
			Actions: func() {
				if diagText != "" && outlineIconButton(c, remixicon.Copy, tr(c, "common.error.copy_diagnostics")).Clicked() {
					copyErrorDiagnostics(c, owner, pendingToast, diagText)
				}
				if owner != nil && outlineIconButton(c, remixicon.MessageSquare, tr(c, "feedback.action.report_issue")).Clicked() {
					owner.openFeedbackDialogFromErrorForNode(spec.targetNodeID, e, message)
				}
				if spec.actions != nil {
					spec.actions()
				}
			},
			Details: detailsFn,
		})
	})
}

func diagnosticCalloutLine(c *ui.Context, text string, kind stateKind) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	t := tokens(c)
	scale := stateScale(c, kind)
	accent := scale.Border
	if c.Preferences().HighContrast {
		accent = scale.Solid
	}
	ui.Row(c).FillWidth().AlignItems(ui.Stretch).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.ControlY, 0).Children(func() {
		ui.Box(c).Width(2).Shrink(0).Radius(t.Radius.Full).Background(accent)
		ui.Text(c, text).FontSize(t.Type.Caption).LineHeight(1.45).TextColor(t.Color.FgPrimary).Selectable().Grow(1).MinWidth(0)
	})
}

func diagnosticLogBlock(c *ui.Context, key, title, body string, onSunken bool) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	t := tokens(c)
	bg := t.Color.Sunken
	if onSunken {
		bg = t.Color.Surface
	}
	border := t.Color.BorderDefault
	if c.Theme().Dark && !c.Preferences().HighContrast {
		border = t.Color.BorderSubtle
	}
	box := ui.Column(c.Key(key)).FillWidth().MinWidth(0).
		Radius(t.Radius.Control).
		Background(bg).
		Border(1, border)
	box.Children(func() {
		if title != "" {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
				Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Children(func() {
				components.Icon(c, remixicon.Code).Size(12, 12).Shrink(0).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
				ui.Text(c, title).FontSize(t.Type.ShellLabel).FontWeight(500).TextColor(t.Color.FgSecondary).SingleLine()
			})
			cardDivider(c)
		}
		scrollHost := ui.Column(c.Key("err-diag-scroll-host-" + key)).FillWidth().MaxHeight(180)
		scrollSt := ui.Local(scrollHost, "scroll", func() ui.ScrollState { return ui.ScrollState{} })
		scrollHost.Children(func() {
			sc := components.ScrollView(c.Key("err-diag-scroll-"+key), components.ScrollViewOptions{}).
				FillWidth().MaxHeight(180).TrackScroll(scrollSt).Scrollbars(false)
			sc.Children(func() {
				ui.Box(c).FillWidth().Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedX).Children(func() {
					ui.Text(c, body).
						Font("monospace").
						FontSize(c.Theme().Rem(0.86)).
						LineHeight(1.5).
						TextColor(t.Color.FgPrimary).
						Selectable()
				})
			})
			design.RenderOverlayScrollbars(c, scrollHost, sc, design.OverlayScrollbarOptions{
				Key:          "err-diag-" + key,
				Scroll:       scrollSt,
				Vertical:     true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: bg,
			})
		})
	})
}

func diagnosticCodeChip(c *ui.Context, code string) {
	t := tokens(c)
	border := t.Color.BorderDefault
	if c.Theme().Dark && !c.Preferences().HighContrast {
		border = t.Color.BorderSubtle
	}
	ui.Box(c).Shrink(0).Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.XS).
		Background(t.Color.Sunken).Border(1, border).Children(func() {
		ui.Text(c, code).
			Font("monospace").
			FontSize(c.Theme().Rem(0.84)).
			TextColor(t.Color.FgPrimary).
			Selectable().
			SingleLine()
	})
}

func diagnosticMetaLabelMinWidth(c *ui.Context) float32 {
	t := tokens(c)
	minW := max(float32(76), c.Theme().Rem(6.2))
	for _, key := range []string{"common.error.code_label", "common.error.limitations_label"} {
		w, _ := c.MeasureText(0, ui.Span{Text: tr(c, key), Size: t.Type.Caption})
		if ceilW := float32(math.Ceil(float64(w))) + 2; ceilW > minW {
			minW = ceilW
		}
	}
	return minW
}

func diagnosticMetaRow(c *ui.Context, label string, content func()) {
	t := tokens(c)
	ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		ui.Text(c, label).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary).MinWidth(diagnosticMetaLabelMinWidth(c)).SingleLine()
		ui.Row(c).Grow(1).MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(content)
	})
}

func diagnosticDetailsFold(c *ui.Context, e *core.ApiError, restDetails map[string]any) {
	foldKeyedWith(c, "error-details-"+e.Code, tr(c, "common.error.details"), true, true, func() {
		if e.Code != "" {
			diagnosticMetaRow(c, tr(c, "common.error.code_label"), func() {
				diagnosticCodeChip(c, e.Code)
			})
		}
		if lims := distinctErrorLimitations(e); len(lims) > 0 {
			diagnosticMetaRow(c, tr(c, "common.error.limitations_label"), func() {
				for _, item := range lims {
					diagnosticCodeChip(c, item)
				}
			})
		}
		if len(restDetails) > 0 {
			kvview(c, "kv-error-details", restDetails)
		}
	})
}
