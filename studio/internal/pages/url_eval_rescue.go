package pages

import (
	"cmp"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
	"inferyard/internal/preflight"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

func (p *urlEvalPanelState) syncMemoryOverrideKey(nodeID, mode string) {
	key := core.CanonicalNodeID(nodeID) + "\x00" + p.source + "\x00" + p.variantID + "\x00" + urlEvalNormalizeIntent(mode)
	if p.overrideKey != key {
		p.overrideKey = key
		p.allowMemoryOverride = false
	}
}

func (v *viewState) evaluateURLEvalVerdict(
	nodeID string,
	ins inferyard.ModelInspectResult,
	variant inferyard.ModelInspectVariant,
	mode string,
	allowUnsafe, forceMemory bool,
) preflight.Verdict {
	var verdict preflight.Verdict
	if v.service != nil {
		verdict = v.service.EvaluateURLEvalVerdict(nodeID, ins, variant, mode, 0, allowUnsafe, forceMemory)
	} else {
		verdict = v.evaluateURLEvalVerdictFallback(nodeID, ins, variant, mode, allowUnsafe, forceMemory)
	}
	if urlEvalNeedsMemoryRescue(verdict, mode) && !verdict.HasAction(preflight.ActionSwitchNode) {
		v.appendViewStateSwitchNodeAction(&verdict, nodeID, ins, variant)
	}
	return verdict
}

func (v *viewState) appendViewStateSwitchNodeAction(verdict *preflight.Verdict, excludeNodeID string, ins inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant) {
	canonExclude := core.CanonicalNodeID(excludeNodeID)
	spec := preflight.TargetSpec{
		ModelBytes:   variant.Bytes,
		Format:       variant.Kind,
		EngineFamily: cmp.Or(trim(variant.EngineFamily), trim(ins.Engine.Family)),
		Mode:         preflight.ModeRun,
		ContextSize:  int64(variant.AssumedContextSize),
		Installed:    true,
	}
	for _, snap := range v.nodes.snapshots {
		id := core.CanonicalNodeID(snap.Record.NodeID)
		if id == canonExclude || !snap.Online {
			continue
		}
		prof := catalog.ExtractHardwareProfile(snap.DeviceSnapshot.Snapshot)
		if prof.RAMTotalBytes <= 0 && prof.VRAMBytes <= 0 {
			continue
		}
		altV := preflight.Evaluate(spec, preflight.HardwareSnapshot{Profile: prof})
		if !altV.Blocked() {
			name := v.nodeName(snap)
			verdict.Actions = append(verdict.Actions, preflight.Action{
				Kind:     preflight.ActionSwitchNode,
				Label:    "Switch to " + name,
				NodeID:   snap.Record.NodeID,
				NodeName: name,
			})
			return
		}
	}
}

func (v *viewState) evaluateURLEvalVerdictFallback(
	nodeID string,
	ins inferyard.ModelInspectResult,
	variant inferyard.ModelInspectVariant,
	mode string,
	allowUnsafe, forceMemory bool,
) preflight.Verdict {
	canonNode := core.CanonicalNodeID(nodeID)
	actionMode := preflight.ModeEval
	switch strings.ToLower(trim(mode)) {
	case "download":
		actionMode = preflight.ModeDownload
	case "run":
		actionMode = preflight.ModeRun
	}
	var rawSnap []byte
	if canonNode == core.LocalNodeID {
		rawSnap = v.device.Snapshot
		if len(rawSnap) == 0 {
			if node, ok := v.findNode(core.LocalNodeID); ok {
				rawSnap = node.DeviceSnapshot.Snapshot
			}
		}
	} else if node, ok := v.findNode(canonNode); ok {
		rawSnap = node.DeviceSnapshot.Snapshot
	}
	hw := preflight.HardwareSnapshot{Profile: catalog.ExtractHardwareProfile(rawSnap)}
	for _, snap := range v.nodes.snapshots {
		id := core.CanonicalNodeID(snap.Record.NodeID)
		if id == canonNode || !snap.Online {
			continue
		}
		prof := catalog.ExtractHardwareProfile(snap.DeviceSnapshot.Snapshot)
		if prof.RAMTotalBytes <= 0 && prof.VRAMBytes <= 0 {
			continue
		}
		hw.RemoteAlternatives = append(hw.RemoteAlternatives, preflight.RemoteAlternative{
			NodeID:   snap.Record.NodeID,
			NodeName: v.nodeName(snap),
			Hardware: prof,
		})
	}
	alts := make([]preflight.VariantAlternative, 0, len(ins.Variants))
	for _, alt := range ins.Variants {
		if alt.ID == variant.ID {
			continue
		}
		alts = append(alts, preflight.VariantAlternative{
			ID:                alt.ID,
			Label:             alt.Label,
			Quantization:      alt.Quantization,
			Bytes:             alt.Bytes,
			EstimatedMemBytes: alt.EstimatedMemBytes,
			Fit:               alt.Fit,
			DiskOK:            alt.DiskOK,
		})
	}
	ctxSize := int64(variant.AssumedContextSize)
	spec := preflight.TargetSpec{
		ModelBytes:     variant.Bytes,
		Format:         variant.Kind,
		EngineFamily:   cmp.Or(trim(variant.EngineFamily), trim(ins.Engine.Family)),
		Mode:           actionMode,
		ContextSize:    ctxSize,
		MinDiskBytes:   variant.MinDiskBytes,
		Alternatives:   alts,
		OverrideUnsafe: allowUnsafe,
		OverrideMemory: forceMemory,
	}
	if ins.Security.Verdict != "" || len(ins.Security.Findings) > 0 || ins.Security.Blocked() {
		sec := ins.Security
		spec.Security = &sec
	}
	if !variant.DiskOK {
		zero := int64(0)
		hw.Profile.DiskFreeBytes = &zero
		if spec.MinDiskBytes <= 0 {
			spec.MinDiskBytes = max(catalog.DefaultMinDiskBytes(variant.Bytes), int64(1))
		}
	}
	verdict := preflight.Evaluate(spec, hw)
	if verdict.Breakdown.HardwareCapBytes == 0 && strings.EqualFold(trim(variant.Fit), "wont_fit") && verdict.Level != preflight.LevelHardBlock {
		if verdict.Level == preflight.LevelSoftBlock && verdict.PrimaryReason == preflight.ReasonSecurityBlocked {
			return verdict
		}
		for _, alt := range ins.Variants {
			if alt.ID == variant.ID || !alt.DiskOK {
				continue
			}
			low := strings.ToLower(trim(alt.Fit))
			if low == "wont_fit" || low == "incompatible" {
				continue
			}
			lbl := cmp.Or(trim(alt.Label), trim(alt.Quantization), alt.ID)
			verdict.Actions = append(verdict.Actions, preflight.Action{Kind: preflight.ActionSwitchVariant, Label: "Switch to " + lbl, VariantID: alt.ID})
		}
		if forceMemory {
			verdict.Level = preflight.LevelWarn
			verdict.MemoryOverridden = true
			verdict.PrimaryReason = preflight.ReasonMemoryOverridden
			verdict.Reasons = append(verdict.Reasons, preflight.ReasonMemoryOverridden, preflight.ReasonInsufficientMemory)
			return verdict
		}
		verdict.Level = preflight.LevelSoftBlock
		verdict.CanOverride = true
		verdict.PrimaryReason = preflight.ReasonInsufficientMemory
		verdict.Reasons = append(verdict.Reasons, preflight.ReasonInsufficientMemory)
		verdict.Actions = append(verdict.Actions, preflight.Action{Kind: preflight.ActionForceOverride, Label: "Force override"})
	}
	return verdict
}

func urlEvalMemorySummaryText(variant inferyard.ModelInspectVariant, verdict preflight.Verdict) string {
	if variant.EstimatedWeightsBytes > 0 && variant.EstimatedKVBytes > 0 {
		total := cmp.Or(variant.EstimatedMemBytes, variant.EstimatedWeightsBytes+variant.EstimatedKVBytes)
		assumed := cmp.Or(int64(variant.AssumedContextSize), verdict.Breakdown.AssumedContextSize, preflight.DefaultAssumedContext)
		return trf("downloads.url_eval.hw_fit_memory_kv", "memory", catalogHumanSize(total), "context", formatContextTokens(assumed))
	}
	if mem := cmp.Or(variant.EstimatedMemBytes, verdict.Breakdown.EstimatedMemBytes); mem > 0 {
		return trf("downloads.url_eval.hw_fit_memory", "memory", catalogHumanSize(mem))
	}
	return ""
}

func urlEvalNeedsMemoryRescue(verdict preflight.Verdict, mode string) bool {
	if strings.EqualFold(trim(mode), "download") {
		return false
	}
	if verdict.Level == preflight.LevelHardBlock {
		return false
	}
	if verdict.Level == preflight.LevelSoftBlock && verdict.PrimaryReason == preflight.ReasonInsufficientMemory {
		return true
	}
	return verdict.MemoryOverridden
}

func urlEvalVariantActionLabel(ins inferyard.ModelInspectResult, act preflight.Action) string {
	for _, vr := range ins.Variants {
		if vr.ID == act.VariantID {
			return cmp.Or(trim(vr.Label), trim(vr.Quantization), trim(vr.Filename), vr.ID)
		}
	}
	lbl := strings.TrimPrefix(trim(act.Label), "Switch to ")
	return cmp.Or(lbl, act.VariantID)
}

func (v *viewState) switchURLEvalToNode(panel *urlEvalPanelState, targetNodeID string) {
	targetID := core.CanonicalNodeID(targetNodeID)
	srcURL, tok := trim(panel.source), trim(panel.tokenEnv)
	intent, suites := urlEvalNormalizeIntent(panel.intent), panel.suites()
	st := v.ensureDownloadsUI()
	drawerOpen, drawerMode := st.urlEvalDrawer.open, urlEvalNormalizeIntent(st.urlEvalDrawer.mode)
	v.selectViewNode(targetID)
	st = v.ensureDownloadsUI()
	st.urlEvalDrawer.open, st.urlEvalDrawer.mode = drawerOpen, drawerMode
	if targetID == core.LocalNodeID {
		st.customModelURL = srcURL
		v.tokenEnv = tok
		st.urlEval.intent = intent
		st.urlEval.suiteSel = nil
		for _, name := range suites {
			st.urlEval.setSuite(name, true)
		}
		res, p, _, nid, _ := v.urlEvalDrawerRefs()
		callIf(srcURL != "", func() { v.startURLInspect(res, p, srcURL, tok, nid, suites) })
		return
	}
	v.nodes.remoteCustomURL = srcURL
	v.nodes.remoteURLEval.panel.tokenEnv = tok
	v.nodes.remoteURLEval.panel.intent = intent
	v.nodes.remoteURLEval.panel.suiteSel = nil
	for _, name := range suites {
		v.nodes.remoteURLEval.panel.setSuite(name, true)
	}
	res, p, _, nid, offline := v.urlEvalDrawerRefs()
	callIf(srcURL != "" && !offline, func() { v.startURLInspect(res, p, srcURL, tok, nid, suites) })
}

func (v *viewState) renderURLEvalMemoryRescueCard(
	panel *urlEvalPanelState,
	ins inferyard.ModelInspectResult,
	variant inferyard.ModelInspectVariant,
	verdict preflight.Verdict,
	mode string,
) {
	if !urlEvalNeedsMemoryRescue(verdict, mode) {
		return
	}
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	sc := design.StateScale(pick(panel.allowMemoryOverride, design.StateWarning, design.StateDanger))
	estBytes := cmp.Or(variant.EstimatedMemBytes, verdict.Breakdown.EstimatedMemBytes)
	capBytes := verdict.Breakdown.HardwareCapBytes
	summary := tr("downloads.url_eval.rescue.summary_generic")
	if estBytes > 0 && capBytes > 0 {
		summary = trf("downloads.url_eval.rescue.summary_cap", "est", catalogHumanSize(estBytes), "cap", catalogHumanSize(capBytes))
	} else if estBytes > 0 {
		summary = trf("downloads.url_eval.rescue.summary_est", "est", catalogHumanSize(estBytes))
	}
	var switchVar *preflight.Action
	var switchNode *preflight.Action
	for i := range verdict.Actions {
		act := &verdict.Actions[i]
		if switchVar == nil && act.Kind == preflight.ActionSwitchVariant && trim(act.VariantID) != "" {
			switchVar = act
		}
		if switchNode == nil && act.Kind == preflight.ActionSwitchNode && trim(act.NodeID) != "" {
			switchNode = act
		}
	}
	box := ui.Column().Key("url-eval-memory-rescue").Style(
		fillMin0, sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Control),
	)
	hcBorderOr(box, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	box.Children(func() {
		hCenter(g.Atomic, func() {
			svgGlyph(remixicon.TriangleAlert, 14, semanticAccentColor(sc))
			txtOf(tr("downloads.url_eval.rescue.title"), ty.Caption, sc.Fg, sy.FontWeight(600), growMin0)
		}).Style(fillMin0)
		capTxt(summary, c.FgSecondary, sy.FontFeatures("tnum"), sy.Pretty(true))
		emitIf(switchVar != nil || switchNode != nil, func() {
			hWrapCenter(g.Atomic, func() {
				emitIf(switchVar != nil, func() {
					vid := switchVar.VariantID
					lbl := trf("downloads.url_eval.rescue.switch_variant", "variant", urlEvalVariantActionLabel(ins, *switchVar))
					btnKind := pick(panel.allowMemoryOverride, design.ButtonSecondary, design.ButtonPrimary)
					sizedIconLabelButton(btnKind, design.SizeSM, buttonIconLeading, remixicon.Layers, lbl).
						Key("url-eval-rescue-switch-variant").
						OnClick(v.act(func() {
							panel.variantID = vid
							panel.allowMemoryOverride = false
							panel.note = ""
						}))
				})
				emitIf(switchNode != nil, func() {
					nid := switchNode.NodeID
					nName := cmp.Or(trim(switchNode.NodeName), nid)
					lbl := trf("downloads.url_eval.rescue.switch_node", "node", nName)
					sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Server, lbl).
						Key("url-eval-rescue-switch-node").
						OnClick(v.act(func() { v.switchURLEvalToNode(panel, nid) }))
				})
			}).Style(fillMin0)
		})
		cbSig := bindSignal(&panel.allowMemoryOverride, true)
		design.Checkbox(cbSig, tr("downloads.url_eval.rescue.force_override"))
	})
}

