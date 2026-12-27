package pages

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

type interferenceOwnerKind int

const (
	interferenceOwnerProcess interferenceOwnerKind = iota
	interferenceOwnerManaged
	interferenceOwnerExternal
)

type interferenceIdentity struct {
	kind                     interferenceOwnerKind
	processName, primary     string
	model                    string
	models                   []string
	port, pid                int
	pids                     []int
}

func (ident interferenceIdentity) ownerLabelKey() string {
	switch ident.kind {
	case interferenceOwnerManaged:
		return "device.interference.owner.managed"
	case interferenceOwnerExternal:
		return "device.interference.owner.external"
	default:
		return "device.interference.owner.process"
	}
}

func (ident interferenceIdentity) ownerKind() design.StateKind {
	switch ident.kind {
	case interferenceOwnerManaged:
		return design.StateActive
	case interferenceOwnerExternal:
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func (ident interferenceIdentity) title() string {
	switch ident.kind {
	case interferenceOwnerExternal:
		name := cmp.Or(ident.primary, ident.processName)
		return pick(ident.model != "", svcFmt("%s (%s)", name, ident.model), name)
	default:
		return cmp.Or(ident.primary, ident.processName)
	}
}

func (ident interferenceIdentity) closeName() string {
	return pick(ident.pid > 0, svcFmt("%s · PID %d", ident.title(), ident.pid), ident.title())
}

func (ident interferenceIdentity) pidText() string {
	parts := make([]string, len(ident.pids))
	for i, pid := range ident.pids {
		parts[i] = strconv.Itoa(pid)
	}
	return strings.Join(parts, ", ")
}

func (ident interferenceIdentity) impactKey() string {
	return pick(ident.kind == interferenceOwnerManaged, "device.interference.close.impact_managed", "device.interference.close.impact_process")
}

func interferenceServicePort(st core.EngineState) int {
	if st.Port > 0 {
		return st.Port
	}
	if u, _, _ := parseServiceHTTPURL(trim(st.Endpoint), false); u != nil {
		if p, err := strconv.Atoi(u.Port()); err == nil {
			return p
		}
	}
	return 0
}

func interferenceDiscoveredInfo(d inferyard.DiscoveredService) (models []string, port int) {
	for _, ep := range d.Endpoints {
		for _, m := range ep.Models {
			if m = trim(m); m != "" && !slices.Contains(models, m) {
				models = append(models, m)
			}
		}
		if port == 0 {
			if u, _, _ := parseServiceHTTPURL(trim(ep.URL), false); u != nil {
				if p, err := strconv.Atoi(u.Port()); err == nil {
					port = p
				}
			}
		}
	}
	return
}

func (s *viewState) resolveInterferenceIdentity(item interferenceProcessItem) interferenceIdentity {
	id := interferenceIdentity{kind: interferenceOwnerProcess, processName: item.Name, primary: item.Name, pids: slices.Clone(item.PIDs)}
	setIf(&id.pid, len(id.pids) > 0, orDefault(id.pids, nil))
	for _, pid := range item.PIDs {
		if svc, ok := findOne(s.activeManagedServices(), func(st svcES) bool { return st.Pid == int64(pid) }); ok {
			model := s.serviceModelTitle(svc)
			return interferenceIdentity{kind: interferenceOwnerManaged, processName: item.Name, primary: model, model: model, port: interferenceServicePort(svc), pids: slices.Clone(item.PIDs), pid: pid}
		}
		if !s.remoteView() {
			if disc, ok := findOne(s.discovery.Services, func(d inferyard.DiscoveredService) bool { return d.PID == int64(pid) }); ok {
				models, port := interferenceDiscoveredInfo(disc)
				name := cmp.Or(displayName(disc.ProcessName), item.Name)
				return interferenceIdentity{kind: interferenceOwnerExternal, processName: name, primary: name, model: orDefault(models, nil), models: models, port: port, pids: slices.Clone(item.PIDs), pid: pid}
			}
		}
	}
	return id
}

func (s *viewState) renderInterferenceIdentityChip(ident interferenceIdentity, theme *ui.Theme, t design.Tokens) {
	sep := func() { txtOf("·", theme.Rem(.84), t.Color.FgTertiary, singleEnd) }
	switch ident.kind {
	case interferenceOwnerManaged:
		smBadge(tr("device.interference.owner.managed"), design.StateActive, badgeSoft).Style(noShrink)
		txtOf(cmp.Or(ident.model, ident.processName), theme.Rem(.88), t.Color.FgPrimary, style.FontWeight(500), singleMin0)
		emitIf(ident.port > 0, func() { sep(); txtOf(svcFmt(":%d", ident.port), theme.Rem(.86), t.Color.FgSecondary, tnumSingle, noShrink) })
		emitIf(ident.port <= 0 && ident.pid > 0, func() { sep(); txtOf(svcFmt("PID %d", ident.pid), theme.Rem(.86), t.Color.FgSecondary, tnumSingle, noShrink) })
	case interferenceOwnerExternal:
		smBadge(tr("device.interference.owner.external"), design.StateWarning, badgeSoft).Style(noShrink)
		txtOf(cmp.Or(ident.processName, ident.primary), theme.Rem(.88), t.Color.FgPrimary, style.FontWeight(500), singleMin0)
		emitIf(ident.model != "", func() { sep(); txtOf(ident.model, theme.Rem(.86), t.Color.FgSecondary, singleMin0) })
		emitIf(ident.port > 0, func() { sep(); txtOf(svcFmt(":%d", ident.port), theme.Rem(.86), t.Color.FgSecondary, tnumSingle, noShrink) })
		emitIf(ident.pid > 0, func() { sep(); txtOf(svcFmt("PID %d", ident.pid), theme.Rem(.86), t.Color.FgSecondary, tnumSingle, noShrink) })
	default:
		txtOf(ident.processName, theme.Rem(.88), t.Color.FgPrimary, style.FontWeight(500), singleMin0)
		emitIf(ident.pid > 0, func() { sep(); txtOf(svcFmt("PID %d", ident.pid), theme.Rem(.86), t.Color.FgTertiary, tnumSingle, noShrink) })
	}
}

func (s *viewState) renderInterferenceNoticeActions(showRecheck bool) {
	hasRecheck := showRecheck && !s.remoteView() && s.service != nil
	hasViewSvc := s.activeNodeOnline()
	emitIf(hasRecheck || hasViewSvc, func() {
		hCenter(design.TokensOf().Space.Rel.Tight, func() {
			emitIf(hasRecheck, func() {
				refreshIconButton(tr("device.interference.recheck"), s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(s.withNotify(s.refreshDevice))
			})
			emitIf(hasViewSvc, func() {
				sizedButton(design.ButtonSecondary, design.SizeSM, tr("device.interference.action.view_services")).OnClick(s.withNotify(func() { s.selectPage("services") }))
			})
		}).Style(noShrink)
	})
}

func (s *viewState) interferenceChipTooltip(item interferenceProcessItem, ident interferenceIdentity, fullDetail string) string {
	parts := appendNonEmpty(nil, tr(ident.ownerLabelKey()))
	switch ident.kind {
	case interferenceOwnerManaged:
		parts = appendNonEmpty(parts, cmp.Or(ident.model, item.Name), pick(ident.port > 0, svcFmt(":%d", ident.port), pick(ident.pid > 0, svcFmt("PID %d", ident.pid), "")))
	case interferenceOwnerExternal:
		parts = appendNonEmpty(parts, cmp.Or(ident.processName, item.Name), ident.model, pick(ident.port > 0, svcFmt(":%d", ident.port), ""), pick(ident.pid > 0, svcFmt("PID %d", ident.pid), ""))
	default:
		parts = appendNonEmpty(parts, item.Name, pick(ident.pid > 0, svcFmt("PID %d", ident.pid), ""))
	}
	return strings.Join(appendNonEmpty(parts, fullDetail), " · ")
}

func (s *viewState) newPendingProcessClose(item interferenceProcessItem, ident interferenceIdentity, fullDetail string) pendingProcessCloseState {
	return pendingProcessCloseState{open: true, name: item.Name, detail: strings.TrimSpace(fullDetail), targets: slices.Clone(item.Targets), identity: ident}
}

func (s *viewState) renderProcessCloseDialogBody(d pendingProcessCloseState) {
	t, ident := design.TokensOf(), d.identity
	vStack(t.Space.Rel.Group, func() {
		hWrapCenter(t.Space.Rel.Atomic, func() {
			smBadge(tr(ident.ownerLabelKey()), ident.ownerKind(), badgeSoft)
			prettyText(ident.title()).Style(style.FontWeight(600), style.TextColor(t.Color.FgPrimary))
		})
		ui.Column().Style(fillMin0, style.Gap(t.Space.Rel.Atomic)).Children(func() {
			keyValueRow(tr("device.interference.dialog.owner"), tr(ident.ownerLabelKey()), false)
			if ident.kind == interferenceOwnerExternal && len(ident.models) > 1 {
				keyValueRow(tr("device.interference.dialog.models"), strings.Join(ident.models, ", "), false)
			} else {
				callIf(ident.model != "", func() { keyValueRow(tr("common.model"), ident.model, false) })
			}
			callIf(ident.processName != "", func() { keyValueRow(tr("device.interference.dialog.process"), ident.processName, false) })
			callIf(ident.port > 0, func() { keyValueRow(tr("device.interference.dialog.port"), svcFmt(":%d", ident.port), true) })
			callIf(ident.pidText() != "", func() { keyValueRow(tr("device.interference.dialog.pid"), ident.pidText(), true) })
			callIf(d.detail != "", func() { keyValueRow(tr("device.interference.dialog.resources"), d.detail, false) })
		})
		callIf(ident.kind == interferenceOwnerExternal, func() {
			noticeBanner(noticeBannerOptions{Key: "process-close-external-risk", Kind: design.StateWarning, Message: tr("device.interference.close.external_warning")})
		})
		prettyText(tr(ident.impactKey())).Style(style.TextColor(t.Color.FgSecondary))
	})
}
