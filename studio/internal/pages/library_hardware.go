package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) sidebarHardwareRow() {
	t := design.TokensOf()
	isRemote, node, reg, dev := s.remoteView(), s.activeNode(), s.activeRegistry(), s.activeDevice()
	snapshot, parseError := parseDeviceSnapshot(dev.Snapshot)
	summary := s.hardwareCompactSummary(snapshot, parseError)
	if isRemote {
		summary = cmp.Or(s.nodeHardwareLabel(node), summary)
		if reg.DiskFreeBytes != nil {
			summary += " · " + trf("nodes.lib.hw_disk_free", "disk", formatDownloadBytes(*reg.DiskFreeBytes))
		}
	}

	scanned := !reg.ScanIncomplete && reg.ModelError == nil
	badges := libraryHardwareBadges(isRemote && !node.Online, scanned, registryTaskAssets(reg))

	dot, kind, highlight := false, design.StateSuccess, false
	if parseError != nil || (!isRemote && s.device.LastError != nil && !s.suppressOutdatedCLIError(s.device.LastError)) {
		dot, kind, highlight = true, design.StateDanger, true
	} else if slices.ContainsFunc(badges, func(b hardwareBadge) bool { return b.kind == design.StateWarning }) {
		dot, kind = true, design.StateWarning
	}

	hwHint := cmp.Or(hardwarePrimaryBrandHint(snapshot.object("hardware")), summary)
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-hardware-status", label: summary, ariaLabel: tr("library.hw.title") + " · " + summary,
		dot: dot, kind: kind, highlight: highlight, progress: -1, popWidth: currentTheme().Space(96),
		leadingWith: func(hovered bool) {
			iconColor := t.Color.FgSecondary
			if highlight {
				iconColor = design.TokensOf().State.ForKind(kind)
			} else if hovered || s.libraryHwExpanded {
				iconColor = t.Color.FgPrimary
			}
			renderBrandHardwareIcon(hwHint, 15, remixicon.Cpu, iconColor)
		},
		open: &s.libraryHwExpanded,
		pop: func(close func()) {
			s.sidebarHardwarePopoverContent(hardwarePopoverSpec{
				isRemote: isRemote, snapshot: snapshot, parseError: parseError,
				summary: summary, badges: badges, close: close,
			})
		},
	})
}

type hardwarePopoverSpec struct {
	isRemote   bool
	snapshot   deviceObject
	parseError error
	summary    string
	badges     []hardwareBadge
	close      func()
}

func (s *viewState) sidebarHardwarePopoverContent(spec hardwarePopoverSpec) {
	t := design.TokensOf()
	hwHint := cmp.Or(hardwarePrimaryBrandHint(spec.snapshot.object("hardware")), spec.summary)
	verticalFadeScrollBleed("library-hw-popover-scroll", 420, tr("library.hw.title"), t.Card.Padding, func() {
		ui.Column().Key("library-hw-popover").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
			hRow(t.Space.Rel.Tight, func() {
				renderBrandHardwareIcon(hwHint, 15, remixicon.Cpu, design.TokensOf().State.ForKind(design.StateActive))
				truncTextMiddle(spec.summary, t.Type.Body, 700, t.Color.FgPrimary, true).Style(style.Grow(1))
				if !spec.isRemote {
					s.libraryDeviceRefreshButton(tr("device.action.refresh"))
				}
			}).Style(style.MinWidth(0))
			ui.Row().Key("library-hw-badges").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(t.Control.MD), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				for _, b := range spec.badges {
					smBadge(tr(b.key), b.kind, badgeSoft)
					if b.action != "" {
						targetPage := b.page
						ghostButton(tr(b.action)).OnClick(func() { s.navigateTo(targetPage, ""); spec.close(); s.notify() })
					}
				}
			})
			ui.Column().Key("library-hw-details").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(180), style.Gap(t.Space.Rel.Tight), sizeHeightTransition()).Children(func() {
				if spec.isRemote {
					if hw := nodeHardware(spec.snapshot); len(hw) > 0 && spec.parseError == nil {
						s.renderProcessInterferenceNotice("sidebar-hw-interference-remote", true, spec.snapshot, sidebarInterferenceMaxShown, false)
						renderHardwarePopoverFactGrid(hw)
					}
				} else {
					s.libraryHardwareDetails(spec.snapshot, spec.parseError)
				}
			})
		})
	})
}

