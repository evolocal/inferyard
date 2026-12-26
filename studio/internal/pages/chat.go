package pages

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type (
	chatSess       = core.ChatSession
	chatSnap       = core.ChatSnapshot
	chatTargetKind string
	chatTarget     struct {
		ID, NodeID, ServiceID, MachineName, ModelName, ServedModel, EngineName, EngineFamily, Endpoint string
		Kind                                                                                           chatTargetKind
		ContextLength, TunnelLocalPort                                                                 int
		IsRemote, NeedsTunnel, TunnelOpened, WebUIUnavailable, SupportsDecodeTiming, BusyBenchmark     bool
	}
	chatViewState struct {
		sessions                                                                                                               []chatSess
		blankSession                                                                                                           chatSess
		blankActive, historyOpen, paramsOpen, autoFollow, wideHistoryCollapsed, wideParamsCollapsed                            bool
		activeSessionID, selectedTargetID, streamingSessionID, streamingMsgID, draft, editingMsgID, editingDraft, historyQuery string
		samplingPreset, tempInput, topPInput, maxTokensInput, lastTrackSessionID, lastStreamMsgID, copiedKey                   string
		lastAutoFocusKey, syncedParamsSessionID                                                                                string
		appliedSeq, copyTimerSeq                                                                                               uint64
		expandedThinking                                                                                                       map[string]bool
		scroll                                                                                                                 *ui.ScrollState
		followSettleUntil, copiedUntil                                                                                         time.Time
		lastScrollY, lastScrollMaxY                                                                                            float32
		lastStreamStatus                                                                                                       core.ChatMessageStatus
	}
	mdBlockKind int
	mdBlock     struct {
		kind           mdBlockKind
		level          int
		lang, text     string
		items, headers []string
		rows           [][]string
	}
	mdStreamCursor struct {
		buf                    *design.StreamBuffer
		visible                string
		searchByte, runeCursor int
		streaming              bool
	}
)

const (
	chatTargetLocalManaged, chatTargetDiscovered, chatTargetRemote                        chatTargetKind = "local_managed", "discovered", "remote"
	mdParagraph, mdHeading, mdCode, mdBulletList, mdOrderedList, mdQuote, mdTable, mdRule mdBlockKind    = 0, 1, 2, 3, 4, 5, 6, 7
	chatKWSet                                                                                            = " func type struct interface return if else for range defer go select case switch package import var const map chan default def class async await from as with let export function fn pub impl match true false nil null None True False "
	chatTypeSet                                                                                          = " string int int64 int32 uint64 float64 float32 bool byte rune error any context Context number boolean void Promise String "
)

var (
	chatSamplingPresets = [3]struct {
		id, key string
		temp, p float64
	}{{"precise", "chat.params.preset.precise", 0.2, 0.85}, {"balanced", "chat.params.preset.balanced", 0.7, 0.9}, {"creative", "chat.params.preset.creative", 1.0, 0.95}}
	chatStarterKeys = [4][3]string{
		{"chat.starter.summary_title", "chat.starter.summary_prompt", "chat.starter.tag.everyday"},
		{"chat.starter.table_title", "chat.starter.table_prompt", "chat.starter.tag.everyday"},
		{"chat.starter.code_title", "chat.starter.code_prompt", "chat.starter.tag.capability"},
		{"chat.starter.json_title", "chat.starter.json_prompt", "chat.starter.tag.capability"},
	}
	chatSplitTableRow = func(x string) []string { return swpSlice(strings.Split(strings.Trim(swpTrim(x), "|"), "|"), swpTrim) }
	chatFont          = func(f string, z float32, w int, ft string) ui.Font {
		return ui.Font{Family: cmp.Or(f, geistFontFamily), Size: z, Weight: w, Features: ft, Lang: uiLang()}
	}
	chatFormatK = func(n int) string {
		return pick(n >= 1024, pick(n%1024 == 0, swpFmt("%dK", n/1024), swpFmt("%.1fK", float64(n)/1024.0)), strconv.Itoa(n))
	}
	chatFindTarget = func(ts []chatTarget, id string) *chatTarget {
		i := swpIdx(ts, func(t chatTarget) bool { return id != "" && t.ID == id })
		return swpIf(i >= 0, func() *chatTarget { return &ts[i] })
	}
	chatHeadingMatch = func(txt string) int {
		n := len(txt) - len(strings.TrimLeft(txt, "#"))
		return pick(n >= 1 && n <= 3 && n < len(txt) && txt[n] == ' ', n, 0)
	}
	chatIsTableSep = func(line string) bool {
		t, cs := swpTrim(line), chatSplitTableRow(swpTrim(line))
		return strings.Contains(t, "|") && strings.Contains(t, "-") && strings.Trim(t, "|-: \t") == "" && len(cs) > 0 && !swpAny(cs, func(c string) bool { return !strings.Contains(c, "-") })
	}
	chatIsBlockBoundary = func(txt string) bool {
		return txt == "" || strings.HasPrefix(txt, "```") || txt == "---" || txt == "***" || strings.HasPrefix(txt, ">") || chatHeadingMatch(txt) > 0 || chatListItem(txt, false) != "" || chatListItem(txt, true) != ""
	}
	chatGhostBtn = func(ic func() *ui.SVG, tip string, sz, icoSz, rad float32, fg, hFg s.Color, dis bool) ui.Element {
		clr, trp := design.TokensOf().Color, s.Transparent
		return cardSquareIconButtonR(ic, tip, cardSquareButtonStyle{size: sz, rad: rad, iconSize: icoSz, bg: trp, hoverBg: pick(dis, trp, clr.SurfaceHover), pressedBg: pick(dis, trp, clr.SurfacePressed), border: trp, hoverBorder: trp, pressedBorder: trp, fg: fg, hoverFg: hFg}).Disabled(dis)
	}
)

