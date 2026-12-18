package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) copyCaseText(content string) {
	s.copyToClipboardKeys(content, "detail.case_drawer.copied", "detail.case_drawer.copy_failed")
}

func caseModalIconButton(variant design.ButtonVariant, icon func() *ui.SVG, iconSize float32, label string, disabled bool) ui.Element {
	return withDisabledTooltip(label, func() ui.Element {
		t := tokens()
		attrs := []style.Attr{
			style.Width(28),
			style.Height(28),
			style.Padding(0),
			style.Radius(t.Radius.Control),
		}
		iconColor := t.Color.FgSecondary
		if variant == design.ButtonOutline {
			if disabled {
				iconColor = t.Color.FgTertiary
				attrs = append(attrs,
					style.Background(t.Color.Sunken),
					style.BorderWidth(1),
					style.BorderColor(t.Color.BorderDefault),
				)
			} else {
				iconColor = t.Color.FgPrimary
				attrs = append(attrs,
					style.Background(t.Color.Surface),
					style.Hover(style.Background(t.Color.SurfaceHover)),
					style.Pressed(style.Background(t.Color.SurfacePressed)),
					style.BorderWidth(1),
					style.BorderColor(t.Color.BorderDefault),
				)
			}
		} else if disabled {
			iconColor = t.Color.FgTertiary
		} else {
			attrs = append(attrs,
				style.TextColor(t.Color.FgSecondary),
				style.Hover(style.TextColor(t.Color.FgPrimary)),
				style.Pressed(style.TextColor(t.Color.FgPrimary)),
			)
		}
		b := design.Button("", variant).Style(attrs...).Label(label).Disabled(disabled)
		b.Children(func() { remixicon.Icon(icon, iconSize, iconColor, b) })
		return b
	})
}

func (s *viewState) caseDetailDrawer(modalKey string, open bool, item caseDetailItem, onClose func()) {
	if !open {
		return
	}

	t := tokens()
	sz := currentWindowSize()
	winW, winH := sz.Width, sz.Height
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

	ariaTitle := tr("detail.case_drawer.title")
	headerTitle := cmp.Or(item.CaseID, ariaTitle)
	requestRecede()

	closeModal := func() {
		if onClose != nil {
			onClose()
		}
		s.notify()
	}

	ui.Overlay(func() {
		ui.Box().Key(modalKey+"-scrim").Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Background(t.Color.Backdrop), scrimTransition(motionPreview))
		back := ui.Row().Key(modalKey).Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.Page)).Modal()
		back.OnClick(closeModal).OverlayShortcut(0, ui.KeyEscape, closeModal)
		if item.OnPrev != nil {
			onPrev := item.OnPrev
			back.OverlayShortcut(ui.Alt, ui.KeyLeft, func() {
				onPrev()
				s.notify()
			})
		}
		if item.OnNext != nil {
			onNext := item.OnNext
			back.OverlayShortcut(ui.Alt, ui.KeyRight, func() {
				onNext()
				s.notify()
			})
		}
		back.Children(func() {
			panel := applyShadow(
				ui.Column().Lang(uiLang()).Role(ui.RoleDialog).Label(ariaTitle).
					Style(style.Width(modalW), style.MaxWidth(style.Percent(94)), style.Height(maxModalH), style.Padding(0), style.Gap(0), style.Background(t.Color.Elevated), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Radius(t.Radius.Modal), style.Overflow(style.Clip), style.TextColor(t.Color.FgPrimary)),
				t.Elevation.LG,
			)
			panel.OnClick(func() {})
			panel.Children(func() {
				s.caseModalHeader(headerTitle, item, closeModal)
				cardDivider().Style(style.NoShrink(true))
				s.caseModalBody(caseModalBodySpec{
					item: item, hasPrompt: hasPrompt, hasResponse: hasResponse,
					showExpected: showExpected, split: split, maxModalH: maxModalH,
				})
			})
			previewEntrance(panel)
		})
	})
}

