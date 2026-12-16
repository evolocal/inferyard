package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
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
	IsLiveStreaming bool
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

	hasPrompt := strings.TrimSpace(item.Prompt) != ""
	hasResponse := strings.TrimSpace(item.Response) != "" || item.IsLiveStreaming
	showExpected := item.ShowExpected && strings.TrimSpace(item.ExpectedAnswer) != ""
	split := hasPrompt && (hasResponse || showExpected) && winW >= 860

	modalW := pick(winW >= 860, min(float32(940), max(float32(720), winW-80)), min(float32(640), max(float32(360), winW-80)))
	maxModalH := min(float32(680), max(float32(340), winH-96))

	ariaTitle := tr(c, "detail.case_drawer.title")
	headerTitle := cmp.Or(item.CaseID, ariaTitle)
	requestRecede(c)

	ui.Overlay(c, func() {
		ui.Box(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).Background(t.Color.Backdrop).Transition(scrimTransition(c, motionPreview))
		back := ui.Row(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).AlignItems(ui.Center).Justify(ui.Center).Padding(t.Space.Inset.Page).Modal()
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
	ui.Row(c).FillWidth().MinWidth(0).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Group).
		Padding(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Inset.Surface, t.Space.Inset.Page).
		Background(t.Color.Elevated).Children(func() {
		vGrow(c, t.Space.Rel.Tight, func() {
			rowMinH := badgeRowMinHeight(c)
			hWrap(c, t.Space.Rel.Tight, func() {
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
			hWrap(c, t.Space.Rel.Group, func() {
				if item.Category != "" && item.Category != "—" {
					hCenter(c, t.Space.Rel.Atomic, func() {
						components.Icon(c, remixicon.Layers).Size(12, 12).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
						secondaryCaption(c, item.Category).SingleLine()
					})
				}
				if item.DurationText != "" && item.DurationText != "—" {
					hCenter(c, t.Space.Rel.Atomic, func() {
						components.Icon(c, remixicon.Clock).Size(12, 12).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
						captionNum(c, item.DurationText).SingleLine()
					})
				}
				if item.ErrorCategory != "" {
					smBadge(c, item.ErrorCategory, stateDanger, badgeSoft)
				}
			}).MinHeight(rowMinH)
		})

		studioTooltipGroup(c, previewControlsEntrance(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight)), func() {
			if item.Total > 1 {
				counterW := tabularSampleWidth(c, fmt.Sprintf("%d / %d", item.Total, item.Total), t.Type.Caption, 400)
				hCenter(c, t.Space.Rel.Tight, func() {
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
	streamKey string
	streamBuf *design.StreamBuffer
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
		ui.Column(c).FillWidth().Grow(1).MinHeight(0).Padding(t.Space.Inset.Page).Children(func() {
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
	respBuf := s.syncCaseResponseBuffer(c, spec.item)
	bodyRow := ui.Row(c).FillWidth().Grow(1).MinHeight(0).AlignItems(ui.Stretch).Gap(0)
	bodyH := bodyRow.LayoutBounds().H
	if bodyH <= 0 {
		bodyH = bodyRow.Bounds().H
	}
	if bodyH <= 0 {
		headerChrome := t.Space.Rel.Section*2 + badgeRowMinHeight(c)*2 + t.Space.Rel.Atomic + 3
		bodyH = max(float32(200), spec.maxModalH-headerChrome)
	}
	bodyRow.Children(func() {
		ui.Column(c).Grow(42).MinWidth(0).FillHeight().MinHeight(0).Background(t.Color.Sunken).Children(func() {
			s.renderCasePane(c, casePaneSpec{
				icon: remixicon.FileText, color: t.Color.FgTertiary,
				titleKey: "detail.case_drawer.prompt_title", copyKey: "detail.case_drawer.copy_prompt",
				body: spec.item.Prompt, scrollKey: "case-prompt-scroll-" + spec.item.Key,
				padL: t.Space.Inset.Page, padR: t.Space.Inset.Surface, padB: t.Space.Inset.Surface,
			})
		})
		cardVerticalDivider(c)
		ui.Column(c).Grow(58).MinWidth(0).FillHeight().MinHeight(0).Background(t.Color.Surface).Children(func() {
			showResponse := spec.hasResponse || spec.showExpected
			if showResponse {
				respBody, respMuted, respBufVal := caseResponseDisplay(c, spec, respBuf)
				ui.Column(c).FillWidth().Grow(1).MinHeight(0).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: responseIcon, color: responseColor,
						titleKey: "detail.case_drawer.response_title", copyKey: "detail.case_drawer.copy_response",
						body: respBody, muted: respMuted, scrollKey: "case-response-scroll-" + spec.item.Key,
						streamKey: spec.item.Key, streamBuf: respBufVal,
						padL: t.Space.Inset.Surface, padR: t.Space.Inset.Page, padB: t.Space.Inset.Surface,
					})
				})
			}
			if spec.showExpected {
				cardDivider(c).Shrink(0)
				expectedBox := ui.Column(c).FillWidth().MinHeight(0).Background(t.Color.Sunken).
					MaxHeight(max(float32(96), bodyH*0.42)).Shrink(1)
				expectedBox.Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: remixicon.CircleCheck, color: expectedColor,
						titleKey: "detail.case_drawer.expected_title", copyKey: "detail.case_drawer.copy_expected",
						body: spec.item.ExpectedAnswer, scrollKey: "case-expected-scroll-" + spec.item.Key,
						padL: t.Space.Inset.Surface, padR: t.Space.Inset.Page, padB: t.Space.Inset.Surface,
					})
				})
			}
		})
	})
}

func (s *viewState) caseModalSingleBody(c *ui.Context, spec caseModalBodySpec) {
	t := tokens(c)
	responseIcon, responseColor, expectedColor := caseResponseStyle(c, spec.item)
	respBuf := s.syncCaseResponseBuffer(c, spec.item)
	body := func() {
		vStack(c, 0, func() {
			if spec.hasPrompt {
				ui.Column(c).FillWidth().MinHeight(124).Background(t.Color.Sunken).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: remixicon.FileText, color: t.Color.FgTertiary,
						titleKey: "detail.case_drawer.prompt_title", copyKey: "detail.case_drawer.copy_prompt",
						body: spec.item.Prompt, padL: t.Space.Inset.Page, padR: t.Space.Inset.Page, padB: t.Space.Inset.Page,
					})
				})
			} else {
				ui.Column(c).FillWidth().Padding(t.Space.Inset.Surface, t.Space.Inset.Page).Children(func() {
					infoBanner(c, tr(c, casePromptMissingKey(spec.item.IsReport)))
				})
			}
			showResponse := spec.hasResponse || spec.showExpected
			if showResponse {
				if spec.hasPrompt {
					cardDivider(c)
				}
				respBody, respMuted, respBufVal := caseResponseDisplay(c, spec, respBuf)
				ui.Column(c).FillWidth().MinHeight(124).Background(t.Color.Surface).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: responseIcon, color: responseColor,
						titleKey: "detail.case_drawer.response_title", copyKey: "detail.case_drawer.copy_response",
						body: respBody, muted: respMuted, streamKey: spec.item.Key, streamBuf: respBufVal,
						padL: t.Space.Inset.Page, padR: t.Space.Inset.Page, padB: t.Space.Inset.Page,
					})
				})
			}
			if spec.showExpected {
				cardDivider(c)
				ui.Column(c).FillWidth().MinHeight(104).Background(t.Color.Sunken).Children(func() {
					s.renderCasePane(c, casePaneSpec{
						icon: remixicon.CircleCheck, color: expectedColor,
						titleKey: "detail.case_drawer.expected_title", copyKey: "detail.case_drawer.copy_expected",
						body: spec.item.ExpectedAnswer, padL: t.Space.Inset.Page, padR: t.Space.Inset.Page, padB: t.Space.Inset.Page,
					})
				})
			}
		})
	}
	if respBuf != nil {
		renderStreamedScrollWrap(c, "case-single-scroll-"+spec.item.Key, respBuf, body)
		return
	}
	ui.Scroll(c.Key("case-single-scroll-" + spec.item.Key)).FillWidth().Grow(1).MinHeight(0).Children(body)
}

