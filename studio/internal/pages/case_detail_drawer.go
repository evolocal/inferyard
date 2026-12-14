package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type caseDetailItem struct {
	Key             string
	CaseID          string
	Category        string
	StateLabel      string
	StateKind       stateKind
	QualityText     string
	QualityKind     stateKind
	HasQualityBadge bool
	DurationText    string
	ErrorCategory   string
	Prompt          string
	Response        string
	ExpectedAnswer  string
	ShowExpected    bool
	IsReport        bool
	Index           int
	Total           int
	OnPrev          func()
	OnNext          func()
}

func (s *viewState) copyCaseText(c *ui.Context, content string) {
	s.copyToClipboardKeys(c, content, "detail.case_drawer.copied", "detail.case_drawer.copy_failed")
}

func caseModalIconButton(c *ui.Context, variant components.ButtonVariant, icon func() *ui.SVG, iconSize float32, label string, disabled bool) ui.Element {
	return withDisabledTooltip(c, label, func() ui.Element {
		t := tokens(c)
		b := components.Button(c, "", variant).Size(28, 28).Padding(0).Radius(t.Radius.Control).Label(label).Disabled(disabled)
		iconColor := t.Color.FgSecondary
		if variant == components.ButtonOutline {
			bg := hoverPressColor(b, t.Color.Surface, t.Color.SurfaceHover, t.Color.SurfacePressed, disabled)
			iconColor = t.Color.FgPrimary
			if disabled {
				bg, iconColor = t.Color.Sunken, t.Color.FgTertiary
			}
			b.Background(bg).Border(1, t.Color.BorderDefault)
		} else if disabled {
			iconColor = t.Color.FgTertiary
		} else if b.Pressed() || b.Hovered() {
			iconColor = t.Color.FgPrimary
		}
		b.Children(func() { remixicon.Icon(c, icon, iconSize, iconColor, b) })
		return b
	})
}

func (s *viewState) caseDetailDrawer(c *ui.Context, modalKey string, open *bool, item caseDetailItem) {
	c.Key(modalKey)
	if !*open {
		ui.Overlay(c, func() {})
		return
	}

	t := tokens(c)
	winW, winH := c.Size()
	if winW <= 0 {
		winW = 1120
	}
	if winH <= 0 {
		winH = 800
	}

	hasPrompt, hasResponse := strings.TrimSpace(item.Prompt) != "", strings.TrimSpace(item.Response) != ""
	showExpected := item.ShowExpected && strings.TrimSpace(item.ExpectedAnswer) != ""
	split := hasPrompt && (hasResponse || showExpected) && winW >= 860

	modalW := pick(winW >= 860, min(float32(940), max(float32(720), winW-80)), min(float32(640), max(float32(360), winW-80)))
	maxModalH := min(float32(680), max(float32(340), winH-96))

	ariaTitle := tr(c, "detail.case_drawer.title")
	headerTitle := cmp.Or(item.CaseID, ariaTitle)
	requestRecede(c)

	ui.Overlay(c, func() {
		ui.Box(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).Background(t.Color.Backdrop).Transition(scrimTransition(c, motionPreview))
		back := ui.Row(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).AlignItems(ui.Center).Justify(ui.Center).Padding(t.Density.Page).Modal()
		if back.Clicked() || back.OverlayShortcut(0, ui.KeyEscape) {
			*open = false
		}
		if item.OnPrev != nil && back.OverlayShortcut(ui.Alt, ui.KeyLeft) {
			item.OnPrev()
		}
		if item.OnNext != nil && back.OverlayShortcut(ui.Alt, ui.KeyRight) {
			item.OnNext()
		}
		back.Children(func() {
			panel := applyShadow(
				ui.Column(c).Lang(uiLang(c)).Role(ui.RoleDialog).Label(ariaTitle).
					Width(modalW).MaxWidthPercent(94).Height(maxModalH).Padding(0).Gap(0).
					Background(t.Color.Elevated).Border(1, t.Color.BorderDefault).Radius(t.Radius.Modal).Clip().TextColor(t.Color.FgPrimary),
				t.Elevation.LG,
			)
			panel.Clicked()
			panel.Children(func() {
				s.caseModalHeader(c, headerTitle, item, func() { *open = false })
				cardDivider(c).Shrink(0)
				s.caseModalBody(c, caseModalBodySpec{
					item: item, hasPrompt: hasPrompt, hasResponse: hasResponse,
					showExpected: showExpected, split: split, maxModalH: maxModalH,
				})
			})
			previewEntrance(c, panel)
		})
	})
}