func (s *viewState) caseModalHeader(headerTitle string, item caseDetailItem, onClose func()) {
	t := tokens()
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.Surface, t.Space.Inset.Page), style.Background(t.Color.Elevated)).Children(func() {
		vGrow(t.Space.Rel.Tight, func() {
			rowMinH := badgeRowMinHeight()
			hWrap(t.Space.Rel.Tight, func() {
				truncTextMiddle(headerTitle, currentTheme().Rem(1.25), 700, t.Color.FgPrimary, true).Style(style.MaxWidth(style.Percent(100))).Selectable()
				if item.StateLabel != "" {
					smBadge(item.StateLabel, item.StateKind, badgeDot)
				}
				if item.HasQualityBadge && item.QualityText != "" {
					smBadge(item.QualityText, item.QualityKind, badgeSoft)
				} else if item.QualityText != "" && item.QualityText != "—" {
					smBadge(item.QualityText, stateNeutral, badgeSoft)
				}
			}).Style(style.MinHeight(rowMinH))
			hWrap(t.Space.Rel.Group, func() {
				if item.Category != "" && item.Category != "—" {
					hCenter(t.Space.Rel.Atomic, func() {
						design.Icon(remixicon.Layers).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
						secondaryCaption(item.Category).Style(style.SingleLine(true))
					})
				}
				if item.DurationText != "" && item.DurationText != "—" {
					hCenter(t.Space.Rel.Atomic, func() {
						design.Icon(remixicon.Clock).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
						captionNum(item.DurationText).Style(style.SingleLine(true))
					})
				}
				if item.ErrorCategory != "" {
					smBadge(item.ErrorCategory, stateDanger, badgeSoft)
				}
			}).Style(style.MinHeight(rowMinH))
		})

		studioTooltipGroup(previewControlsEntrance(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))), func() {
			if item.Total > 1 {
				counterW := tabularSampleWidth(fmt.Sprintf("%d / %d", item.Total, item.Total), t.Type.Caption, 400)
				hCenter(t.Space.Rel.Tight, func() {
					prevBtn := caseModalIconButton(design.ButtonOutline, remixicon.ArrowLeft, 13, tr("detail.case_drawer.prev_case"), item.OnPrev == nil)
					if item.OnPrev != nil {
						onPrev := item.OnPrev
						prevBtn.OnClick(func() {
							onPrev()
							s.notify()
						})
					}
					ui.Box().Style(style.MinWidth(counterW), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						captionNum(fmt.Sprintf("%d / %d", item.Index+1, item.Total)).Style(style.SingleLine(true))
					})
					nextBtn := caseModalIconButton(design.ButtonOutline, remixicon.ArrowRight, 13, tr("detail.case_drawer.next_case"), item.OnNext == nil)
					if item.OnNext != nil {
						onNext := item.OnNext
						nextBtn.OnClick(func() {
							onNext()
							s.notify()
						})
					}
				})
				ui.Box().Style(style.Width(1), style.Height(18), style.NoShrink(true), style.Background(t.Color.BorderSubtle))
			}
			closeBtn := caseModalIconButton(design.ButtonGhost, remixicon.X, 15, tr("common.close"), false)
			if onClose != nil {
				closeBtn.OnClick(onClose)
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
	color     style.Color
	titleKey  string
	copyKey   string
	body      string
	muted     bool
	scrollKey string
	streamKey string
	streamBuf *design.StreamBuffer
	padStart  float32
	padEnd    float32
	padBottom float32
}

func caseResponseStyle(item caseDetailItem) (func() *ui.SVG, style.Color, style.Color) {
	accentKind, responseIcon := stateActive, remixicon.CircleCheck
	if item.HasQualityBadge {
		accentKind = item.QualityKind
		if item.QualityKind == stateDanger {
			responseIcon = remixicon.CircleAlert
		}
	}
	expectedColor := semanticAccentColor(stateScale(stateSuccess))
	responseColor := semanticAccentColor(stateScale(accentKind))
	return responseIcon, responseColor, expectedColor
}

func (s *viewState) caseModalBody(spec caseModalBodySpec) {
	t := tokens()
	if !spec.hasPrompt && !spec.hasResponse && !spec.showExpected {
		ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Padding(t.Space.Inset.Page)).Children(func() {
			infoBanner(tr(casePromptMissingKey(spec.item.IsReport)))
		})
		return
	}
	if spec.split {
		s.caseModalSplitBody(spec)
		return
	}
	s.caseModalSingleBody(spec)
}