func urlEvalSecurityLocked(sec modelguard.Report) bool {
	return sec.Blocked() && (!sec.CanOverride || sec.HasAdvisoryBlock())
}

func urlEvalStartable(sec modelguard.Report, allow bool) bool {
	return !sec.Blocked() || (sec.CanOverride && !sec.HasAdvisoryBlock() && allow)
}

func urlEvalSecurityBadge(sec modelguard.Report) (string, design.StateKind) {
	switch {
	case urlEvalSecurityLocked(sec):
		return tr("downloads.url_eval.security.block_locked"), design.StateDanger
	case sec.Blocked():
		return tr("downloads.url_eval.security.block_override"), design.StateDanger
	case sec.Warned():
		return tr("downloads.url_eval.security.warn"), design.StateWarning
	default:
		return tr("downloads.url_eval.security.pass"), design.StateSuccess
	}
}

func urlEvalSecuritySummary(sec modelguard.Report) string {
	switch {
	case urlEvalSecurityLocked(sec):
		return tr("downloads.url_eval.security.override_locked")
	case sec.Blocked():
		return tr("downloads.url_eval.security.override_allowed")
	case sec.Warned():
		return tr("downloads.url_eval.security.warn_hint")
	default:
		return ""
	}
}

func urlEvalStartBlockedNote(ok bool, variant inferyard.ModelInspectVariant, sec modelguard.Report, allow bool) string {
	switch {
	case !ok:
		return tr("downloads.url_eval.need_preflight")
	case !variant.DiskOK:
		return tr("downloads.url_eval.hw_disk_low")
	case urlEvalSecurityLocked(sec):
		return tr("downloads.url_eval.security.override_locked")
	case sec.Blocked() && !allow:
		return tr("downloads.url_eval.security.need_confirm")
	default:
		return ""
	}
}

func urlEvalStartBlockedReason(ok bool, variant inferyard.ModelInspectVariant, ins inferyard.ModelInspectResult, allowUnsafe bool, verdict preflight.Verdict, mode string) string {
	if note := urlEvalStartBlockedNote(ok, variant, ins.Security, allowUnsafe); note != "" {
		return note
	}
	if mode != "download" && verdict.Blocked() {
		if verdict.PrimaryReason == preflight.ReasonInsufficientMemory || slices.Contains(verdict.Reasons, preflight.ReasonInsufficientMemory) {
			return tr("downloads.url_eval.memory.need_confirm")
		}
		return human(verdict.PrimaryReason)
	}
	return ""
}
