package pages

import (
	"cmp"
	"math"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/agentbench"
	"inferyard/internal/proxy"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type (
	shareCardAgentTurn struct {
		TurnIndex      int
		PromptTokens   int64
		CachedTokens   *int64
		TTFTMS         *float64
		DecodeTPS      *float64
		ToolCallsCount int
		IsCold         bool
	}
	shareCardAgentCurvePoint struct {
		Bucket     string
		MinTokens  int64
		MaxTokens  int64
		Turns      int
		DecodeTPS  *float64
		WarmTTFTMS *float64
	}
	shareCardAgentSpec struct {
		AgentID, AgentName, AgentVersion, ScenarioID string
		ContextTier                                  int
		ContextTierLabel                             string
		ModelName, ModelBrandHint, Engine, Backend   string
		ProtocolMode                                 proxy.ProtocolMode
		ProtocolLabel                                string
		IsBridge                                     bool
		CompletionStatus, CompletionLabel            string
		SweetSpotReached                             bool
		ActualMinTokens, ActualMaxTokens             *int64
		ColdPrefillTPS, ColdTTFTS, WarmTTFTP50MS     *float64
		CacheHitRate, DecodeTPSMedian                *float64
		PrimaryTurns                                 int
		PassedAssertions, TotalAssertions            int
		TotalToolCalls, ProtocolErrors               int
		ValidToolCallRate, PrefixStability           *float64
		CompactionCount                              int
		WallTimeS, ModelTimeS, AgentOverheadS        *float64
		PeakRSSGiB, PeakVRAMGiB                      *float64
		Turns                                        []shareCardAgentTurn
		DecodeCurve                                  []shareCardAgentCurvePoint
	}
)

func scInt64GiB(b *int64) *float64 {
	if b == nil || *b <= 0 {
		return nil
	}
	v := float64(*b) / (1 << 30)
	return &v
}

func agentDriverLabelFor(loc, id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "dima":
		return l10n.T(loc, "agent_bench.agent.dima")
	case "codex":
		return l10n.T(loc, "agent_bench.agent.codex")
	case "pi":
		return l10n.T(loc, "agent_bench.agent.pi")
	case "dsh":
		return l10n.T(loc, "agent_bench.agent.dsh")
	default:
		trimmed := strings.TrimSpace(id)
		if trimmed != "" {
			if drv, err := agentbench.LookupDriver(trimmed); err == nil {
				if name := strings.TrimSpace(drv.DisplayName()); name != "" {
					return name
				}
			}
		}
		return cmp.Or(trimmed, "—")
	}
}

func agentShareProtocolLabel(loc string, mode proxy.ProtocolMode) string {
	switch mode {
	case proxy.ProtocolModeNativeChat:
		return l10n.T(loc, "share_card.agent.protocol.native_chat")
	case proxy.ProtocolModeNativeResponses:
		return l10n.T(loc, "share_card.agent.protocol.native_responses")
	case proxy.ProtocolModeResponsesToChatBridge:
		return l10n.T(loc, "share_card.agent.protocol.responses_to_chat_bridge")
	default:
		return strings.TrimSpace(string(mode))
	}
}

func agentCompletionLabelFor(loc, status string) (string, design.StateKind) {
	switch status {
	case agentbench.CompletionStatusCompleted:
		return l10n.T(loc, "agent_bench.status.completed"), design.StateSuccess
	case agentbench.CompletionStatusCancelled:
		return l10n.T(loc, "agent_bench.status.cancelled"), design.StateWarning
	case agentbench.CompletionStatusTimeout:
		return l10n.T(loc, "agent_bench.status.timeout"), design.StateWarning
	case agentbench.CompletionStatusContextOverflow:
		return l10n.T(loc, "agent_bench.status.context_overflow"), design.StateDanger
	case agentbench.CompletionStatusToolProtocolError:
		return l10n.T(loc, "agent_bench.status.tool_protocol_error"), design.StateDanger
	case agentbench.CompletionStatusTaskFailed:
		return l10n.T(loc, "agent_bench.status.task_failed"), design.StateDanger
	case agentbench.CompletionStatusEngineError:
		return l10n.T(loc, "agent_bench.status.engine_error"), design.StateDanger
	default:
		return strings.TrimSpace(status), design.StateNeutral
	}
}

func agentStatusFromStage(st agentStage) string {
	switch st {
	case agentDone:
		return agentbench.CompletionStatusCompleted
	case agentCancelled:
		return agentbench.CompletionStatusCancelled
	case agentFailed:
		return agentbench.CompletionStatusTaskFailed
	default:
		return ""
	}
}

func scFormatDurationMS(ms *float64) (val, unit string) {
	if ms == nil {
		return "—", ""
	}
	v := *ms
	switch {
	case v >= 10000:
		return rptFmt("%.1f", v/1000), "s"
	case v >= 1000:
		return rptFmt("%.2f", v/1000), "s"
	default:
		return rptFmt("%.0f", v), "ms"
	}
}

func scFormatDurationInline(ms *float64) string {
	v, u := scFormatDurationMS(ms)
	return pick(u == "", v, v+" "+u)
}

func scScaleMaxTokens(ctxTier int, maxObserved int64) int64 {
	peak := max(int64(ctxTier), maxObserved)
	switch {
	case peak <= 0:
		return 204800
	case peak <= 131072:
		return 131072
	case peak <= 204800:
		return 204800
	case peak <= 262144:
		return 262144
	default:
		return ((peak + 32767) / 32768) * 32768
	}
}

func scSampleTurns(turns []shareCardAgentTurn, limit int) []shareCardAgentTurn {
	if len(turns) <= limit || limit < 2 {
		return turns
	}
	out := make([]shareCardAgentTurn, 0, limit)
	lastIdx := -1
	for k := range limit {
		idx := int(math.Round(float64(k) * float64(len(turns)-1) / float64(limit-1)))
		if idx <= lastIdx {
			idx = lastIdx + 1
		}
		if idx >= len(turns) {
			idx = len(turns) - 1
		}
		out = append(out, turns[idx])
		lastIdx = idx
	}
	return out
}

