package pages

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatDrawers(c *ui.Context) {
	s.renderChatHistoryDrawer(c)
	s.renderChatParamsDrawer(c)
}

func (s *viewState) renderChatHistoryDrawer(c *ui.Context) {
	targets := s.chatTargets()
	drawer(c, &s.chat.historyOpen, drawerOptions{
		Title: tr(c, "chat.history.title"),
		Width: c.Theme().Space(94),
	}, func(_ ui.Element) {
		t := tokens(c)
		ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			studioTextBox(c.Key("chat-history-search"), &s.chat.historyQuery, components.TextBoxOptions{
				LeadingIcon: remixicon.Search(),
			}).Grow(1).MinWidth(140).Placeholder(tr(c, "chat.history.search_placeholder")).
				Label(tr(c, "chat.history.search_placeholder"))
			tactileLabeledButton(c, labeledActionPrimary, remixicon.Plus, tr(c, "chat.action.new_chat")).
				OnClick(s.chatNewSession)
		})
		var groupFn func(float32) string
		drawerScrollScaffoldWithOptions(c, "chat-history-list", design.DrawerScrollOptions{
			GroupLabel: func(scrollY float32) string {
				if groupFn != nil {
					return groupFn(scrollY)
				}
				return ""
			},
		}, func() {
			query := strings.ToLower(strings.TrimSpace(s.chat.historyQuery))
			shown := 0
			now := time.Now()
			rowsHost := ui.Column(c.Key("chat-history-rows-host")).FillWidth()
			sessHandles := ui.Local(rowsHost, "chat-sess-handles", func() map[string]*ui.Handle { return map[string]*ui.Handle{} })
			anchors := make([]scrollGroupAnchor, 0, len(s.chat.sessions))
			studioTooltipGroup(c, rowsHost, func() {
				staggerColumn(c, "chat-history-rows", t.Space.Rel.Atomic, func(items *staggerList) {
					for _, sess := range s.chat.sessions {
						sess := sess
						title := s.chatSessionTitle(c, sess)
						if query != "" && !strings.Contains(strings.ToLower(title), query) {
							continue
						}
						shown++
						h := (*sessHandles)[sess.ID]
						if h == nil {
							h = &ui.Handle{}
							(*sessHandles)[sess.ID] = h
						}
						if lbl := recencyGroupLabel(c, now, sess.UpdatedAt); lbl != "" {
							anchors = append(anchors, scrollGroupAnchor{label: lbl, handle: h})
						}
						items.item("chat-sess-"+sess.ID, func() {
							s.renderChatHistoryRow(c, sess, targets, h)
						})
					}
				})
				collapseReveal(c, "chat-history-empty", shown == 0, 0, func() {
					sunkenColumn(c, t.Space.Inset.Surface, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
						ui.Text(c, tr(c, "chat.history.empty")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
					})
				})
			})
			groupFn = buildGroupLabelLookupFromParent(c, anchors)
		}, nil)
	})
}

type chatHistoryRowInfo struct {
	title, targetModel, turnsAndTime, fullMeta string
	active                                     bool
}

func (s *viewState) chatHistoryRowInfo(c *ui.Context, sess core.ChatSession, targets []chatTarget) chatHistoryRowInfo {
	targetModel := ""
	for _, tgt := range targets {
		if tgt.ID == sess.TargetID {
			targetModel = tgt.ModelName
			break
		}
	}
	turnsAndTimeParts := make([]string, 0, 2)
	turnsAndTimeParts = append(turnsAndTimeParts, trf(c, "chat.history.turns", "count", len(sess.Messages)))
	if rel := formatChatRelativeTime(c, time.Now(), sess.UpdatedAt); rel != "" {
		turnsAndTimeParts = append(turnsAndTimeParts, rel)
	}
	turnsAndTime := strings.Join(turnsAndTimeParts, " · ")
	fullMeta := turnsAndTime
	if targetModel != "" {
		fullMeta = targetModel + " · " + turnsAndTime
	}
	return chatHistoryRowInfo{
		title:        s.chatSessionTitle(c, sess),
		targetModel:  targetModel,
		turnsAndTime: turnsAndTime,
		fullMeta:     fullMeta,
		active:       sess.ID == s.chat.activeSessionID,
	}
}

