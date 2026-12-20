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
	StateKind       design.StateKind
	QualityText     string
	QualityKind     design.StateKind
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
	return design.WithDisabledTooltip(label, func() ui.Element {
		t := design.TokensOf()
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
		b.Children(func() {
			design.Icon(icon).Style(style.Width(iconSize), style.Height(iconSize), style.NoShrink(true), style.TextColor(iconColor)).Role(ui.RoleNone)
		})
		return b
	})
}

type caseDetailModalStateKey struct{ key string }

type caseDetailModalState struct {
	openSig       *ui.Signal[bool]
	lastSynced    bool
	controlsShown bool
	onClose       func()
	gen           uint64
	scrolls       map[string]*ui.ScrollState
}

func (m *caseDetailModalState) scrollState(scrollKey string) *ui.ScrollState {
	if m == nil || scrollKey == "" {
		return ui.NewScrollState()
	}
	if m.scrolls == nil {
		m.scrolls = map[string]*ui.ScrollState{}
	}
	if st, ok := m.scrolls[scrollKey]; ok && st != nil {
		return st
	}
	st := ui.NewScrollState()
	m.scrolls[scrollKey] = st
	return st
}

func (s *viewState) syncCaseDetailModalState(modalKey string, open bool, onClose func()) *caseDetailModalState {
	st := pageWindowState(caseDetailModalStateKey{key: modalKey}, func() caseDetailModalState {
		return caseDetailModalState{openSig: ui.NewSignal(open).OwnedWrite(), lastSynced: open}
	})
	if st == nil {
		return &caseDetailModalState{openSig: ui.NewSignal(open).OwnedWrite(), lastSynced: open, onClose: onClose}
	}
	if st.openSig == nil {
		st.openSig = ui.NewSignal(open).OwnedWrite()
		st.lastSynced = open
	}
	st.gen++
	myGen := st.gen
	st.onClose = onClose
	ui.OnCleanup(func() {
		if st.gen == myGen {
			st.onClose = nil
		}
	})
	if !open {
		st.controlsShown = false
		clear(st.scrolls)
	}
	st.lastSynced = open
	if st.openSig.Peek() != open {
		st.openSig.Set(open)
	}
	watchChanges(st.openSig.Get, func(next, _ bool) {
		if next == st.lastSynced {
			return
		}
		st.lastSynced = next
		if !next {
			st.controlsShown = false
			clear(st.scrolls)
			if fn := st.onClose; fn != nil {
				fn()
			}
			s.notify()
		}
	})
	return st
}

func (s *viewState) caseDetailDrawer(modalKey string, open bool, item caseDetailItem, onClose func()) {
	t := design.TokensOf()
	st := s.syncCaseDetailModalState(modalKey, open, onClose)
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

	var respBuf *design.StreamBuffer
	if open && (hasResponse || showExpected) {
		respBuf = s.syncCaseResponseBuffer(item)
	}

	ariaTitle := tr("detail.case_drawer.title")
	headerTitle := cmp.Or(item.CaseID, ariaTitle)
	dialogKey := "case-detail-modal"
	if modalKey != "" {
		dialogKey = "case-detail-modal-" + modalKey
	}

	closeModal := func() {
		st.lastSynced = false
		st.controlsShown = false
		clear(st.scrolls)
		if st.openSig.Peek() {
			st.openSig.Set(false)
		}
		if fn := st.onClose; fn != nil {
			fn()
		}
		s.notify()
	}

	studioDialogSig(st.openSig, design.DialogOptions{Key: dialogKey, Label: ariaTitle, Inset: t.Space.Inset.Page}, modalW, func(panel ui.Element) {
		panel.Key(modalKey).Style(
			style.Width(modalW),
			style.Height(maxModalH),
			style.Padding(0),
			style.Gap(0),
			style.Overflow(style.Clip),
		)
		if item.OnPrev != nil {
			onPrev := item.OnPrev
			panel.OverlayShortcut(ui.Alt, ui.KeyLeft, func() {
				onPrev()
				s.notify()
			})
		}
		if item.OnNext != nil {
			onNext := item.OnNext
			panel.OverlayShortcut(ui.Alt, ui.KeyRight, func() {
				onNext()
				s.notify()
			})
		}
		animateControls := !st.controlsShown
		st.controlsShown = true
		s.caseModalHeader(headerTitle, item, animateControls, closeModal)
		cardDivider().Style(style.NoShrink(true))
		s.caseModalBody(caseModalBodySpec{
			item: item, hasPrompt: hasPrompt, hasResponse: hasResponse,
			showExpected: showExpected, split: split, maxModalH: maxModalH,
			respBuf: respBuf, state: st,
		})
	})
}

func (s *viewState) caseModalHeader(headerTitle string, item caseDetailItem, animateControls bool, onClose func()) {
	t := design.TokensOf()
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
					smBadge(item.QualityText, design.StateNeutral, badgeSoft)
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
					smBadge(item.ErrorCategory, design.StateDanger, badgeSoft)
				}
			}).Style(style.MinHeight(rowMinH))
		})

		controlsRow := ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
		if animateControls {
			design.PreviewControlsEntrance(controlsRow)
		}
		design.TooltipGroup(controlsRow, func() {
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