func buildAgentBenchShareCard(loc string, task *agentTask, hw string) shareCardSpec {
	if task == nil {
		return shareCardSpec{}
	}
	rawModel := task.model
	servedModel := ""
	if task.result != nil && task.result.Model != nil {
		if strings.TrimSpace(task.result.Model.DisplayName) != "" {
			rawModel = task.result.Model.DisplayName
		}
		servedModel = strings.TrimSpace(task.result.Model.ServedModel)
	}
	mdl := scCleanLabel(rawModel)
	brandHint := cmp.Or(scResolveBrandOrg(rawModel), scResolveBrandOrg(task.selectionModel), scResolveBrandOrg(servedModel))
	eng := core.FormatAgentBenchEngineDisplay(task.selectionEngine, task.engine)
	if task.result != nil && task.result.Engine != nil {
		eng = cmp.Or(eng, core.FormatAgentBenchEngineDisplay(task.result.Engine.Adapter, task.result.Engine.Release))
	}
	agentID, agentVer, scenarioID := cmp.Or(strings.TrimSpace(task.agentID), defaultAgentDriverID(nil)), strings.TrimSpace(task.agentVersion), strings.TrimSpace(task.scenario)
	ctxTier := task.context
	protoMode := proxy.ProtocolMode("")
	status := agentStatusFromStage(task.stage)

	ag := &shareCardAgentSpec{
		AgentID:          agentID,
		AgentVersion:     agentVer,
		ScenarioID:       scenarioID,
		ContextTier:      ctxTier,
		ModelName:        mdl,
		ModelBrandHint:   brandHint,
		Engine:           eng,
		Backend:          strings.TrimSpace(task.backend),
		PrimaryTurns:     task.primaryTurns,
		PassedAssertions: task.passedAssertions,
		TotalAssertions:  task.totalAssertions,
		TotalToolCalls:   task.toolCallsCount,
	}

	if res := task.result; res != nil {
		if res.Agent != nil {
			ag.AgentID = cmp.Or(strings.TrimSpace(res.Agent.ID), ag.AgentID)
			ag.AgentVersion = cmp.Or(strings.TrimSpace(res.Agent.Version), ag.AgentVersion)
			protoMode = cmp.Or(res.Agent.ProtocolMode, protoMode)
		}
		if res.Scenario != nil {
			ag.ScenarioID = cmp.Or(strings.TrimSpace(res.Scenario.ID), ag.ScenarioID)
			if res.Scenario.ContextTier > 0 {
				ag.ContextTier = int(res.Scenario.ContextTier)
			}
		}
		if m := res.Metrics; m != nil {
			ag.AgentID = cmp.Or(strings.TrimSpace(m.AgentID), ag.AgentID)
			ag.AgentVersion = cmp.Or(strings.TrimSpace(m.AgentVersion), ag.AgentVersion)
			ag.ScenarioID = cmp.Or(strings.TrimSpace(m.ScenarioID), ag.ScenarioID)
			if m.ContextTier > 0 {
				ag.ContextTier = int(m.ContextTier)
			}
			protoMode = cmp.Or(m.ProtocolMode, protoMode)
			status = cmp.Or(strings.TrimSpace(m.CompletionStatus), status)
			ag.SweetSpotReached = m.SweetSpotReached
			ag.ActualMinTokens = cloneBytesPtr(m.ActualContextMinTokens)
			ag.ActualMaxTokens = cloneBytesPtr(m.ActualContextMaxTokens)
			ag.ColdPrefillTPS = scNum(m.ColdPrefillTPS, 1)
			ag.ColdTTFTS = scNum(m.ColdTTFTS, 1)
			ag.WarmTTFTP50MS = scNum(m.WarmTTFTP50MS, 1)
			ag.CacheHitRate = scNum(m.CacheHitRate, 1)
			ag.DecodeTPSMedian = scNum(m.DecodeTPSMedian, 1)
			if m.PrimaryTurns > 0 {
				ag.PrimaryTurns = m.PrimaryTurns
			}
			if m.TotalToolCalls > 0 {
				ag.TotalToolCalls = m.TotalToolCalls
			}
			ag.ValidToolCallRate = scNum(m.ValidToolCallRate, 1)
			ag.ProtocolErrors = m.ProtocolErrors
			ag.PrefixStability = scNum(m.AgentPrefixStability, 1)
			ag.CompactionCount = m.CompactionCount
			ag.WallTimeS = scNum(m.WallTimeS, 1)
			ag.ModelTimeS = scNum(m.ModelTimeS, 1)
			ag.AgentOverheadS = scNum(m.AgentOverheadS, 1)
			for _, pt := range m.DecodeCurve {
				ag.DecodeCurve = append(ag.DecodeCurve, shareCardAgentCurvePoint{
					Bucket:     strings.ToUpper(strings.TrimSpace(pt.Bucket)),
					MinTokens:  pt.MinTokens,
					MaxTokens:  pt.MaxTokens,
					Turns:      pt.Turns,
					DecodeTPS:  scNum(pt.DecodeTPSMedian, 1),
					WarmTTFTMS: scNum(pt.WarmTTFTMedianMS, 1),
				})
			}
		}
		if vf := res.Verification; vf != nil && vf.TotalCount > 0 {
			ag.PassedAssertions, ag.TotalAssertions = vf.PassedCount, vf.TotalCount
		}
		if rs := res.Resources; rs != nil {
			ag.PeakRSSGiB = scInt64GiB(rs.PeakRSSBytes)
			ag.PeakVRAMGiB = scInt64GiB(rs.PeakVRAMBytes)
		}
	}

	primarySeen := 0
	for _, trRec := range task.turns {
		if trRec.Role != proxy.TurnRolePrimary {
			continue
		}
		primarySeen++
		if trRec.PromptTokens == nil || *trRec.PromptTokens <= 0 {
			continue
		}
		var decPtr *float64
		if trRec.EngineTimings != nil && trRec.EngineTimings.PredictedPerSecond != nil {
			decPtr = scNum(trRec.EngineTimings.PredictedPerSecond, 1)
		} else {
			decPtr = scNum(trRec.ClientDecodeTPS, 1)
		}
		isCold := pick(trRec.PrimaryIndex > 0, trRec.PrimaryIndex == 1, primarySeen == 1)
		ag.Turns = append(ag.Turns, shareCardAgentTurn{
			TurnIndex:      trRec.TurnIndex,
			PromptTokens:   *trRec.PromptTokens,
			CachedTokens:   cloneBytesPtr(trRec.CachedTokens),
			TTFTMS:         scNum(trRec.TTFTMS, 1),
			DecodeTPS:      decPtr,
			ToolCallsCount: trRec.ToolCallsCount,
			IsCold:         isCold,
		})
	}
	if ag.PrimaryTurns == 0 && len(ag.Turns) > 0 {
		ag.PrimaryTurns = len(ag.Turns)
	}

	ag.AgentName = agentDriverLabelFor(loc, ag.AgentID)
	ag.ContextTierLabel = pick(ag.ContextTier > 0, agentContextLabel(ag.ContextTier), "")
	ag.ProtocolMode = protoMode
	ag.ProtocolLabel = agentShareProtocolLabel(loc, protoMode)
	ag.IsBridge = protoMode == proxy.ProtocolModeResponsesToChatBridge
	ag.CompletionStatus = status
	ag.CompletionLabel, _ = agentCompletionLabelFor(loc, status)

	sub := joinNonEmptyParts(ag.Engine, ag.AgentName, ag.ContextTierLabel)
	return shareCardSpec{
		Kicker:            l10n.T(loc, "common.agent_interaction"),
		Title:             mdl,
		Subtitle:          sub,
		BundleLabel:       l10n.T(loc, "common.agent_interaction"),
		Hardware:          rptTrim(hw),
		DateLabel:         scDate(false, task.startedAt),
		Agent:             ag,
		SuggestedFilename: scFilename("inferyard-agent", joinNonEmptyParts(mdl, ag.AgentID)),
	}
}

