package pages

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) polystrataInstallLogSection(taskID, logPath string, running bool) {
	t := tokens()
	container := ui.Column().Key("polystrata-live-log-"+taskID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic))
	open := pageWindowState("polystrata-log-open-"+taskID, func() bool { return false })
	follow := pageWindowState("polystrata-log-follow-"+taskID, newStreamFollowState)
	container.Children(func() {
		toggle := ui.ButtonBase().Key("polystrata-log-toggle-"+taskID).Style(style.AlignSelf(style.Start), style.MinHeight(24), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, 0)).
			Group().Label(tr(pick(*open, "downloads.polystrata.log.hide", "downloads.polystrata.log.view")))
		toggle.OnClick(func() {
			*open = !*open
			if *open {
				follow.jumpToLatest()
			}
			s.notify()
		})
		toggle.Children(func() {
			hCenter(t.Space.Rel.Atomic, func() {
				design.Icon(pick(*open, remixicon.ChevronDown, remixicon.ChevronRight)).Style(
					style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgSecondary),
					style.GroupHover(style.TextColor(t.Color.FgPrimary)),
					style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
				).Role(ui.RoleNone)
				ui.Text(tr("downloads.polystrata.log.title")).Style(
					style.FontWeight(500), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.SingleLine(true),
					style.GroupHover(style.TextColor(t.Color.FgPrimary)),
					style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
				)
			})
		})
		collapseReveal("polystrata-live-log-body-"+taskID, *open, 0, func() {
			snippet := s.readDownloadLogSnippet(taskID, logPath)
			logBuf := s.streams.Sync("log-polystrata-"+taskID, design.StreamConfig{
				Effect: design.StreamEffectPixelTrail,
				Unit:   design.StreamUnitLetter,
			}, snippet, running)
			streaming := logBuf.Streaming() || !logBuf.Settled()
			follow.sync(streaming)
			follow.watchScroll(func() bool { return streaming })
			ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.SM), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.MinHeight(24), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(t.Space.Rel.Tight)).Children(func() {
					logBase, sz := filepath.Base(logPath), max(11, t.Type.Caption-1)
					logEl := ui.Text(logBase).Style(style.FontSize(sz), style.TextColor(t.Color.FgTertiary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
					studioTooltipIfTruncated(logEl, logBase, logPath, sz, false)
					if snippet != "" {
						copyBtn := ui.ButtonBase().Style(style.NoShrink(true), style.MinHeight(24), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY), style.Radius(t.Radius.XS)).Group().Label(tr("downloads.polystrata.log.copy_label"))
						applyHoverPressBg(copyBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
						copyBtn.Children(func() {
							hCenter(t.Space.Rel.Atomic, func() {
								design.Icon(remixicon.Copy).Style(
									style.Width(11), style.Height(11), style.TextColor(t.Color.FgTertiary),
									style.GroupHover(style.TextColor(t.Color.FgSecondary)),
									style.GroupPressed(style.TextColor(t.Color.FgSecondary)),
								).Role(ui.RoleNone)
								ui.Text(tr("common.copy")).Style(
									style.FontSize(sz), style.TextColor(t.Color.FgTertiary), style.SingleLine(true),
									style.GroupHover(style.TextColor(t.Color.FgSecondary)),
									style.GroupPressed(style.TextColor(t.Color.FgSecondary)),
								)
							})
						}).OnClick(func() {
							s.copyDownloadText(tr("downloads.copy_subject.install_log"), snippet)
							s.notify()
						})
					}
				})
				logHost := ui.Column().Key("polystrata-log-host-"+taskID).Style(style.Width(style.Fill), style.Height(168)).Busy(streaming)
				logHost.Children(func() {
					sc := ui.ScrollView().Key("polystrata-log-scroll-"+taskID).TrackScroll(follow.scrollState()).Scrollbars(false).
						Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Padding(0, scrollbarGutter, 0, 0))
					sc.Children(func() {
						if snippet == "" {
							prettyText(tr("downloads.polystrata.log.empty")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary))
							return
						}
						visible := logBuf.VisibleText()
						design.StreamText(visible, design.StreamTextOptions{
							Key:        "polystrata-log-" + taskID,
							Font:       ui.Font{Family: "monospace", Size: max(11, t.Type.Caption-0.5), Lang: uiLang()},
							Color:      t.Color.FgSecondary,
							Dark:       currentTheme().Dark,
							Reduced:    !motionAnimated(),
							Selectable: true,
							Buffer:     logBuf,
						})
					})
					design.RenderOverlayScrollbars(logHost, sc, design.OverlayScrollbarOptions{
						Key:          "polystrata-log-" + taskID,
						Scroll:       follow.scrollState(),
						Vertical:     true,
						HitZoneWidth: scrollbarGutter,
						SurfaceColor: t.Color.Sunken,
					})
					ui.Show(follow.showJumpButton, func() {
						renderJumpToLatestPill("jump-polystrata-log-"+taskID, follow.jumpToLatest)
					})
				})
			})
		})
	})
}

func downloadLogTailKey(taskID, logPath string) string {
	trimmed := strings.TrimSpace(logPath)
	if trimmed == "" {
		return ""
	}
	return "download:" + taskID + "\x00" + trimmed
}

func (s *viewState) readDownloadLogSnippet(taskID, logPath string) string {
	key := downloadLogTailKey(taskID, logPath)
	if key == "" {
		return ""
	}
	snippet, _, _ := s.cachedLogTail(key, func() (string, error) {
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

func (s *viewState) polystrataRuntimeProxyGuidance(task core.DownloadTask) {
	hint := polystrataRuntimeProxyHint(task, strings.TrimSpace(emptyText(s.settings.Settings.DownloadProxy)) != "")
	collapseReveal("polystrata-proxy-guidance-reveal-"+task.TaskId, hint != "", 0, func() {
		t := tokens()
		applyMaterial(ui.Column().Key("polystrata-proxy-guidance-"+task.TaskId).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), materialInset).Children(func() {
			secondaryCaption(hint)
			outlineButton(tr("downloads.polystrata.proxy_hint.action")).Label(trf("downloads.polystrata.proxy_hint.action_label", "taskId", task.TaskId)).OnClick(func() {
				s.openGeneralSettings()
				s.notify()
			})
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

func remoteNonInstallableBadge(mode core.EngineAcquireMode) string {
	if mode == core.EngineAcquireManagedSetup {
		return tr("nodes.lib.cli_setup_badge")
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