func (s *viewState) hardwareCompactSummary(snapshot deviceObject, parseError error) string {
	if snapshot == nil || parseError != nil {
		return tr("library.hw.title")
	}
	hw, missing := snapshot.object("hardware"), tr("common.unknown")
	var parts []string
	if cpu := deviceMeasurementFor(hw, "cpu_model", false); cpu != "" && cpu != missing {
		parts = append(parts, cpu)
	}
	if mem := deviceBytesFor(hw["memory_total_bytes"]); mem != "" && mem != missing {
		parts = append(parts, mem)
	}
	return cmp.Or(strings.Join(parts, " · "), tr("library.hw.title"))
}

func renderHardwarePopoverFactGrid(hw deviceObject) {
	specs := collectDeviceHardwareSpecs(hw, true)
	if len(specs) == 0 {
		return
	}
	items := make([]factGridItem, 0, len(specs))
	for _, sp := range specs {
		items = append(items, factGridItem{
			Label:   sp.label,
			Value:   sp.value,
			Leading: sp.icon,
		})
	}
	factGridWell(items, factGridOptions{MaxCols: 2, MinColWidth: 140})
}

func (s *viewState) libraryHardwareDetails(snapshot deviceObject, parseError error) {
	if snapshot != nil && parseError == nil {
		s.renderProcessInterferenceNotice("sidebar-hw-interference-local", true, snapshot, sidebarInterferenceMaxShown, false)
		renderHardwarePopoverFactGrid(snapshot.object("hardware"))
	}
	deviceErr := s.device.LastError
	if s.suppressOutdatedCLIError(deviceErr) {
		deviceErr = nil
	}
	errorRecoveryBanner(deviceErr, func() {
		s.libraryDeviceRefreshButton(tr("common.retry"))
		button(tr("common.action.go_settings")).OnClick(func() { s.openGeneralSettings(); s.notify() })
	})
	if parseError != nil {
		noticeBanner(noticeBannerOptions{
			Kind: design.StateDanger, Message: tr("device.error.unreadable_snapshot"),
			Actions: func() {
				s.libraryDeviceRefreshButton(tr("device.action.recollect"))
				button(tr("device.action.check_settings")).OnClick(func() { s.openGeneralSettings(); s.notify() })
			},
		})
		return
	}
	if snapshot == nil && s.device.LastError == nil && !s.device.Refreshing {
		secondaryCaption(tr("library.hw.summary_uncollected"))
	}
}