func (s *viewState) caseModalHeader(c *ui.Context, headerTitle string, item caseDetailItem, onClose func()) {
	t := tokens(c)
	ui.Row(c).FillWidth().MinWidth(0).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Stack).
		Padding(t.Density.Section, t.Density.Page, t.Density.Section-2, t.Density.Page).
		Background(t.Color.Elevated).Children(func() {
		vGrow(c, t.Density.Tight+2, func() {
			rowMinH := badgeRowMinHeight(c)
			hWrap(c, t.Density.Row, func() {
				truncTextMiddle(c, headerTitle, c.Theme().Rem(1.25), 700, t.Color.FgPrimary, true).MaxWidthPercent(100).Selectable()
				if item.StateLabel != "" {
					smBadge(c, item.StateLabel, item.StateKind, badgeDot)
				}
				if item.HasQualityBadge && item.QualityText != "" {
					smBadge(c, item.QualityText, item.QualityKind, badgeSoft)
				} else if item.QualityText != "" && item.QualityText != "—" {
					smBadge(c, item.QualityText, stateNeutral, badgeSoft)
				}
			}).MinHeight(rowMinH)
			hWrap(c, t.Density.Stack, func() {
				if item.Category != "" && item.Category != "—" {
					hCenter(c, 5, func() {
						components.Icon(c, remixicon.Layers).Size(12, 12).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
						secondaryCaption(c, item.Category).SingleLine()
					})
				}
				if item.DurationText != "" && item.DurationText != "—" {
					hCenter(c, 5, func() {
						components.Icon(c, remixicon.Clock).Size(12, 12).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
						captionNum(c, item.DurationText).SingleLine()
					})
				}
				if item.ErrorCategory != "" {
					smBadge(c, item.ErrorCategory, stateDanger, badgeSoft)
				}
			}).MinHeight(rowMinH)
		})

		studioTooltipGroup(c, previewControlsEntrance(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Density.Row)), func() {
			if item.Total > 1 {
				counterW := tabularSampleWidth(c, fmt.Sprintf("%d / %d", item.Total, item.Total), t.Type.Caption, 400)
				hCenter(c, t.Density.Tight+2, func() {
					if caseModalIconButton(c, components.ButtonOutline, remixicon.ArrowLeft, 13, tr(c, "detail.case_drawer.prev_case"), item.OnPrev == nil).Clicked() && item.OnPrev != nil {
						item.OnPrev()
					}
					ui.Box(c).MinWidth(counterW).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
						captionNum(c, fmt.Sprintf("%d / %d", item.Index+1, item.Total)).SingleLine()
					})
					if caseModalIconButton(c, components.ButtonOutline, remixicon.ArrowRight, 13, tr(c, "detail.case_drawer.next_case"), item.OnNext == nil).Clicked() && item.OnNext != nil {
						item.OnNext()
					}
				})
				ui.Box(c).Width(1).Height(18).Shrink(0).Background(t.Color.BorderSubtle)
			}
			if caseModalIconButton(c, components.ButtonGhost, remixicon.X, 15, tr(c, "common.close"), false).Clicked() && onClose != nil {
				onClose()
			}
		})
	})
}

func casePromptMissingKey(isReport bool) string {
	return pick(isReport, "detail.case_drawer.prompt_unavailable", "detail.case_drawer.prompt_missing")
}

type caseModalBodySpec struct {
	item         caseDetailItem
	hasPrompt    bool
	hasResponse  bool
	showExpected bool
	split        bool
	maxModalH    float32
}

type casePaneSpec struct {
	icon      func() *ui.SVG
	color     ui.Color
	titleKey  string
	copyKey   string
	body      string
	muted     bool
	scrollKey string
	padL      float32
	padR      float32
	padB      float32
}