func scDrawAgentIcon(p *ui.Painter, r ui.Rect, sz float32, agentID string, mono s.Color) {
	svg, m := resolveAgentBrandIcon(agentID)
	if svg == nil {
		svg, m = remixicon.Code(), true
	}
	if svg == nil {
		return
	}
	dst := scRect(r.X+(r.W-sz)/2, r.Y+(r.H-sz)/2, sz, sz)
	if m {
		p.Icon(svg, dst, mono)
	} else {
		p.Image(svg, dst, ui.Contain)
	}
}

func scAgentPill(label string, bg, bdr, fg s.Color, bold bool) {
	if strings.TrimSpace(label) == "" {
		return
	}
	t := design.TokensOf()
	ui.Row().Style(rptNS, s.Align(s.Center), s.Height(t.Control.XS), s.Padding(0, t.Space.Inset.NestedY), s.Radius(t.Radius.SM), s.Background(bg), border1(bdr)).Children(func() {
		scLine(label, 11.5, s.Weight(pick(bold, 600, 500)), fg, hasDigit(label))
	})
}

func scAgentIdentityPill(pal shareCardPalette, agentID, name, ver string) {
	t := design.TokensOf()
	sp := t.Space
	ui.Row().Style(rptNS, s.Align(s.Center), s.Gap(sp.Rel.Atomic), s.Height(t.Control.XS), s.Padding(0, sp.Inset.NestedY), s.Radius(t.Radius.Full), s.Background(pal.soft), border1(pal.rule)).Children(func() {
		ui.Box().Style(s.Width(14), s.Height(14), rptNS).Draw(func(p *ui.Painter, r ui.Rect) {
			scDrawAgentIcon(p, r, 14, agentID, pal.ink)
		})
		scLine(name, 12, 600, pal.ink, false)
		if ver != "" {
			scLine("· "+ver, 11.5, 400, pal.muted, true)
		}
	})
}