func caseResponseDisplay(c *ui.Context, spec caseModalBodySpec, respBuf *design.StreamBuffer) (string, bool, *design.StreamBuffer) {
	if spec.hasResponse || (respBuf != nil && respBuf.Streaming()) {
		return spec.item.Response, false, respBuf
	}
	return tr(c, "detail.case_drawer.response_empty"), true, nil
}

func (s *viewState) renderCasePane(c *ui.Context, spec casePaneSpec) {
	t := tokens(c)
	s.casePaneHeader(c, spec)
	content := func() {
		col := ui.Column(c).FillWidth().Padding(0, spec.padR, spec.padB, spec.padL)
		if spec.streamBuf != nil {
			col.Busy(spec.streamBuf.Streaming() || !spec.streamBuf.Settled())
		}
		col.Children(func() {
			if spec.streamBuf == nil {
				bodyColor := t.Color.FgPrimary
				if spec.muted {
					bodyColor = t.Color.FgTertiary
				}
				ui.Text(c, spec.body).FontSize(t.Type.Body).TextColor(bodyColor).Selectable()
				return
			}
			renderStreamedBodyWithWait(
				c,
				"case-resp-"+cmp.Or(spec.streamKey, spec.scrollKey),
				spec.streamBuf,
				ui.Font{Family: geistFontFamily, Size: t.Type.Body, Lang: uiLang(c)},
				t.Color.FgPrimary,
				tr(c, "chat.wait.thinking"),
			)
		})
	}
	if spec.scrollKey != "" {
		if spec.streamBuf == nil {
			ui.Scroll(c.Key(spec.scrollKey)).FillWidth().Grow(1).MinHeight(0).Children(content)
			return
		}
		renderStreamedScrollWrap(c, spec.scrollKey, spec.streamBuf, content)
		return
	}
	content()
}

func (s *viewState) casePaneHeader(c *ui.Context, spec casePaneSpec) {
	t := tokens(c)
	hRow(c, t.Space.Rel.Tight, func() {
		components.Icon(c, spec.icon).Size(13, 13).TextColor(spec.color).Shrink(0).Role(ui.RoleNone)
		truncText(c, tr(c, spec.titleKey), t.Type.Caption, 700, t.Color.FgSecondary, false).Grow(1)
		copyDisabled := spec.muted || strings.TrimSpace(spec.body) == "" || (spec.streamBuf != nil && spec.streamBuf.Streaming())
		caseModalIconButton(c, components.ButtonGhost, remixicon.Copy, 14, tr(c, spec.copyKey), copyDisabled).OnClick(func() { s.copyCaseText(c, spec.body) })
	}).Padding(t.Space.Inset.Surface, spec.padR, t.Space.Inset.NestedX, spec.padL)
}