func caseResponseStyle(c *ui.Context, item caseDetailItem) (func() *ui.SVG, ui.Color, ui.Color) {
	accentKind, responseIcon := stateActive, remixicon.CircleCheck
	if item.HasQualityBadge {
		accentKind = item.QualityKind
		if item.QualityKind == stateDanger {
			responseIcon = remixicon.CircleAlert
		}
	}
	expectedColor := semanticAccentColor(c, stateScale(c, stateSuccess))
	responseColor := semanticAccentColor(c, stateScale(c, accentKind))
	return responseIcon, responseColor, expectedColor
}

func (s *viewState) caseModalBody(c *ui.Context, spec caseModalBodySpec) {
	t := tokens(c)
	if !spec.hasPrompt && !spec.hasResponse && !spec.showExpected {
		ui.Column(c).FillWidth().Grow(1).MinHeight(0).Padding(t.Density.Page).Children(func() {
			infoBanner(c, tr(c, casePromptMissingKey(spec.item.IsReport)))
		})
		return
	}
	if spec.split {
		s.caseModalSplitBody(c, spec)
		return
	}
	s.caseModalSingleBody(c, spec)
}

func (s *viewState) caseModalSplitBody(c *ui.Context, spec caseModalBodySpec) {
	t := tokens(c)
	responseIcon, responseColor, expectedColor := caseResponseStyle(c, spec.item)
	bodyRow := ui.Row(c).FillWidth().Grow(1).MinHeight(0).AlignItems(ui.Stretch).Gap(0)
	bodyH := bodyRow.LayoutBounds().H
	if bodyH <= 0 {
		bodyH = bodyRow.Bounds().H
	}
	if bodyH <= 0 {
		headerChrome := t.Density.Section*2 + badgeRowMinHeight(c)*2 + t.Density.Tight + 3
		bodyH = max(float32(200), spec.maxModalH-headerChrome)
	}
	bodyRow.Children(func() {
		ui.Column(c).Grow(42).MinWidth(0).FillHeight().MinHeight(0).Background(t.Color.Sunken).Children(func() {
			s.renderCasePane(c, casePaneSpec{
				icon: remixicon.FileText, color: t.Color.FgTertiary,
				titleKey: "detail.case_drawer.prompt_title", copyKey: "detail.case_drawer.copy_prompt",
				body: spec.item.Prompt, scrollKey: "case-prompt-scroll-" + spec.item.Key,
				padL: t.Density.Page, padR: t.Density.Section, padB: t.Density.Section,
			})
		})
		cardVerticalDivider(c)
		ui.Column(c).Grow(58).MinWidth(0).FillHeight().MinHeight(0).Background(t.Color.Surface).Children(func() {
			showResponse := spec.hasResponse || spec.showExpected
			if showResponse {
				respBody, respCopy, respMuted := spec.item.Response, "detail.case_drawer.copy_response", false
				if !spec.hasResponse {
					respBody, respCopy, respMuted = tr(c, "detail.case_drawer.response_empty"), "", true
				}
				ui.Column(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: responseIcon, color: responseColor,
						titleKey: "detail.case_drawer.response_title", copyKey: respCopy,
						body: respBody, muted: respMuted, scrollKey: "case-response-scroll-" + spec.item.Key,
						padL: t.Density.Section, padR: t.Density.Page, padB: t.Density.Section,
					})
				})
			}
			if showResponse && spec.showExpected {
				cardDivider(c).Shrink(0)
			}
			if spec.showExpected {
				expectedBox := ui.Column(c).FillWidth().MinHeight(0).Background(t.Color.Sunken)
				if showResponse {
					expectedBox.MaxHeight(max(float32(96), bodyH*0.42)).Shrink(1)
				} else {
					expectedBox.Grow(1)
				}
				expectedBox.Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: remixicon.CircleCheck, color: expectedColor,
						titleKey: "detail.case_drawer.expected_title", copyKey: "detail.case_drawer.copy_expected",
						body: spec.item.ExpectedAnswer, scrollKey: "case-expected-scroll-" + spec.item.Key,
						padL: t.Density.Section, padR: t.Density.Page, padB: t.Density.Section,
					})
				})
			}
		})
	})
}