func (s *viewState) renderChatHistorySelectButton(c *ui.Context, sessID string, info chatHistoryRowInfo) {
	t := tokens(c)
	selectBtn := ui.Column(c.Key("chat-sess-open-" + sessID)).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).
		Role(ui.RoleButton).Focusable().AccessSelected(info.active).Label(info.title + " · " + info.fullMeta)
	if selectBtn.Clicked() {
		s.chatSelectSession(sessID)
	}
	var titleEl, modelEl ui.Element
	selectBtn.Children(func() {
		titleEl = ui.Text(c, info.title).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine().TruncateMiddle()
		if info.active {
			titleEl.FontWeight(600)
		}
		hRow(c, t.Space.Rel.Atomic, func() {
			if info.targetModel != "" {
				modelEl = ui.Text(c, info.targetModel).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			}
			ui.Text(c, info.turnsAndTime).FontSize(t.Type.ShellLabel).FontFeatures("tnum").
				TextColor(t.Color.FgTertiary).Shrink(0).SingleLine()
		}).MinWidth(0)
	})
	if design.ElementTextTruncated(c, titleEl, info.title, info.title, t.Type.Body, pick(info.active, 600, 400)) ||
		(modelEl.Valid() && design.ElementTextTruncated(c, modelEl, info.targetModel, info.targetModel, t.Type.ShellLabel, 400)) {
		fullTip := info.title + "\n" + info.fullMeta
		selectBtn.Description(fullTip)
		design.TooltipVisualStyled(c, selectBtn, fullTip, design.TooltipStyleOptions{
			FontSize:   t.Type.Caption,
			AlignStart: true,
			ShowArrow:  true,
		})
	}
}

func (s *viewState) renderChatHistoryRow(c *ui.Context, sess core.ChatSession, targets []chatTarget, handle *ui.Handle) {
	t := tokens(c)
	info := s.chatHistoryRowInfo(c, sess, targets)
	row := ui.Row(c.Key("chat-sess-row-"+sess.ID)).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control)
	if handle != nil {
		row.Bind(handle)
	}
	if info.active {
		row.Background(t.Color.AccentSelection)
	} else if row.Pressed() {
		row.Background(t.Color.SurfacePressed)
	} else if row.Hovered() {
		row.Background(t.Color.SurfaceHover)
	}
	row.Children(func() {
		s.renderChatHistorySelectButton(c, sess.ID, info)
		ui.Box(c.Key("chat-sess-stream-"+sess.ID)).Size(12, 12).Shrink(0).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if s.chat.streamingSessionID == sess.ID && s.chatIsStreaming() {
				dotLoader(c, dots.PatternTyping, 12, t.Color.Accent, tr(c, "chat.status.streaming"))
			}
		})
		delBtn := cardGhostIconButton(c, remixicon.Trash, tr(c, "chat.history.delete"))
		delBtn.Label(tr(c, "chat.history.delete") + " · " + info.title)
		if delBtn.Clicked() {
			s.chatDeleteSession(sess.ID)
		}
	})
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

func (s *viewState) renderChatParamsDrawer(c *ui.Context) {
	sess := s.activeChatSession()
	if sess == nil {
		return
	}
	target := s.activeChatTarget()
	drawer(c, &s.chat.paramsOpen, drawerOptions{
		Title: tr(c, "chat.params.title"),
		Width: c.Theme().Space(108),
	}, func(_ ui.Element) {
		drawerScrollScaffold(c, "chat-params-scroll", func() {
			s.renderChatParamsBody(c, sess, target)
		}, func() {
			outlineButton(c, tr(c, "chat.params.reset")).OnClick(func() {
				sess.Params = core.DefaultChatParams()
				s.syncChatParamInputs()
				s.chatSaveParams()
			})
			ui.Spacer(c)
			primaryButton(c, tr(c, "chat.action.done")).OnClick(func() { s.chat.paramsOpen = false })
		})
	})
}

func (s *viewState) renderChatParamsBody(c *ui.Context, sess *core.ChatSession, target *chatTarget) {
	t := tokens(c)
	if target != nil {
		sunkenColumn(c.Key("chat-params-target"), t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
			ui.Text(c, tr(c, "chat.params.active_target")).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).SingleLine()
			ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				ui.Box(c).Grow(1).MinWidth(120).MaxWidthPercent(100).Children(func() {
					truncTextMiddle(c, target.ModelName, t.Type.Body, 600, t.Color.FgPrimary, false).FillWidth()
				})
				metaText := target.EngineName + " · " + formatContextK(target.ContextLength)
				truncTextMiddle(c, metaText, t.Type.Caption, 400, t.Color.FgSecondary, true).Shrink(0).MaxWidthPercent(100)
			})
		})
	}
	vStack(c, t.Space.Rel.Atomic, func() {
		ui.Text(c, tr(c, "chat.params.system_title")).FontWeight(600).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).SingleLine()
		sysBox := studioTextBox(c.Key("chat-system-prompt"), &sess.Params.SystemPrompt, components.TextBoxOptions{
			Multiline: true,
		}).FillWidth().MinHeight(88).MaxHeight(168).
			Placeholder(tr(c, "chat.params.system_placeholder")).
			Label(tr(c, "chat.params.system_title"))
		if sysBox.Changed() {
			s.chatSaveParams()
		}
	})
	cardDivider(c)
	cardSettingRow(c, tr(c, "chat.thinking.label"), tr(c, "chat.params.thinking_desc"), func() {
		prevThinking := sess.Params.ThinkingMode
		components.Switch(c.Key("chat-params-thinking-switch"), &sess.Params.ThinkingMode,
			tr(c, "chat.thinking.label"), components.SwitchOptions{HideLabel: true})
		if sess.Params.ThinkingMode != prevThinking {
			s.chatSaveParams()
		}
	})
	cardDivider(c)
	s.renderChatSamplingPresets(c, sess)
	s.renderChatNumericFields(c, sess)
}