func (s *viewState) caseModalSplitBody(spec caseModalBodySpec) {
	t := tokens()
	responseIcon, responseColor, expectedColor := caseResponseStyle(spec.item)
	respBuf := s.syncCaseResponseBuffer(spec.item)
	bodyRow := ui.Row().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Align(style.Stretch), style.Gap(0))
	bodyH := bodyRow.LayoutBounds().H
	if bodyH <= 0 {
		bodyH = bodyRow.Bounds().H
	}
	if bodyH <= 0 {
		headerChrome := t.Space.Rel.Section*2 + badgeRowMinHeight()*2 + t.Space.Rel.Atomic + 3
		bodyH = max(float32(200), spec.maxModalH-headerChrome)
	}
	bodyRow.Children(func() {
		ui.Column().Style(style.Grow(42), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0), style.Background(t.Color.Sunken)).Children(func() {
			s.renderCasePane(casePaneSpec{
				icon: remixicon.FileText, color: t.Color.FgTertiary,
				titleKey: "detail.case_drawer.prompt_title", copyKey: "detail.case_drawer.copy_prompt",
				body: spec.item.Prompt, scrollKey: "case-prompt-scroll-" + spec.item.Key,
				padStart: t.Space.Inset.Page, padEnd: t.Space.Inset.Surface, padBottom: t.Space.Inset.Surface,
			})
		})
		cardVerticalDivider()
		ui.Column().Style(style.Grow(58), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0), style.Background(t.Color.Surface)).Children(func() {
			showResponse := spec.hasResponse || spec.showExpected
			if showResponse {
				respBody, respMuted, respBufVal := caseResponseDisplay(spec, respBuf)
				ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
					s.renderCasePane(casePaneSpec{
						icon: responseIcon, color: responseColor,
						titleKey: "detail.case_drawer.response_title", copyKey: "detail.case_drawer.copy_response",
						body: respBody, muted: respMuted, scrollKey: "case-response-scroll-" + spec.item.Key,
						streamKey: spec.item.Key, streamBuf: respBufVal,
						padStart: t.Space.Inset.Surface, padEnd: t.Space.Inset.Page, padBottom: t.Space.Inset.Surface,
					})
				})
			}
			if spec.showExpected {
				cardDivider().Style(style.NoShrink(true))
				expectedBox := ui.Column().Style(style.Width(style.Fill), style.MinHeight(0), style.Background(t.Color.Sunken), style.MaxHeight(max(float32(96), bodyH*0.42)), style.Shrink(1))
				expectedBox.Children(func() {
					s.renderCasePane(casePaneSpec{
						icon: remixicon.CircleCheck, color: expectedColor,
						titleKey: "detail.case_drawer.expected_title", copyKey: "detail.case_drawer.copy_expected",
						body: spec.item.ExpectedAnswer, scrollKey: "case-expected-scroll-" + spec.item.Key,
						padStart: t.Space.Inset.Surface, padEnd: t.Space.Inset.Page, padBottom: t.Space.Inset.Surface,
					})
				})
			}
		})
	})
}