func renderShareCardAgentView(pal shareCardPalette, spec shareCardSpec, opts shareCardOptions, loc string, portrait bool, onM func(float32)) {
	a := spec.Agent
	if a == nil {
		return
	}
	sp := design.TokensOf().Space
	g, sc, in := sp.Rel, sp.Scale, sp.Inset
	colors := design.ColorTokensFor(ui.Current().Theme(), core.NormalizeAccent(opts.Accent), false)
	tl := func(k string) string { return l10n.T(loc, k) }
	tlf := func(k string, kv ...any) string { return l10n.Tf(loc, k, kv...) }

	agentName := cmp.Or(agentDriverLabelFor(loc, a.AgentID), a.AgentName)
	protoLabel := cmp.Or(agentShareProtocolLabel(loc, a.ProtocolMode), a.ProtocolLabel)
	statusLabel, statusKind := agentCompletionLabelFor(loc, a.CompletionStatus)
	if statusLabel == "" {
		statusLabel = a.CompletionLabel
	}
	statusScale := colors.Neutral
	switch statusKind {
	case design.StateSuccess:
		statusScale = colors.Success
	case design.StateWarning:
		statusScale = colors.Warning
	case design.StateDanger:
		statusScale = colors.Danger
	}
	hwTxt := shareCardHardwareText(spec, opts)

	padH := pick(portrait, in.Page, sc.S9)
	padTop := pick(portrait, sc.S7, sc.S8)
	padBot := pick(portrait, in.Page, sc.S7)

	ui.Column().Lang(loc).Style(
		rptWFill, s.Background(pal.bg), s.TextColor(pal.ink),
		s.Padding(padTop, padH, padBot, padH), s.Gap(sc.S5),
	).Draw(func(_ *ui.Painter, r ui.Rect) {
		rptWhen(onM != nil && r.H > 0, func() { onM(r.Y + r.H) })
	}).Children(func() {
		// Section 1: Dedicated Agent Header.
		renderAgentHeader := func() {
			metaPills := func() {
				hWrapCenter(g.Tight, func() {
					if engLine := joinNonEmptyParts(a.Engine, strings.ToUpper(a.Backend)); engLine != "" {
						scLine(engLine, 12.5, 500, pal.muted, true)
					}
					scAgentIdentityPill(pal, a.AgentID, agentName, a.AgentVersion)
					if a.ContextTierLabel != "" {
						scAgentPill(a.ContextTierLabel, pal.soft, pal.rule, pal.ink, true)
					}
					if protoLabel != "" {
						if a.IsBridge {
							scAgentPill(protoLabel, colors.Warning.SubtleBg, colors.Warning.Border, colors.Warning.Fg, false)
						} else {
							scAgentPill(protoLabel, pal.soft, pal.rule, pal.muted, false)
						}
					}
					if statusLabel != "" {
						scAgentPill(statusLabel, statusScale.SubtleBg, statusScale.Border, statusScale.Fg, true)
					}
				})
			}
			iconSz, iconRad, glyphSz := pick(portrait, float32(40), float32(44)), pick(portrait, float32(10), float32(11)), pick(portrait, float32(24), float32(26))
			titleSz := pick(portrait, float32(20), float32(24))
			if portrait {
				vStack(g.Tight, func() {
					hCenter(g.Group, func() {
						if a.ModelBrandHint != "" {
							pal.brandBox(iconSz, iconRad, glyphSz, a.ModelBrandHint)
						}
						vStack(g.Atomic, func() {
							balancedText(a.ModelName).Style(scFont(titleSz, 700, pal.ink, false), s.MaxLines(2)).TruncateMiddle()
						}).Style(rptG1, rptM0)
					}).Style(rptWFill)
					metaPills()
					if hwTxt != "" {
						scLine(hwTxt, 12, 500, pal.muted, true, rptM0).TruncateMiddle()
					}
				})
				return
			}
			ui.Row().Style(rptWFill, s.Align(s.Start), s.Justify(s.SpaceBetween), s.Gap(g.Section)).Children(func() {
				ui.Row().Style(rptG1, rptM0, s.Align(s.Start), s.Gap(g.Group)).Children(func() {
					if a.ModelBrandHint != "" {
						pal.brandBox(iconSz, iconRad, glyphSz, a.ModelBrandHint)
					}
					vStack(g.Tight, func() {
						balancedText(a.ModelName).Style(scFont(titleSz, 700, pal.ink, false), s.MaxLines(2)).TruncateMiddle()
						metaPills()
					}).Style(rptG1, rptM0)
				})
				if hwTxt != "" {
					scLine(hwTxt, 12, 500, pal.muted, true, s.MaxWidth(280), rptNS, s.Padding(g.Atomic, 0, 0, 0)).TruncateMiddle()
				}
			})
		}
		renderAgentHeader()

		// Section 2: 4 Hero Stat Blocks.
		renderHeroStats := func() {
			valSz := pick(portrait, float32(26), float32(32))
			cols := pick(portrait, 2, 4)

			coldVal := scFmtPtr(a.ColdPrefillTPS, "%.1f", "—")
			coldSub := pick(a.ColdTTFTS != nil, tlf("agent_bench.kpi.cold_ttft_sub", "seconds", scFmtPtr(a.ColdTTFTS, "%.1f", "")), "")

			warmVal, warmUnit := scFormatDurationMS(a.WarmTTFTP50MS)
			warmSub := ""
			if a.CacheHitRate != nil {
				warmSub = tlf("agent_bench.kpi.warm_cache_sub", "pct", rptFmt("%.1f", *a.CacheHitRate*100))
			}

			decVal := scFmtPtr(a.DecodeTPSMedian, "%.1f", "—")
			depthSpan := a.ContextTierLabel
			if a.ActualMinTokens != nil && a.ActualMaxTokens != nil {
				minLbl, maxLbl := agentTokensKLabel(*a.ActualMinTokens), agentTokensKLabel(*a.ActualMaxTokens)
				depthSpan = pick(minLbl == maxLbl, maxLbl, rptFmt("%s → %s", minLbl, maxLbl))
			} else if a.ActualMaxTokens != nil {
				depthSpan = agentTokensKLabel(*a.ActualMaxTokens)
			}
			showSweet := a.SweetSpotReached || a.ActualMaxTokens != nil || a.PrimaryTurns > 0

			taskVal := pick(a.TotalAssertions > 0, rptFmt("%d / %d", a.PassedAssertions, a.TotalAssertions), "—")
			toolSub := ""
			switch {
			case a.TotalToolCalls > 0 && a.ValidToolCallRate != nil:
				toolSub = tlf("share_card.agent.tools_summary", "count", a.TotalToolCalls, "pct", rptFmt("%.1f", *a.ValidToolCallRate*100))
			case a.ValidToolCallRate != nil:
				toolSub = tlf("share_card.agent.tools_valid_only", "pct", rptFmt("%.1f", *a.ValidToolCallRate*100))
			case a.TotalToolCalls > 0:
				toolSub = tlf("share_card.agent.tools_count_only", "count", a.TotalToolCalls)
			}

			vStack(0, func() {
				scRule(pal.rule)
				scColGrid(cols, g.Section, 4, func(idx int) {
					switch idx {
					case 0:
						vStack(g.Atomic, func() {
							scLine(tl("agent_bench.kpi.cold_prefill"), 12.5, 500, pal.muted, false)
							hCenter(g.Atomic, func() {
								scLine(coldVal, valSz, 700, pick(coldVal == "—", pal.faint, pal.accent), true)
								if coldVal != "—" {
									scLine("tok/s", 12.5, 600, pal.muted, false, s.Padding(0, 0, in.ControlY, 0), rptNS)
								}
							}).Style(s.Align(s.End))
							if coldSub != "" {
								scLine(coldSub, 12, 400, pal.muted, true)
							}
						}).Style(rptM0)
					case 1:
						vStack(g.Atomic, func() {
							scLine(tl("agent_bench.kpi.warm_feel"), 12.5, 500, pal.muted, false)
							hCenter(g.Atomic, func() {
								scLine(warmVal, valSz, 700, pick(warmVal == "—", pal.faint, pal.ink), true)
								if warmUnit != "" {
									scLine(warmUnit, 12.5, 600, pal.muted, false, s.Padding(0, 0, in.ControlY, 0), rptNS)
								}
							}).Style(s.Align(s.End))
							if warmSub != "" {
								scLine(warmSub, 12, 400, pal.muted, true)
							}
							if a.CacheHitRate != nil {
								rate := scF(*a.CacheHitRate)
								fillCol := pick(*a.CacheHitRate >= 0.70, colors.Success.Solid, pal.accent)
								ui.Box().Style(rptWFill, s.MaxWidth(180), s.Height(4), s.Margin(g.Atomic, 0, 0, 0)).Draw(func(p *ui.Painter, r ui.Rect) {
									p.Fill(r, pal.soft, 2)
									if w := r.W * rate; w > 0.5 {
										p.Fill(scRect(r.X, r.Y, max(4, w), r.H), fillCol, 2)
									}
								})
							}
						}).Style(rptM0)
					case 2:
						vStack(g.Atomic, func() {
							scLine(tl("agent_bench.kpi.long_decode"), 12.5, 500, pal.muted, false)
							hCenter(g.Atomic, func() {
								scLine(decVal, valSz, 700, pick(decVal == "—", pal.faint, pal.ink), true)
								if decVal != "—" {
									scLine("tok/s", 12.5, 600, pal.muted, false, s.Padding(0, 0, in.ControlY, 0), rptNS)
								}
							}).Style(s.Align(s.End))
							if depthSpan != "" || showSweet {
								hWrapCenter(g.Atomic, func() {
									if depthSpan != "" {
										scLine(depthSpan, 12, 500, pal.muted, true)
									}
									if showSweet {
										if depthSpan != "" {
											scLine("·", 12, 400, pal.faint, false)
										}
										stTxt := tl(pick(a.SweetSpotReached, "share_card.agent.sweet_spot_ok", "share_card.agent.sweet_spot_short"))
										stFg := pick(a.SweetSpotReached, colors.Success.Fg, colors.Warning.Fg)
										scLine(stTxt, 11.5, 600, stFg, false)
									}
								})
							}
						}).Style(rptM0)
					case 3:
						vStack(g.Atomic, func() {
							scLine(tl("agent_bench.kpi.task_tools"), 12.5, 500, pal.muted, false)
							scLine(taskVal, valSz, 700, pick(taskVal == "—", pal.faint, pal.ink), true)
							if toolSub != "" || a.ProtocolErrors > 0 {
								hWrapCenter(g.Atomic, func() {
									if toolSub != "" {
										scLine(toolSub, 12, 400, pal.muted, true)
									}
									if a.ProtocolErrors > 0 {
										if toolSub != "" {
											scLine("·", 12, 400, pal.faint, false)
										}
										scLine(tlf("share_card.agent.protocol_errors", "count", a.ProtocolErrors), 11.5, 600, colors.Danger.Fg, true)
									}
								})
							}
						}).Style(rptM0)
					}
				}, s.Padding(in.Surface, 0))
				scRule(pal.rule)
			})
		}
		renderHeroStats()

		// Section 3: Compact Telemetry Spec Strip.
		renderSpecStrip := func() {
			prefixVal := "—"
			if a.PrefixStability != nil {
				prefixVal = rptFmt("%.1f%%", *a.PrefixStability*100)
			}
			compVal := rptFmt("%d", a.CompactionCount)
			timeVal := "—"
			if a.WallTimeS != nil || a.ModelTimeS != nil || a.AgentOverheadS != nil {
				key := pick(portrait, "share_card.agent.spec.time_split_compact", "share_card.agent.spec.time_split")
				timeVal = tlf(key, "wall", scFmtPtr(a.WallTimeS, "%.1f", "—"), "model", scFmtPtr(a.ModelTimeS, "%.1f", "—"), "overhead", scFmtPtr(a.AgentOverheadS, "%.1f", "—"))
			}
			memVal := "—"
			switch {
			case a.PeakRSSGiB != nil && a.PeakVRAMGiB != nil:
				memVal = tlf("share_card.agent.spec.mem_with_vram", "rss", rptFmt("%.1f", *a.PeakRSSGiB), "vram", rptFmt("%.1f", *a.PeakVRAMGiB))
			case a.PeakRSSGiB != nil:
				memVal = rptFmt("%.1f GiB", *a.PeakRSSGiB)
			case a.PeakVRAMGiB != nil:
				memVal = tlf("agent_bench.kpi.vram_sub", "gib", rptFmt("%.1f", *a.PeakVRAMGiB))
			}
			specs := [4][2]string{
				{tl("agent_bench.meta.prefix_stability"), prefixVal},
				{tl("agent_bench.meta.compactions"), compVal},
				{tl("agent_bench.meta.time_split"), timeVal},
				{tl("agent_bench.kpi.peak_memory"), memVal},
			}
			ui.Box().Style(rptWFill, s.Radius(design.TokensOf().Radius.Floating), s.Background(pal.soft), border1(pal.rule.Alpha(0.65)), s.Padding(in.NestedX, in.Surface)).Children(func() {
				scColGrid(pick(portrait, 2, 4), g.Group, 4, func(i int) {
					vStack(g.Atomic, func() {
						scLine(specs[i][0], 11, 500, pal.muted, false)
						scLine(specs[i][1], pick(portrait, float32(12), float32(13)), 600, pick(specs[i][1] == "—", pal.faint, pal.ink), true, rptM0).TruncateMiddle()
					}).Style(rptM0)
				})
			})
		}
		renderSpecStrip()

		// Section 4: Adaptive Signature Custom Visualization (Mode A / B / C).
		switch {
		case len(a.Turns) >= 2:
			renderAgentTurnsTrajectory(pal, a, loc, portrait)
		case len(a.DecodeCurve) >= 2:
			renderAgentCurveChart(pal, colors, a, loc, portrait)
		default:
			renderAgentDepthGauge(pal, a, loc, portrait)
		}

		// Section 5: Dedicated Branded Footer.
		vStack(g.Group, func() {
			scRule(pal.rule)
			fillRow(g.Group, func() {
				hCenter(g.Tight, func() {
					scBox(20, 20, 5, pal.ink).Children(func() { scLine("IY", 10.5, 700, pal.bg, false) })
					scLine(joinNonEmptyParts(tl("share_card.agent.footer.brand"), a.ScenarioID), 12, 600, pal.muted, false, rptM0, s.Shrink(1)).TruncateMiddle()
				}).Style(rptM0, s.Shrink(1))
				if spec.DateLabel != "" {
					scLine(spec.DateLabel, 12, 400, pal.faint, true, rptNS)
				}
			}).Style(s.Justify(s.SpaceBetween))
		})
	})
}

