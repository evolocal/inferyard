package pages

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) polystrataInstallLogSection(c *ui.Context, taskID, logPath string, running bool) {
	t := tokens(c)
	container := ui.Column(c.Key("polystrata-live-log-" + taskID)).FillWidth().Gap(t.Space.Rel.Atomic)
	open := ui.Local(container, "open", func() bool { return false })
	follow := ui.Local(container, "follow", func() streamFollowState { return streamFollowState{} })
	container.Children(func() {
		toggle := ui.ButtonBase(c.Key("polystrata-log-toggle-"+taskID)).AlignSelf(ui.Start).MinHeight(24).
			Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, 0).
			Label(tr(c, pick(*open, "downloads.polystrata.log.hide", "downloads.polystrata.log.view")))
		if toggle.Clicked() {
			*open = !*open
			if *open {
				follow.jumpToLatest()
			}
		}
		toggleFg := hoverPressColor(toggle, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
		toggle.Children(func() {
			hCenter(c, t.Space.Rel.Atomic, func() {
				components.Icon(c, pick(*open, remixicon.ChevronDown, remixicon.ChevronRight)).Size(13, 13).Shrink(0).TextColor(toggleFg).Role(ui.RoleNone)
				ui.Text(c, tr(c, "downloads.polystrata.log.title")).FontWeight(500).FontSize(t.Type.Caption).TextColor(toggleFg).SingleLine()
			})
		})
		collapseReveal(c, "polystrata-live-log-body-"+taskID, *open, 0, func() {
			snippet := s.readDownloadLogSnippet(taskID, logPath)
			logBuf := s.streams.Sync(c, "log-polystrata-"+taskID, design.StreamConfig{
				Effect: design.StreamEffectPixelTrail,
				Unit:   design.StreamUnitLetter,
			}, snippet, running)
			follow.sync(logBuf.Streaming() || !logBuf.Settled())
			ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.SM).Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Children(func() {
				ui.Row(c).FillWidth().MinHeight(24).AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(t.Space.Rel.Tight).Children(func() {
					logBase, sz := filepath.Base(logPath), max(11, t.Type.Caption-1)
					logEl := ui.Text(c, logBase).FontSize(sz).TextColor(t.Color.FgTertiary).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
					studioTooltipIfTruncated(c, logEl, logBase, logPath, sz, false)
					if snippet != "" {
						copyBtn := ui.ButtonBase(c).Shrink(0).MinHeight(24).Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY).Radius(t.Radius.XS).Label(tr(c, "downloads.polystrata.log.copy_label"))
						applyHoverPressBg(copyBtn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
						copyFg := hoverPressColor(copyBtn, t.Color.FgTertiary, t.Color.FgSecondary, t.Color.FgSecondary, false)
						copyBtn.Children(func() {
							hCenter(c, t.Space.Rel.Atomic, func() {
								components.Icon(c, remixicon.Copy).Size(11, 11).TextColor(copyFg).Role(ui.RoleNone)
								ui.Text(c, tr(c, "common.copy")).FontSize(sz).TextColor(copyFg).SingleLine()
							})
						}).OnClick(func() { s.copyDownloadText(c, tr(c, "downloads.copy_subject.install_log"), snippet) })
					}
				})
				logHost := ui.Column(c.Key("polystrata-log-host-" + taskID)).FillWidth().Height(168).Busy(logBuf.Streaming() || !logBuf.Settled())
				logHost.Children(func() {
					sc := ui.Scroll(c.Key("polystrata-log-scroll-" + taskID)).TrackScroll(&follow.scroll).Scrollbars(false).
						FillWidth().Grow(1).MinHeight(0).Padding(0, scrollbarGutter, 0, 0)
					sc.Children(func() {
						if snippet == "" {
							prettyText(c, tr(c, "downloads.polystrata.log.empty")).FontSize(t.Type.Caption).TextColor(t.Color.FgTertiary)
							return
						}
						visible := logBuf.VisibleText()
						design.StreamText(c, visible, design.StreamTextOptions{
							Key:        "polystrata-log-" + taskID,
							Font:       ui.Font{Family: "monospace", Size: max(11, t.Type.Caption-0.5), Lang: uiLang(c)},
							Color:      t.Color.FgSecondary,
							Dark:       c.Theme().Dark,
							Reduced:    !motionAnimated(c),
							Selectable: true,
							Buffer:     logBuf,
						})
					})
					design.RenderOverlayScrollbars(c, logHost, sc, design.OverlayScrollbarOptions{
						Key:          "polystrata-log-" + taskID,
						Scroll:       &follow.scroll,
						Vertical:     true,
						HitZoneWidth: scrollbarGutter,
						SurfaceColor: t.Color.Sunken,
					})
					if follow.showJumpButton() {
						renderJumpToLatestPill(c, "jump-polystrata-log-"+taskID, follow.jumpToLatest)
					}
				})
			})
		})
	})
}