func (s *viewState) caseModalSingleBody(spec caseModalBodySpec) {
	t := tokens()
	responseIcon, responseColor, expectedColor := caseResponseStyle(spec.item)
	respBuf := s.syncCaseResponseBuffer(spec.item)
	body := func() {
		vStack(0, func() {
			if spec.hasPrompt {
				ui.Column().Style(style.Width(style.Fill), style.MinHeight(124), style.Background(t.Color.Sunken)).Children(func() {
					s.renderCasePane(casePaneSpec{
						icon: remixicon.FileText, color: t.Color.FgTertiary,
						titleKey: "detail.case_drawer.prompt_title", copyKey: "detail.case_drawer.copy_prompt",
						body: spec.item.Prompt, padStart: t.Space.Inset.Page, padEnd: t.Space.Inset.Page, padBottom: t.Space.Inset.Page,
					})
				})
			} else {
				ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.Surface, t.Space.Inset.Page)).Children(func() {
					infoBanner(tr(casePromptMissingKey(spec.item.IsReport)))
				})
			}
			showResponse := spec.hasResponse || spec.showExpected
			if showResponse {
				if spec.hasPrompt {
					cardDivider()
				}
				respBody, respMuted, respBufVal := caseResponseDisplay(spec, respBuf)
				ui.Column().Style(style.Width(style.Fill), style.MinHeight(124), style.Background(t.Color.Surface)).Children(func() {
					s.renderCasePane(casePaneSpec{
						icon: responseIcon, color: responseColor,
						titleKey: "detail.case_drawer.response_title", copyKey: "detail.case_drawer.copy_response",
						body: respBody, muted: respMuted, streamKey: spec.item.Key, streamBuf: respBufVal,
						padStart: t.Space.Inset.Page, padEnd: t.Space.Inset.Page, padBottom: t.Space.Inset.Page,
					})
				})
			}
			if spec.showExpected {
				cardDivider()
				ui.Column().Style(style.Width(style.Fill), style.MinHeight(104), style.Background(t.Color.Sunken)).Children(func() {
					s.renderCasePane(casePaneSpec{
						icon: remixicon.CircleCheck, color: expectedColor,
						titleKey: "detail.case_drawer.expected_title", copyKey: "detail.case_drawer.copy_expected",
						body: spec.item.ExpectedAnswer, padStart: t.Space.Inset.Page, padEnd: t.Space.Inset.Page, padBottom: t.Space.Inset.Page,
					})
				})
			}
		})
	}
	if respBuf != nil {
		renderStreamedScrollWrap("case-single-scroll-"+spec.item.Key, respBuf, body)
		return
	}
	ui.ScrollView().Key("case-single-scroll-"+spec.item.Key).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(body)
}

func caseResponseDisplay(spec caseModalBodySpec, respBuf *design.StreamBuffer) (string, bool, *design.StreamBuffer) {
	if spec.hasResponse || (respBuf != nil && respBuf.Streaming()) {
		return spec.item.Response, false, respBuf
	}
	return tr("detail.case_drawer.response_empty"), true, nil
}

func (s *viewState) renderCasePane(spec casePaneSpec) {
	t := tokens()
	s.casePaneHeader(spec)
	content := func() {
		col := ui.Column().Style(style.Width(style.Fill), style.PaddingStart(spec.padStart), style.PaddingEnd(spec.padEnd), style.PaddingBottom(spec.padBottom))
		if spec.streamBuf != nil {
			col.Busy(spec.streamBuf.Streaming() || !spec.streamBuf.Settled())
		}
		col.Children(func() {
			if spec.streamBuf == nil {
				bodyColor := t.Color.FgPrimary
				if spec.muted {
					bodyColor = t.Color.FgTertiary
				}
				ui.Text(spec.body).Style(style.FontSize(t.Type.Body), style.TextColor(bodyColor)).Selectable()
				return
			}
			renderStreamedBodyWithWait(
				"case-resp-"+cmp.Or(spec.streamKey, spec.scrollKey),
				spec.streamBuf,
				ui.Font{Family: geistFontFamily, Size: t.Type.Body, Lang: uiLang()},
				t.Color.FgPrimary,
				tr("chat.wait.thinking"),
			)
		})
	}
	if spec.scrollKey != "" {
		if spec.streamBuf == nil {
			ui.ScrollView().Key(spec.scrollKey).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(content)
			return
		}
		renderStreamedScrollWrap(spec.scrollKey, spec.streamBuf, content)
		return
	}
	content()
}

func (s *viewState) casePaneHeader(spec casePaneSpec) {
	t := tokens()
	hRow(t.Space.Rel.Tight, func() {
		design.Icon(spec.icon).Style(style.Width(13), style.Height(13), style.TextColor(spec.color), style.NoShrink(true)).Role(ui.RoleNone)
		truncText(tr(spec.titleKey), t.Type.Caption, 700, t.Color.FgSecondary, false).Style(style.Grow(1))
		copyDisabled := spec.muted || strings.TrimSpace(spec.body) == "" || (spec.streamBuf != nil && spec.streamBuf.Streaming())
		caseModalIconButton(design.ButtonGhost, remixicon.Copy, 14, tr(spec.copyKey), copyDisabled).OnClick(func() {
			s.copyCaseText(spec.body)
			s.notify()
		})
	}).Style(style.PaddingTop(t.Space.Inset.Surface), style.PaddingBottom(t.Space.Inset.NestedX), style.PaddingStart(spec.padStart), style.PaddingEnd(spec.padEnd))
}