func renderAgentTurnsTrajectory(pal shareCardPalette, a *shareCardAgentSpec, loc string, portrait bool) {
	sp := design.TokensOf().Space
	g := sp.Rel
	tl, tlf := func(k string) string { return l10n.T(loc, k) }, func(k string, kv ...any) string { return l10n.Tf(loc, k, kv...) }

	sampled := scSampleTurns(a.Turns, 8)
	var maxPrompt int64
	for _, tr := range sampled {
		maxPrompt = max(maxPrompt, tr.PromptTokens)
	}
	scaleMax := scScaleMaxTokens(a.ContextTier, maxPrompt)
	show128K := scaleMax >= 131072
	cachedColor := pal.accent.Mix(pal.bg, 0.50)
	prefillColor := pal.accent
	unknownColor := pal.faint.Mix(pal.bg, 0.25)

	countTxt := pick(len(sampled) < len(a.Turns), tlf("share_card.agent.section.turns_sampled", "shown", len(sampled), "total", len(a.Turns)), tlf("share_card.agent.section.turns_count", "count", len(a.Turns)))

	vStack(g.Tight, func() {
		ui.Row().Style(rptWFill, s.Wrap(true), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(g.Tight)).Children(func() {
			hCenter(g.Tight, func() {
				scLine(tl("share_card.agent.section.turns_title"), 14.5, 700, pal.ink, false)
				scLine(countTxt, 12, 400, pal.muted, true)
			})
			hWrapCenter(g.Group, func() {
				hCenter(g.Atomic, func() {
					scBox(10, 10, 3, cachedColor)
					scLine(tl("share_card.agent.legend.cached"), 11.5, 500, pal.muted, false)
				})
				hCenter(g.Atomic, func() {
					scBox(10, 10, 3, prefillColor)
					scLine(tl("share_card.agent.legend.new_prefill"), 11.5, 500, pal.muted, false)
				})
				if show128K {
					hCenter(g.Atomic, func() {
						ui.Box().Style(s.Width(10), s.Height(10), rptNS).Draw(func(p *ui.Painter, r ui.Rect) {
							cx := r.X + r.W/2
							p.StrokePath((&ui.Path{}).MoveTo(cx, r.Y).LineTo(cx, r.Y+r.H).Dash(0, 2.5, 2), 1.2, pal.faint)
						})
						scLine(tl("share_card.agent.legend.baseline_128k"), 11.5, 500, pal.muted, false)
					})
				}
			})
		})

		rulerH, rowH := float32(22), float32(32)
		canvasH := rulerH + float32(len(sampled))*rowH + 4
		coldLabel := tl("share_card.agent.turn.cold_tag")

		ui.Box().Style(rptWFill, s.Height(canvasH)).Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 120 || r.H <= 40 {
				return
			}
			leftW := pick(portrait, float32(54), float32(72))
			leftGap := pick(portrait, float32(8), float32(12))
			rightGap := pick(portrait, float32(10), float32(16))
			col1W := pick(portrait, float32(82), float32(108))
			col2W := pick(portrait, float32(58), float32(94))
			col3W := pick(portrait, float32(60), float32(94))
			rightW := col1W + col2W + col3W
			trackX := r.X + leftW + leftGap
			trackW := max(float32(60), r.W-leftW-leftGap-rightGap-rightW)
			trackEnd := trackX + trackW
			col1End := trackEnd + rightGap + col1W
			col2End := col1End + col2W
			col3End := col2End + col3W

			rulerSt := scFont(10.5, 500, pal.faint, true)
			rowsTop := r.Y + rulerH
			rowsBot := rowsTop + float32(len(sampled))*rowH

			// Top scale ruler.
			scPaintText(p, trackX, r.Y+rulerH-6, 0, 1, "0", rulerSt)
			scPaintText(p, trackEnd, r.Y+rulerH-6, 1, 1, agentTokensKLabel(scaleMax), rulerSt)
			if show128K {
				x128 := trackX + trackW*scF(131072.0/float64(scaleMax))
				if x128-trackX >= 36 && trackEnd-x128 >= 36 {
					scPaintText(p, x128, r.Y+rulerH-6, 0.5, 1, "128K", rulerSt)
				}
				p.StrokePath((&ui.Path{}).MoveTo(x128, rowsTop+2).LineTo(x128, rowsBot-2).Dash(0, 3, 3), 1, pal.faint.Alpha(0.65))
			}

			turnSt := scFont(pick(portrait, float32(11), float32(12)), 600, pal.ink, true)
			coldTagSt := scFont(10.5, 700, pal.accent, false)
			metaSt := scFont(pick(portrait, float32(10.5), float32(12)), 500, pal.muted, true)
			decSt := scFont(pick(portrait, float32(11), float32(12.5)), 700, pal.ink, true)

			for i, tr := range sampled {
				ry := rowsTop + float32(i)*rowH
				cy := ry + rowH/2
				barH := float32(14)
				barY := cy - barH/2

				// Left turn label + cold pill.
				idxTxt := rptFmt("#%d", tr.TurnIndex)
				scPaintText(p, r.X, cy, 0, 0.5, idxTxt, turnSt)
				if tr.IsCold {
					iw, _ := scMeasure(p, idxTxt, turnSt, 0)
					cw, ch := scMeasure(p, coldLabel, coldTagSt, 0)
					px := r.X + iw + 5
					pillW := cw + 8
					if px+pillW <= r.X+leftW {
						pillR := scRect(px, cy-(ch+4)/2, pillW, ch+4)
						p.Fill(pillR, pal.accent.Alpha(0.14), 4)
						scPaintText(p, pillR.X+pillR.W/2, cy, 0.5, 0.5, coldLabel, coldTagSt)
					}
				}

				// Center two-tone context & KV cache bar.
				p.Fill(scRect(trackX, barY, trackW, barH), pal.soft, 4)
				totalW := max(float32(4), trackW*scF(float64(tr.PromptTokens)/float64(scaleMax)))
				totalR := scRect(trackX, barY, totalW, barH)
				var cachedTok int64
				if tr.CachedTokens != nil && *tr.CachedTokens > 0 {
					cachedTok = min(tr.PromptTokens, *tr.CachedTokens)
				}
				cachedW := trackW * scF(float64(cachedTok)/float64(scaleMax))
				p.Clip(totalR, 4, func() {
					if tr.CachedTokens == nil {
						p.Fill(totalR, unknownColor, 0)
					} else {
						p.Fill(totalR, prefillColor, 0)
						if cachedW > 0.5 {
							p.Fill(scRect(trackX, barY, min(totalW, cachedW), barH), cachedColor, 0)
							if totalW-cachedW >= 2 {
								p.Line(trackX+cachedW, barY, trackX+cachedW, barY+barH, 1, pal.bg.Alpha(0.75))
							}
						}
					}
				})

				// Right tabular metric columns.
				promptTxt := agentTokensKLabel(tr.PromptTokens)
				if tr.CachedTokens != nil && tr.PromptTokens > 0 {
					pct := int(math.Round(float64(cachedTok) * 100 / float64(tr.PromptTokens)))
					promptTxt = pick(portrait, rptFmt("%s·%d%%", promptTxt, pct), rptFmt("%s (%d%%)", promptTxt, pct))
				}
				scPaintText(p, col1End, cy, 1, 0.5, promptTxt, metaSt)
				scPaintText(p, col2End, cy, 1, 0.5, scFormatDurationInline(tr.TTFTMS), metaSt)
				decTxt := "—"
				if tr.DecodeTPS != nil {
					decTxt = pick(portrait, rptFmt("%.1f/s", *tr.DecodeTPS), rptFmt("%.1f tok/s", *tr.DecodeTPS))
				}
				scPaintText(p, col3End, cy, 1, 0.5, decTxt, pick(tr.DecodeTPS == nil, metaSt, decSt))
			}
		})

		// Optional compact multi-bucket progression strip when decode curve has >= 2 buckets.
		if len(a.DecodeCurve) >= 2 {
			var parts []string
			var baseTPS *float64
			for i, pt := range a.DecodeCurve {
				if pt.DecodeTPS == nil {
					continue
				}
				seg := rptFmt("%s: %.1f tok/s", pt.Bucket, *pt.DecodeTPS)
				if i == 0 {
					baseTPS = pt.DecodeTPS
				} else if baseTPS != nil && *baseTPS > 0 {
					delta := (*pt.DecodeTPS - *baseTPS) * 100 / *baseTPS
					seg += rptFmt(" (%+.1f%%)", delta)
				}
				parts = append(parts, seg)
			}
			if len(parts) >= 2 {
				scLine(strings.Join(parts, "  →  "), 11.5, 500, pal.muted, true, rptM0).TruncateMiddle()
			}
		}
	})
}