func (s *viewState) readDownloadLogSnippet(taskID, logPath string) string {
	if strings.TrimSpace(logPath) == "" {
		return ""
	}
	snippet, _, _ := s.cachedLogTail("download:"+taskID+"\x00"+logPath, func() (string, error) {
		return readLogTail(logPath, 4096), nil
	})
	return snippet
}

func polystrataRuntimeNetworkFailure(task core.DownloadTask) bool {
	if task.Kind != "polystrata" || task.State != "failed" || task.Error == nil {
		return false
	}
	failureStage, _ := task.Error.Details["failure_stage"].(string)
	inRuntimeStage := task.Stage == "downloading_runtime" || failureStage == "downloading_runtime" ||
		failureStage == "download_open" || failureStage == "download_body" ||
		slices.Contains(task.Error.Limitations, "engine_acquire_incomplete")
	if !inRuntimeStage {
		return false
	}
	cause, _ := task.Error.Details["failure_cause"].(string)
	return cause == "connection_error" || cause == "network_timeout"
}

func polystrataRuntimeProxyHint(task core.DownloadTask, proxyConfigured bool) string {
	if !polystrataRuntimeNetworkFailure(task) {
		return ""
	}
	return l10n.TR(pick(proxyConfigured, "downloads.polystrata.proxy_hint.configured", "downloads.polystrata.proxy_hint.unconfigured"))
}

func (s *viewState) polystrataRuntimeProxyGuidance(c *ui.Context, task core.DownloadTask) {
	hint := polystrataRuntimeProxyHint(task, strings.TrimSpace(emptyText(s.settings.Settings.DownloadProxy)) != "")
	collapseReveal(c, "polystrata-proxy-guidance-reveal-"+task.TaskId, hint != "", 0, func() {
		t := tokens(c)
		applyMaterial(c, ui.Column(c.Key("polystrata-proxy-guidance-"+task.TaskId)).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
			secondaryCaption(c, hint)
			outlineButton(c, tr(c, "downloads.polystrata.proxy_hint.action")).Label(trf(c, "downloads.polystrata.proxy_hint.action_label", "taskId", task.TaskId)).OnClick(s.openGeneralSettings)
		})
	})
}

func resolveEnginePlatform(saved, host string, platforms []string) string {
	for _, candidate := range []string{saved, host, "any"} {
		if candidate != "" && slices.Contains(platforms, candidate) {
			return candidate
		}
	}
	return platforms[0]
}

func isCUDAEngineBuild(b core.EnginePlatformBuild) bool {
	return strings.Contains(strings.ToLower(b.Variant), "cuda") || strings.Contains(strings.ToLower(b.Profile), "cuda")
}

func hardwareHasNVIDIAGPU(hw deviceObject) bool {
	for _, raw := range hw.object("gpu").list("devices") {
		gpu := deviceItem(raw)
		vendor := strings.ToLower(strings.TrimSpace(gpu.valueWithMissing("vendor", "")))
		name := strings.ToLower(strings.TrimSpace(gpu.valueWithMissing("name", "")))
		if vendor == "nvidia" || hasAnySubstring(name, "nvidia", "geforce", "rtx", "quadro", "tesla") {
			return true
		}
	}
	return false
}

func nodePrefersCUDA(node core.NodeSnapshot) bool {
	if hasAnySubstring(strings.ToLower(node.Record.HardwareSummary), "nvidia", "geforce", "rtx", "quadro", "tesla") {
		return true
	}
	snap, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	return err == nil && snap != nil && hardwareHasNVIDIAGPU(nodeHardware(snap))
}

func (s *viewState) localPrefersCUDA() bool {
	return s.cachedLocalPrefersCUDA()
}

func (s *viewState) isCatalogEngineBuildInstalled(famID string, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) bool {
	if !s.isCatalogEngineReleaseInstalled(famID, rel) {
		return false
	}
	if famID != "llama-cpp" || len(rel.BuildsForPlatform(hostPlatform)) <= 1 {
		return true
	}
	wantCUDA, wantVer := isCUDAEngineBuild(build), normalizeCatalogEngineVersion(rel.Version)
	for _, eng := range s.registry.Engines {
		if eng.Family != famID && !(eng.Family == "" && strings.Contains(strings.ToLower(eng.Name), "llama")) {
			continue
		}
		el := s.eligibility(eng.Name)
		verMatch := wantVer == "" || normalizeCatalogEngineVersion(eng.Version) == wantVer ||
			normalizeCatalogEngineVersion(el.Version) == wantVer ||
			(el.State == core.EngineCheckEligible && normalizeCatalogEngineVersion(el.Release) == wantVer) ||
			strings.Contains(strings.ToLower(eng.Name), wantVer)
		if !verMatch {
			continue
		}
		gotCUDA := hasAnySubstring(strings.ToLower(eng.Distribution+" "+eng.Path+" "+eng.Name), "cuda")
		if gotCUDA == wantCUDA {
			return true
		}
	}
	return false
}

