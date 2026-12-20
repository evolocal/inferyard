package pages

import (
	"cmp"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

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
	respBuf      *design.StreamBuffer
	state        *caseDetailModalState
}

type casePaneSpec struct {
	icon      func() *ui.SVG
	color     style.Color
	titleKey  string
	copyKey   string
	body      string
	muted     bool
	scrollKey string
	scroll    *ui.ScrollState
	streamKey string
	streamBuf *design.StreamBuffer
	padStart  float32
	padEnd    float32
	padBottom float32
}

func caseResponseStyle(item caseDetailItem) (func() *ui.SVG, style.Color, style.Color) {
	accentKind, responseIcon := design.StateActive, remixicon.CircleCheck
	if item.HasQualityBadge {
		accentKind = item.QualityKind
		if item.QualityKind == design.StateDanger {
			responseIcon = remixicon.CircleAlert
		}
	}
	expectedColor := semanticAccentColor(design.StateScale(design.StateSuccess))
	responseColor := semanticAccentColor(design.StateScale(accentKind))
	return responseIcon, responseColor, expectedColor
}

func (s *viewState) caseModalBody(spec caseModalBodySpec) {
	t := design.TokensOf()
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
	t := design.TokensOf()
	responseIcon, responseColor, expectedColor := caseResponseStyle(spec.item)
	respBuf := spec.respBuf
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
			promptScrollKey := "case-prompt-scroll-" + spec.item.Key
			s.renderCasePane(casePaneSpec{
				icon: remixicon.FileText, color: t.Color.FgTertiary,
				titleKey: "detail.case_drawer.prompt_title", copyKey: "detail.case_drawer.copy_prompt",
				body: spec.item.Prompt, scrollKey: promptScrollKey, scroll: spec.state.scrollState(promptScrollKey),
				padStart: t.Space.Inset.Page, padEnd: t.Space.Inset.Surface, padBottom: t.Space.Inset.Surface,
			})
		})
		cardVerticalDivider()
		ui.Column().Style(style.Grow(58), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0), style.Background(t.Color.Surface)).Children(func() {
			showResponse := spec.hasResponse || spec.showExpected
			if showResponse {
				respBody, respMuted, respBufVal := caseResponseDisplay(spec, respBuf)
				respScrollKey := "case-response-scroll-" + spec.item.Key
				ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).Children(func() {
					s.renderCasePane(casePaneSpec{
						icon: responseIcon, color: responseColor,
						titleKey: "detail.case_drawer.response_title", copyKey: "detail.case_drawer.copy_response",
						body: respBody, muted: respMuted, scrollKey: respScrollKey, scroll: spec.state.scrollState(respScrollKey),
						streamKey: spec.item.Key, streamBuf: respBufVal,
						padStart: t.Space.Inset.Surface, padEnd: t.Space.Inset.Page, padBottom: t.Space.Inset.Surface,
					})
				})
			}
			if spec.showExpected {
				cardDivider().Style(style.NoShrink(true))
				expectedBox := ui.Column().Style(style.Width(style.Fill), style.MinHeight(0), style.Background(t.Color.Sunken), style.MaxHeight(max(float32(96), bodyH*0.42)), style.Shrink(1))
				expectedBox.Children(func() {
					expectedScrollKey := "case-expected-scroll-" + spec.item.Key
					s.renderCasePane(casePaneSpec{
						icon: remixicon.CircleCheck, color: expectedColor,
						titleKey: "detail.case_drawer.expected_title", copyKey: "detail.case_drawer.copy_expected",
						body: spec.item.ExpectedAnswer, scrollKey: expectedScrollKey, scroll: spec.state.scrollState(expectedScrollKey),
						padStart: t.Space.Inset.Surface, padEnd: t.Space.Inset.Page, padBottom: t.Space.Inset.Surface,
					})
				})
			}
		})
	})
}

func (s *viewState) caseModalSingleBody(spec caseModalBodySpec) {
	t := design.TokensOf()
	responseIcon, responseColor, expectedColor := caseResponseStyle(spec.item)
	respBuf := spec.respBuf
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
	singleScrollKey := "case-single-scroll-" + spec.item.Key
	if respBuf != nil {
		renderStreamedScrollWrap(singleScrollKey, respBuf, body)
		return
	}
	ui.ScrollView().Key(singleScrollKey).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).TrackScroll(spec.state.scrollState(singleScrollKey)).Children(body)
}

func caseResponseDisplay(spec caseModalBodySpec, respBuf *design.StreamBuffer) (string, bool, *design.StreamBuffer) {
	if spec.hasResponse || (respBuf != nil && respBuf.Streaming()) {
		return spec.item.Response, false, respBuf
	}
	return tr("detail.case_drawer.response_empty"), true, nil
}

func (s *viewState) renderCasePane(spec casePaneSpec) {
	t := design.TokensOf()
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
			sc := ui.ScrollView().Key(spec.scrollKey).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
			if spec.scroll != nil {
				sc.TrackScroll(spec.scroll)
			}
			sc.Children(content)
			return
		}
		renderStreamedScrollWrap(spec.scrollKey, spec.streamBuf, content)
		return
	}
	content()
}

func (s *viewState) casePaneHeader(spec casePaneSpec) {
	t := design.TokensOf()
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