func renderAgentCurveChart(pal shareCardPalette, colors design.ColorTokens, a *shareCardAgentSpec, loc string, portrait bool) {
	g := design.TokensOf().Space.Rel
	tl, tlf := func(k string) string { return l10n.T(loc, k) }, func(k string, kv ...any) string { return l10n.Tf(loc, k, kv...) }

	maxTPS := 0.0
	var baseTPS *float64
	for i, pt := range a.DecodeCurve {
		if pt.DecodeTPS != nil {
			maxTPS = max(maxTPS, *pt.DecodeTPS)
			if i == 0 {
				baseTPS = pt.DecodeTPS
			}
		}
	}
	if maxTPS <= 0 {
		maxTPS = 1
	}

	vStack(g.Tight, func() {
		scLine(tl("share_card.agent.section.curve_title"), 14.5, 700, pal.ink, false)
		rowH := float32(40)
		canvasH := float32(len(a.DecodeCurve))*rowH + 4
		ui.Box().Style(rptWFill, s.Height(canvasH)).Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 120 || r.H <= 32 {
				return
			}
			leftW := pick(portrait, float32(104), float32(156))
			rightW := pick(portrait, float32(156), float32(256))
			gap := pick(portrait, float32(10), float32(16))
			trackX := r.X + leftW + gap
			trackW := max(float32(56), r.W-leftW-rightW-gap*2)

			bktSt := scFont(12.5, 700, pal.ink, true)
			subSt := scFont(10.5, 400, pal.muted, true)
			valSt := scFont(pick(portrait, float32(12), float32(13.5)), 700, pal.ink, true)
			ttftSt := scFont(11, 500, pal.muted, true)

			for i, pt := range a.DecodeCurve {
				ry := r.Y + float32(i)*rowH
				cy := ry + rowH/2
				barH := float32(14)

				// Left bucket label + token range/turn count.
				scPaintText(p, r.X, ry+11, 0, 0.5, pt.Bucket, bktSt)
				rangeParts := []string{}
				if pt.MinTokens > 0 || pt.MaxTokens > 0 {
					rangeParts = append(rangeParts, rptFmt("%s–%s", agentTokensKLabel(pt.MinTokens), agentTokensKLabel(pt.MaxTokens)))
				}
				if pt.Turns > 0 {
					rangeParts = append(rangeParts, tlf("share_card.agent.curve.turns", "count", pt.Turns))
				}
				if len(rangeParts) > 0 {
					scPaintText(p, r.X, ry+28, 0, 0.5, strings.Join(rangeParts, " · "), subSt)
				}

				// Center decode bar.
				p.Fill(scRect(trackX, cy-barH/2, trackW, barH), pal.soft, 4)
				if pt.DecodeTPS != nil && *pt.DecodeTPS > 0 {
					bw := max(float32(6), trackW*scF(*pt.DecodeTPS/maxTPS))
					barCol := pick(i == 0, pal.accent, pal.accent.Mix(pal.bg, 0.22))
					p.Fill(scRect(trackX, cy-barH/2, bw, barH), barCol, 4)
				}

				// Right speed + decay + warm TTFT.
				rightEnd := r.X + r.W
				speedTxt := "—"
				if pt.DecodeTPS != nil {
					speedTxt = rptFmt("%.1f tok/s", *pt.DecodeTPS)
				}
				deltaTxt := ""
				deltaCol := pal.muted
				if i > 0 && pt.DecodeTPS != nil && baseTPS != nil && *baseTPS > 0 {
					d := (*pt.DecodeTPS - *baseTPS) * 100 / *baseTPS
					deltaTxt = rptFmt("%+.1f%%", d)
					deltaCol = pick(d >= -1.0, colors.Success.Fg, colors.Warning.Fg)
				}
				if deltaTxt != "" {
					dSt := scFont(11, 600, deltaCol, true)
					dw, _ := scMeasure(p, deltaTxt, dSt, 0)
					scPaintText(p, rightEnd, ry+12, 1, 0.5, deltaTxt, dSt)
					scPaintText(p, rightEnd-dw-8, ry+12, 1, 0.5, speedTxt, valSt)
				} else {
					scPaintText(p, rightEnd, ry+12, 1, 0.5, speedTxt, valSt)
				}
				if pt.WarmTTFTMS != nil {
					scPaintText(p, rightEnd, ry+29, 1, 0.5, tlf("share_card.agent.curve.warm_ttft", "val", scFormatDurationInline(pt.WarmTTFTMS)), ttftSt)
				}
			}
		})
	})
}

