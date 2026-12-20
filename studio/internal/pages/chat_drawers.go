package pages

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatDrawers() {
	s.renderChatHistoryDrawer()
	s.renderChatParamsDrawer()
}

func (s *viewState) renderChatHistoryDrawer() {
	targets := s.chatTargets()
	drawer(&s.chat.historyOpen, drawerOptions{
		Title: tr("chat.history.title"),
		Width: currentTheme().Space(94),
	}, func(_ ui.Element) {
		t := design.TokensOf()
		querySig := bindSignal(&s.chat.historyQuery, false)
		searchPH := tr("chat.history.search_placeholder")
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			studioTextBox(&s.chat.historyQuery, design.TextBoxOptions{
				LeadingIcon: remixicon.Search(),
				Placeholder: searchPH,
			}).Key("chat-history-search").Style(style.Grow(1), style.MinWidth(140)).Label(searchPH)
			tactileLabeledButton(labeledActionPrimary, remixicon.Plus, tr("chat.action.new_chat")).
				OnClick(func() {
					s.chatNewSession()
					s.notify()
				})
		})
		var groupFn func(float32) string
		drawerScrollScaffoldWithOptions("chat-history-list", design.DrawerScrollOptions{
			GroupLabel: func(scrollY float32) string {
				if groupFn != nil {
					return groupFn(scrollY)
				}
				return ""
			},
		}, func() {
			ui.Dynamic(func() {
				query := strings.ToLower(strings.TrimSpace(querySig.Get()))
				shown := 0
				now := time.Now()
				rowsHost := ui.Column().Key("chat-history-rows-host").Style(style.Width(style.Fill))
				anchors := make([]scrollGroupAnchor, 0, len(s.chat.sessions))
				design.TooltipGroup(rowsHost, func() {
					staggerColumn("chat-history-rows", t.Space.Rel.Atomic, func(items *design.StaggerList) {
						for _, sess := range s.chat.sessions {
							sess := sess
							title := s.chatSessionTitle(sess)
							if query != "" && !strings.Contains(strings.ToLower(title), query) {
								continue
							}
							shown++
							var rowEl ui.Element
							items.Item("chat-sess-"+sess.ID, func() {
								rowEl = s.renderChatHistoryRow(sess, targets)
							})
							if lbl := recencyGroupLabel(now, sess.UpdatedAt); lbl != "" {
								anchors = append(anchors, scrollGroupAnchor{label: lbl, target: rowEl})
							}
						}
					})
					collapseReveal("chat-history-empty", shown == 0, 0, func() {
						sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
							ui.Text(tr("chat.history.empty")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
						})
					})
				})
				groupFn = buildGroupLabelLookupFromParent(anchors)
			})
		}, nil)
	})
}

type chatHistoryRowInfo struct {
	title, targetModel, turnsAndTime, fullMeta string
	active                                     bool
}

func (s *viewState) chatHistoryRowInfo(sess core.ChatSession, targets []chatTarget) chatHistoryRowInfo {
	targetModel := ""
	for _, tgt := range targets {
		if tgt.ID == sess.TargetID {
			targetModel = tgt.ModelName
			break
		}
	}
	turnsAndTimeParts := make([]string, 0, 2)
	turnsAndTimeParts = append(turnsAndTimeParts, trf("chat.history.turns", "count", len(sess.Messages)))
	if rel := formatChatRelativeTime(time.Now(), sess.UpdatedAt); rel != "" {
		turnsAndTimeParts = append(turnsAndTimeParts, rel)
	}
	turnsAndTime := strings.Join(turnsAndTimeParts, " · ")
	fullMeta := turnsAndTime
	if targetModel != "" {
		fullMeta = targetModel + " · " + turnsAndTime
	}
	return chatHistoryRowInfo{
		title:        s.chatSessionTitle(sess),
		targetModel:  targetModel,
		turnsAndTime: turnsAndTime,
		fullMeta:     fullMeta,
		active:       sess.ID == s.chat.activeSessionID,
	}
}