func swpPtr[T any](p *T) (z T)                   { emitIf(p != nil, func() { z = *p }); return }
func swpMap[T, R any](p *T, fn func(*T) R) (z R) { emitIf(p != nil, func() { z = fn(p) }); return }
func swpIf[T any](ok bool, fn func() T) (z T)    { emitIf(ok, func() { z = fn() }); return }
func swpSet[T any](p *T, ok bool, v T)           { emitIf(ok, func() { *p = v }) }
func swpPush[T any](d *[]T, ok bool, x T)        { emitIf(ok, func() { *d = append(*d, x) }) }
func swpAny[T any](xs []T, fn func(T) bool) bool { return slices.ContainsFunc(xs, fn) }
func swpIdx[T any](xs []T, fn func(T) bool) int  { return slices.IndexFunc(xs, fn) }
func swpKeep[T any](xs []T, fn func(T) bool) []T {
	return slices.DeleteFunc(slices.Clone(xs), func(x T) bool { return !fn(x) })
}
func chatDiscoveredTargetID(ep string) string            { return "disc-" + ep }
func chatRemoteTargetID(nodeID, svcID string) string     { return "remote-" + nodeID + "-" + svcID }
func (v *viewState) hasRunningChatTargets() bool         { return len(v.chatTargets()) > 0 }
func (v *viewState) chatIsStreaming() bool               { return v.chat.streamingMsgID != "" }
func (v *viewState) chatThinkingExpanded(id string) bool { return v.chat.expandedThinking[id] }
func (v *viewState) openChatForService(e swpES)          { v.openChatForTargetID(v.chatServiceTargetID(e)) }
func (v *viewState) chatWide3Col() bool {
	return safeCurrentContext() != nil && v.shellContentAreaWidth() >= 1280
}
func (v *viewState) chatView() {
	if !v.chatWide3Col() {
		v.chatMessagesStage()
		v.chatComposer()
		return
	}
	t, clr, in, rel := swpTok()
	showHist, showParams := !v.chat.wideHistoryCollapsed, !v.chat.wideParamsCollapsed
	dividerV := func() { ui.Box().Style(s.Width(1), s.Height(s.Fill), swpNoShr, s.Background(clr.BorderSubtle)) }
	ui.Row().Key("chat-wide-shell").Style(s.Grow(1), s.MinHeight(0), swpWFill, s.Justify(s.Center)).Children(func() {
		ui.Row().Key("chat-wide-canvas").Style(s.Grow(1), s.MinHeight(0), swpWFill, s.MaxWidth(layoutMaxSplitInspector), s.MinWidth(0)).Children(func() {
			if showHist {
				ui.Column().Key("chat-wide-history-rail").Style(s.Width(268), s.Height(s.Fill), s.MinHeight(0), swpNoShr, s.Padding(in.NestedX, in.NestedX), s.Gap(rel.Tight), s.Overflow(s.Clip)).Children(func() {
					hRow(rel.Tight, func() {
						heading(tr("chat.history.title"), 3).Style(swpGrow0)
					}).Style(swpWFill)
					v.renderChatHistoryContent(true)
				})
				dividerV()
			}
			ui.Column().Key("chat-wide-center").Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Height(s.Fill)).Children(func() {
				v.chatMessagesStage()
				v.chatComposer()
			})
			if showParams {
				dividerV()
				ui.Column().Key("chat-wide-params-rail").Style(s.Width(320), s.Height(s.Fill), s.MinHeight(0), swpNoShr, s.Padding(in.NestedX, in.NestedX), s.Gap(rel.Tight), s.Overflow(s.Clip)).Children(func() {
					sess := v.activeChatSession()
					hRow(rel.Tight, func() {
						heading(tr("chat.params.title"), 3).Style(swpGrow0)
						emitIf(sess != nil, func() {
							onRst := v.withNotify(func() { sess.Params = core.DefaultChatParams(); v.chatSyncParamInputs(); v.chatSaveParams() })
							sizedButton(design.ButtonGhost, design.SizeSM, tr("chat.params.reset")).Key("chat-wide-params-reset").Style(swpNoShr).OnClick(onRst)
						})
					}).Style(swpWFill)
					ui.ScrollView().Key("chat-wide-params-scroll").Style(s.Grow(1), s.MinHeight(0), swpWFill).Children(func() {
						withContainerWidthHint(320-in.NestedX*2, func() {
							v.renderChatParamsBody()
						})
					})
				})
			}
		})
	})
	_ = t
}
func (v *viewState) renderChatDrawers() {
	if v.chatWide3Col() {
		return
	}
	v.chatHistoryDrawer()
	v.chatParamsDrawer()
}
func (t chatTarget) ready() bool {
	return t.ID != "" && (!t.IsRemote || !t.NeedsTunnel || t.TunnelOpened) && swpTrim(t.Endpoint) != ""
}
func (t chatTarget) displayLabel() string {
	base := t.ModelName + pick(t.EngineName != "", " · "+t.EngineName, "")
	return pick(t.IsRemote, swpFmt("%s · %s (%s)", t.MachineName, base, pick(t.TunnelOpened && t.TunnelLocalPort > 0, swpFmt(":%d", t.TunnelLocalPort), tr("chat.target.unmapped"))), pick(t.Kind == chatTargetDiscovered, base+" · "+tr("chat.target.external"), base))
}
func (st *chatViewState) scrollState() *ui.ScrollState {
	emitIf(st.scroll == nil, func() { st.scroll = ui.NewScrollState() })
	return st.scroll
}
func (v *viewState) chatResetTransientUI() {
	v.chat.historyOpen, v.chat.paramsOpen, v.chat.historyQuery, v.chat.editingMsgID, v.chat.editingDraft, v.chat.autoFollow, v.chat.followSettleUntil, v.chat.lastAutoFocusKey = false, false, "", "", "", true, time.Time{}, ""
}
func (v *viewState) chatServiceTargetID(st core.EngineState) string {
	return pick(v.remoteView(), chatRemoteTargetID(v.activeNodeID(), st.ServiceID), "svc-"+cmp.Or(st.ServiceID, st.ModelName, st.Model))
}
func chatFmtNum[T ~int64 | ~float64](p *T, k, fk, f string, div float64) string {
	return swpMap(p, func(v *T) string { return trf(k, fk, swpFmt(f, float64(*v)/div)) })
}
func (v *viewState) chatTargets() []chatTarget {
	localName, seen, out := l10n.TR("chat.machine.local"), map[string]bool{}, []chatTarget(nil)
	push := func(t chatTarget) {
		if !seen[t.ID] {
			seen[t.ID], t.ContextLength, t.SupportsDecodeTiming = true, pick(t.ContextLength > 0, t.ContextLength, 32768), t.EngineFamily == "llama-cpp" || t.EngineFamily == "polystrata" || t.EngineFamily == "ninfer"
			out = append(out, t)
		}
	}
	addSvc := func(kind chatTargetKind, id, nodeID, machine, ep string, port int, remote, tunOpen, busy bool, svc swpES) {
		mdl := cmp.Or(svc.ModelName, displayName(svc.Model))
		caps, known := engine.CapabilitiesOf(svc.Family)
		push(chatTarget{ID: id, Kind: kind, NodeID: nodeID, ServiceID: svc.ServiceID, MachineName: machine, ModelName: mdl, ServedModel: cmp.Or(swpTrim(svc.ServedModel), mdl), EngineName: cmp.Or(svc.EngineName, svc.Family), EngineFamily: svc.Family, ContextLength: int(svc.ContextSize), Endpoint: ep, IsRemote: remote, NeedsTunnel: remote, TunnelOpened: tunOpen, TunnelLocalPort: port, WebUIUnavailable: !remote && (svc.WebUIDisabled || (known && !caps.SupportsWebUI)), BusyBenchmark: busy})
	}
	localBusy := v.queueActivity().active() || (v.localAgentBenchCurrent() != nil && v.localAgentBenchCurrent().active())
	for _, svc := range v.managedServices {
		ep, ok := serviceLocalURL(svc)
		emitIf(svc.State == "running" && ok, func() {
			addSvc(chatTargetLocalManaged, "svc-"+cmp.Or(svc.ServiceID, svc.ModelName, svc.Model), "", localName, normalizeOpenAIBaseURL(ep), 0, false, false, localBusy, svc)
		})
	}
	for _, disc := range v.discovery.Services {
		for _, ep := range disc.Endpoints {
			if mdl := swpIf(swpTrim(ep.URL) != "" && len(ep.Models) > 0 && !v.managedEndpoint(disc, ep), func() string { return swpTrim(ep.Models[0]) }); mdl != "" {
				fam := swpTrim(emptyText(ep.EngineFamily))
				push(chatTarget{ID: chatDiscoveredTargetID(ep.URL), Kind: chatTargetDiscovered, MachineName: localName, ModelName: mdl, ServedModel: mdl, EngineName: cmp.Or(disc.ProcessName, fam, "OpenAI API"), EngineFamily: fam, ContextLength: int(swpPtr(ep.MaxContext)), Endpoint: normalizeOpenAIBaseURL(ep.URL)})
			}
		}
	}
	for _, node := range v.nodes.snapshots {
		busy := node.Online && swpAny(node.Jobs, func(j core.RemoteNodeJob) bool { return !terminal(j.Task.State) })
		for _, svc := range pick(node.Online, node.Services, nil) {
			if svc.State == "running" {
				tun, ep, port := v.tunnelForService(node.Record.NodeID, svc.ServiceID), "", 0
				emitIf(tun != nil, func() { ep, port = normalizeOpenAIBaseURL(tun.LocalURL), tun.LocalPort })
				addSvc(chatTargetRemote, chatRemoteTargetID(node.Record.NodeID, svc.ServiceID), node.Record.NodeID, cmp.Or(node.Record.DisplayName, node.Record.NodeID), ep, port, true, tun != nil, busy, svc)
			}
		}
	}
	return out
}
func (v *viewState) activeChatTarget() (tgt *chatTarget) {
	if ts := v.chatTargets(); len(ts) > 0 {
		tgt = cmp.Or(chatFindTarget(ts, swpMap(v.activeChatSession(), func(x *chatSess) string { return x.TargetID })), chatFindTarget(ts, v.chat.selectedTargetID), &ts[0])
		v.chat.selectedTargetID = tgt.ID
	}
	return
}
func (v *viewState) activeChatSession() *core.ChatSession {
	c := &v.chat
	if !c.blankActive && len(c.sessions) > 0 {
		i := max(0, swpIdx(c.sessions, func(x chatSess) bool { return x.ID == c.activeSessionID }))
		c.activeSessionID = c.sessions[i].ID
		return &c.sessions[i]
	}
	c.blankSession.Params = pick(c.blankSession.Params.MaxTokens > 0, c.blankSession.Params, core.DefaultChatParams())
	return &c.blankSession
}
func (v *viewState) chatSyncParamInputs() {
	if s := v.activeChatSession(); s != nil {
		v.chat.tempInput, v.chat.topPInput, v.chat.maxTokensInput, v.chat.syncedParamsSessionID = swpFmt("%.2g", s.Params.Temperature), swpFmt("%.2g", s.Params.TopP), strconv.Itoa(s.Params.MaxTokens), cmp.Or(s.ID, "blank")
	}
}
func (v *viewState) chatCommitStream(seq uint64, sID, mID string, apply func()) {
	c := &v.chat
	wasS, wasAS := c.streamingMsgID != "", c.streamingMsgID != "" && c.streamingSessionID == c.activeSessionID
	c.appliedSeq, c.streamingSessionID, c.streamingMsgID = pick(seq > 0, seq, c.appliedSeq), sID, mID
	apply()
	sc, isAS := c.scrollState(), c.streamingMsgID != "" && c.streamingSessionID == c.activeSessionID
	curY, curMaxY := ui.Untrack(sc.Y), ui.Untrack(sc.MaxY)
	emitIf((isAS || wasAS) && (c.autoFollow || !wasS || (!wasAS && (curMaxY <= 4 || curMaxY-curY <= 4))), func() { c.autoFollow, c.followSettleUntil = true, time.Time{} })
	v.bumpUIRev()
}
func (v *viewState) applyChatSessionDelta(sess core.ChatSession, streamSessID, streamMsgID string, seq uint64) bool {
	idx := swpIdx(v.chat.sessions, func(x chatSess) bool { return x.ID == sess.ID })
	emitIf((seq == 0 || seq >= v.chat.appliedSeq) && idx >= 0, func() { v.chatCommitStream(seq, streamSessID, streamMsgID, func() { v.chat.sessions[idx] = sess }) })
	return (seq > 0 && seq < v.chat.appliedSeq) || idx >= 0
}
func (v *viewState) applyChatSnapshot(snap core.ChatSnapshot) {
	if c := &v.chat; snap.Seq == 0 || snap.Seq >= c.appliedSeq {
		v.chatCommitStream(snap.Seq, snap.StreamingSessionID, snap.StreamingMessageID, func() {
			c.sessions = snap.Sessions
			if len(c.sessions) == 0 || c.blankActive {
				c.activeSessionID, c.blankSession.Params = "", pick(c.blankSession.Params.MaxTokens > 0, c.blankSession.Params, core.DefaultChatParams())
			} else if !swpAny(c.sessions, func(x chatSess) bool { return x.ID == c.activeSessionID }) {
				c.activeSessionID = c.sessions[0].ID
				swpSet(&c.selectedTargetID, chatFindTarget(v.chatTargets(), c.sessions[0].TargetID) != nil, c.sessions[0].TargetID)
				emitIf(!c.paramsOpen, v.chatSyncParamInputs)
			}
		})
	}
}
func (v *viewState) chatStartEdit(msgID string) {
	if sess := v.activeChatSession(); !v.chatIsStreaming() && sess != nil {
		i := swpIdx(sess.Messages, func(m core.ChatMessage) bool { return m.ID == msgID && m.Role == "user" })
		emitIf(i >= 0, func() { v.chat.editingMsgID, v.chat.editingDraft = msgID, sess.Messages[i].Content })
	}
}
func (v *viewState) chatSubmitTurn(sess *chatSess, mode int, editID, prompt string) bool {
	target, c := v.activeChatTarget(), &v.chat
	if target == nil || !target.ready() || v.chatIsStreaming() {
		return false
	}
	c.autoFollow = true
	if v.service != nil {
		params, sessID := core.DefaultChatParams(), ""
		emitIf(sess != nil, func() { sessID, params = sess.ID, sess.Params })
		req := core.ChatSendRequest{SessionID: sessID, TargetID: target.ID, Endpoint: target.Endpoint, Model: cmp.Or(swpTrim(target.ServedModel), swpTrim(target.ModelName)), ModelLabel: target.ModelName, EngineLabel: target.EngineName, EngineFamily: target.EngineFamily, Prompt: prompt, Params: params}
		if snap, err := [3]func() (chatSnap, *swpAE){func() (chatSnap, *swpAE) { return v.service.SendChatMessage(req) }, func() (chatSnap, *swpAE) { return v.service.EditAndResendChatMessage(sessID, editID, req) }, func() (chatSnap, *swpAE) { return v.service.RegenerateChatMessage(sessID, req) }}[mode](); err != nil {
			v.enqueueErrorToast(apiErrorSummary(err))
		} else {
			emitIf(len(snap.Sessions) > 0 && sess != nil && sess.ID == "", func() { c.blankActive, c.activeSessionID = false, snap.Sessions[0].ID })
			v.applyChatSnapshot(snap)
		}
	}
	return true
}
func (v *viewState) chatSendPrompt(prompt string) {
	p := swpTrim(prompt)
	swpSet(&v.chat.draft, p != "" && v.chatSubmitTurn(v.activeChatSession(), 0, "", p), "")
}
func (v *viewState) chatRegenLast() {
	s := v.activeChatSession()
	emitIf(s != nil && len(s.Messages) > 0 && s.ID != "", func() { v.chatSubmitTurn(s, 2, "", "") })
}
func (v *viewState) chatStartBlank(targetID string) {
	c := &v.chat
	p := pick(c.blankActive && c.blankSession.Params.MaxTokens > 0, c.blankSession.Params, core.DefaultChatParams())
	c.editingMsgID, c.editingDraft, c.historyOpen, c.paramsOpen, c.selectedTargetID, c.activeSessionID, c.blankActive, c.autoFollow, c.lastAutoFocusKey, c.blankSession = "", "", false, false, targetID, "", true, true, "", chatSess{TargetID: targetID, Params: p}
	v.chatSyncParamInputs()
}
func (v *viewState) chatTargetSwitchBlocked(targetID string) bool {
	if !v.chatIsStreaming() {
		return false
	}
	i := swpIdx(v.chat.sessions, func(x chatSess) bool { return x.ID == v.chat.streamingSessionID })
	st := pick(i >= 0, swpIf(i >= 0, func() string { return v.chat.sessions[i].TargetID }), swpMap(v.activeChatTarget(), func(t *chatTarget) string { return t.ID }))
	return st != "" && st != targetID
}
func (v *viewState) openChatForTargetID(targetID string) {
	if !v.chatTargetSwitchBlocked(targetID) {
		c, cur := &v.chat, v.activeChatSession()
		c.selectedTargetID = targetID
		onS := swpFn(c.streamingSessionID != "", func() { c.blankActive, c.activeSessionID = false, c.streamingSessionID })
		reuse := cur != nil && len(cur.Messages) == 0 && (cur.TargetID == "" || cur.TargetID == targetID)
		swpElse(v.chatIsStreaming(), onS, pick(reuse, func() { cur.TargetID = targetID }, func() { v.chatStartBlank(targetID) }))
		v.navigateTo("chat", "")
	}
}
func (v *viewState) chatNewSession() {
	c, params := &v.chat, core.DefaultChatParams()
	c.editingMsgID, c.editingDraft, c.historyOpen, c.autoFollow, c.lastAutoFocusKey = "", "", false, true, ""
	emitIf(v.activeChatSession() != nil, func() { params = v.activeChatSession().Params })
	if v.service == nil {
		c.blankActive, c.activeSessionID, c.blankSession = true, "", chatSess{TargetID: c.selectedTargetID, Params: params}
	} else {
		c.blankActive, c.activeSessionID = false, v.service.CreateChatSession(c.selectedTargetID, params).ID
		v.applyChatSnapshot(v.service.ChatSnapshot())
	}
	v.chatSyncParamInputs()
}
func (v *viewState) chatSaveParams() {
	emitIf(v.service != nil && v.activeChatSession() != nil && v.activeChatSession().ID != "", func() { s := v.activeChatSession(); _, _ = v.service.UpdateChatSessionParams(s.ID, s.Params) })
}
func (v *viewState) chatOpenParams() func() {
	return v.withNotify(func() {
		if v.chatWide3Col() {
			v.chat.wideParamsCollapsed = !v.chat.wideParamsCollapsed
			if !v.chat.wideParamsCollapsed {
				v.chatSyncParamInputs()
			}
			return
		}
		next := !v.chat.paramsOpen
		v.chat.historyOpen = false
		if next {
			v.chatSyncParamInputs()
		}
		v.chat.paramsOpen = next
	})
}
func (v *viewState) renderChatNavRow() {
	if v.hasRunningChatTargets() {
		t, clr, _, rel := swpTok()
		c, active, label, rowH, txt := &v.chat, canonicalPageID(v.selected) == "chat", tr("chat.nav.label"), v.sidebarRowHeight(), ui.Element{}
		onNav := v.withNotify(func() {
			v.pendingDestructive = destructiveRequest{}
			if cur, targets := v.activeChatSession(), v.chatTargets(); !v.chatIsStreaming() && !c.blankActive && len(c.sessions) > 0 && len(targets) > 0 && cur != nil && len(cur.Messages) > 0 {
				pending := (strings.HasPrefix(cur.TargetID, "disc-") && (!v.discoveryLoaded || v.discovering)) || (strings.HasPrefix(cur.TargetID, "remote-") && (v.nodes.checkAllBusy || len(v.nodes.checking) > 0))
				emitIf(!pending && chatFindTarget(targets, cur.TargetID) == nil, func() { v.chatStartBlank(targets[0].ID) })
			}
			v.selectPage("chat")
		})
		fg := pick(active, clr.Accent, clr.FgSecondary)
		bgStream := v.chatIsStreaming() && !active
		trW, lbA := max(t.Control.XS, tabularSampleWidth("99+", t.Type.ShellDetail, 600)+12), s.Of(s.FontWeight(500), styleIf(!active, s.GroupHover(s.TextColor(clr.FgPrimary)), s.GroupPressed(s.TextColor(clr.FgPrimary)), design.ButtonTransition(false)))
		trF := pick(bgStream, func() { design.DotTyping(10, clr.Accent, "") }, func() { renderSidebarCountPill(strconv.Itoa(len(c.sessions)), false) })
		c3 := swpFn(bgStream || len(c.sessions) > 0, func() { centeredSlot(trW, 20, trF).Key("nav-chat-trail") })
		row := ui.Row().Key("nav-chat").Group().FocusRing(true).FocusRingOffset(-2).Style(swpWFill, s.MinHeight(rowH), s.Align(s.Center), s.Gap(rel.Tight), s.Padding(0, rel.Tight), s.Radius(sidebar.InsetControlRadius), sidebarRowSurfaceStyle(active), collapseTransition()).Role(ui.RoleButton).Focusable().AccessSelected(active).Current(pick(active, ui.CurrentPage, ui.CurrentNone)).Label(label).OnClick(onNav)
		c1, c2 := func() {
			sidebarIconSlot(func() {
				remixicon.IconWithHover(remixicon.MessageSquare, sidebar.ControlIconSize, fg, pick(active, fg, clr.FgPrimary), row)
			})
		}, func() { txt = bodyTxt(label, fg, swpGrow1L, lbA) }
		row.Children(swpDo(c1, c2, c3))
		tooltipOnParentIfTruncated(row, txt, label, t.Type.Body, 500)
	}
}
func (v *viewState) chatPageHeader() pageHeaderSpec {
	targets, target := v.chatTargets(), v.activeChatTarget()
	badges := func() {
		v.renderChatHeaderModelPicker(targets, target)
	}
	actions := func() {
		t, clr, in, _ := swpTok()
		if target != nil && target.ContextLength > 0 {
			used, start, lim, rc := 0, 0, target.ContextLength, utf8.RuneCountInString
			if sess := v.activeChatSession(); sess != nil {
				used = rc(sess.Params.SystemPrompt) / 2
				for i := len(sess.Messages) - 1; i >= 0; i-- {
					if m := sess.Messages[i].Metrics; m.PromptTokens > 0 || m.CompletionTokens > 0 {
						used, start = m.PromptTokens+m.CompletionTokens, i+1
						break
					}
				}
				swpEach(sess.Messages[start:], func(m core.ChatMessage) { used += max(12, (rc(m.Content)+rc(m.Thinking))/2) })
			}
			ratio := min(1.0, float64(used)/float64(max(1, lim)))
			sc, txt, mw := design.StateScale(pick(ratio >= 0.9, swpSD, swpSW)), chatFormatK(used)+" / "+chatFormatK(lim), tabularSampleWidth("999.9K / "+chatFormatK(lim), t.Type.ShellDetail, 400)+18
			bg, bdr, fg := pick(ratio >= 0.75, sc.SubtleBg, clr.Sunken), pick(ratio >= 0.75, sc.Border, clr.BorderSubtle), pick(ratio >= 0.75, sc.Fg, clr.FgSecondary)
			m := swpRow("chat-context-meter", func() { swpTxt(txt, t.Type.ShellDetail, 400, fg, true, swp1L) }, swpNoShr, s.Height(t.Control.XS), s.MinWidth(mw), centerXY, s.Padding(0, in.MicroX), s.Radius(t.Radius.Full), s.Background(bg), border1(bdr))
			design.Tooltip(m, swpFmt("%s · %s (%.0f%%)", tr("chat.context.label"), txt, ratio*100))
		}
		toggleBtn := func(ic func() *ui.SVG, lbl string, active bool, fn func()) {
			b, glyph := headerPlainIconButtonBase(lbl)
			emitIf(active, func() { b.Style(s.Background(clr.AccentSelection)) })
			b.AccessSelected(active).OnClick(fn).Children(func() {
				if active {
					svgGlyph(ic, glyph, clr.Accent)
				} else {
					remixicon.IconWithHover(ic, glyph, clr.FgSecondary, clr.FgPrimary, b)
				}
			})
		}
		wide := v.chatWide3Col()
		histActive := pick(wide, !v.chat.wideHistoryCollapsed, v.chat.historyOpen)
		paramsActive := pick(wide, !v.chat.wideParamsCollapsed, v.chat.paramsOpen)
		toggleBtn(remixicon.History, tr("chat.action.history"), histActive, v.withNotify(func() {
			if v.chatWide3Col() {
				v.chat.wideHistoryCollapsed = !v.chat.wideHistoryCollapsed
				return
			}
			next := !v.chat.historyOpen
			v.chat.paramsOpen = false
			v.chat.historyOpen = next
		}))
		toggleBtn(remixicon.SlidersHorizontal, tr("chat.action.params"), paramsActive, v.chatOpenParams())
		headerPlainIconButton(remixicon.Plus, tr("chat.action.new_chat")).OnClick(v.withNotify(v.chatNewSession))
	}
	return pageHeaderSpec{title: tr("chat.nav.label"), badges: badges, actions: actions}
}
func (v *viewState) renderChatHeaderModelPicker(targets []chatTarget, target *chatTarget) {
	if len(targets) > 0 && target != nil {
		ch, curLbl, pLbl := &v.chat, target.displayLabel(), tr("chat.target.label")
		t, clr, in, rel := swpTok()
		maxW := max(float32(120), min(float32(340), estimatedContentWidth()*0.36))
		bindSignal(&ch.selectedTargetID, true, func(next string) {
			ch.selectedTargetID = next
			if sess := v.activeChatSession(); sess != nil {
				sess.TargetID = next
				emitIf(v.service != nil && sess.ID != "", func() { _, _ = v.service.UpdateChatSessionTarget(sess.ID, next) })
			}
		})
		sel, trigTxt := studioSelect(&ch.selectedTargetID), ui.Element{}
		sel.Trigger.Key("chat-target-picker").Style(s.MinHeight(t.Control.SM), s.Shrink(1), swpMin0, s.MaxWidth(maxW), s.Padding(in.ControlY, t.Space.Scale.S7, in.ControlY, in.ControlX), s.Radius(t.Radius.Control), siblingPositionTransition()).Label(pLbl).Value(curLbl).Children(func() { trigTxt = capTxt(curLbl, clr.FgPrimary, s.FontFeatures("tnum"), swpGrow1L).TruncateMiddle() })
		tooltipOnParentIfTruncated(sel.Trigger, trigTxt, curLbl, t.Type.Caption, 400)
		sel.Popup(func(panel ui.Element) {
			panel.Style(selectPopupWidthAttrs(sel.Trigger, min(maxW, 240), 420))
			menuVerticalFadeScroll("chat-target-list", 280, pLbl, func() {
				for _, cand := range targets {
					lbl, active, ov := cand.displayLabel(), cand.ID == ch.selectedTargetID, false
					r1, r2 := func() {
						var txt ui.Element
						txt, ov = fadedMenuText(lbl, t.Type.Caption, pick(active, 600, 400), clr.FgPrimary)
						txt.Style(s.FontFeatures("tnum"))
					}, func() {
						centeredSlot(14, 14, func() { emitIf(active, func() { svgGlyph(remixicon.Check, 14, clr.Accent) }) })
					}
					item := sel.Item(cand.ID).Label(lbl).Children(func() { fillRow(rel.Tight, swpDo(r1, r2)) })
					emitIf(ov, func() { design.Tooltip(item, lbl) })
				}
			})
		})
	}
}
func (v *viewState) chatUserMsg(msg *core.ChatMessage, idx int, target *ui.Element) {
	t, clr, in, rel := swpTok()
	c, k := &v.chat, design.MotionAccordion
	col := ui.Column().Key("chat-msg-"+msg.ID).Style(fillMin0, s.Padding(pick(idx > 0, in.Surface, float32(0)), 0, 0, 0), styleIf(design.MotionAnimated(), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: max(k.Dur(k.Tokens().Duration), time.Millisecond), Ease: design.MotionEaseOut}, Height: true, Position: true})))
	emitIf(target != nil, func() { col.Ref(target) })
	col.Children(func() {
		if c.editingMsgID == msg.ID {
			editSig, clrEd := bindSignal(&c.editingDraft, false), func() { c.editingMsgID, c.editingDraft = "", "" }
			card := ui.Column().Key("chat-edit-"+msg.ID).Style(swpWFill, s.Gap(rel.Tight), s.Padding(in.NestedX, in.NestedX), s.Radius(t.Radius.Surface), s.Background(clr.Surface), border1(clr.BorderStrong))
			commit := v.withNotify(func() {
				s, tx := v.activeChatSession(), swpTrim(c.editingDraft)
				emitIf(s != nil && c.editingMsgID != "" && tx != "" && v.chatSubmitTurn(s, 1, c.editingMsgID, tx), clrEd)
			})
			canL, savL, edL, edK, edO, empty := tr("common.cancel"), tr("chat.action.save_send"), tr("chat.action.edit"), "chat-edit-input-"+msg.ID, design.TextBoxOptions{Multiline: true}, func() bool { return swpTrim(editSig.Get()) == "" }
			edSt, acts := s.Of(swpWFill, s.MinHeight(48), s.MaxHeight(140), s.Background(s.Transparent), s.BorderWidth(0), s.BorderColor(s.Transparent)), swpDo(func() { outlineButton(canL).OnClick(v.withNotify(clrEd)) }, func() { primaryButton(savL).Disabled(empty).OnClick(commit) })
			card.Children(swpDo(func() { studioTextBox(&c.editingDraft, edO).Key(edK).Style(edSt).FocusRing(false).Label(edL) }, func() { dialogActionsRow(acts) }))
		} else {
			design.TooltipGroup(ui.Row().Key("chat-user-row-"+msg.ID).Group().Style(fillMin0, s.Align(s.Center), s.Justify(s.End), s.Gap(rel.Tight)), func() {
				actions := ui.Row().Key("chat-user-actions-"+msg.ID).Style(s.Width(52), s.MinHeight(t.Control.XS), swpNoShr, s.Align(s.Center), s.Justify(s.End), s.Gap(rel.Atomic), s.Opacity(0))
				cpL, edL, edIc, onEd, rad := tr("chat.action.copy"), tr("chat.action.edit"), remixicon.SlidersHorizontal, v.withNotify(func() { v.chatStartEdit(msg.ID) }), t.Radius.SM
				a1, a2 := func() { v.chatCopyBtn("user-"+msg.ID, cpL, msg.Content) }, func() {
					chatGhostBtn(edIc, edL, t.Control.XS, 12, rad, clr.FgTertiary, clr.FgPrimary, false).OnClick(onEd)
				}
				swpElse(v.chatIsStreaming(), func() { actions.PassThrough(true) }, func() { actions.Style(s.GroupHover(s.Opacity(1))).Children(swpDo(a1, a2)) })
				swpCol("", func() { bodyTxt(msg.Content, clr.FgPrimary, s.LineHeight(1.55), swpMin0).Selectable() }, swpMin0, s.Shrink(1), s.MaxWidth(560), s.Padding(in.NestedX, in.Surface), s.Radius(t.Radius.Modal), s.Background(pick(currentTheme().Dark, clr.SurfaceHover, clr.Sunken)))
			})
		}
	})
}
func (v *viewState) renderChatAssistantMessage(msg *core.ChatMessage, isLast bool, target *ui.Element) {
	t, clr, in, rel := swpTok()
	c, isThinking, isStreamBody, reduced := ui.Current(), msg.Status == core.ChatStatusThinking, msg.Status == core.ChatStatusStreaming, !design.MotionAnimated()
	isActive := isThinking || isStreamBody
	syncBuf := func(k, txt string, act bool) *design.StreamBuffer {
		return swpIf(act || v.streams.Has(k), pick(txt != "" || act, func() *design.StreamBuffer { return v.streams.Sync(k, txt, act) }, func() *design.StreamBuffer { return v.streams.FinishIfExists(k) }))
	}
	thinkText, bodyText := strings.TrimLeft(msg.Thinking, " \t\r\n"), pick(swpTrim(msg.Content) != "", msg.Content, "")
	thinkBuf, bodyBuf := syncBuf("chat-think-"+msg.ID, thinkText, isThinking), syncBuf("chat-body-"+msg.ID, bodyText, isStreamBody)
	emitIf(msg.Status == core.ChatStatusDone && bodyBuf != nil && bodyBuf.ConsumeCompletionAnnouncement(), func() { c.Announce(tr("chat.status.response_ready")) })
	visibleBody := pick(bodyBuf != nil, swpMap(bodyBuf, (*design.StreamBuffer).VisibleText), bodyText)
	hasVisBody, hasThink, now := swpTrim(visibleBody) != "", thinkText != "" && (thinkBuf != nil || !isThinking), c.Now()
	wT, wB := thinkBuf != nil && thinkBuf.WaitActive(now), bodyBuf != nil && bodyBuf.WaitActive(now) && !isThinking
	waitBuf, waitKey := pick(wT, thinkBuf, pick(wB, bodyBuf, nil)), pick(wT, "chat-think-"+msg.ID, pick(wB, "chat-body-"+msg.ID, ""))
	col := ui.Column().Key("chat-msg-"+msg.ID).Style(swpWFill, s.Gap(rel.Group)).Busy(isActive || (thinkBuf != nil && !thinkBuf.Settled()) || (bodyBuf != nil && !bodyBuf.Settled()))
	emitIf(target != nil, func() { col.Ref(target) })
	col.Children(func() {
		stL, bH := tr("chat.status.stopped"), s.MinHeight(badgeRowMinHeight())
		emitIf(msg.Status == core.ChatStatusStopped, func() { hRow(rel.Tight, func() { smBadge(stL, swpSN, badgeSoft) }).Style(bH) })
		if hasAny := hasThink || hasVisBody; hasAny || waitBuf != nil {
			swpKBox("chat-stage-"+msg.ID, func() {
				if hasAny {
					vStack(rel.Group, func() {
						if hasThink {
							vis, settled := pick(thinkBuf != nil, swpMap(thinkBuf, (*design.StreamBuffer).VisibleText), thinkText), thinkBuf == nil || thinkBuf.Settled()
							expanded, sec := v.chatThinkingExpanded(msg.ID) || isThinking || !settled, swpFmt("%.1f", float64(msg.Metrics.ThinkingMs)/1000.0)
							title := pick(isThinking, pick(msg.Metrics.ThinkingMs >= 100, trf("chat.thinking.active_timed", "sec", sec), tr("chat.status.thinking")), pick(msg.Metrics.ThinkingMs > 0, trf("chat.thinking.header_timed", "sec", sec), tr("chat.thinking.header")))
							vStack(rel.Atomic, func() {
								fg, ic := s.Of(s.TextColor(clr.FgSecondary), styleIf(!isThinking, s.GroupHover(s.TextColor(clr.FgPrimary)))), pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)
								toggle := ui.Row().Key("chat-think-toggle-"+msg.ID).Group().Style(s.AlignSelf(s.Start), s.MinHeight(t.Control.SM), s.Align(s.Center), s.Gap(rel.Atomic), s.Padding(0, in.ControlCompact, 0, in.ControlY), s.Radius(t.Radius.SM), styleIf(!isThinking, s.Hover(s.Background(clr.SurfaceHover)))).Role(ui.RoleButton).Focusable().Label(title)
								onTog := v.withNotify(func() { setMap(&v.chat.expandedThinking, msg.ID, !v.chatThinkingExpanded(msg.ID)) })
								emitIf(!isThinking, func() { toggle.OnClick(onTog) })
								tSt := s.Of(s.FontWeight(500), s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), fg, swp1L)
								t1, t2, t3 := func() {
									centeredSlot(14, 14, func() { design.Icon(ic).Style(s.Width(13), s.Height(13), swpNoShr, fg).Role(ui.RoleNone) })
								}, func() { ui.Text(title).Style(tSt) }, swpFn(isThinking, func() { design.DotTyping(10, clr.Accent, "") })
								toggle.Children(swpDo(t1, t2, t3))
								opts := design.StreamTextOptions{Key: "think-" + msg.ID, Font: chatFont("", t.Type.Caption, 0, ""), LineHeight: 1.6, Color: clr.FgSecondary, Dark: currentTheme().Dark, Reduced: reduced, Selectable: true, Buffer: thinkBuf}
								thBar, thB := func() {
									ui.Box().Style(s.Width(2), s.Height(s.Fill), swpNoShr, s.Radius(1), s.Background(pick(isThinking, clr.Accent, clr.BorderDefault)))
								}, func() { swpBox(func() { design.StreamText(vis, opts) }, swpGrow0) }
								thSt := s.Of(swpWFill, s.Gap(rel.Group), s.Padding(in.ControlY, in.ControlY, in.ControlY, in.NestedY))
								collapseReveal("chat-think-body-"+msg.ID, expanded && swpTrim(vis) != "", rel.Atomic, func() { swpRow("", swpDo(thBar, thB), thSt) })
							}).Key("chat-think-" + msg.ID)
						}
						mdF := func() { v.chatMarkdownBlocks(msg.ID, visibleBody, bodyBuf) }
						emitIf(hasVisBody, func() { vStack(rel.Group, mdF).Key("chat-content-" + msg.ID).Style(swpMin0) })
					}).Style(swpMin0)
				}
				if waitBuf != nil {
					opts := design.StreamWaitOptions{Key: waitKey, Label: tr(pick(isThinking, "chat.wait.thinking", "chat.wait.generating")), Font: chatFont("", t.Type.Caption, 500, ""), Ink: clr.FgPrimary, Dark: currentTheme().Dark, Reduced: reduced, Buffer: waitBuf, Overlayed: hasAny}
					waitFn := func() { design.StreamWaitIndicator(opts) }
					swpElse(hasAny, func() { swpBox(waitFn, s.Position(s.Absolute), s.Top(0), s.Left(0)).PassThrough(true) }, waitFn)
				}
			}, fillMin0)
		}
		swpRev("chat-err-reveal-"+msg.ID, msg.Status == core.ChatStatusError, func() {
			sc, retL, onRet := design.StateScale(swpSD), tr("chat.action.retry"), v.withNotify(v.chatRegenLast)
			errDisp := humanizeChatError(msg.ErrorText)
			e1, e2 := func() { svgGlyph(remixicon.CircleAlert, 15, sc.Fg) }, func() { capTxt(errDisp, sc.Fg, s.LineHeight(1.5), s.Grow(1), s.MinWidth(160)).Selectable() }
			e3 := swpFn(msg.ErrorText != "" || (isLast && !v.chatIsStreaming()), func() {
				hCenter(rel.Atomic, swpDo(swpFn(msg.ErrorText != "", func() { v.chatCopyBtn("err-"+msg.ID, tr("common.error.copy_diagnostics"), msg.ErrorText) }), swpFn(isLast && !v.chatIsStreaming(), func() { inlineButton(design.ButtonSecondary, retL).OnClick(onRet) })))
			})
			hcBorderOr(hWrap(rel.Tight, swpDo(e1, e2, e3)).Key("chat-err-"+msg.ID).Style(s.Padding(in.NestedY, in.NestedX), s.Radius(t.Radius.Control)), t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
		})
		if msg.Status != core.ChatStatusError {
			m := msg.Metrics
			parts := appendNonEmpty(nil, chatFmtNum(m.TTFTMs, "chat.metric.ttft", "sec", "%.2f", 1000), cmp.Or(chatFmtNum(m.DecodeTokPerSec, "chat.metric.decode", "rate", "%.1f", 1), chatFmtNum(m.OutputThroughputTokPerSec, "chat.metric.throughput", "rate", "%.1f", 1)), pick(m.CompletionTokens > 0, trf("chat.metric.tokens", "count", m.CompletionTokens), ""))
			fSt := s.Of(s.Align(s.Center), s.Gap(rel.Atomic), styleIf(design.MotionAnimated(), s.Enter(s.Opacity(0)), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.MotionDuration(design.MotionPage.Tokens().Fade), Ease: design.MotionEaseOut}, Opacity: true})))
			cpL, rgL, rgIc, onRg, rad := tr("chat.action.copy"), tr("chat.action.regenerate"), remixicon.RotateCw, v.withNotify(v.chatRegenLast), t.Radius.SM
			f1, f2 := swpFn(msg.Content != "", func() { v.chatCopyBtn("msg-"+msg.ID, cpL, msg.Content) }), swpFn(isLast, func() {
				chatGhostBtn(rgIc, rgL, t.Control.XS, 13, rad, clr.FgTertiary, clr.FgPrimary, false).OnClick(onRg)
			})
			fActs := swpFn(!isActive && !v.chatIsStreaming() && (msg.Content != "" || isLast), func() { swpRow("chat-footer-actions-"+msg.ID, swpDo(f1, f2), fSt) })
			mText, shSz, mSt := strings.Join(parts, " · "), t.Type.ShellLabel, s.Of(s.FontFeatures("tnum"), s.Shrink(1), swp1LMin0)
			mEl := swpFn(len(parts) > 0, func() { tipTrunc(shellTxt(mText, clr.FgTertiary, mSt), mText, shSz, false) })
			design.TooltipGroup(ui.Row().Key("chat-footer-"+msg.ID).Style(fillMin0, s.MinHeight(t.Control.SM), s.Align(s.Center), s.Gap(rel.Atomic), s.Padding(in.ControlY, 0, 0, 0)), swpDo(fActs, func() { ui.Spacer() }, mEl))
		}
	})
}
func humanizeChatError(raw string) string {
	trimmed := swpTrim(raw)
	low := strings.ToLower(trimmed)
	switch {
	case strings.Contains(low, "context deadline exceeded") || strings.Contains(low, "i/o timeout"):
		return tr("err.network_timeout")
	case strings.Contains(low, "connection refused"):
		return tr("err.local.service_unavailable")
	case strings.Contains(low, "unexpected eof") || low == "eof":
		return tr("err.connection_error")
	default:
		return trimmed
	}
}
func (v *viewState) chatCopyBtn(copyKey, label, text string) {
	t, c := design.TokensOf(), &v.chat
	copied := c.copiedKey == copyKey && !c.copiedUntil.IsZero() && time.Now().Before(c.copiedUntil)
	fg, okL, failL := pick(copied, design.StateScale(swpSS).Fg, t.Color.FgTertiary), tr("chat.toast.copied"), tr("chat.toast.copy_failed")
	onDone := func() {
		c.copiedKey, c.copiedUntil, c.copyTimerSeq = copyKey, time.Now().Add(1500*time.Millisecond), c.copyTimerSeq+1
		seq := c.copyTimerSeq
		rst := func() {
			ok := c.copyTimerSeq == seq && c.copiedKey == copyKey
			swpSet(&c.copiedKey, ok, "")
			swpSet(&c.copiedUntil, ok, time.Time{})
		}
		time.AfterFunc(1500*time.Millisecond, func() { v.updateViewIfActive(rst) })
	}
	chatGhostBtn(pick(copied, remixicon.Check, remixicon.Copy), pick(copied, tr("chat.action.copied"), label), t.Control.XS, 13, t.Radius.SM, fg, pick(copied, fg, t.Color.FgPrimary), false).OnClick(v.withNotify(func() { v.copyToClipboard(text, okL, failL, onDone) }))
}
func (v *viewState) chatComposer() {
	if target := v.activeChatTarget(); target != nil {
		t, clr, in, rel := swpTok()
		c, ch, sess, ready, draftSig := ui.Current(), &v.chat, v.activeChatSession(), target.ready(), bindSignal(&v.chat.draft, false)
		swpBox(func() {
			var composer ui.Element
			hc := c.Preferences().HighContrast
			bdrC := func() s.Color {
				f := ready && composer.Valid() && composer.FocusWithin()
				return pick(f, clr.Accent, clr.BorderStrong)
			}
			bdrW := pick(hc, float32(2), float32(1.5))
			composer = ui.Column().Key("chat-composer").Style(swpWFill, s.MaxWidth(780), s.AlignSelf(s.Center), s.Gap(rel.Tight), s.Padding(in.NestedX, in.Surface), s.Radius(t.Radius.Modal), s.Background(clr.Elevated), s.BorderWidth(bdrW), s.BorderColor(bdrC))
			design.ApplyShadow(composer, pick(hc, design.ShadowSpec{}, t.Elevation.MD))
			composer.Children(func() {
				ph := tr("chat.composer.placeholder")
				onKey := func(k ui.TextKey) bool {
					ok := k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Cmd)
					emitIf(ok && ready && swpTrim(k.Text()) != "" && !v.chatIsStreaming(), func() { v.chatSendPrompt(k.Text()); k.SetText(""); v.notify() })
					return ok
				}
				input := studioTextBox(&ch.draft, design.TextBoxOptions{Multiline: true, Placeholder: ph, OnTextKey: onKey}).Key("chat-composer-input").Style(swpWFill, s.MinHeight(t.Control.LG), s.MaxHeight(160), s.Background(s.Transparent), s.BorderWidth(0), s.BorderColor(s.Transparent), s.Padding(0, scrollbarGutter, 0, 0)).Disabled(!ready).FocusRing(false).Label(ph)
				focusKey := cmp.Or(ch.activeSessionID, "blank") + "|" + target.ID
				if ready && !ch.historyOpen && !ch.paramsOpen && ch.editingMsgID == "" && ch.lastAutoFocusKey != focusKey {
					ch.lastAutoFocusKey = focusKey
					input.AutoFocus()
					input.Focus()
				}
				design.TooltipGroup(ui.Row().Key("chat-composer-toolbar").Style(fillMin0, s.Wrap(true), s.Align(s.Center), s.Gap(rel.Tight)), func() {
					if sess != nil {
						design.Switch(bindSignal(&sess.Params.ThinkingMode, true, func(bool) { v.chatSaveParams() }), tr("chat.thinking.label")).Key("chat-thinking-switch")
						summary, pLbl, slIc, fg := trf("chat.composer.params_chip", "temp", swpFmt("%.2g", sess.Params.Temperature), "max", sess.Params.MaxTokens), tr("chat.action.params"), remixicon.SlidersHorizontal, s.Of(s.TextColor(clr.FgSecondary), s.GroupHover(s.TextColor(clr.FgPrimary)), s.GroupPressed(s.TextColor(clr.FgPrimary)))
						p1, p2 := func() { design.Icon(slIc).Style(s.Width(12), s.Height(12), swpNoShr, fg).Role(ui.RoleNone) }, func() { ui.Text(summary).Style(s.FontSize(t.Type.ShellLabel), s.FontFeatures("tnum"), fg, swp1LMin0) }
						chip := ui.Row().Key("chat-composer-params").Group().Style(s.MinHeight(t.Control.SM), swpMax100, swpMin0, s.Align(s.Center), s.Gap(rel.Atomic), s.Padding(in.MicroY, in.MicroX), s.Radius(t.Radius.Full), s.Hover(s.Background(clr.SurfaceHover)), s.Pressed(s.Background(clr.SurfacePressed))).Role(ui.RoleButton).Focusable().Label(pLbl).OnClick(v.chatOpenParams()).Children(swpDo(p1, p2))
						design.Tooltip(chip, pLbl+" · "+summary)
						if len(sess.Messages) > 0 {
							st, syncSnap := v.chatIsStreaming(), func() { v.applyChatSnapshot(v.service.ChatSnapshot()) }
							btn := chatGhostBtn(remixicon.Trash, tr("chat.action.clear"), t.Control.SM, 13, t.Radius.Full, pick(st, clr.FgDisabled, clr.FgTertiary), pick(st, clr.FgDisabled, clr.FgPrimary), st)
							cLoc, cSvc := func() { sess.Messages, sess.Title = nil, "" }, func() { emitIf(v.service.ClearChatSession(sess.ID), syncSnap) }
							emitIf(!st, func() {
								btn.OnClick(v.withNotify(swpDo(func() { ch.editingMsgID, ch.editingDraft = "", "" }, func() { swpElse(v.service == nil || sess.ID == "", cLoc, cSvc) })))
							})
						}
					}
					ui.Spacer()
					circleBtn := func(key, label, tip string, ic func() *ui.SVG, icoSz float32, en bool, fn func()) {
						btn := ui.ButtonBase().Key(key).Style(s.Width(t.Control.MD), s.Height(t.Control.MD), swpNoShr, s.Radius(t.Radius.Full), centerXY, s.Background(pick(en, clr.FgPrimary, clr.Sunken)), s.Y(0), styleIf(en, s.Hover(s.Opacity(0.86)), s.Pressed(s.Y(1)), design.ButtonTransition(true))).Disabled(!en).Label(label)
						btn.Children(func() { remixicon.Icon(ic, icoSz, pick(en, clr.Surface, clr.FgTertiary), btn) })
						emitIf(en, func() { btn.OnClick(fn) })
						design.Tooltip(btn, tip)
					}
					if !v.chatIsStreaming() {
						shellTxt(trf("chat.composer.shortcut_hint", "send", ui.ShortcutText(0, ui.KeyEnter), "newline", ui.ShortcutText(ui.Shift, ui.KeyEnter)), clr.FgTertiary, swpFix1L).Key("chat-composer-shortcut-hint")
						sK, sIc, sendTip, sendFn, sendLbl := "chat-send-circle", remixicon.ArrowUp, tr("chat.action.send")+" ("+ui.ShortcutText(0, ui.KeyEnter)+")", v.withNotify(func() { v.chatSendPrompt(draftSig.Peek()) }), tr("chat.action.send")
						sendOK := func() bool { return ready && swpTrim(draftSig.Get()) != "" && !v.chatIsStreaming() }
						ui.Dynamic(func() { circleBtn(sK, sendLbl, sendTip, sIc, 15, sendOK(), sendFn) })
					} else {
						stL, syncSnap := tr("chat.action.stop"), func() { v.applyChatSnapshot(v.service.ChatSnapshot()) }
						circleBtn("chat-stop-circle", stL, stL, remixicon.Square, 12, true, v.withNotify(func() { emitIf(v.service != nil && v.service.StopChatStream(), syncSnap) }))
					}
				})
			})
		}, swpWFill, swpNoShr, s.Padding(in.ControlY, in.Page, in.Surface, in.Page))
	}
}
func (v *viewState) renderChatHistoryContent(inline bool) {
	targets, c := v.chatTargets(), &v.chat
	t, clr, in, rel := swpTok()
	querySig, searchPH, newL, delL, empL, groupFn := bindSignal(&c.historyQuery, false), tr("chat.history.search_placeholder"), tr("chat.action.new_chat"), tr("chat.history.delete"), tr("chat.history.empty"), func(float32) string { return "" }
	tbO, sK, sSt, onNew := design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: searchPH}, "chat-history-search", s.Of(s.Grow(1), s.MinWidth(120)), v.withNotify(v.chatNewSession)
	h1, h2 := func() { studioTextBox(&c.historyQuery, tbO).Key(sK).Style(sSt).Label(searchPH) }, func() { tactileLabeledButton(labeledActionPrimary, remixicon.Plus, newL).OnClick(onNew) }
	hWrap(rel.Tight, swpDo(h1, h2)).Style(swpMin0)
	renderRows := func() {
		ui.Dynamic(func() {
			query, shown, now, anchors, defTitle, stLbl := strings.ToLower(swpTrim(querySig.Get())), 0, time.Now(), make([]scrollGroupAnchor, 0, len(c.sessions)), tr("chat.new_session_title"), tr("chat.status.streaming")
			design.TooltipGroup(ui.Column().Key("chat-history-rows-host").Style(swpWFill), func() {
				staggerColumn("chat-history-rows", rel.Atomic, func(items *design.StaggerList) {
					for _, sess := range c.sessions {
						if title := cmp.Or(swpTrim(sess.Title), defTitle); query == "" || strings.Contains(strings.ToLower(title), query) {
							shown++
							var rowEl ui.Element
							items.Item("chat-sess-"+sess.ID, func() {
								active, tgtMdl, turns := sess.ID == c.activeSessionID, swpMap(chatFindTarget(targets, sess.TargetID), func(x *chatTarget) string { return x.ModelName }), trf("chat.history.turns", "count", len(sess.Messages))
								if !sess.UpdatedAt.IsZero() {
									d := max(0, now.Sub(sess.UpdatedAt))
									turns += " · " + pick(d >= time.Hour, trf("chat.time.hours_ago", "count", int(d/time.Hour)), pick(d >= time.Minute, trf("chat.time.minutes_ago", "count", int(d/time.Minute)), tr("chat.time.just_now")))
								}
								fullMeta := pick(tgtMdl != "", tgtMdl+" · "+turns, turns)
								onOpen := v.withNotify(func() {
									c.blankActive, c.activeSessionID, c.autoFollow, c.editingMsgID, c.editingDraft = false, sess.ID, true, "", ""
									if !inline {
										c.historyOpen = false
									}
									if cur := v.activeChatSession(); cur != nil {
										swpSet(&c.selectedTargetID, chatFindTarget(v.chatTargets(), cur.TargetID) != nil, cur.TargetID)
										v.chatSyncParamInputs()
									}
								})
								rowEl = swpRow("chat-sess-row-"+sess.ID, func() {
									m1, m2 := swpFn(tgtMdl != "", func() { shellTxt(tgtMdl, clr.FgTertiary, swpGrow1L).TruncateMiddle() }), func() { shellTxt(turns, clr.FgTertiary, s.FontFeatures("tnum"), swpFix1L) }
									selectBtn := ui.Column().Key("chat-sess-open-"+sess.ID).Style(swpGrow0, s.Gap(rel.Atomic)).Role(ui.RoleButton).Focusable().AccessSelected(active).Label(title + " · " + fullMeta).OnClick(onOpen).Children(swpDo(func() { bodyTxt(title, clr.FgPrimary, swp1LMin0, styleIf(active, s.FontWeight(600))).TruncateMiddle() }, func() { fillRow(rel.Atomic, swpDo(m1, m2)) }))
									cut, fullTip := selectBtn.Truncated(), title+"\n"+fullMeta
									selectBtn.Description(func() string { return pick(cut.Get(), fullTip, "") })
									design.TooltipOnParentIfTruncated(selectBtn, selectBtn, fullTip, fullTip, design.TooltipStyleOptions{FontSize: t.Type.Caption})
									isSessStream := c.streamingSessionID == sess.ID && v.chatIsStreaming()
									centeredSlot(pick(isSessStream && !active, float32(24), float32(12)), 12, func() {
										emitIf(isSessStream, func() {
											if active {
												design.StaticStatusDot(clr.Accent)
											} else {
												design.DotTyping(10, clr.Accent, stLbl)
											}
										})
									}).Key("chat-sess-stream-" + sess.ID)
									afterDel := func() { v.applyChatSnapshot(v.service.ChatSnapshot()); v.chatSyncParamInputs() }
									cardGhostIconButton(remixicon.Trash, delL).Label(delL + " · " + title).OnClick(v.withNotify(func() { emitIf(v.service != nil && v.service.DeleteChatSession(sess.ID), afterDel) }))
								}, swpWFill, s.Align(s.Center), s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedX), s.Radius(t.Radius.Control), hoverSelStyle(active))
							})
							gLbl := recencyGroupLabel(now, sess.UpdatedAt)
							swpPush(&anchors, gLbl != "", scrollGroupAnchor{label: gLbl, target: rowEl})
						}
					}
				})
				swpRev("chat-history-empty", shown == 0, func() {
					ui.Column().Style(swpWFill, s.Gap(rel.Atomic), s.Padding(in.Surface, in.NestedX)).Children(func() { capTxt(empL, clr.FgSecondary) })
				})
			})
			groupFn = buildGroupLabelLookupFromParent(anchors)
		})
	}
	if inline {
		ui.ScrollView().Key("chat-history-inline-scroll").Style(s.Grow(1), s.MinHeight(0), swpWFill).Children(renderRows)
		return
	}
	drawerScrollScaffoldWithOptions("chat-history-list", design.DrawerScrollOptions{GroupLabel: func(y float32) string { return groupFn(y) }}, renderRows, nil)
}
func (v *viewState) chatHistoryDrawer() {
	c := &v.chat
	drawer(&c.historyOpen, drawerOptions{Title: tr("chat.history.title"), Width: currentTheme().Space(94)}, func(_ ui.Element) {
		v.renderChatHistoryContent(false)
	})
}
func (v *viewState) renderChatParamsBody() {
	sess, c := v.activeChatSession(), &v.chat
	if sess == nil {
		return
	}
	if curKey := cmp.Or(sess.ID, "blank"); c.tempInput == "" || c.syncedParamsSessionID != curKey {
		v.chatSyncParamInputs()
	}
	target := v.activeChatTarget()
	t, clr, in, rel := swpTok()
	vStack(rel.Section, func() {
		if target != nil {
			atL, meta := tr("chat.params.active_target"), target.EngineName+" · "+chatFormatK(target.ContextLength)
			t2 := func() { truncTextMiddle(target.ModelName, t.Type.Body, 600, clr.FgPrimary, false).Style(swpWFill) }
			mIn := swpDo(func() { swpBox(t2, s.Grow(1), s.MinWidth(120), swpMax100) }, func() { truncTextMiddle(meta, t.Type.Caption, 400, clr.FgSecondary, true).Style(swpNoShr, swpMax100) })
			ui.Column().Key("chat-params-target").Style(fillMin0, s.Gap(rel.Atomic), s.Padding(in.NestedY, 0)).Children(swpDo(func() { shellTxt(atL, clr.FgTertiary, swp1L) }, func() { hWrap(rel.Tight, mIn).Style(swpMin0) }))
		}
		sysL, thL, thD, sK := tr("chat.params.system_title"), tr("chat.thinking.label"), tr("chat.params.thinking_desc"), "chat-params-system"
		sysO, swO, sysSt := design.TextBoxOptions{Multiline: true, Placeholder: tr("chat.params.system_placeholder")}, design.SwitchOptions{HideLabel: true}, s.Of(swpWFill, s.MinHeight(88), s.MaxHeight(168))
		bindSignal(&sess.Params.SystemPrompt, false, func(string) { v.chatSaveParams() })
		vStack(rel.Atomic, swpDo(func() { capTxt(sysL, clr.FgSecondary, s.FontWeight(600), swp1L) }, func() { studioTextBox(&sess.Params.SystemPrompt, sysO).Key(sK).Style(sysSt).Label(sysL) }))
		cardSettingRow(thL, thD, func() {
			design.Switch(bindSignal(&sess.Params.ThinkingMode, true, func(bool) { v.chatSaveParams() }), thL, swO).Key("chat-params-thinking-switch")
		})
		sp, curPair, presetOpts := &sess.Params, swpFmt("%.2g/%.2g", sess.Params.Temperature, sess.Params.TopP), make([]swpOpt, len(chatSamplingPresets))
		c.samplingPreset = "custom"
		for i, p := range chatSamplingPresets {
			presetOpts[i] = swpOpt{Value: p.id, Label: tr(p.key)}
			swpSet(&c.samplingPreset, curPair == swpFmt("%.2g/%.2g", p.temp, p.p), p.id)
		}
		bindSignal(&c.samplingPreset, true, func(next string) {
			for _, p := range chatSamplingPresets {
				emitIf(p.id == next, func() { sp.Temperature, sp.TopP = p.temp, p.p; v.chatSyncParamInputs(); v.chatSaveParams() })
			}
		})
		pLbl, bH, segK, aS := tr("chat.params.preset_label"), s.MinHeight(badgeRowMinHeight()), "chat-sampling-preset", s.AlignSelf(s.Start)
		pIn := func() {
			secondaryCaption(pLbl).Style(s.FontWeight(600), swpFix1L)
			emitIf(c.samplingPreset == "custom", func() { tertiaryCaption(tr("chat.params.custom")).Style(swpFix1L) })
		}
		vStack(rel.Atomic, swpDo(func() { hRow(rel.Tight, pIn).Style(bH) }, func() { segmentedControlNoClamp(segK, pLbl, &c.samplingPreset, presetOpts).Style(aS) }))
		host := ui.Box().Key("chat-param-numeric-host").Style(fillMin0)
		cols := gridColumnsForWidth(containerWidth(host, 0), 136, rel.Tight, 3)
		nf := func(lk, k string, p *string, lo, hi float64, ex bool, df *float64, di *int) {
			lbl := tr(lk)
			ui.Field(lbl, func() {
				bindSignal(p, false, func(val string) {
					if di != nil {
						n, err := strconv.Atoi(swpTrim(val))
						emitIf(err == nil && n >= int(lo) && n <= int(hi), func() { *di = n; v.chatSaveParams() })
					} else if n, err := strconv.ParseFloat(swpTrim(val), 64); err == nil && (n > lo || (!ex && n >= lo)) && n <= hi {
						*df = n
						v.chatSaveParams()
					}
				})
				studioTextBox(p).Key(k).Style(swpWFill, s.FontFeatures("tnum")).Label(lbl)
			})
		}
		grid := func() {
			nf("chat.params.temperature", "chat-params-temp", &c.tempInput, 0, 2, false, &sp.Temperature, nil)
			nf("chat.params.top_p", "chat-params-top-p", &c.topPInput, 0, 1, true, &sp.TopP, nil)
			nf("chat.params.max_tokens", "chat-params-max-tokens", &c.maxTokensInput, 64, 65536, false, nil, &sp.MaxTokens)
		}
		host.Children(func() { gridCols(cols, rel.Tight, s.Align(s.End)).Children(grid) })
	})
}
func (v *viewState) chatParamsDrawer() {
	if sess, c := v.activeChatSession(), &v.chat; sess != nil {
		drawer(&c.paramsOpen, drawerOptions{Title: tr("chat.params.title"), Width: currentTheme().Space(108)}, func(_ ui.Element) {
			drawerScrollScaffold("chat-params-scroll", v.renderChatParamsBody, func() {
				onRst := v.withNotify(func() { sess.Params = core.DefaultChatParams(); v.chatSyncParamInputs(); v.chatSaveParams() })
				outlineButton(tr("chat.params.reset")).OnClick(onRst)
				primaryButton(tr("chat.action.done")).OnClick(v.flagClick(&c.paramsOpen, false))
			})
		})
	}
}
func (v *viewState) chatTrackScroll(act bool, curY, curMaxY float32) bool {
	c, up := &v.chat, curY < v.chat.lastScrollY-1 && curY < curMaxY-1
	emitIf(up, func() { c.autoFollow, c.followSettleUntil = false, time.Time{} })
	swpSet(&c.autoFollow, !up && act && curY > c.lastScrollY+1 && curMaxY-curY <= 4, true)
	changed := curMaxY != c.lastScrollMaxY
	c.lastScrollY, c.lastScrollMaxY = curY, curMaxY
	return changed
}
func (v *viewState) chatMessagesStage() {
	t, clr, in, rel := swpTok()
	c, sess, target := &v.chat, v.activeChatSession(), v.activeChatTarget()
	scSt := c.scrollState()
	scrollBot := func() { scSt.ScrollTo(0, math.MaxFloat32, ui.Animation{}) }
	isStreaming := func() bool {
		return (c.streamingMsgID != "" && c.streamingSessionID == c.activeSessionID) || (sess != nil && len(sess.Messages) > 0 && (v.streams.IsActive("chat-body-"+sess.Messages[len(sess.Messages)-1].ID) || v.streams.IsActive("chat-think-"+sess.Messages[len(sess.Messages)-1].ID)))
	}
	if c.lastTrackSessionID != c.activeSessionID {
		c.lastTrackSessionID, c.lastScrollY, c.lastScrollMaxY, c.followSettleUntil, c.lastStreamMsgID, c.lastStreamStatus = c.activeSessionID, 0, 0, time.Time{}, "", ""
	}
	actStr, lastID, lastSt := isStreaming(), "", core.ChatMessageStatus("")
	maxYChg := v.chatTrackScroll(actStr, ui.Untrack(scSt.Y), ui.Untrack(scSt.MaxY))
	emitIf(sess != nil && len(sess.Messages) > 0, func() { last := sess.Messages[len(sess.Messages)-1]; lastID, lastSt = last.ID, last.Status })
	changed := (lastID != "" && (lastID != c.lastStreamMsgID || lastSt != c.lastStreamStatus)) || maxYChg
	c.lastStreamMsgID, c.lastStreamStatus = lastID, lastSt
	if c.autoFollow {
		stop, now, anim, settleDur := func() { c.autoFollow, c.followSettleUntil = false, time.Time{} }, ui.Current().Now(), design.MotionAnimated(), design.MotionAccordion.Dur(design.MotionAccordion.Tokens().Duration)+40*time.Millisecond
		c.followSettleUntil = pick(actStr || changed, pick(anim, now.Add(settleDur), pick(changed, now, c.followSettleUntil)), c.followSettleUntil)
		scrollBot()
		if !actStr && (!anim || (!c.followSettleUntil.IsZero() && !now.Before(c.followSettleUntil))) {
			emitIf(!changed || anim, stop)
		} else if !actStr {
			c.followSettleUntil = pick(c.followSettleUntil.IsZero(), now.Add(settleDur), c.followSettleUntil)
			ui.OnCleanup(ui.OnFrame(func(f ui.Frame) bool {
				active := c.autoFollow && !c.followSettleUntil.IsZero()
				emitIf(active, scrollBot)
				emitIf(active && !f.Now.Before(c.followSettleUntil), stop)
				return active && f.Now.Before(c.followSettleUntil)
			}).Stop)
		}
	}
	stageHost, msgTargets := ui.Column().Key("chat-messages-stage").Style(s.Grow(1), s.MinHeight(0), swpWFill), map[string]ui.Element{}
	ui.Watch(func() [2]float32 { return [2]float32{scSt.Y(), scSt.MaxY()} }, func(cur, _ [2]float32) {
		act := isStreaming()
		v.chatTrackScroll(act, cur[0], cur[1])
		emitIf((act || (c.autoFollow && !c.followSettleUntil.IsZero())) && c.autoFollow && cur[1] > cur[0]+1, scrollBot)
	})
	stageHost.Children(func() {
		sc := ui.ScrollView().Key("chat-messages-scroll-"+c.activeSessionID).Style(s.Grow(1), s.MinHeight(0), swpWFill).TrackScroll(scSt).Scrollbars(false)
		scRect := sc.Bounds()
		scRect = pick(scRect.W <= 0 || scRect.H <= 0, sc.LayoutBounds(), scRect)
		sc.Children(func() {
			design.WithParentScroll(scRect, scSt, func() {
				chatCol := ui.Column().Style(swpWFill, s.MaxWidth(780), s.AlignSelf(s.Center), s.Padding(in.Surface, in.Page, t.Space.Scale.S7, in.Page), s.Gap(rel.Group))
				chatInnerW := max(float32(220), containerWidth(chatCol, min(float32(780), v.shellContentAreaWidth()))-in.Page*2)
				chatCol.Children(func() {
					withContainerWidthHint(chatInnerW, func() {
						v.feedback()
						collapseReveal("chat-remote-tunnel-reveal", target != nil && target.IsRemote && target.NeedsTunnel && !target.TunnelOpened, rel.Atomic, func() {
							if target == nil {
								return
							}
							sc, otL := design.StateScale(swpSW), tr("chat.action.open_tunnel")
							onTun := v.withNotify(func() {
								if node, ok := v.findNode(target.NodeID); ok {
									i := swpIdx(node.Services, func(svc swpES) bool { return svc.ServiceID == target.ServiceID })
									emitIf(i >= 0, func() { v.openServiceTunnel(node, node.Services[i]) })
								}
							})
							t1, t2, t3 := func() { svgGlyph(remixicon.Link, 15, sc.Fg) }, func() {
								prettyText(trf("chat.notice.remote_unmapped", "machine", target.MachineName)).Style(s.FontSize(t.Type.Caption), s.TextColor(clr.FgPrimary), s.Grow(1), s.MinWidth(180))
							}, func() { tactileLabeledButton(labeledActionPrimary, remixicon.Link, otL).OnClick(onTun) }
							hcBorderOr(hWrap(rel.Tight, swpDo(t1, t2, t3)).Key("chat-remote-tunnel-banner").Style(s.Padding(in.NestedY, in.NestedX), s.Radius(t.Radius.Surface)), t.Radius.Surface, sc.Solid, sc.SubtleBg, sc.Border)
						})
						compactNoticeReveal("chat-bench-busy-reveal", target != nil && target.BusyBenchmark, rel.Atomic, swpSW, tr("chat.notice.benchmark_busy"))
						if sess == nil || len(sess.Messages) == 0 {
							dis, host := target == nil || !target.ready() || v.chatIsStreaming(), ui.Column().Key("chat-empty-ready").Style(fillMin0, s.Gap(rel.Chapter), s.Padding(t.Space.Scale.S12, 0, 0, 0))
							cols, cSt := gridColumnsForWidth(containerWidth(host, 0), 240, rel.Group, 2), s.Of(fillMin0, s.Gap(rel.Atomic), s.Padding(t.Card.PaddingY, t.Card.PaddingX), s.Radius(t.Radius.Surface), s.Background(clr.Surface), border1(clr.BorderSubtle), styleIf(!dis, s.Hover(s.Background(clr.SurfaceHover), s.BorderColor(clr.BorderDefault)), s.Pressed(s.Background(clr.SurfacePressed), s.BorderColor(clr.BorderStrong)), design.ButtonTransition(false)))
							host.Children(func() {
								if target != nil {
									hT, mT := trf(pick(target.ready(), "chat.empty.ready_heading", "chat.empty.pending_heading"), "model", target.ModelName), trf("chat.empty.ready_meta", "engine", target.EngineName, "ctx", chatFormatK(target.ContextLength))
									vStack(rel.Tight, swpDo(func() { swpTxt(hT, t.Type.PageTitle, 600, clr.FgPrimary, false, swpMin0) }, func() { bodyTxt(mT, clr.FgSecondary, s.FontFeatures("tnum"), swpMin0) }))
								}
								gridCols(cols, rel.Group).Children(func() {
									for i, item := range chatStarterKeys {
										title, prompt, tag, titleEl := tr(item[0]), tr(item[1]), tr(item[2]), ui.Element{}
										tagKind := pick(item[2] == "chat.starter.tag.everyday", design.StateInfo, design.StateNeutral)
										card := ui.Column().Key(swpFmt("chat-starter-%d", i)).Style(cSt).Role(ui.RoleButton).Focusable().Disabled(dis).Label(title)
										emitIf(!dis, func() { card.OnClick(v.withNotify(func() { v.chatSendPrompt(prompt) })) })
										card.Children(swpDo(
											func() {
												hWrapCenter(rel.Tight, func() {
													titleEl = capTxt(title, clr.FgPrimary, s.FontWeight(600), swpGrow0, s.MaxLines(2))
													smBadge(tag, tagKind, badgeSoft)
												}).Style(fillMin0)
											},
											func() { capTxt(prompt, clr.FgSecondary, s.LineHeight(1.45), swpMin0) },
										))
										tooltipOnParentIfTruncated(card, titleEl, title, t.Type.Caption, 600)
									}
								})
							})
						} else {
							for idx := range sess.Messages {
								msg, el, last := &sess.Messages[idx], ui.Element{}, idx == len(sess.Messages)-1
								swpElse(msg.Role == "user", func() { v.chatUserMsg(msg, idx, &el) }, func() { v.renderChatAssistantMessage(msg, last, &el) })
								msgTargets[msg.ID] = el
							}
						}
					})
				})
			})
		})
		topSt := s.Of(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(scrollbarGutter), s.Height(t.Space.Scale.S4), ui.GradientFill(ui.LinearGradient{From: clr.Canvas, To: clr.Canvas.Alpha(0), Angle: 180}))
		ui.Show(func() bool { return scSt.Y() > 4 }, func() { ui.Box().Style(topSt).PassThrough(true) })
		landmarks := swpIf(sess != nil && len(sess.Messages) > 0, func() []design.ScrollbarLandmark { return buildChatTurnLandmarks(sess.Messages, msgTargets) })
		design.RenderOverlayScrollbars(stageHost, sc, design.OverlayScrollbarOptions{Key: "chat-" + c.activeSessionID, Scroll: scSt, Vertical: true, SurfaceColor: clr.Canvas, Landmarks: landmarks, OnUserScroll: v.flagClick(&c.autoFollow, false)})
		ui.Show(func() bool { return !c.autoFollow && scSt.MaxY() > 72 && (scSt.MaxY()-scSt.Y()) > 72 }, func() {
			hc := currentPreferences().HighContrast
			jumpLbl, jSt := tr("chat.action.scroll_bottom"), s.Of(s.MinHeight(t.Control.SM), s.Padding(0, in.ControlX, 0, in.ControlCompact), centerXY, s.Radius(t.Radius.Full), s.Background(clr.Elevated), border1(pick(hc, clr.BorderStrong, clr.BorderDefault)), s.Hover(s.Background(clr.SurfaceHover), s.BorderColor(clr.BorderStrong)))
			jIn, jClick := swpDo(func() { svgGlyph(remixicon.ChevronDown, 14, clr.FgPrimary) }, func() { capTxt(jumpLbl, clr.FgPrimary, s.FontWeight(500), swp1L) }), v.flagClick(&c.autoFollow, true)
			jC := func() { hCenter(rel.Atomic, jIn) }
			swpRow("", func() {
				design.ApplyShadow(ui.ButtonBase().Key("chat-scroll-bottom").Style(jSt).Label(jumpLbl).OnClick(jClick).Children(jC), pick(hc, design.ShadowSpec{}, t.Elevation.MD))
			}, s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(rel.Tight), s.Justify(s.Center)).PassThrough(true)
		})
	})
}
func chatListItem(txt string, ord bool) string {
	j := 0
	for ord && j < len(txt) && txt[j] >= '0' && txt[j] <= '9' {
		j++
	}
	return swpIf((!ord && len(txt) > 2 && (txt[0] == '-' || txt[0] == '*') && txt[1] == ' ') || (ord && j > 0 && j+1 < len(txt) && txt[j] == '.' && txt[j+1] == ' '), func() string { return swpTrim(txt[pick(ord, j+2, 2):]) })
}
func parseMarkdownBlocks(raw string) []mdBlock {
	lines, out, i := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n"), []mdBlock(nil), 0
	take := func(fn func(int, string) (string, bool)) (res []string) {
		for ; i < len(lines); i++ {
			val, ok := fn(i, swpTrim(lines[i]))
			if !ok {
				break
			}
			res = append(res, val)
		}
		return
	}
	for i < len(lines) {
		trm := swpTrim(lines[i])
		switch {
		case trm == "":
			i++
		case strings.HasPrefix(trm, "```"):
			lang := swpTrim(strings.TrimPrefix(trm, "```"))
			i++
			buf := take(func(j int, t string) (string, bool) { return lines[j], !strings.HasPrefix(t, "```") })
			out, i = append(out, mdBlock{kind: mdCode, lang: lang, text: strings.TrimRight(strings.Join(buf, "\n"), "\n")}), i+pick(i < len(lines), 1, 0)
		case trm == "---" || trm == "***":
			out, i = append(out, mdBlock{kind: mdRule}), i+1
		case chatHeadingMatch(trm) > 0:
			lvl := chatHeadingMatch(trm)
			out, i = append(out, mdBlock{kind: mdHeading, level: lvl, text: swpTrim(trm[lvl+1:])}), i+1
		case strings.Contains(trm, "|") && i+1 < len(lines) && chatIsTableSep(lines[i+1]):
			headers, rows := chatSplitTableRow(lines[i]), [][]string(nil)
			for i += 2; i < len(lines) && strings.Contains(swpTrim(lines[i]), "|") && !chatIsBlockBoundary(swpTrim(lines[i])); i++ {
				rows = append(rows, chatSplitTableRow(lines[i]))
			}
			out = append(out, mdBlock{kind: mdTable, headers: headers, rows: rows})
		case strings.HasPrefix(trm, ">"):
			out = append(out, mdBlock{kind: mdQuote, text: strings.Join(take(func(_ int, t string) (string, bool) { b, ok := strings.CutPrefix(t, ">"); return swpTrim(b), ok }), "\n")})
		case chatListItem(trm, false) != "", chatListItem(trm, true) != "":
			ord := chatListItem(trm, false) == ""
			out = append(out, mdBlock{kind: pick(ord, mdOrderedList, mdBulletList), items: take(func(_ int, t string) (string, bool) { it := chatListItem(t, ord); return it, it != "" })})
		default:
			para := swpTrim(strings.Join(take(func(j int, t string) (string, bool) {
				return lines[j], (t == "***" || !chatIsBlockBoundary(t)) && !(strings.Contains(t, "|") && j+1 < len(lines) && chatIsTableSep(lines[j+1]))
			}), "\n"))
			swpPush(&out, para != "", mdBlock{kind: mdParagraph, text: para})
		}
	}
	return out
}
func (v *viewState) chatMarkdownBlocks(msgID, raw string, buf *design.StreamBuffer) {
	t, clr, in, rel := swpTok()
	streaming, bSz, cSz, hSc := buf != nil && buf.Streaming(), t.Type.Body, t.Type.Caption, studioHorizontalOverlayScroll
	cur := &mdStreamCursor{buf: buf, visible: raw, streaming: streaming}
	for idx, blk := range parseMarkdownBlocks(normalizeStreamingMarkdown(raw, streaming)) {
		key := swpFmt("%s-%d", msgID, idx)
		swpCol(swpFmt("md-blk-%s-%d-%d", msgID, idx, blk.kind), func() {
			switch blk.kind {
			case mdHeading:
				sz := pick(blk.level <= 2, t.Type.CardTitle, t.Type.Section)
				swpKBox("md-h-"+key, func() { cur.inline("h-"+key, blk.text, sz, 600, "", 1.4, clr.FgPrimary) }, swpWFill, s.Padding(pick(idx == 0, float32(0), rel.Tight), 0, 0, 0))
			case mdParagraph:
				cur.inline("p-"+key, blk.text, bSz, 0, "", 1.65, clr.FgPrimary)
			case mdBulletList, mdOrderedList:
				ord, pfx, oSt, bPad := blk.kind == mdOrderedList, pick(blk.kind == mdOrderedList, "ol", "ul"), s.Of(s.FontSize(bSz), s.LineHeight(1.6), s.FontFeatures("tnum"), s.TextColor(clr.FgTertiary), s.MinWidth(20), swpFix1L), s.Of(s.Width(t.Space.Scale.S4), swpNoShr, s.Padding(in.NestedY, 0, 0, in.ControlY))
				dSt := s.Of(s.Width(4.5), s.Height(4.5), s.Radius(t.Radius.Full), swpNoShr, s.AlignSelf(s.Center), s.Background(clr.FgTertiary))
				mBul := func() { swpBox(func() { ui.Box().Style(dSt) }, bPad) }
				vStack(rel.Atomic, func() {
					for j, item := range blk.items {
						ik := swpFmt("%s-%s-%d", pfx, key, j)
						mOrd, tx := func() { ui.Textf("%d.", j+1).Style(oSt) }, func() { cur.inline(ik, item, bSz, 0, "", 1.6, clr.FgPrimary).Style(swpGrow0) }
						swpRow(swpFmt("%s-%d", pfx, j), swpDo(pick(ord, mOrd, mBul), tx), swpWFill, s.Align(s.Start), s.Gap(rel.Tight), styleIf(!ord, s.Padding(0, 0, 0, in.ControlY)))
					}
				}).Key("md-" + pfx + "-" + key)
			case mdQuote:
				qBar, qF := func() {
					ui.Box().Style(s.Width(2.5), s.Height(s.Fill), swpNoShr, s.Radius(2), s.Background(clr.BorderStrong))
				}, func() { cur.inline("q-"+key, blk.text, bSz, 0, "", 1.6, clr.FgSecondary).Style(swpGrow0) }
				swpRow("md-q-"+key, swpDo(qBar, qF), swpWFill, s.Gap(rel.Group), s.Padding(in.ControlY))
			case mdTable:
				if cols := len(blk.headers); cols > 0 {
					outer := ui.Column().Key("md-tbl-"+key).Style(fillMin0, s.Radius(t.Radius.Control), s.Overflow(s.Clip), s.Background(clr.Surface), border1(clr.BorderSubtle))
					tableW, cPad := max(max(float32(220), containerWidth(outer, 0)-2), float32(cols)*max(float32(110), 110*fontScaleFactor())), s.Of(fillMin0, s.Padding(in.NestedY, in.NestedX))
					emitRow := func(rKey string, bg s.Attr, cells []string, w int, feat string, lh float32, fg s.Color, pfx string) {
						g := gridCols(cols, 0, bg)
						emitIf(rKey != "", func() { g.Key(rKey) })
						g.Children(func() {
							for ci := range cols {
								txt, ck := swpIf(ci < len(cells), func() string { return cells[ci] }), swpFmt("%s-%d", pfx, ci)
								swpBox(func() { cur.inline(ck, txt, cSz, w, feat, lh, fg).Style(swpMin0) }, cPad)
							}
						})
					}
					tblCol := func() {
						swpCol("", func() {
							emitRow("", s.Background(clr.Sunken), blk.headers, 600, "", 0, clr.FgSecondary, "th-"+key)
							for rIdx, row := range blk.rows {
								cardDivider()
								emitRow(swpFmt("r-%d", rIdx), s.Of(), row, 0, "tnum", 1.45, clr.FgPrimary, swpFmt("td-%s-%d", key, rIdx))
							}
						}, s.Width(tableW), swpNoShr)
					}
					tO := horizontalOverlayOptions{SurfaceColor: clr.Surface, StickyHorizontal: true, ReserveBottomPad: true}
					outer.Children(func() { hSc("md-tbl-"+key, tO, tblCol) })
				}
			case mdRule:
				swpKBox("md-hr-"+key, swpDiv, swpWFill, s.Padding(in.ControlY, 0))
			case mdCode:
				lang, dark, cpL := swpTrim(blk.lang), currentTheme().Dark, tr("chat.action.copy_code")
				headBg, codeBg, bdrCol := studioCodeSurfaceColors(true)
				disp, mSt := pick(lang != "", lang, tr("chat.code.plain")), s.Of(s.Font("monospace"), s.FontWeight(500), swpGrow1L)
				h1, hSt := func() {
					svgGlyph(remixicon.Code, 13, clr.FgTertiary)
					tipTrunc(shellTxt(disp, clr.FgSecondary, mSt), disp, t.Type.ShellLabel, false)
				}, s.Of(fillMin0, s.MinHeight(t.Control.MD), s.Align(s.Center), s.Background(headBg), s.Padding(in.ControlY, in.NestedY, in.ControlY, in.NestedX), s.Gap(rel.Tight))
				hIn := swpDo(h1, func() { v.chatCopyBtn("code-"+key, cpL, blk.text) })
				codeInner := func() {
					spans, off, spanOffs := chatHighlightCode(strings.ReplaceAll(blk.text, "\t", "    "), lang, dark, clr.FgPrimary), 0, []int(nil)
					if cur.buf != nil && !cur.buf.Settled() {
						off = cur.nextBlockOffset(blk.text)
						rawRunes, m, fi := []rune(strings.TrimRight(blk.text, "\n")), make([]int, 0, len(blk.text)+16), 0
						for ri, r := range rawRunes {
							m = pick(r == '\t', append(m, ri, ri, ri, ri), append(m, ri))
						}
						spanOffs = swpSlice(spans, func(sp ui.Span) int {
							pos := off + pick(fi < len(m), swpIf(fi < len(m), func() int { return m[fi] }), len(rawRunes))
							fi += utf8.RuneCountInString(sp.Text)
							return pos
						})
					}
					cur.renderRich("code-"+key, spans, off, spanOffs, chatFont("monospace", cSz, 0, ""), 1.58, clr.FgPrimary, true)
				}
				cPad, hO := func() { swpBox(codeInner, swpNoShr, s.Padding(in.NestedX, in.Surface)) }, horizontalOverlayOptions{SurfaceColor: codeBg, StickyHorizontal: true, ReserveBottomPad: true}
				hdr, body := func() { swpRow("", hIn, hSt) }, func() { hSc("md-code-"+key, hO, cPad) }
				codeCol := swpCol("chat-code-"+key, swpDo(hdr, swpDiv, body), fillMin0, s.Radius(t.Radius.Floating), s.Overflow(s.Clip), s.Background(codeBg))
				if currentPreferences().HighContrast {
					design.ApplyBorderOverlay(codeCol, 1.5, bdrCol, t.Radius.Floating)
				} else {
					codeCol.Style(border1(bdrCol))
				}
			}
		}, fillMin0)
	}
}
func (m *mdStreamCursor) nextBlockOffset(rawText string) int {
	if m.buf == nil || m.buf.Settled() || rawText == "" {
		return 0
	}
	probe, _, _ := strings.Cut(swpTrim(rawText), "\n")
	probe = strings.TrimLeft(swpTrim(probe), "*`~#> ")
	swpSet(&probe, strings.IndexAny(probe, "*`~") > 0, probe[:max(0, strings.IndexAny(probe, "*`~"))])
	emitIf(utf8.RuneCountInString(probe) > 16, func() { probe = string([]rune(probe)[:16]) })
	if idx := pick(probe != "", strings.Index(m.visible[m.searchByte:], probe), -1); idx >= 0 {
		m.runeCursor, m.searchByte = m.runeCursor+utf8.RuneCountInString(m.visible[m.searchByte:m.searchByte+idx]), m.searchByte+idx
		off, adv := m.runeCursor, min(len(rawText), len(m.visible)-m.searchByte)
		m.runeCursor, m.searchByte = m.runeCursor+utf8.RuneCountInString(m.visible[m.searchByte:m.searchByte+adv]), m.searchByte+adv
		return off
	}
	return m.runeCursor
}
func (m *mdStreamCursor) renderRich(key string, spans []ui.Span, off int, spanOffs []int, font ui.Font, lh float32, color s.Color, noWrap bool) ui.Element {
	return design.StreamRichText(design.StreamTextOptions{Key: key, Spans: spans, RuneOffset: off, SpanRuneOffsets: spanOffs, Font: font, LineHeight: lh, Color: color, Dark: currentTheme().Dark, Reduced: !design.MotionAnimated(), NoWrap: noWrap, Selectable: true, Buffer: m.buf})
}
func (m *mdStreamCursor) inline(key, raw string, sz float32, w int, feat string, lh float32, color s.Color) ui.Element {
	off := m.nextBlockOffset(raw)
	spans, spanOffsets := chatInlineSpans(raw, m.streaming, off)
	return m.renderRich("md-"+key, spans, off, spanOffsets, chatFont("", sz, w, feat), lh, color, false)
}
func normalizeStreamingMarkdown(raw string, streaming bool) string {
	if !streaming || raw == "" {
		return raw
	}
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	endsNL := strings.HasSuffix(text, "\n")
	lines, out, inCode, inTable, codeStart, codeLines := strings.Split(strings.TrimSuffix(text, "\n"), "\n"), make([]string, 0, 16), false, false, -1, 0
	for i := 0; i < len(lines); i++ {
		line, trm, inc := lines[i], swpTrim(lines[i]), i == len(lines)-1 && !endsNL
		switch {
		case inCode && strings.HasPrefix(trm, "```"):
			out, inCode, codeStart, codeLines = append(out, line), false, -1, 0
		case inCode:
			emitIf(!inc || (trm != "`" && trm != "``"), func() { out, codeLines = append(out, line), codeLines+pick(!inc, 1, 0) })
		case inTable && strings.Contains(trm, "|") && !chatIsBlockBoundary(trm):
			out = append(out, line)
		case strings.HasPrefix(trm, "```"):
			inTable, inCode, codeStart, codeLines, out = false, true, len(out), 0, append(out, line)
		case inc && (strings.HasPrefix(trm, "|") || slices.Contains([]string{"`", "``", "#", "##", "###", "-", "--", "*", "**", ">"}, trm)):
			inTable = false
		case !inc && !chatIsTableSep(trm) && strings.Count(trm, "|") >= 2:
			inTable, out = false, append(out, line)
			if cells := chatSplitTableRow(trm); len(cells) >= 2 && swpTrim(strings.Join(cells, "")) != "" {
				synth, next := "| "+strings.Repeat("--- | ", len(cells)-1)+"--- |", swpIf(i+1 < len(lines), func() string { return lines[i+1] })
				if i == len(lines)-1 || chatIsTableSep(next) || (i+1 == len(lines)-1 && !endsNL && strings.Trim(swpTrim(next), "|-: \t") == "") {
					out, inTable, i = append(out, pick(i < len(lines)-1 && chatIsTableSep(next), next, synth)), true, i+pick(i < len(lines)-1, 1, 0)
				}
			}
		default:
			inTable, out = false, append(out, line)
		}
	}
	swpSet(&out, inCode && codeStart >= 0 && codeLines == 0, out[:max(0, codeStart)])
	return strings.Join(out, "\n")
}
func parseChatInlineSpansStreaming(raw string, streaming bool) []ui.Span {
	sp, _ := chatInlineSpans(raw, streaming, 0)
	return sp
}
func chatInlineSpans(raw string, streaming bool, base int) ([]ui.Span, []int) {
	t, clr, _, rel := swpTok()
	dark := ui.Current() != nil && ui.Current().Theme().Dark
	rules := [4]struct {
		d  string
		st s.Attr
	}{{"`", s.Of(s.Font("monospace"), s.FontSize(t.Type.Caption), s.TextColor(clr.FgPrimary), s.Background(pick(dark, clr.SurfaceHover, clr.Sunken)), s.Radius(t.Radius.XS), s.Padding(t.Space.Scale.Zero, rel.Atomic))}, {"**", s.FontWeight(600)}, {"~~", s.Of(s.Strikethrough(true), s.TextColor(clr.FgSecondary))}, {"*", s.Italic(true)}}
	spans, offs, plainStart, pos := []ui.Span(nil), []int(nil), -1, base
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			spans, offs, plainStart = append(spans, ui.Span{Text: plain.String()}), append(offs, plainStart), -1
			plain.Reset()
		}
	}
	for i := 0; i < len(raw); {
		rest, matched := raw[i:], false
		if streaming && (rest == "``" || rest == "~") {
			flush()
			return spans, offs
		}
		for _, r := range rules {
			if body, ok := strings.CutPrefix(rest, r.d); ok && (r.d != "*" || !strings.HasPrefix(body, "*")) {
				if end := strings.Index(body, r.d); end > 0 && !strings.ContainsRune(body[:end], '\n') {
					next := i + len(r.d)*2 + end
					flush()
					spans, offs, pos, i, matched = append(spans, ui.Span{Text: body[:end], Style: r.st}), append(offs, pos+len(r.d)), pos+utf8.RuneCountInString(raw[i:next]), next, true
					break
				}
				if streaming && !strings.ContainsRune(rest, '\n') && !strings.HasPrefix(rest, "```") && (r.d != "*" || body == "" || body[0] != ' ') {
					flush()
					body = pick(len(r.d) == 2, strings.TrimSuffix(body, r.d[:1]), body)
					emitIf(body != "", func() { spans, offs = append(spans, ui.Span{Text: body, Style: r.st}), append(offs, pos+len(r.d)) })
					return spans, offs
				}
			}
		}
		if !matched {
			_, sz := utf8.DecodeRuneInString(rest)
			plainStart = pick(plainStart < 0, pos, plainStart)
			plain.WriteString(rest[:sz])
			pos, i = pos+1, i+sz
		}
	}
	flush()
	return pick(len(spans) == 0 && !streaming, []ui.Span{{Text: raw}}, spans), pick(len(spans) == 0 && !streaming, []int{base}, offs)
}
func chatHighlightCode(code, lang string, dark bool, baseFg s.Color) []ui.Span {
	return highlightStudioCode(code, lang, dark, baseFg)
}