func (s *viewState) shouldShowLocalCatalogFamily(st *downloadsUIState, fam core.EngineFamilyCatalog, hostReleases []core.EngineRelease, hostPlatform string) bool {
	if !s.isEngineFamilyInstalled(fam.ID) {
		return true
	}
	rel := resolveEngineReleaseForInstall(st.selectedRelease[fam.ID], hostReleases, hostPlatform)
	builds := rel.BuildsForPlatform(hostPlatform)
	if len(builds) <= 1 {
		return false
	}
	for _, b := range builds {
		if (b.CanDirectDownloadOn(hostPlatform) || b.CanManagedVenvInstallOn(hostPlatform)) && !s.isCatalogEngineBuildInstalled(fam.ID, rel, b, hostPlatform) {
			return true
		}
	}
	return false
}

func remoteNonInstallableBadge(c *ui.Context, mode core.EngineAcquireMode) string {
	if mode == core.EngineAcquireManagedSetup {
		return tr(c, "nodes.lib.cli_setup_badge")
	}
	return core.AcquireModeLabel(mode)
}

func nodeEnginesRoot(node core.NodeSnapshot, platform string) string {
	for _, root := range nodeAssetScan(node).Roots {
		if root.Kind == "engines" && strings.TrimSpace(root.Path) != "" {
			return strings.TrimRight(strings.TrimSpace(root.Path), `\/`)
		}
	}
	return pick(strings.HasPrefix(platform, "windows/"), `$HOME\.inferyard\node\workspace\engines`, `$HOME/.inferyard/node/workspace/engines`)
}

func remoteEngineInstallCommand(node core.NodeSnapshot, build core.EnginePlatformBuild, platform string) string {
	cmd := strings.TrimSpace(build.InstallCommand)
	if cmd == "" {
		return ""
	}
	root := nodeEnginesRoot(node, platform)
	sep := pick(strings.HasPrefix(platform, "windows/") || strings.Contains(root, `\`), `\`, "/")
	target := root + sep + "polystrata"
	if strings.ContainsAny(target, " \t$()") {
		target = `"` + target + `"`
	}
	for _, placeholder := range []string{`--out .\polystrata`, `--out ./polystrata`} {
		if strings.Contains(cmd, placeholder) {
			return strings.Replace(cmd, placeholder, "--out "+target, 1)
		}
	}
	return cmd
}

func pickEngineBuildForPlatform(st *downloadsUIState, familyID string, rel core.EngineRelease, platform string) core.EnginePlatformBuild {
	return pickEngineBuildForPlatformPref(st, familyID, rel, platform, false)
}

func pickEngineBuildForPlatformPref(st *downloadsUIState, familyID string, rel core.EngineRelease, platform string, preferCUDA bool) core.EnginePlatformBuild {
	builds := rel.BuildsForPlatform(platform)
	if len(builds) == 0 {
		return rel.Builds[0]
	}
	return pickEngineBuildForIDPref(st.selectedBuild[familyID], builds, preferCUDA)
}

func pickEngineBuildForIDPref(wantID string, builds []core.EnginePlatformBuild, preferCUDA bool) core.EnginePlatformBuild {
	for _, b := range builds {
		if b.ID == wantID {
			return b
		}
	}
	if preferCUDA {
		for _, b := range builds {
			if isCUDAEngineBuild(b) {
				return b
			}
		}
	}
	return builds[0]
}

func engineReleaseOptionLabel(rel core.EngineRelease) string {
	label := rel.Version + " · " + core.DistributionLabel(rel.Distribution) + " · " + core.ChannelLabel(rel.Channel)
	if rel.Recommended {
		return l10n.TRf("downloads.engine_drawer.release_recommended", "label", label)
	}
	return label
}

func engineReleaseLink(family core.EngineFamilyCatalog, rel core.EngineRelease) string {
	return cmp.Or(rel.ReleaseURL, family.ReleasesURL, family.HomepageURL)
}

func engineChannelState(ch core.ReleaseChannel) stateKind {
	switch ch {
	case core.ReleaseStable, core.ReleaseLatest:
		return stateSuccess
	case core.ReleasePreRelease:
		return stateWarning
	default:
		return stateNeutral
	}
}