func (s *viewState) caseModalSingleBody(c *ui.Context, spec caseModalBodySpec) {
	t := tokens(c)
	responseIcon, responseColor, expectedColor := caseResponseStyle(c, spec.item)
	ui.Scroll(c.Key("case-single-scroll-" + spec.item.Key)).FillWidth().Grow(1).MinHeight(0).Children(func() {
		vStack(c, 0, func() {
			if spec.hasPrompt {
				ui.Column(c).FillWidth().MinHeight(124).Background(t.Color.Sunken).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: remixicon.FileText, color: t.Color.FgTertiary,
						titleKey: "detail.case_drawer.prompt_title", copyKey: "detail.case_drawer.copy_prompt",
						body: spec.item.Prompt, padL: t.Density.Page, padR: t.Density.Page, padB: t.Density.Page,
					})
				})
			} else {
				ui.Column(c).FillWidth().Padding(t.Density.Section, t.Density.Page).Children(func() {
					infoBanner(c, tr(c, casePromptMissingKey(spec.item.IsReport)))
				})
			}
			showResponse := spec.hasResponse || spec.showExpected
			if showResponse {
				if spec.hasPrompt {
					cardDivider(c)
				}
				respBody, respCopy, respMuted := spec.item.Response, "detail.case_drawer.copy_response", false
				if !spec.hasResponse {
					respBody, respCopy, respMuted = tr(c, "detail.case_drawer.response_empty"), "", true
				}
				ui.Column(c).FillWidth().MinHeight(124).Background(t.Color.Surface).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: responseIcon, color: responseColor,
						titleKey: "detail.case_drawer.response_title", copyKey: respCopy,
						body: respBody, muted: respMuted, padL: t.Density.Page, padR: t.Density.Page, padB: t.Density.Page,
					})
				})
			}
			if spec.showExpected {
				if spec.hasPrompt || showResponse {
					cardDivider(c)
				}
				ui.Column(c).FillWidth().MinHeight(104).Background(t.Color.Sunken).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: remixicon.CircleCheck, color: expectedColor,
						titleKey: "detail.case_drawer.expected_title", copyKey: "detail.case_drawer.copy_expected",
						body: spec.item.ExpectedAnswer, padL: t.Density.Page, padR: t.Density.Page, padB: t.Density.Page,
					})
				})
			}
		})
	})
}

func (s *viewState) renderCasePane(c *ui.Context, spec casePaneSpec) {
	t := tokens(c)
	s.casePaneHeader(c, spec)
	content := func() {
		bodyColor := t.Color.FgPrimary
		if spec.muted {
			bodyColor = t.Color.FgTertiary
		}
		ui.Column(c).FillWidth().Padding(0, spec.padR, spec.padB, spec.padL).Children(func() {
			ui.Text(c, spec.body).FontSize(t.Type.Body).TextColor(bodyColor).Selectable()
		})
	}
	if spec.scrollKey != "" {
		ui.Scroll(c.Key(spec.scrollKey)).FillWidth().Grow(1).MinHeight(0).Children(content)
		return
	}
	content()
}

func (s *viewState) casePaneHeader(c *ui.Context, spec casePaneSpec) {
	t := tokens(c)
	hRow(c, t.Density.Tight+2, func() {
		components.Icon(c, spec.icon).Size(13, 13).TextColor(spec.color).Shrink(0).Role(ui.RoleNone)
		truncText(c, tr(c, spec.titleKey), t.Type.Caption, 700, t.Color.FgSecondary, false).Grow(1)
		if spec.copyKey != "" {
			caseModalIconButton(c, components.ButtonGhost, remixicon.Copy, 14, tr(c, spec.copyKey), false).OnClick(func() { s.copyCaseText(c, spec.body) })
		}
	}).Padding(t.Density.Stack+2, spec.padR, t.Density.Stack, spec.padL)
}

func isFailedQuality(quality *string) bool {
	q := emptyText(quality)
	return q == "fail" || q == "failed"
}

