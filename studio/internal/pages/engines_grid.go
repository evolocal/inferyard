package pages

import (
	"cmp"
	"strconv"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderInstalledEngineGroupsList(st enginesTabState) {
	t := design.TokensOf()
	g, in, c, ty, groups, nid, eW, bOpt, mPre, stI, bs, md, bt := t.Space.Rel, t.Space.Inset, t.Color, t.Type, s.engGroupInstalled(st), st.node.Record.NodeID, sy.MinWidth(engineEligibilityBadgeMinWidth()), badgeOptions{Style: badgeDot, Size: design.SizeSM}, tr("common.more")+" · ", remixicon.Star, design.ButtonSecondary, design.SizeMD, buttonIconTrailing
	rSub := func(ps []string, rawPath string) {
		txt := joinParts(ps)
		callIf(txt != "", func() {
			if rawPath != "" && !strings.Contains(txt, rawPath) {
				attachCompactPathTip(truncTextMiddleNoFocus(txt, ty.Caption, 400, c.FgSecondary, true).Style(svcWFill), txt, rawPath)
			} else {
				truncTextMiddle(txt, ty.Caption, 400, c.FgSecondary, true).Style(svcWFill)
			}
		})
	}
	rRow := func(k string, grp engineFamilyGroup, sub, fillCard bool, det, acts func()) {
		row := ui.Row().Key(k).Style(svcFill0, svcAttr(!sub && fillCard, svcG1), sy.Align(sy.Center), sy.Gap(g.Group), sy.Padding(pick(sub, in.NestedY, in.NestedX), pick(sub, float32(0), t.Card.PaddingX)))
		stk := compactForWidth(containerWidth(row, 0), 690)
		callIf(stk, func() {
			row.Style(sy.Direction(sy.Vertical), sy.Align(sy.Stretch), sy.Gap(g.Tight), svcAttr(!sub && fillCard, sy.Justify(sy.SpaceBetween)))
		})
		lA, rA, lFn := []sy.Attr{svcMin0, sy.Align(sy.Center), sy.Gap(g.Group), svcAttr(!stk, svcG1)}, []sy.Attr{svcNoShr, sy.Justify(sy.End), svcAttr(stk, sy.Of(sy.Wrap(true), svcMax100))}, svcDo(svcFn(!sub, func() { engineIconBox(grp.Title+" "+grp.FamilyID, engineRowIconSize, t.Radius.Control) }), func() { vGrow(g.Atomic, det).Style(sizeHeightTransition()) })
		row.Children(svcDo(func() { ui.Row().Style(lA...).Children(lFn) }, func() { svcTipRow(g.Tight, acts, rA...) }))
	}
	rBadges := func(e svcEA, wUpd bool) {
		callIf(!st.isRemote, func() {
			l, k := s.engineBadgeState(e)
			if s.eligibility(e.Name).State == core.EngineCheckEligible {
				capTxt(l, c.FgTertiary, noShrink)
			} else {
				inlineBadge(l, k, bOpt).Style(eW)
			}
		})
		callIf(wUpd, func() { s.renderEngineUpdateBadge(e) })
	}
	hasUpd := func(e svcEA) bool { return hasActionableEngineUpdate(s.activeEngineUpdateMap(), e.Name) }
	titMinH := sy.MinHeight(badgeRowMinHeight())
	rLeaf := func(grp engineFamilyGroup, e svcEA, sub, fillCard bool) {
		isDef, dv := grp.DefaultNames[e.Name], core.EngineDisplayVersion(e)
		title, key, sp := pick(sub, cmp.Or(dv, core.EngineDisambiguatorLabel(e), tr("models.engine.version_unknown")), grp.Title), pick(st.isRemote, pick(sub, "remote-sub-eng-", "remote-inst-eng-")+e.Path, pick(sub, "local-sub-eng-", "local-inst-eng-")+e.Name), s.engSubParts(e, st.isRemote, sub && isDef, sub && grp.DuplicateVer[dv])
		callIf(sub && len(sp) > 0 && dv != "" && sp[0] == dv, func() { sp = sp[1:] })
		upd, canD, sdL, sdA, sdF, subN := hasUpd(e), sub && !st.isRemote && !isDef && s.eligibility(e.Name).State != core.EngineCheckIneligible, tr("models.engine.action.set_default"), trf("models.engine.action.set_default_label", "name", e.Name), func() { s.setDefaultEngineAction(e) }, pick(sub, e.Name, "")
		mOpt := moreMenuOptions{ID: pick(sub, "eng-sub-", "eng-single-") + key, Tooltip: mPre + e.Name, Items: s.engOverflowItems(st, grp, e, !sub, canD && upd, false)}
		titFn := func() {
			el := truncTextMiddle(title, ty.Body, pick(sub, 600, 700), c.FgPrimary, sub).Style(svcMax100)
			callIf(sub && trim(e.Version) != "" && trim(e.Version) != title, func() { design.TooltipVisual(el, trim(e.Version)) })
		}
		acts := svcDo(svcFn(upd, func() { s.renderEngineUpdateAction(e) }), svcFn(!upd && canD, func() { outlineIconButton(stI, sdL).Label(sdA).Disabled(s.busy).OnClick(sdF) }), func() { s.renderSupportedModelsButton(grp, subN) }, func() { moreMenuButton(mOpt) })
		rRow(key, grp, sub, fillCard, svcDo(func() { hWrapCenter(g.Tight, svcDo(titFn, func() { rBadges(e, true) })).Style(svcMin0, titMinH) }, func() { rSub(sp, pick(st.isRemote, trim(e.Path), "")) }), acts)
	}
	cS, pN, qd, icT := sy.AlignSelf(sy.Center), sy.Padding(in.NestedY, 0), labeledActionQuietDanger, remixicon.Trash
	renderGroupBody := func(grp engineFamilyGroup, fillCard bool) {
		if len(grp.Engines) == 1 {
			rLeaf(grp, grp.Engines[0], false, fillCard)
			return
		}
		exp, prim, cs, ver, vars := st.expandedGroups[grp.FamilyID], grp.Primary, strconv.Itoa(len(grp.Engines)), core.EngineDisplayVersion(grp.Primary), strings.Join(grp.Variants, " / ")
		subP := pick(exp, nonEmptyStrings(pick(ver != "", trf("models.engine.expanded_summary", "count", cs, "version", ver), trf("models.engine.expanded_summary_plain", "count", cs)), vars), s.engSubParts(prim, st.isRemote, false, grp.DuplicateVer[ver], nonEmptyStrings(pick(vars != "", trf("models.engine.summary.with_variant", "variants", vars), ""), pick(!st.isRemote && grp.CleanableCount > 0, trf("models.engine.cleanup.subtitle_hint", "count", grp.CleanableCount), ""))...))
		updS, uv, unavS, unavOn := trf("models.engine.summary.updates_available", "count", grp.UpdateCount), trf("models.engine.update_available_more", "version", displayEngineUpdateVersion(prim, s.activeEngineUpdateMap()[prim.Name].LatestVersion), "more", strconv.Itoa(grp.UpdateCount-1)), trf("models.engine.summary.unavailable_count", "count", grp.UnavailableCount), !grp.HasPrimaryUpdate && grp.UpdateCount == 0 && !st.isRemote && grp.UnavailableCount > 0 && s.eligibility(prim.Name).State != core.EngineCheckIneligible
		vIc, vLbl, vAria, onExp, mOpt := pick(exp, remixicon.ChevronUp, remixicon.ChevronDown), trf("models.engine.versions_count", "count", cs), trf(pick(exp, "models.engine.collapse_versions_label", "models.engine.expand_versions_label"), "name", grp.Title, "count", cs), s.act(func() { st.expandedGroups[grp.FamilyID] = !exp }), moreMenuOptions{ID: "eng-grp-more-" + grp.FamilyID, Tooltip: mPre + grp.Title, Items: s.engOverflowItems(st, grp, prim, true, false, true)}
		hdrB := svcDo(func() { truncTextMiddle(grp.Title, ty.Body, 700, c.FgPrimary, false).Style(svcMax100) }, svcFn(!exp, svcDo(func() { rBadges(prim, false) }, svcFn(grp.HasPrimaryUpdate && grp.UpdateCount > 1, func() { design.TooltipVisual(smBadge(uv, svcSI, badgeSoft), updS) }), svcFn(grp.HasPrimaryUpdate && grp.UpdateCount <= 1, func() { s.renderEngineUpdateBadge(prim) }), func() { svcBadge(!grp.HasPrimaryUpdate && grp.UpdateCount > 0, updS, svcSI, badgeSoft) }, func() { svcBadge(unavOn, unavS, svcSD, badgeSoft) })))
		vBtn := func() { sizedIconLabelButton(bs, md, bt, vIc, vLbl).Style(cS).Label(vAria).OnClick(onExp) }
		hActs := svcDo(svcFn(!exp && hasUpd(prim), func() { s.renderEngineUpdateAction(prim) }), vBtn, func() { s.renderSupportedModelsButton(grp, "") }, func() { moreMenuButton(mOpt) })
		svcCol("eng-grp-col-"+grp.FamilyID, 0, func() {
			rRow("eng-grp-hdr-"+grp.FamilyID, grp, false, fillCard && !exp, svcDo(func() { hWrapCenter(g.Tight, hdrB).Style(svcMin0, titMinH) }, func() { rSub(subP, pick(!exp && st.isRemote, trim(prim.Path), "")) }), hActs)
			collapseReveal("eng-grp-versions-"+pick(st.isRemote, nid+"-", "local-")+grp.FamilyID, exp, 0, func() {
				svcCol("", 0, func() {
					ccs, cDis := strconv.Itoa(grp.CleanableCount), s.busy || st.cleanupPending.inspecting
					cSum, cBtn, cAria, cA := trf("models.engine.cleanup.bar_summary", "count", grp.CleanableCount), trf("models.engine.action.cleanup_old", "count", ccs), trf("models.engine.action.cleanup_old_label", "name", grp.Title, "count", ccs), s.act(func() { s.engCleanupConfirm(st.cleanupPending, grp.FamilyID, grp.Title) })
					mkC := func() { tactileLabeledButton(qd, icT, cBtn).Style(cS).Label(cAria).Disabled(cDis).OnClick(cA) }
					collapseReveal("eng-grp-cleanup-"+grp.FamilyID, !st.isRemote && grp.CleanableCount > 0, 0, func() { svcH(g.Tight, func() { secondaryCaption(cSum).Style(svcGrow0, svcTNum) }, mkC).Style(pN) })
					for _, e := range grp.Engines {
						ui.Column().Key("eng-sub-item-"+pick(st.isRemote, e.Path, e.Name)).Style(svcWFill, sy.Gap(0), siblingPositionTransition()).Children(func() { rLeaf(grp, e, true, false) })
					}
				}, sy.Background(c.Sunken), sy.PaddingStart(t.Card.PaddingX+engineRowIconSize+g.Group), sy.PaddingEnd(t.Card.PaddingX), sy.PaddingY(in.ControlY), sizeHeightTransition())
			})
		}, svcAttr(fillCard && !exp, svcG1))
	}
	effW := estimatedContentWidth()
	if len(groups) > 1 && !compactForWidth(effW, layoutBreakWorkbench) && adaptiveGridColumns(effW, 460, g.Group, 2) >= 2 {
		layoutAdaptiveGrid(460, 2, g.Group, func(cols int) {
			step := max(1, cols)
			for i, grp := range groups {
				grp, rowStart := grp, (i/step)*step
				rowExp := false
				for j := rowStart; j < min(rowStart+step, len(groups)); j++ {
					if st.expandedGroups[groups[j].FamilyID] {
						rowExp = true
						break
					}
				}
				design.ApplyMaterial(ui.Column().Key("inst-eng-card-"+pick(st.isRemote, "remote-"+nid+"-"+grp.FamilyID, "local-"+grp.FamilyID)).Role(ui.RoleGroup).Label(grp.Title).Style(svcFill0, svcAttr(rowExp, sy.AlignSelf(sy.Start)), sy.Padding(in.ControlY, 0), sy.Gap(0), sy.Overflow(sy.Clip)), design.MaterialCard).Children(func() {
					renderGroupBody(grp, !rowExp)
				})
			}
		}).Key("library-installed-engines-grid")
		return
	}
	design.ApplyMaterial(ui.Column().Style(svcFill0, sy.Padding(in.ControlY, 0), sy.Gap(0)), design.MaterialCard).Children(func() {
		staggerColumn("library-installed-engines-list", 0, func(items *design.StaggerList) {
			for i, grp := range groups {
				grp := grp
				items.Item("inst-eng-grp-"+pick(st.isRemote, "remote-"+nid+"-"+grp.FamilyID, "local-"+grp.FamilyID), func() {
					svcDiv(i > 0)
					renderGroupBody(grp, false)
				})
			}
		})
	})
}