func (s *viewState) libraryDeviceRefreshButton(label string) {
	refreshIconButton(label, s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(func() { s.refreshDevice(); s.notify() })
}

type hardwareBadge struct {
	key, action string
	kind        design.StateKind
	page        string
}

func libraryHardwareBadges(offline, scanned bool, assets taskAssets) []hardwareBadge {
	if offline {
		return []hardwareBadge{{key: "nodes.lib.hw_cached", kind: design.StateNeutral}}
	}
	if !scanned {
		return nil
	}
	var badges []hardwareBadge
	if !assets.engine {
		badges = append(badges, hardwareBadge{key: "library.hw.missing_engine", action: "library.hw.go_engines", kind: design.StateWarning, page: "engines"})
	}
	if !assets.model {
		badges = append(badges, hardwareBadge{key: "library.hw.missing_model", action: "common.action.download_model", kind: design.StateWarning, page: "models"})
	}
	if len(badges) == 0 {
		return []hardwareBadge{{key: "library.hw.ready", kind: design.StateSuccess}}
	}
	return badges
}

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func quote(s string) string           { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func joinParts(parts []string) string { return strings.Join(parts, " · ") }

func modelTaskAction(s *viewState, model core.ModelAsset) {
	if !model.Available {
		return
	}
	var reason string
	switch {
	case s.environmentMissing():
		reason = tr("shell.nav.new_task_hint.env_missing")
	case s.busy:
		reason = tr("models.action.blocked.busy")
	case s.roundWorkActive():
		reason = tr("models.action.benchmark_blocked_hint")
	}
	modelRowButton(cardGhostIconButton, remixicon.Gauge, tr("models.action.benchmark_with_model"), model.Name, reason, func() {
		if eng := s.resolveCompatibleEngineForModel(model.Name); eng != "" {
			s.newBenchmarkWithSelection(eng, model.Name)
		} else {
			s.newBenchmark()
		}
		s.notify()
	})
}

func modelRowButton(render func(func() *ui.SVG, string) ui.Element, icon func() *ui.SVG, label, modelName, reason string, onClick func()) {
	renderButton := func() ui.Element { return render(icon, "").Label(label + " · " + modelName) }
	if reason != "" {
		iconButtonWithTooltip(reason, func() ui.Element { return renderButton().Disabled(true) })
		return
	}
	btn := renderButton()
	design.TooltipVisual(btn, label)
	if onClick != nil {
		btn.OnClick(onClick)
	}
}

func (s *viewState) engineBadgeState(engine core.EngineAsset) (string, design.StateKind) {
	switch s.eligibility(engine.Name).State {
	case core.EngineCheckEligible:
		return l10n.TR("engine.badge.eligible"), design.StateSuccess
	case core.EngineCheckChecking:
		return l10n.TR("engine.badge.checking"), design.StateActive
	case core.EngineCheckIneligible:
		return l10n.TR("common.unavailable"), design.StateDanger
	default:
		return l10n.TR("engine.badge.unknown"), design.StateNeutral
	}
}

func (s *viewState) engineStateLine(engine core.EngineAsset) string {
	return s.engineCleanSubtitle(engine, false)
}

func formatEngineFitSummary(families, total, eligible, ineligible, checking int) string {
	grouped := families > 0 && total > families
	unverified := max(0, total-eligible-ineligible)
	var summary string
	switch {
	case checking == 0 && ineligible == 0 && eligible > 0:
		if grouped {
			summary = l10n.TRf("engine.fit.grouped_available_only", "families", strconv.Itoa(families), "eligible", strconv.Itoa(eligible))
		} else {
			summary = l10n.TRf("engine.fit.available_only", "eligible", strconv.Itoa(eligible))
		}
	case grouped:
		key := pick(checking > 0, "engine.fit.grouped_checking", "engine.fit.grouped_summary")
		summary = l10n.TRf(key, "families", strconv.Itoa(families), "eligible", strconv.Itoa(eligible), "ineligible", strconv.Itoa(ineligible))
	default:
		key := pick(checking > 0, "engine.fit.checking", "engine.fit.summary")
		summary = l10n.TRf(key, "eligible", strconv.Itoa(eligible), "ineligible", strconv.Itoa(ineligible))
	}
	if checking == 0 && unverified > 0 {
		summary += " · " + l10n.TRf("engine.fit.unverified_part", "count", strconv.Itoa(unverified))
	}
	return summary
}

func (s *viewState) engineFit() string {
	if !s.checks.Supported && len(s.registry.Engines) > 0 {
		return l10n.TR("common.cli_outdated_verify_hint")
	}
	eligible, ineligible := 0, 0
	families := map[string]struct{}{}
	for _, e := range s.registry.Engines {
		families[core.EngineFamilyKey(e.Family, e.Name)] = struct{}{}
		switch s.eligibility(e.Name).State {
		case core.EngineCheckEligible:
			eligible++
		case core.EngineCheckIneligible:
			ineligible++
		}
	}
	return formatEngineFitSummary(len(families), len(s.registry.Engines), eligible, ineligible, s.checks.Checking)
}

func (s *viewState) refreshAssetsAction() {
	if s.refreshing || s.busy || s.service == nil {
		return
	}
	s.refreshing = true
	_ = s.service.RefreshAssets()
	_ = s.service.RefreshDevice()
	go s.service.VerifyEngines()
	go s.refresh(true)
}