func bindCaseItemNavigation(item *caseDetailItem, idx, total int, selectIdx func(int)) {
	item.Index, item.Total = idx, total
	if idx > 0 {
		prev := idx - 1
		item.OnPrev = func() { selectIdx(prev) }
	}
	if idx+1 < total {
		next := idx + 1
		item.OnNext = func() { selectIdx(next) }
	}
}

func detailCaseItem(c *ui.Context, item core.CaseProgress) caseDetailItem {
	qKind, hasQBadge := reportQualityBadgeKind(item.QualityState)
	cat, dur := "", ""
	if item.Category != nil && *item.Category != "" {
		cat = categoryLabelFor(c, *item.Category)
	}
	if item.DurationMs != nil {
		dur = formatDurationMs(item.DurationMs)
	}
	return caseDetailItem{
		Key: "detail-" + item.CaseId, CaseID: item.CaseId, Category: cat,
		StateLabel: stateLabel(item.State), StateKind: caseStateKind(item.State),
		QualityText: caseQuality(item), QualityKind: qKind, HasQualityBadge: hasQBadge,
		DurationText: dur, ErrorCategory: emptyText(item.ErrorCategory),
		Prompt: emptyText(item.Prompt), Response: emptyText(item.Response),
		ExpectedAnswer: emptyText(item.ReferenceAnswer), ShowExpected: isFailedQuality(item.QualityState),
	}
}

func reportCaseItem(c *ui.Context, runID string, idx int, req core.ReportRequest) caseDetailItem {
	qKind, hasQBadge := reportQualityBadgeKind(req.Quality)
	dur := ""
	if req.LatencyMS != nil {
		dur = reportScaled(req.LatencyMS, 1000, "s")
	}
	return caseDetailItem{
		Key: fmt.Sprintf("report-%s-%d-%s", runID, idx, req.CaseID), CaseID: reportText(req.CaseID),
		Category:   reportText(categoryLabelFor(c, req.CategoryLabel)),
		StateLabel: reportText(stateLabel(req.State)), StateKind: caseStateKind(req.State),
		QualityText: reportQualityFor(c, req.Quality), QualityKind: qKind, HasQualityBadge: hasQBadge,
		DurationText: dur, Prompt: emptyText(req.Prompt), Response: emptyText(req.Response),
		ExpectedAnswer: emptyText(req.ReferenceAnswer), ShowExpected: isFailedQuality(req.Quality), IsReport: true,
	}
}

func (s *viewState) detailCaseDrawer(c *ui.Context, d *core.RunTaskDetail) {
	open := s.detailCaseID != "" && d != nil && d.Progress != nil
	var item caseDetailItem
	if open {
		cases := d.Progress.Cases
		idx := -1
		for i := range cases {
			if cases[i].CaseId == s.detailCaseID {
				idx = i
				break
			}
		}
		if idx < 0 {
			open, s.detailCaseID = false, ""
		} else {
			s.casesTable.selectedKey = cases[idx].CaseId
			item = detailCaseItem(c, cases[idx])
			bindCaseItemNavigation(&item, idx, len(cases), func(next int) {
				s.detailCaseID, s.casesTable.selectedKey, s.casesTablePage = cases[next].CaseId, cases[next].CaseId, next/50
			})
		}
	}
	s.caseDetailDrawer(c, "detail-case-drawer", &open, item)
	if !open {
		s.detailCaseID = ""
	}
}

func (s *viewState) reportCaseDrawer(c *ui.Context, report *reportViewState, run core.ReportRun) {
	open := report != nil && report.detailCaseOpen && report.detailCaseIndex >= 0 && report.detailCaseIndex < len(run.Requests)
	var item caseDetailItem
	if open {
		idx := report.detailCaseIndex
		report.requests.selectedKey = idx
		item = reportCaseItem(c, run.Source.RunID, idx, run.Requests[idx])
		bindCaseItemNavigation(&item, idx, len(run.Requests), func(next int) {
			report.detailCaseIndex, report.requests.selectedKey, report.requestsPage = next, next, next/reportRequestPageSize
		})
	}
	s.caseDetailDrawer(c, "report-case-drawer", &open, item)
	if !open && report != nil {
		report.detailCaseOpen, report.detailCaseIndex = false, -1
	}
}