func (s *viewState) renderChatHistorySelectButton(sessID string, info chatHistoryRowInfo) {
	t := design.TokensOf()
	selectBtn := ui.Column().Key("chat-sess-open-"+sessID).Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).
		Role(ui.RoleButton).Focusable().AccessSelected(info.active).Label(info.title + " · " + info.fullMeta)
	selectBtn.OnClick(func() {
		s.chatSelectSession(sessID)
		s.notify()
	})
	selectBtn.Children(func() {
		titleAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)}
		if info.active {
			titleAttrs = append(titleAttrs, style.FontWeight(600))
		}
		ui.Text(info.title).Style(titleAttrs...).TruncateMiddle()
		hRow(t.Space.Rel.Atomic, func() {
			if info.targetModel != "" {
				ui.Text(info.targetModel).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			}
			ui.Text(info.turnsAndTime).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
		}).Style(style.MinWidth(0))
	})
	// Read Truncated() lazily inside Description/Tooltip bindings instead of synchronously
	// inside ui.Dynamic; otherwise checkTruncated() triggers an endless rebuild-after-layout loop.
	cut := selectBtn.Truncated()
	fullTip := info.title + "\n" + info.fullMeta
	selectBtn.Description(func() string {
		if cut.Get() {
			return fullTip
		}
		return ""
	})
	design.TooltipOnParentIfTruncated(selectBtn, selectBtn, fullTip, fullTip, design.TooltipStyleOptions{
		FontSize: t.Type.Caption,
	})
}

func (s *viewState) renderChatHistoryRow(sess core.ChatSession, targets []chatTarget) ui.Element {
	t := design.TokensOf()
	info := s.chatHistoryRowInfo(sess, targets)
	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.Align(style.Center),
		style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Radius(t.Radius.Control),
	}
	if info.active {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	} else {
		rowAttrs = append(rowAttrs,
			style.Hover(style.Background(t.Color.SurfaceHover)),
			style.Pressed(style.Background(t.Color.SurfacePressed)),
		)
	}
	row := ui.Row().Key("chat-sess-row-" + sess.ID).Style(rowAttrs...)
	row.Children(func() {
		s.renderChatHistorySelectButton(sess.ID, info)
		ui.Box().Key("chat-sess-stream-"+sess.ID).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if s.chat.streamingSessionID == sess.ID && s.chatIsStreaming() {
				design.DotLoader(dots.PatternTyping, 12, t.Color.Accent, tr("chat.status.streaming"))
			}
		})
		delBtn := cardGhostIconButton(remixicon.Trash, tr("chat.history.delete"))
		delBtn.Label(tr("chat.history.delete") + " · " + info.title)
		delBtn.OnClick(func() {
			s.chatDeleteSession(sess.ID)
			s.notify()
		})
	})
	return row
}

const (
	chatPresetPrecise  = "precise"
	chatPresetBalanced = "balanced"
	chatPresetCreative = "creative"
	chatPresetCustom   = "custom"
)

func detectChatSamplingPreset(p core.ChatParams) string {
	t := fmt.Sprintf("%.2g", p.Temperature)
	tp := fmt.Sprintf("%.2g", p.TopP)
	switch {
	case t == "0.2" && tp == "0.85":
		return chatPresetPrecise
	case t == "0.7" && tp == "0.9":
		return chatPresetBalanced
	case t == "1" && tp == "0.95":
		return chatPresetCreative
	default:
		return chatPresetCustom
	}
}

func (s *viewState) renderChatParamsDrawer() {
	sess := s.activeChatSession()
	if sess == nil {
		return
	}
	target := s.activeChatTarget()
	drawer(&s.chat.paramsOpen, drawerOptions{
		Title: tr("chat.params.title"),
		Width: currentTheme().Space(108),
	}, func(_ ui.Element) {
		drawerScrollScaffold("chat-params-scroll", func() {
			s.renderChatParamsBody(sess, target)
		}, func() {
			outlineButton(tr("chat.params.reset")).OnClick(func() {
				sess.Params = core.DefaultChatParams()
				s.syncChatParamInputs()
				s.chatSaveParams()
				s.notify()
			})
			ui.Spacer()
			primaryButton(tr("chat.action.done")).OnClick(func() {
				s.chat.paramsOpen = false
				s.notify()
			})
		})
	})
}

func (s *viewState) renderChatParamsBody(sess *core.ChatSession, target *chatTarget) {
	t := design.TokensOf()
	if target != nil {
		sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
			ui.Text(tr("chat.params.active_target")).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				ui.Box().Style(style.Grow(1), style.MinWidth(120), style.MaxWidth(style.Percent(100))).Children(func() {
					truncTextMiddle(target.ModelName, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Width(style.Fill))
				})
				metaText := target.EngineName + " · " + formatContextK(target.ContextLength)
				truncTextMiddle(metaText, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)))
			})
		}).Key("chat-params-target")
	}
	vStack(t.Space.Rel.Atomic, func() {
		ui.Text(tr("chat.params.system_title")).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
		bindSignal(&sess.Params.SystemPrompt, false, func(string) {
			s.chatSaveParams()
		})
		studioTextBox(&sess.Params.SystemPrompt, design.TextBoxOptions{
			Multiline:   true,
			Placeholder: tr("chat.params.system_placeholder"),
		}).Key("chat-params-system").Style(style.Width(style.Fill), style.MinHeight(88), style.MaxHeight(168)).
			Label(tr("chat.params.system_title"))
	})
	cardDivider()
	cardSettingRow(tr("chat.thinking.label"), tr("chat.params.thinking_desc"), func() {
		thinkingSig := bindSignal(&sess.Params.ThinkingMode, true, func(bool) {
			s.chatSaveParams()
		})
		design.Switch(thinkingSig, tr("chat.thinking.label"), design.SwitchOptions{HideLabel: true}).
			Key("chat-params-thinking-switch")
	})
	cardDivider()
	s.renderChatSamplingPresets(sess)
	s.renderChatNumericFields(sess)
}