func renderAgentDepthGauge(pal shareCardPalette, a *shareCardAgentSpec, loc string, portrait bool) {
	g := design.TokensOf().Space.Rel
	tl, tlf := func(k string) string { return l10n.T(loc, k) }, func(k string, kv ...any) string { return l10n.Tf(loc, k, kv...) }

	var obsMin, obsMax int64
	if a.ActualMinTokens != nil {
		obsMin = *a.ActualMinTokens
	}
	if a.ActualMaxTokens != nil {
		obsMax = *a.ActualMaxTokens
	}
	if obsMax == 0 && len(a.Turns) == 1 {
		obsMin, obsMax = a.Turns[0].PromptTokens, a.Turns[0].PromptTokens
	}
	scaleMax := scScaleMaxTokens(a.ContextTier, obsMax)

	vStack(g.Tight, func() {
		scLine(tl("share_card.agent.section.depth_gauge"), 14.5, 700, pal.ink, false)
		ui.Box().Style(rptWFill, s.Height(56)).Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 80 {
				return
			}
			rulerSt := scFont(11, 500, pal.faint, true)
			lblSt := scFont(11.5, 600, pal.ink, true)
			barY, barH := r.Y+20, float32(12)

			p.Fill(scRect(r.X, barY, r.W, barH), pal.soft, 6)
			scPaintText(p, r.X, barY-6, 0, 1, "0", rulerSt)
			scPaintText(p, r.X+r.W, barY-6, 1, 1, agentTokensKLabel(scaleMax), rulerSt)

			if scaleMax >= 131072 {
				x128 := r.X + r.W*scF(131072.0/float64(scaleMax))
				if x128-r.X >= 36 && r.X+r.W-x128 >= 36 {
					scPaintText(p, x128, barY-6, 0.5, 1, "128K", rulerSt)
				}
				p.StrokePath((&ui.Path{}).MoveTo(x128, barY-2).LineTo(x128, barY+barH+2).Dash(0, 2.5, 2), 1, pal.faint.Alpha(0.75))
			}

			if obsMax > 0 {
				x0 := r.X + r.W*scF(float64(obsMin)/float64(scaleMax))
				x1 := r.X + r.W*scF(float64(obsMax)/float64(scaleMax))
				if x1-x0 < 10 {
					mid := (x0 + x1) / 2
					x0, x1 = max(r.X, mid-5), min(r.X+r.W, mid+5)
				}
				p.Fill(scRect(x0, barY, x1-x0, barH), pal.accent, 6)
				spanTxt := pick(obsMin > 0 && obsMin != obsMax, rptFmt("%s → %s", agentTokensKLabel(obsMin), agentTokensKLabel(obsMax)), agentTokensKLabel(obsMax))
				tw, _ := scMeasure(p, spanTxt, lblSt, 0)
				cx := scClamp((x0+x1)/2-tw/2, r.X, r.X+r.W-tw)
				p.RichText(cx, barY+barH+6, 0, ui.Span{Text: spanTxt, Style: lblSt})
			}
		})

		if len(a.DecodeCurve) == 1 {
			pt := a.DecodeCurve[0]
			var bits []string
			bits = appendNonEmpty(bits, pt.Bucket)
			if pt.DecodeTPS != nil {
				bits = append(bits, rptFmt("%.1f tok/s", *pt.DecodeTPS))
			}
			if pt.WarmTTFTMS != nil {
				bits = append(bits, tlf("share_card.agent.curve.warm_ttft", "val", scFormatDurationInline(pt.WarmTTFTMS)))
			}
			if pt.Turns > 0 {
				bits = append(bits, tlf("share_card.agent.curve.turns", "count", pt.Turns))
			}
			if len(bits) > 0 {
				scLine(strings.Join(bits, " · "), pick(portrait, float32(11.5), float32(12)), 500, pal.muted, true)
			}
		}
	})
}