func (s *viewState) renderChatSamplingPresets(c *ui.Context, sess *core.ChatSession) {
	t := tokens(c)
	presetVal := detectChatSamplingPreset(sess.Params)
	prevPreset := presetVal
	presetOpts := []components.NativeSelectOption[string]{
		{Value: chatPresetPrecise, Label: tr(c, "chat.params.preset.precise")},
		{Value: chatPresetBalanced, Label: tr(c, "chat.params.preset.balanced")},
		{Value: chatPresetCreative, Label: tr(c, "chat.params.preset.creative")},
	}
	vStack(c, t.Space.Rel.Atomic, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			secondaryCaption(c, tr(c, "chat.params.preset_label")).FontWeight(600).Shrink(0).SingleLine()
			if presetVal == chatPresetCustom {
				smBadge(c, tr(c, "chat.params.custom"), stateNeutral, badgeSoft)
			}
		}).MinHeight(badgeRowMinHeight(c))
		segmentedControlNoClamp(c, "chat-sampling-preset", tr(c, "chat.params.preset_label"), &presetVal, presetOpts).AlignSelf(ui.Start)
	})
	if presetVal == prevPreset || presetVal == chatPresetCustom {
		return
	}
	switch presetVal {
	case chatPresetPrecise:
		sess.Params.Temperature, sess.Params.TopP = 0.2, 0.85
	case chatPresetBalanced:
		sess.Params.Temperature, sess.Params.TopP = 0.7, 0.9
	case chatPresetCreative:
		sess.Params.Temperature, sess.Params.TopP = 1.0, 0.95
	}
	s.syncChatParamInputs()
	s.chatSaveParams()
}

func (s *viewState) renderChatNumericFields(c *ui.Context, sess *core.ChatSession) {
	t := tokens(c)
	host := ui.Box(c.Key("chat-param-numeric-host")).FillWidth().MinWidth(0)
	drawerInnerW := containerWidth(c, host, 0)
	cols := gridColumnsForWidth(c, drawerInnerW, 136, t.Space.Rel.Tight, 3)
	host.Children(func() {
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Tight).AlignItems(ui.End).Children(func() {
			ui.Field(c, tr(c, "chat.params.temperature"), func() {
				el := studioTextBox(c.Key("chat-param-temp"), &s.chat.tempInput).FillWidth().Label(tr(c, "chat.params.temperature"))
				if el.Changed() {
					if v, err := strconv.ParseFloat(strings.TrimSpace(s.chat.tempInput), 64); err == nil && v >= 0 && v <= 2 {
						sess.Params.Temperature = v
						s.chatSaveParams()
					}
				}
			})
			ui.Field(c, tr(c, "chat.params.top_p"), func() {
				el := studioTextBox(c.Key("chat-param-topp"), &s.chat.topPInput).FillWidth().Label(tr(c, "chat.params.top_p"))
				if el.Changed() {
					if v, err := strconv.ParseFloat(strings.TrimSpace(s.chat.topPInput), 64); err == nil && v > 0 && v <= 1 {
						sess.Params.TopP = v
						s.chatSaveParams()
					}
				}
			})
			ui.Field(c, tr(c, "chat.params.max_tokens"), func() {
				el := studioTextBox(c.Key("chat-param-maxtok"), &s.chat.maxTokensInput).FillWidth().Label(tr(c, "chat.params.max_tokens"))
				if el.Changed() {
					if v, err := strconv.Atoi(strings.TrimSpace(s.chat.maxTokensInput)); err == nil && v >= 64 && v <= 65536 {
						sess.Params.MaxTokens = v
						s.chatSaveParams()
					}
				}
			})
		})
	})
}

func formatChatRelativeTime(c *ui.Context, now, ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	diff := max(0, now.Sub(ts))
	switch {
	case diff < time.Minute:
		return tr(c, "chat.time.just_now")
	case diff < time.Hour:
		return trf(c, "chat.time.minutes_ago", "count", int(diff/time.Minute))
	default:
		return trf(c, "chat.time.hours_ago", "count", int(diff/time.Hour))
	}
}