func (s *viewState) renderChatSamplingPresets(sess *core.ChatSession) {
	t := design.TokensOf()
	presetVal := detectChatSamplingPreset(sess.Params)
	s.chat.samplingPreset = presetVal
	presetOpts := []design.NativeSelectOption[string]{
		{Value: chatPresetPrecise, Label: tr("chat.params.preset.precise")},
		{Value: chatPresetBalanced, Label: tr("chat.params.preset.balanced")},
		{Value: chatPresetCreative, Label: tr("chat.params.preset.creative")},
	}
	bindSignal(&s.chat.samplingPreset, true, func(next string) {
		switch next {
		case chatPresetPrecise:
			sess.Params.Temperature, sess.Params.TopP = 0.2, 0.85
		case chatPresetBalanced:
			sess.Params.Temperature, sess.Params.TopP = 0.7, 0.9
		case chatPresetCreative:
			sess.Params.Temperature, sess.Params.TopP = 1.0, 0.95
		default:
			return
		}
		s.syncChatParamInputs()
		s.chatSaveParams()
	})
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			secondaryCaption(tr("chat.params.preset_label")).Style(style.FontWeight(600), style.NoShrink(true), style.SingleLine(true))
			if presetVal == chatPresetCustom {
				smBadge(tr("chat.params.custom"), design.StateNeutral, badgeSoft)
			}
		}).Style(style.MinHeight(badgeRowMinHeight()))
		segmentedControlNoClamp("chat-sampling-preset", tr("chat.params.preset_label"), &s.chat.samplingPreset, presetOpts).Style(style.AlignSelf(style.Start))
	})
}

func (s *viewState) renderChatNumericFields(sess *core.ChatSession) {
	t := design.TokensOf()
	host := ui.Box().Key("chat-param-numeric-host").Style(style.Width(style.Fill), style.MinWidth(0))
	drawerInnerW := containerWidth(host, 0)
	cols := gridColumnsForWidth(drawerInnerW, 136, t.Space.Rel.Tight, 3)
	host.Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Tight), style.Align(style.End)).Children(func() {
			ui.Field(tr("chat.params.temperature"), func() {
				bindSignal(&s.chat.tempInput, false, func(val string) {
					if v, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil && v >= 0 && v <= 2 {
						sess.Params.Temperature = v
						s.chatSaveParams()
					}
				})
				studioTextBox(&s.chat.tempInput).Key("chat-params-temp").Style(style.Width(style.Fill)).Label(tr("chat.params.temperature"))
			})
			ui.Field(tr("chat.params.top_p"), func() {
				bindSignal(&s.chat.topPInput, false, func(val string) {
					if v, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil && v > 0 && v <= 1 {
						sess.Params.TopP = v
						s.chatSaveParams()
					}
				})
				studioTextBox(&s.chat.topPInput).Key("chat-params-top-p").Style(style.Width(style.Fill)).Label(tr("chat.params.top_p"))
			})
			ui.Field(tr("chat.params.max_tokens"), func() {
				bindSignal(&s.chat.maxTokensInput, false, func(val string) {
					if v, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && v >= 64 && v <= 65536 {
						sess.Params.MaxTokens = v
						s.chatSaveParams()
					}
				})
				studioTextBox(&s.chat.maxTokensInput).Key("chat-params-max-tokens").Style(style.Width(style.Fill)).Label(tr("chat.params.max_tokens"))
			})
		})
	})
}

func formatChatRelativeTime(now, ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	diff := max(0, now.Sub(ts))
	switch {
	case diff < time.Minute:
		return tr("chat.time.just_now")
	case diff < time.Hour:
		return trf("chat.time.minutes_ago", "count", int(diff/time.Minute))
	default:
		return trf("chat.time.hours_ago", "count", int(diff/time.Hour))
	}
}
