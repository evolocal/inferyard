package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func derefOr[T any](p *T) (z T) {
	if p != nil {
		return *p
	}
	return z
}

// Downloads UI state, scope & active downloads/drawers adapters.
type downloadsUIState struct {
	activeTab                                                             int
	hostPlatform, engineDrawerFamilyID, modelSource                       string
	polystrataModelSource, modelDrawerID                                  string
	customEngineURL, customModelURL                                       string
	selectedRelease, selectedPlatform, selectedBuild                      map[string]string
	drawerStableOnly, engineDrawerOpen, sourceCustomized, modelDrawerOpen bool
	customModelResolve                                                    *modelResolveState
	execHooks                                                             *modelDownloadExecHooks
}
type modelResolveOutcome struct {
	reqID                     uint64
	source, tokenEnv, errText string
	resolved                  *inferyard.ModelResolve
}
type modelResolveMailbox struct {
	mu      sync.Mutex
	latest  uint64
	pending *modelResolveOutcome
}
type modelResolveState struct {
	reqID                     uint64
	source, tokenEnv, errText string
	resolving                 bool
	resolved                  *inferyard.ModelResolve
	cancel                    context.CancelFunc
	mailbox                   *modelResolveMailbox
}

func (st *modelResolveState) invalidate(source, tokenEnv string) {
	callIf(st.cancel != nil, func() { st.cancel(); st.cancel = nil })
	st.reqID++
	st.source, st.tokenEnv, st.resolving, st.resolved, st.errText = source, tokenEnv, false, nil, ""
	callIf(st.mailbox != nil, func() {
		st.mailbox.mu.Lock()
		st.mailbox.latest, st.mailbox.pending = st.reqID, nil
		st.mailbox.mu.Unlock()
	})
}
func (s *viewState) ensureDownloadsUI() *downloadsUIState {
	defSrc := s.effectiveDownloadSource()
	callIf(s.downloadsUI == nil, func() { s.downloadsUI = &downloadsUIState{modelSource: defSrc, polystrataModelSource: defSrc} })
	st := s.downloadsUI
	callIf(st.selectedRelease == nil, func() { st.selectedRelease = map[string]string{} })
	callIf(st.selectedPlatform == nil, func() { st.selectedPlatform = map[string]string{} })
	callIf(st.selectedBuild == nil, func() { st.selectedBuild = map[string]string{} })
	setIf(&st.modelSource, st.modelSource != core.DownloadSourceModelScope && st.modelSource != core.DownloadSourceHuggingFace, defSrc)
	setIf(&st.polystrataModelSource, st.polystrataModelSource != core.DownloadSourceModelScope && st.polystrataModelSource != core.DownloadSourceHuggingFace && st.polystrataModelSource != "auto", defSrc)
	callIf(st.customModelResolve == nil, func() { st.customModelResolve = &modelResolveState{mailbox: &modelResolveMailbox{}} })
	callIf(st.customModelResolve.mailbox == nil, func() { st.customModelResolve.mailbox = &modelResolveMailbox{} })
	return st
}
func (s *viewState) downloadsHostPlatform() string {
	return cmp.Or(trim(s.ensureDownloadsUI().hostPlatform), core.CurrentPlatform())
}
func (s *viewState) engineCatalogRegistry() *core.EngineCatalogRegistry {
	return pick(s.engineCatalog != nil, s.engineCatalog, core.DefaultEngineCatalog())
}
func (st *downloadsUIState) openEngineDrawer(familyID, releaseID, platform, buildID string) {
	st.modelDrawerOpen, st.engineDrawerOpen, st.engineDrawerFamilyID = false, true, familyID
	callIf(releaseID != "", func() { st.selectedRelease[familyID] = releaseID })
	callIf(platform != "", func() { st.selectedPlatform[familyID] = platform })
	callIf(buildID != "", func() { st.selectedBuild[familyID] = buildID })
}
func (st *downloadsUIState) applyDefaultModelSource(source string) {
	n := core.NormalizeDownloadSource(source)
	st.modelSource, st.polystrataModelSource, st.sourceCustomized = n, n, false
}
func (st *downloadsUIState) setDirectModelSource(source string) {
	n := core.NormalizeDownloadSource(source)
	st.modelSource, st.polystrataModelSource, st.sourceCustomized = n, n, true
}
func (s *viewState) remoteEngineUI() *downloadsUIState {
	st := &s.nodes.remoteEngineSelection
	callIf(st.selectedRelease == nil, func() {
		st.selectedRelease, st.selectedBuild, st.selectedPlatform = map[string]string{}, map[string]string{}, map[string]string{}
	})
	return st
}

type downloadsScope int

const (
	downloadsScopeAll downloadsScope = iota
	downloadsScopeModels
)

func (sc downloadsScope) includes(kind string) bool {
	return sc != downloadsScopeModels || !isEngineDownloadKind(kind)
}
func (s *viewState) activeDownloads() []core.RemoteDownloadTask {
	if s.remoteView() {
		node := s.activeNode()
		return visibleRemoteDownloads(node.Downloads, s.nodes.engineUpdateTargets[node.Record.NodeID])
	}
	return mapTo(keepWhere(s.downloads, func(dl core.DownloadTask) bool { return !s.isDownloadDismissed(dl) }), func(dl core.DownloadTask) core.RemoteDownloadTask {
		return core.RemoteDownloadTask{TaskID: dl.TaskId, Kind: dl.Kind, Title: cmp.Or(dl.DisplayName, dl.OutName), Source: dl.ModelSource, SourceURL: dl.SourceUrl, State: dl.State, DownloadedBytes: dl.DownloadedBytes, TotalBytes: derefOr(dl.TotalBytes), BytesPerSecond: derefOr(dl.BytesPerSecond), Percent: cmp.Or(dl.OverallPercent, dl.Percent), StartedAt: dl.StartedAt, FinishedAt: dl.FinishedAt}
	})
}
func (s *viewState) activeEngineInstallCount() int {
	return countWhere(s.activeDownloads(), func(t core.RemoteDownloadTask) bool { return t.State == "downloading" && isEngineDownloadKind(t.Kind) })
}
func (s *viewState) downloadsPage() string {
	dls := s.activeDownloads()
	hasEng := slices.ContainsFunc(dls, func(t core.RemoteDownloadTask) bool { return !terminal(t.State) && isEngineDownloadKind(t.Kind) })
	hasMod := slices.ContainsFunc(dls, func(t core.RemoteDownloadTask) bool { return !terminal(t.State) && !isEngineDownloadKind(t.Kind) })
	return pick(hasEng && hasMod, "overview", pick(hasEng, "engines", "models"))
}
func (s *viewState) renderActiveDownloadsCard(scope downloadsScope) {
	downloads := keepWhere(s.activeDownloads(), func(t core.RemoteDownloadTask) bool { return scope.includes(t.Kind) })
	if s.remoteView() {
		node := s.activeNode()
		collapseReveal("active-downloads-card-"+node.Record.NodeID, len(downloads) > 0, 0, func() { s.renderRemoteDownloadsCard(node, downloads) })
		return
	}
	collapseReveal("active-downloads-card-local", len(downloads) > 0, 0, func() {
		t := design.TokensOf()
		design.ApplyMaterial(ui.Column().Key("library-downloads-card").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
			hRow(t.Space.Rel.Atomic, func() {
				ui.Text(tr("downloads.section.tasks")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
				smBadge(strconv.Itoa(len(downloads)), design.StateNeutral, badgeSoft)
			})
			cardDivider()
			vStack(0, func() { s.downloadsView(scope) })
		})
	})
}
func (s *viewState) renderActiveLibraryDrawers() {
	s.modelEngineDialog()
	if s.remoteView() {
		node := s.activeNode()
		s.renderModelDetailDrawer(true, node, nodeAssetScan(node))
		s.renderEngineDetailDrawer(true, node)
	} else {
		s.standaloneDrawer()
		s.standaloneStopDialog()
		s.renderEngineDetailDrawer(false, core.NodeSnapshot{})
		s.renderModelDetailDrawer(false, core.NodeSnapshot{}, inferyard.AssetScan{})
	}
	s.renderModelFamilyDrawer()
}
func (s *viewState) copyDownloadText(label, value string) {
	s.copyToClipboard(value, l10n.TRf("downloads.toast.copied", "label", label), l10n.TRf("downloads.toast.copy_failed", "label", label), nil)
}
func (s *viewState) openDownloadURL(_, rawURL string) {
	callIf(strings.HasPrefix(rawURL, "https://"), func() {
		ui.Current().OpenURLThen(rawURL, func(err error) {
			callIf(err != nil, func() { s.enqueueErrorToast(l10n.TR("downloads.toast.open_url_failed")) })
		})
	})
}
func downloadURLError(value string) string {
	if value == "" {
		return ""
	}
	u, err := url.Parse(trim(value))
	return pick(err != nil || u.Scheme != "https" || u.Host == "", l10n.TR("downloads.validation.https_url"), "")
}
func customModelURLError(value string) string {
	t := trim(value)
	return pick(t == "", "", cmp.Or(downloadURLError(t), pick(core.IsSupportedModelURL(t), "", l10n.TR("downloads.validation.model_url"))))
}
func catalogHumanSize(bytes int64) string {
	return pick(bytes <= 0, l10n.TR("downloads.size.unknown"), formatDownloadBytes(bytes))
}

// Downloads Models Tab & custom URL resolver.
func (s *viewState) downloadsModelsTab() {
	st, t := s.ensureDownloadsUI(), design.TokensOf()
	vStack(t.Space.Rel.Section, func() {
		s.renderLocalUnifiedModelCatalog(st)
		res, urlSig, tokenSig := st.customModelResolve, bindSignal(&st.customModelURL, false), bindSignal(&s.tokenEnv, false)
		design.FoldKeyed("downloads-custom-model-url", tr("downloads.models.custom_url_fold"), func() {
			syncInputs := func(peek bool) (string, string) {
				rawURL, tokenEnv := pick(peek, urlSig.Peek(), urlSig.Get()), pick(peek, tokenSig.Peek(), tokenSig.Get())
				st.customModelURL, s.tokenEnv = rawURL, tokenEnv
				trimmed := trim(rawURL)
				callIf(res.source != trimmed || res.tokenEnv != tokenEnv, func() { res.invalidate(trimmed, tokenEnv) })
				res.mailbox.mu.Lock()
				p := res.mailbox.pending
				res.mailbox.pending = nil
				res.mailbox.mu.Unlock()
				callIf(p != nil && p.reqID == res.reqID && p.source == trimmed && p.tokenEnv == tokenEnv, func() { res.resolving, res.resolved, res.errText = false, p.resolved, p.errText })
				return trimmed, tokenEnv
			}
			vStack(t.Space.Rel.Tight, func() {
				submit := s.act(func() {
					trimmed, tokenEnv := syncInputs(true)
					callIf(!s.busy && trimmed != "" && customModelURLError(trimmed) == "" && tokenNameError(tokenEnv) == "", func() {
						s.requestModelDownload(localCustomModelDownloadIntent(cmp.Or(pick(res.resolved != nil, derefOr(res.resolved).PinnedURL, ""), trimmed), tokenEnv, res.resolved))
					})
				})
				monoFieldWithSubmit(tr("downloads.models.custom_url_label"), tr("downloads.models.custom_url_desc"), "", customModelURLError(st.customModelURL), &st.customModelURL, submit)
				design.FoldKeyed("downloads-custom-model-auth", tr("downloads.models.auth_fold"), func() {
					monoFieldWithSubmit(tr("downloads.models.token_env_label"), tr("downloads.models.token_env_desc"), "", tokenNameError(s.tokenEnv), &s.tokenEnv, submit)
				})
				ui.Dynamic(func() {
					trimmed, tokenEnv := syncInputs(false)
					tokOK := tokenNameError(tokenEnv) == ""
					dialogActionsRow(func() {
						outlineButton(tr("downloads.models.resolve_url")).Disabled(s.busy || res.resolving || trimmed == "" || !core.IsResolvableModelURL(trimmed) || !tokOK).OnClick(s.act(func() {
							callIf(res.mailbox == nil, func() { res.mailbox = &modelResolveMailbox{} })
							res.invalidate(trimmed, tokenEnv)
							if s.service == nil {
								res.errText = l10n.TR("downloads.resolve.service_not_ready")
								return
							}
							reqCtx, cancel := context.WithCancel(s.nodeContext())
							res.cancel, res.resolving = cancel, true
							reqID, mailbox := res.reqID, res.mailbox
							go func() {
								defer cancel()
								resolved, apiErr := s.service.ResolveModelURL(reqCtx, trimmed, tokenEnv)
								out := &modelResolveOutcome{reqID: reqID, source: trimmed, tokenEnv: tokenEnv}
								if apiErr != nil {
									msg, cause := cmp.Or(apiErr.Message, human(apiErr.Code)), stringDetail(apiErr.Details, "failure_cause")
									out.errText = pick(cause != "", l10n.TRf("downloads.resolve.error_with_cause", "message", msg, "cause", human(cause)), msg)
								} else {
									out.resolved = &resolved
								}
								mailbox.mu.Lock()
								stale := mailbox.latest != reqID
								setIf(&mailbox.pending, !stale, out)
								mailbox.mu.Unlock()
								callIf(!stale && reqCtx.Err() == nil, func() { s.updateViewIfActive(func() {}) })
							}()
						}))
						primaryButton(tr("common.action.download_model")).Label(tr("downloads.models.download_custom_label")).Disabled(s.busy || trimmed == "" || customModelURLError(trimmed) != "" || !tokOK).OnClick(submit)
					})
				})
				ui.DynamicOn(func() bool { syncInputs(false); return res.resolving || res.errText != "" || res.resolved != nil }, func(show bool) {
					collapseReveal("custom-model-resolution-reveal", show, 0, func() {
						ui.Dynamic(func() {
							syncInputs(false)
							ui.Column().Key("custom-model-resolution-body").Style(style.Width(style.Fill), sizeHeightTransition()).Children(func() {
								switch {
								case res.resolving:
									mutedCaption(tr("downloads.models.resolving"))
								case res.errText != "":
									prettyText(res.errText).Style(style.FontSize(t.Type.Caption), style.TextColor(stateCol(design.StateDanger)))
								case res.resolved != nil:
									insetColumn("custom-model-resolved-inset", func() {
										ui.Text(trf("downloads.models.resolved_revision", "revision", res.resolved.Revision)).Selectable().Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"))
										captionNum(trf("downloads.models.resolved_file", "filename", res.resolved.Filename, "size", catalogHumanSize(derefOr(res.resolved.Bytes))))
										hRow(t.Space.Rel.Atomic, func() {
											secondaryCaption(trf("downloads.models.resolved_pinned_url", "url", res.resolved.PinnedURL)).Style(style.Grow(1), style.MinWidth(0)).Selectable()
											outlineIconButton(remixicon.Copy, tr("downloads.models.copy_pinned_url")).Style(style.NoShrink(true)).OnClick(s.act(func() { s.copyDownloadText(tr("downloads.copy_subject.pinned_url"), res.resolved.PinnedURL) }))
										})
									})
								}
							})
						})
					})
				})
			})
		})
	}).Key("downloads-models-tab")
}

// Engine catalog platform/build selection & downloads engines tab.
func isCUDAEngineBuild(b core.EnginePlatformBuild) bool {
	return strings.Contains(strings.ToLower(b.Variant+" "+b.Profile), "cuda")
}
func hardwareHasNVIDIAGPU(hw deviceObject) bool {
	return slices.ContainsFunc(hw.object("gpu").list("devices"), func(raw any) bool {
		g := deviceItem(raw)
		return strings.EqualFold(trim(g.valueWithMissing("vendor", "")), "nvidia") || hasAnySubstring(strings.ToLower(g.valueWithMissing("name", "")), "nvidia", "geforce", "rtx", "quadro", "tesla")
	})
}
func nodePrefersCUDA(node core.NodeSnapshot) bool {
	if hasAnySubstring(strings.ToLower(node.Record.HardwareSummary), "nvidia", "geforce", "rtx", "quadro", "tesla") {
		return true
	}
	snap, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	return err == nil && snap != nil && hardwareHasNVIDIAGPU(nodeHardware(snap))
}
func (s *viewState) localPrefersCUDA() bool {
	if rec, ok := core.ParseStarterRecommendation(s.device.Snapshot); ok && rec.Backend == "cuda" {
		return true
	}
	snap, err := parseDeviceSnapshot(s.device.Snapshot)
	return err == nil && snap != nil && hardwareHasNVIDIAGPU(nodeHardware(snap))
}
func pickEngineBuildForIDPref(wantID string, builds []core.EnginePlatformBuild, preferCUDA bool) core.EnginePlatformBuild {
	b, _ := findFirstMatch(builds, func(b core.EnginePlatformBuild) bool { return b.ID == wantID }, func(b core.EnginePlatformBuild) bool { return preferCUDA && isCUDAEngineBuild(b) }, func(core.EnginePlatformBuild) bool { return true })
	return b
}
func pickEngineBuildForPlatformPref(st *downloadsUIState, familyID string, rel core.EngineRelease, platform string, preferCUDA bool) core.EnginePlatformBuild {
	if builds := rel.BuildsForPlatform(platform); len(builds) > 0 {
		return pickEngineBuildForIDPref(st.selectedBuild[familyID], builds, preferCUDA)
	}
	return rel.Builds[0]
}
func pickEngineBuildForPlatform(st *downloadsUIState, familyID string, rel core.EngineRelease, platform string) core.EnginePlatformBuild {
	return pickEngineBuildForPlatformPref(st, familyID, rel, platform, false)
}
func engineReleaseOptionLabel(rel core.EngineRelease) string {
	lbl := rel.Version + " · " + core.DistributionLabel(rel.Distribution) + " · " + core.ChannelLabel(rel.Channel)
	return pick(rel.Recommended, l10n.TRf("downloads.engine_drawer.release_recommended", "label", lbl), lbl)
}
func resolveEngineRelease(wantID string, releases []core.EngineRelease) core.EngineRelease {
	return orDefault(releases, func(r core.EngineRelease) bool { return r.ID == wantID })
}
func resolveEngineReleaseForInstall(wantID string, releases []core.EngineRelease, hostPlatform string) core.EngineRelease {
	r, _ := findFirstMatch(releases, func(r core.EngineRelease) bool { return r.ID == wantID }, func(r core.EngineRelease) bool {
		return slices.ContainsFunc(r.Builds, func(b core.EnginePlatformBuild) bool {
			return b.CanDirectDownloadOn(hostPlatform) || b.CanManagedVenvInstallOn(hostPlatform) || b.AcquireMode == core.EngineAcquireManagedSetup
		})
	}, func(core.EngineRelease) bool { return true })
	return r
}
func enginePlatformSummary(rel core.EngineRelease) string {
	return strings.Join(mapTo(rel.Platforms(), core.PlatformLabel), l10n.TR("common.list_separator"))
}
func engineCatalogMeta(fam core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, extra ...string) string {
	return joinParts(slices.Compact(nonEmptyStrings(append([]string{core.ModelFormatLabel(fam.ModelFormat), core.DistributionLabel(rel.Distribution), rel.Version, core.PlatformLabel(build.Platform), build.Variant}, extra...)...)))
}
func remoteNonInstallableBadge(mode core.EngineAcquireMode) string {
	return pick(mode == core.EngineAcquireManagedSetup, tr("nodes.lib.cli_setup_badge"), core.AcquireModeLabel(mode))
}
func (s *viewState) isEngineFamilyInstalled(familyID string) bool {
	return slices.ContainsFunc(s.registry.Engines, func(e core.EngineAsset) bool {
		return e.Family == familyID || (familyID == "llama-cpp" && e.Family == "" && strings.Contains(strings.ToLower(e.Name), "llama"))
	})
}
func (s *viewState) isCatalogEngineBuildInstalled(famID string, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) bool {
	if !s.isEngineFamilyInstalled(famID) {
		return false
	}
	norm := func(raw string) string { return strings.TrimPrefix(lowerTrim(raw), "v") }
	wantVer, checkCUDA, wantCUDA := norm(rel.Version), famID == "llama-cpp" && len(rel.BuildsForPlatform(hostPlatform)) > 1, isCUDAEngineBuild(build)
	return slices.ContainsFunc(s.registry.Engines, func(eng core.EngineAsset) bool {
		if eng.Family != famID && !(famID == "llama-cpp" && eng.Family == "" && strings.Contains(strings.ToLower(eng.Name), "llama")) {
			return false
		}
		el := s.eligibility(eng.Name)
		verOK := wantVer == "" || norm(eng.Version) == wantVer || norm(el.Version) == wantVer || (el.State == core.EngineCheckEligible && norm(el.Release) == wantVer) || strings.Contains(strings.ToLower(eng.Name), wantVer)
		return verOK && (!checkCUDA || hasAnySubstring(strings.ToLower(eng.Distribution+" "+eng.Path+" "+eng.Name), "cuda") == wantCUDA)
	})
}
func (s *viewState) isEngineFamilyDownloading(fam core.EngineFamilyCatalog) bool {
	return slices.ContainsFunc(s.downloads, func(task core.DownloadTask) bool {
		if task.State != "downloading" {
			return false
		}
		if fam.ID == "polystrata" && task.Kind == "polystrata" {
			return true
		}
		if (task.Kind != "engine" && task.Kind != "engine_install") || !s.downloadTaskInCurrentWorkspace(task) {
			return false
		}
		return strings.HasPrefix(task.RequestedSourceUrl, fam.ID+":") || (fam.ID == "llama-cpp" && (task.DisplayName == "llama-server" || strings.Contains(strings.ToLower(task.SourceUrl), "llama"))) ||
			slices.ContainsFunc(fam.Releases, func(rel core.EngineRelease) bool {
				return slices.ContainsFunc(rel.Builds, func(b core.EnginePlatformBuild) bool { return b.PrimaryURL() != "" && task.SourceUrl == b.PrimaryURL() })
			})
	})
}
func polystrataEngineRequestForBuild(rel core.EngineRelease, build core.EnginePlatformBuild) core.PolystrataSetupRequest {
	req := core.PolystrataSetupRequest{EngineOnly: true, DisplayVersion: trim(rel.Version), Backend: pick(strings.HasPrefix(build.Platform, "darwin/"), "metal", "cuda")}
	for _, art := range build.Artifacts {
		setIf(&req.Source, art.Role == "source", cmp.Or(req.Source, trim(art.URL)))
		callIf(art.Role == "engine" && req.PrebuiltSource == "", func() { req.PrebuiltSource, req.PrebuiltSHA256 = trim(art.URL), trim(art.SHA256) })
	}
	return req
}
func strataEngineRequestForBuild(rel core.EngineRelease, build core.EnginePlatformBuild) core.StrataSetupRequest {
	req := core.StrataSetupRequest{DisplayVersion: trim(rel.Version)}
	for _, art := range build.Artifacts {
		callIf(art.Role == "engine", func() { req.TerminalURL, req.TerminalSHA256 = trim(art.URL), trim(art.SHA256) })
		if dir, _ := path.Split(trim(art.URL)); art.Role == "update_feed" && dir != "" {
			req.FeedURL = strings.TrimSuffix(dir, "/")
		}
	}
	return req
}
func (s *viewState) startLocalEngineDownload(fam core.EngineFamilyCatalog, rel core.EngineRelease, build core.EnginePlatformBuild, hostPlatform string) (kind string, active bool, fn func()) {
	switch {
	case build.AcquireMode == core.EngineAcquireManagedSetup && (build.Platform == hostPlatform || build.Platform == "any"):
		busy := slices.ContainsFunc(s.downloads, func(t core.DownloadTask) bool {
			return t.State == "downloading" && (t.Kind == "polystrata" || t.Kind == core.ManagedStrataInstallMode)
		})
		return "install", busy, func() {
			s.workDownload(func() (string, *core.ApiError) {
				if fam.ID == inferyard.StrataFamily {
					_, e := s.service.CreateStrataSetup(strataEngineRequestForBuild(rel, build), nil)
					return l10n.TR("downloads.toast.queued"), e
				}
				_, e := s.service.CreatePolystrataSetup(polystrataEngineRequestForBuild(rel, build))
				return l10n.TR("downloads.toast.polystrata_started"), e
			})
		}
	case build.CanManagedVenvInstallOn(hostPlatform):
		return "install", s.isEngineFamilyDownloading(fam), func() {
			req := core.ManagedEngineInstallRequest{Family: fam.ID, ReleaseID: rel.ID, BuildID: build.ID}
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.CreateManagedEngineInstall(s.ctx, req)
				return l10n.TR("downloads.toast.queued"), e
			})
		}
	case build.CanDirectDownloadOn(hostPlatform):
		src := build.PrimaryURL()
		dl := src != "" && slices.ContainsFunc(s.downloads, func(t core.DownloadTask) bool {
			return t.Kind == "engine" && t.State == "downloading" && t.SourceUrl == src && s.downloadTaskInCurrentWorkspace(t)
		})
		return "download", dl, func() {
			callIf(downloadURLError(src) == "", func() {
				s.workDownload(func() (string, *core.ApiError) {
					_, e := s.service.CreateEngineDownload(src, "")
					return l10n.TR("downloads.toast.queued"), e
				})
			})
		}
	case build.PrimaryURL() != "":
		return "link", false, func() { s.openDownloadURL(fam.Name, build.PrimaryURL()) }
	}
	return "", false, nil
}
func catalogEngineStatusBadgeMinWidth() float32 {
	t := design.TokensOf()
	return dotBadgeMinWidth(ui.Current().Theme().Rem(.86), 2*t.Space.Rel.Tight+2, tr("downloads.badge.installing"), tr("downloads.badge.installed"), tr("common.badge.linked"))
}
func catalogStatusBadge(key, label string, kind design.StateKind, minW float32) {
	keyedWrap(key, collapseTransition(), func() {
		b := smBadge(label, kind, badgeSoft)
		callIf(minW > 0, func() { b.Style(style.MinWidth(minW)) })
	}).Style(style.AlignSelf(style.Center))
}
func (s *viewState) catalogHomepageBtn(fam core.EngineFamilyCatalog, rel core.EngineRelease) {
	if hp := core.EngineFamilyHomepageURL(fam.ID, "", rel.Version, rel.Distribution); hp != "" {
		lbl := trf("downloads.engines.homepage_label", "id", fam.ID)
		cardGhostIconButton(remixicon.Globe, lbl).Label(lbl).OnClick(s.act(func() { s.openDownloadURL(fam.Name, hp) }))
	}
}

type catalogEngineRowSpec struct {
	key, openLabel                          string
	selected, showRec                       bool
	fam                                     core.EngineFamilyCatalog
	statusBadges, metaLine, onOpen, actions func()
}

func (s *viewState) renderCatalogEngineRow(spec catalogEngineRowSpec) {
	t := design.TokensOf()
	row := ui.Row().Key(spec.key).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY), style.Radius(t.Radius.Control))
	if spec.selected {
		row.Style(style.Background(t.Color.AccentSelection))
	} else if spec.onOpen != nil {
		row.Style(style.Cursor(style.CursorPointer), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
	}
	callIf(spec.onOpen != nil, func() {
		row.Role(ui.RoleGroup).Focusable().Label(cmp.Or(spec.openLabel, spec.fam.Name)).OnClick(spec.onOpen)
	})
	row.Children(func() {
		engineIconBox(spec.fam.Name+" "+spec.fam.ID, 36, t.Radius.Control)
		ui.Column().Key(spec.key+"-body").Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				if spec.onOpen != nil {
					truncTextNoFocus(spec.fam.Name, t.Type.Body, 700, t.Color.FgPrimary, false)
				} else {
					truncText(spec.fam.Name, t.Type.Body, 700, t.Color.FgPrimary, false)
				}
				callIf(spec.showRec, func() {
					catalogStatusBadge(spec.key+"-rec-badge", tr("engines.badge.recommended"), design.StateActive, 0)
				})
				callIf(spec.statusBadges != nil, spec.statusBadges)
			})
			callIf(spec.metaLine != nil, spec.metaLine)
			callIf(spec.fam.Description != "", func() { mutedCaption(spec.fam.Description) })
		})
		ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			callIf(spec.actions != nil, func() {
				actWrap := ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
				callIf(spec.onOpen != nil, func() { actWrap.OnClick(func() {}) })
				design.TooltipGroup(actWrap, spec.actions)
			})
			callIf(spec.onOpen != nil, func() { decorIcon(remixicon.ChevronRight, 14, t.Color.FgTertiary) })
		})
	})
}
func (s *viewState) renderManagedCatalogEngineRow(isRemote bool, node core.NodeSnapshot, assets inferyard.AssetScan, st *downloadsUIState, fam core.EngineFamilyCatalog, platform string, prefersCUDA, showRec bool) {
	rel := resolveEngineReleaseForInstall(st.selectedRelease[fam.ID], pick(isRemote, fam.Releases, fam.ReleasesForPlatform(platform, false)), platform)
	build := pickEngineBuildForPlatformPref(st, fam.ID, rel, platform, prefersCUDA)
	var installed, installing, installable, exactInstalled, isUpgrade, localActive bool
	var req core.NodeDownloadStartRequest
	var targetName, localKind string
	var localRun func()
	if isRemote {
		req, targetName, isUpgrade = remoteEngineRequestForTarget(node, fam, rel, build, false, "")
		hasFam := slices.ContainsFunc(assets.Engines, func(e inferyard.ScannedEngine) bool {
			return hasAnySubstring(strings.ToLower(e.Path), fam.ID, pick(fam.ID == "llama-cpp", "llama-server", fam.ID))
		})
		exactInstalled, installable, installing = remoteEngineExactBuildInstalled(node, fam, rel, build), remoteEngineBuildInstallable(build, platform), remoteDownloadInFlight(node, req.Title, req.SourceURL)
		installed = exactInstalled || (hasFam && !isUpgrade && len(rel.BuildsForPlatform(platform)) <= 1)
	} else {
		installed, installing = s.isCatalogEngineBuildInstalled(fam.ID, rel, build, platform), s.isEngineFamilyDownloading(fam)
		localKind, localActive, localRun = s.startLocalEngineDownload(fam, rel, build, platform)
	}
	s.renderCatalogEngineRow(catalogEngineRowSpec{
		key: pick(isRemote, "remote-cat-eng-", "downloads-engine-") + fam.ID, selected: pick(isRemote, s.nodes.remoteEngineDetails == fam.ID, st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID),
		showRec: showRec, fam: fam, openLabel: trf("downloads.engines.versions_urls_label", "id", fam.ID),
		onOpen: s.act(func() {
			if isRemote {
				s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath = fam.ID, false, ""
				st.selectedRelease[fam.ID], st.selectedBuild[fam.ID] = rel.ID, build.ID
			} else {
				st.openEngineDrawer(fam.ID, rel.ID, build.Platform, build.ID)
			}
		}),
		statusBadges: func() {
			k := pick(isRemote, "remote-cat-eng-status-", "cat-eng-status-") + fam.ID
			switch {
			case isRemote && installing:
				catalogStatusBadge(k, tr("downloads.badge.installing"), design.StateActive, catalogEngineStatusBadgeMinWidth())
			case installed || (!isRemote && installing):
				catalogStatusBadge(k, tr(pick(installed, "downloads.badge.installed", "downloads.badge.installing")), pick(installed, design.StateSuccess, design.StateActive), catalogEngineStatusBadgeMinWidth())
			case isRemote && !installable:
				catalogStatusBadge(k, remoteNonInstallableBadge(build.AcquireMode), design.StateNeutral, 0)
			}
		},
		metaLine: func() {
			captionNum(pick(isRemote, engineCatalogMeta(fam, rel, build), engineCatalogMeta(fam, rel, build, core.ChannelLabel(rel.Channel), pick(build.TotalBytes() > 0, catalogHumanSize(build.TotalBytes()), "")))).Style(style.MinWidth(0))
		},
		actions: func() {
			s.catalogHomepageBtn(fam, rel)
			if isRemote {
				callIf(installable, func() {
					lbl := remoteEngineActionLabel(isUpgrade)
					primaryIconButton(remixicon.Download, lbl).Label(lbl + " · " + fam.Name).Disabled(!node.Online || s.busy || installing || exactInstalled).OnClick(s.act(func() { s.requestNodeDownloadWithTarget(node, req, targetName, nil) }))
				})
				return
			}
			if localKind == "link" {
				outlineIconButton(remixicon.ExternalLink, trf("downloads.action.open_download_page_label", "id", fam.ID)).OnClick(s.act(localRun))
			} else if localKind != "" {
				btn := primaryIconButton(remixicon.Download, trf("downloads.engines.install_label", "id", fam.ID)).Disabled(localActive || installed || s.busy)
				callIf(!localActive && !installed, func() { btn.OnClick(s.act(localRun)) })
			}
		},
	})
}
func (s *viewState) downloadsEnginesTab() {
	st, t, hostPlatform := s.ensureDownloadsUI(), design.TokensOf(), s.downloadsHostPlatform()
	recommended, prefersCUDA, hasSupportedManaged := s.recommendedEngineFamilies(), s.localPrefersCUDA(), false
	var managed, externalApps, otherPlatform []core.EngineFamilyCatalog
	for _, fam := range s.engineCatalogRegistry().Families() {
		hostRels := fam.ReleasesForPlatform(hostPlatform, false)
		switch {
		case len(hostRels) == 0:
			otherPlatform = append(otherPlatform, fam)
		case fam.ExternalApp:
			externalApps = append(externalApps, fam)
		default:
			hasSupportedManaged = true
			show := !s.isEngineFamilyInstalled(fam.ID)
			if !show {
				rel := resolveEngineReleaseForInstall(st.selectedRelease[fam.ID], hostRels, hostPlatform)
				builds := rel.BuildsForPlatform(hostPlatform)
				show = len(builds) > 1 && slices.ContainsFunc(builds, func(b core.EnginePlatformBuild) bool {
					return (b.CanDirectDownloadOn(hostPlatform) || b.CanManagedVenvInstallOn(hostPlatform)) && !s.isCatalogEngineBuildInstalled(fam.ID, rel, b, hostPlatform)
				})
			}
			pushIf(&managed, show, fam)
		}
	}
	vStack(t.Space.Rel.Section, func() {
		collapseReveal("downloads-catalog-engines-section", len(managed) > 0, t.Space.Rel.Tight, func() {
			heading(tr("library.section.catalog_engines"), 2)
			design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, t.Card.PaddingX), style.Gap(0)), design.MaterialCard).Children(func() {
				staggerColumn("downloads-catalog-engines-list", 0, func(items *design.StaggerList) {
					for i, famCopy := range managed {
						idx, fam := i, famCopy
						items.Item("cat-eng-"+fam.ID, func() {
							callIf(idx > 0, func() { cardDivider() })
							s.renderManagedCatalogEngineRow(false, core.NodeSnapshot{}, inferyard.AssetScan{}, st, fam, hostPlatform, prefersCUDA, recommended[fam.ID])
						})
					}
				})
			})
		})
		callIf(len(managed) == 0 && !hasSupportedManaged, func() { secondaryCaption(tr("downloads.engines.none_available")) })
		callIf(len(externalApps) > 0, func() {
			groupedSection(tr("downloads.engines.external_apps"), nil, func() {
				vStack(0, func() {
					for i, fam := range externalApps {
						callIf(i > 0, func() { cardDivider() })
						rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.ReleasesForPlatform(hostPlatform, false))
						build := pickEngineBuildForPlatform(st, fam.ID, rel, hostPlatform)
						s.renderCatalogEngineRow(catalogEngineRowSpec{key: "downloads-ext-" + fam.ID, showRec: recommended[fam.ID], fam: fam, statusBadges: func() {
							callIf(s.isEngineFamilyInstalled(fam.ID), func() {
								catalogStatusBadge("cat-ext-status-"+fam.ID, tr("common.badge.linked"), design.StateSuccess, catalogEngineStatusBadgeMinWidth())
							})
						}, metaLine: func() { captionNum(engineCatalogMeta(fam, rel, build)) }, actions: func() {
							outlineIconButton(remixicon.ExternalLink, trf("downloads.engines.open_website_label", "id", fam.ID)).OnClick(s.act(func() { s.openDownloadURL(fam.Name, build.PrimaryURL()) }))
							outlineIconButton(remixicon.Link, trf("downloads.engines.link_label", "id", fam.ID)).OnClick(s.act(func() { s.openLocalEngineWizard(fam.ID) }))
						}})
					}
				})
			})
		})
		callIf(len(otherPlatform) > 0, func() {
			design.FoldKeyed("downloads-other-platform-engines", trf("downloads.engines.other_platform_fold", "count", strconv.Itoa(len(otherPlatform))), func() {
				vStack(0, func() {
					for i, fam := range otherPlatform {
						callIf(i > 0, func() { cardDivider() })
						rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.Releases)
						plat := cmp.Or(orDefault(rel.Platforms(), nil), "any")
						b := orDefault(rel.BuildsForPlatform(plat), nil)
						setIf(&b, b.ID == "", rel.Builds[0])
						s.renderCatalogEngineRow(catalogEngineRowSpec{key: "downloads-other-engine-" + fam.ID, selected: st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID, fam: fam, openLabel: trf("downloads.engines.versions_urls_label", "id", fam.ID), onOpen: s.act(func() { st.openEngineDrawer(fam.ID, rel.ID, plat, b.ID) }), metaLine: func() {
							mutedCaption(joinParts(nonEmptyStrings(core.ModelFormatLabel(fam.ModelFormat), enginePlatformSummary(rel))))
						}})
					}
				})
			})
		})
		urlSig := bindSignal(&st.customEngineURL, false)
		design.FoldKeyed("downloads-custom-engine-url", tr("downloads.engines.custom_url_fold"), func() {
			vStack(t.Space.Rel.Tight, func() {
				submit := s.act(func() {
					st.customEngineURL = urlSig.Peek()
					if trimmed := trim(st.customEngineURL); !s.busy && trimmed != "" && downloadURLError(trimmed) == "" {
						s.workDownload(func() (string, *core.ApiError) {
							_, e := s.service.CreateEngineDownload(trimmed, "")
							return l10n.TR("downloads.toast.queued"), e
						})
					}
				})
				monoFieldWithSubmit(tr("downloads.engines.custom_url_label"), "", "", downloadURLError(st.customEngineURL), &st.customEngineURL, submit)
				ui.Dynamic(func() {
					st.customEngineURL = urlSig.Get()
					trimmed := trim(st.customEngineURL)
					dialogActionsRow(func() {
						primaryButton(tr("downloads.engines.download_verify")).Disabled(s.busy || trimmed == "" || downloadURLError(trimmed) != "").OnClick(submit)
					})
				})
			})
		})
	}).Key("downloads-engines-tab")
}

// Unified local + remote engine install drawer.
type remoteDrawerState struct {
	openSig    *ui.Signal[bool]
	lastSynced bool
	onClose    func()
	gen        uint64
}

func (s *viewState) syncRemoteDrawerOpen(key string, isOpen bool, onClose func()) *ui.Signal[bool] {
	st := pageWindowState("remote-drawer:"+key, func() remoteDrawerState {
		return remoteDrawerState{openSig: ui.NewSignal(isOpen).OwnedWrite(), lastSynced: isOpen}
	})
	if st == nil {
		return ui.NewSignal(isOpen).OwnedWrite()
	}
	callIf(st.openSig == nil, func() { st.openSig, st.lastSynced = ui.NewSignal(isOpen).OwnedWrite(), isOpen })
	st.gen++
	myGen := st.gen
	st.onClose, st.lastSynced = onClose, isOpen
	ui.OnCleanup(func() { callIf(st.gen == myGen, func() { st.onClose = nil }) })
	callIf(st.openSig.Peek() != isOpen, func() { st.openSig.Set(isOpen) })
	watchChanges(st.openSig.Get, func(next, _ bool) {
		callIf(next != st.lastSynced, func() { st.lastSynced = next; callIf(!next, s.act(st.onClose)) })
	})
	return st.openSig
}
func syncDrawerSelect(stateKey, cur string, onChange func(string)) *string {
	ptr := pageWindowState(stateKey, func() string { return cur })
	*ptr = cur
	sig := bindSignal(ptr, true, onChange)
	callIf(sig.Peek() != cur, func() { sig.Set(cur) })
	return ptr
}
func (s *viewState) renderEngineDrawerArtifactTile(build core.EnginePlatformBuild, index int, artifact core.EngineArtifact) {
	t, title, sha, idxStr := design.TokensOf(), cmp.Or(artifact.Label, artifact.Filename), trim(artifact.SHA256), strconv.Itoa(index)
	cardInsetWell(ui.Column().Key(fmt.Sprintf("downloads-art-%s-%d", build.ID, index)).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				truncTextMiddle(title, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Grow(1), style.MinWidth(0))
				callIf(artifact.Bytes > 0, func() {
					captionNum(catalogHumanSize(artifact.Bytes)).Style(style.NoShrink(true), style.SingleLine(true))
				})
			})
			tooltipRow(t.Space.Rel.Atomic, func() {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).Label(trf("downloads.engine_drawer.copy_url_label", "buildId", build.ID, "index", idxStr)).OnClick(s.act(func() { s.copyDownloadText(tr("downloads.engine_drawer.section.urls"), artifact.URL) }))
				if sha != "" {
					moreMenuButton(moreMenuOptions{ID: fmt.Sprintf("eng-art-more-%s-%d", build.ID, index), Tooltip: tr("common.more") + " · " + title, Items: []moreMenuItem{
						{Label: tr("downloads.action.copy_sha256"), Icon: remixicon.Copy, OnClick: func() { s.copyDownloadText("SHA-256", sha) }},
						{Label: tr("downloads.engine_drawer.btn.open_link"), Icon: remixicon.ExternalLink, OnClick: func() { s.openDownloadURL(title, artifact.URL) }},
					}})
				} else {
					cardGhostIconButton(remixicon.ExternalLink, tr("downloads.engine_drawer.btn.open_link")).Label(trf("downloads.engine_drawer.open_link_label", "buildId", build.ID, "index", idxStr)).OnClick(s.act(func() { s.openDownloadURL(title, artifact.URL) }))
				}
			})
		})
		design.TooltipIfTruncated(ui.Text(artifact.URL).Selectable().Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), artifact.URL, artifact.URL, t.Type.Caption, false)
		callIf(artifact.Role != "release_page" && sha != "", func() {
			factGrid([]factGridItem{{Label: "SHA-256", Value: sha, Monospace: true, SingleLine: true, Copyable: true}}, factGridOptions{MaxCols: 1})
		})
	})
}
func (s *viewState) renderEngineDetailDrawer(isRemote bool, node core.NodeSnapshot) {
	drawerTitle, isStable := tr("downloads.engine_drawer.title"), func(r core.EngineRelease) bool {
		return r.Channel == core.ReleaseStable || r.Channel == core.ReleaseLatest
	}
	filterRels := func(rels []core.EngineRelease, stableOnly bool) []core.EngineRelease {
		out := pick(stableOnly, keepWhere(rels, isStable), rels)
		return pick(len(out) == 0, rels, out)
	}
	clearRemote := func() {
		s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath = "", false, ""
	}
	var family core.EngineFamilyCatalog
	var st *downloadsUIState
	var openSig *ui.Signal[bool]
	var hostPlatform, activePlatform string
	var releases []core.EngineRelease
	var rel core.EngineRelease
	var platforms []string
	var builds []core.EnginePlatformBuild
	var build core.EnginePlatformBuild
	if isRemote {
		if s.nodes.remoteEngineDetails != "" {
			family, _ = findOne(s.remoteEngineFamilies(node), func(c core.EngineFamilyCatalog) bool { return c.ID == s.nodes.remoteEngineDetails })
		}
		openSig, st, hostPlatform = s.syncRemoteDrawerOpen("remote-engine-detail-drawer", family.ID != "", clearRemote), s.remoteEngineUI(), nodeTargetPlatform(node)
	} else {
		st, hostPlatform = s.ensureDownloadsUI(), s.downloadsHostPlatform()
		if st.engineDrawerOpen {
			if f, ok := s.engineCatalogRegistry().FamilyByID(st.engineDrawerFamilyID); ok && len(f.Releases) > 0 {
				family = f
			} else {
				st.engineDrawerOpen = false
			}
		}
		openSig = bindSignal(&st.engineDrawerOpen, true)
		if !st.engineDrawerOpen {
			drawerSig(openSig, drawerOptions{Key: "downloads-engine-detail-drawer", Label: drawerTitle, Title: drawerTitle}, nil)
			return
		}
	}
	hasStable, hasNonStable := slices.ContainsFunc(family.Releases, isStable), slices.ContainsFunc(family.Releases, func(r core.EngineRelease) bool { return !isStable(r) })
	if family.ID != "" && len(family.Releases) > 0 {
		releases = filterRels(family.Releases, st.drawerStableOnly && (isRemote || hasStable))
		if isRemote {
			rel, platforms, activePlatform = resolveEngineReleaseForInstall(st.selectedRelease[family.ID], releases, hostPlatform), []string{hostPlatform}, hostPlatform
			builds, build = rel.BuildsForPlatform(hostPlatform), pickEngineBuildForPlatformPref(st, family.ID, rel, hostPlatform, nodePrefersCUDA(node))
		} else {
			rel = resolveEngineRelease(st.selectedRelease[family.ID], releases)
			platforms = rel.Platforms()
			activePlatform = orDefault(platforms, nil)
			if cand, ok := findOne([]string{st.selectedPlatform[family.ID], hostPlatform, "any"}, func(c string) bool { return c != "" && slices.Contains(platforms, c) }); ok {
				activePlatform = cand
			}
			builds = rel.BuildsForPlatform(activePlatform)
			build = pickEngineBuildForIDPref(st.selectedBuild[family.ID], builds, activePlatform == hostPlatform && s.localPrefersCUDA())
		}
	}
	homepageURL, relURL, primaryURL := core.EngineFamilyHomepageURL(family.ID, "", rel.Version, rel.Distribution), cmp.Or(rel.ReleaseURL, family.ReleasesURL, family.HomepageURL), build.PrimaryURL()
	opts := drawerOptions{Key: pick(isRemote, "remote-engine-detail-drawer", "downloads-engine-detail-drawer"), Label: drawerTitle, Title: family.Name, Subtitle: joinParts(nonEmptyStrings(core.ModelFormatLabel(family.ModelFormat), rel.Version, pick(isRemote, core.PlatformLabel(hostPlatform), ""))), ID: family.ID, CopyableID: true, ScrollKey: pick(isRemote, "remote-engine-drawer-scroll", "downloads-engine-drawer-scroll"), Width: currentTheme().Space(145)}
	if family.ID != "" {
		opts.HeaderToolsKey = [3]string{homepageURL, pick(isRemote, "", relURL), primaryURL}
		opts.HeaderTools = func() {
			s.catalogHomepageBtn(family, rel)
			callIf(!isRemote && relURL != "" && relURL != primaryURL && relURL != homepageURL, func() {
				cardGhostIconButton(remixicon.ExternalLink, tr("downloads.engine_drawer.open_release_page")).OnClick(s.act(func() { s.openDownloadURL(family.Name+" "+rel.Version, relURL) }))
			})
			callIf(primaryURL != "", func() {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(s.act(pick(isRemote, func() { s.copyNodeText(primaryURL) }, func() { s.copyDownloadText(tr("downloads.engine_drawer.section.urls"), primaryURL) })))
			})
		}
		opts.Footer = func() {
			if isRemote {
				button(tr("common.close")).OnClick(s.act(clearRemote))
				ui.Box().Style(style.Grow(1))
				inst := remoteEngineBuildInstallable(build, hostPlatform)
				req, targetName, isUpgrade := remoteEngineRequestForTarget(node, family, rel, build, s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath)
				morphingLabelButton("remote-engine-drawer-cta", design.ButtonPrimary, design.SizeMD, pick(inst, remoteEngineActionLabel(isUpgrade), remoteNonInstallableBadge(build.AcquireMode))).Disabled(!inst || !node.Online || s.busy || remoteEngineExactBuildInstalled(node, family, rel, build) || remoteDownloadInFlight(node, req.Title, req.SourceURL)).OnClick(s.act(func() { callIf(inst, func() { s.requestNodeDownloadWithTarget(node, req, targetName, nil) }) }))
				return
			}
			callIf(family.SupportsWizard, func() {
				keyedWrap("engine-drawer-register-btn", siblingPositionTransition(), func() {
					outlineButton(tr("common.action.register_local_engine")).Label(trf("downloads.engine_drawer.register_local_label", "id", family.ID)).OnClick(s.act(func() { st.engineDrawerOpen = false; s.openLocalEngineWizard(family.ID) }))
				})
			})
			ui.Box().Style(style.Grow(1))
			kind, active, run := s.startLocalEngineDownload(family, rel, build, hostPlatform)
			if kind == "" {
				return
			}
			variant, lbl, aria, disabled, onClick := design.ButtonPrimary, tr("downloads.engine_drawer.install_version"), trf("downloads.engine_drawer.install_version_label", "id", family.ID), s.busy, s.act(func() { setIf(&st.engineDrawerOpen, kind == "install", false); run() })
			switch {
			case kind == "link":
				variant, lbl, aria, disabled, onClick = design.ButtonOutline, tr("downloads.action.open_download_page"), trf("downloads.action.open_download_page_label", "id", family.ID), false, s.act(run)
			case active:
				lbl, disabled, onClick = tr(pick(kind == "download", "downloads.action.downloading", "downloads.action.installing")), true, nil
			case s.isCatalogEngineBuildInstalled(family.ID, rel, build, hostPlatform):
				variant, lbl, disabled, onClick = design.ButtonSecondary, tr("downloads.starter.cta.ready"), true, nil
			}
			keyedWrap("engine-drawer-primary-cta-wrap", siblingPositionTransition(), func() {
				btn := morphingLabelButton("engine-drawer-primary-cta", variant, design.SizeMD, lbl).Disabled(disabled).Label(aria)
				callIf(onClick != nil, func() { btn.OnClick(onClick) })
			})
		}
	}
	drawerSig(openSig, opts, func(panel ui.Element) {
		callIf(isRemote, func() { panel.Key("remote-engine-drawer") })
		t := design.TokensOf()
		if family.Description != "" {
			if isRemote {
				ui.Text(family.Description).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
			} else {
				prettyText(family.Description).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
			}
		}
		drawerSel := func(revKey, fldKey, selKey, nameKey, cur string, show bool, opts []design.NativeSelectOption[string], onChange func(string)) {
			collapseReveal(revKey+family.ID, show, 0, func() {
				studioSelectField(studioSelectFieldSpec[string]{Key: fldKey + family.ID, Name: tr(nameKey), Selected: syncDrawerSelect(selKey+family.ID, cur, onChange), Options: opts})
			})
		}
		vStack(t.Space.Rel.Tight, func() {
			collapseReveal("engine-drawer-stable-"+family.ID, hasStable && hasNonStable, 0, func() {
				bindSignal(&st.drawerStableOnly, true, func(next bool) {
					if nextRel := resolveEngineRelease(st.selectedRelease[family.ID], filterRels(family.Releases, next)); nextRel.ID != st.selectedRelease[family.ID] {
						st.selectedRelease[family.ID], st.selectedBuild[family.ID] = nextRel.ID, ""
					}
				})
				studioSwitch(&st.drawerStableOnly, tr("downloads.engine_drawer.stable_only"))
			})
			drawerSel("engine-drawer-ver-field-", "downloads-drawer-ver-", "downloads-drawer-ver-sel-", "downloads.engine_drawer.select_version", rel.ID, len(releases) > 1, mapTo(releases, func(c core.EngineRelease) design.NativeSelectOption[string] {
				return design.NativeSelectOption[string]{Value: c.ID, Label: engineReleaseOptionLabel(c)}
			}), func(next string) { st.selectedRelease[family.ID], st.selectedBuild[family.ID] = next, "" })
			collapseReveal("engine-drawer-plat-field-"+family.ID, len(platforms) > 1, 0, func() {
				richSelectField("downloads-drawer-plat-"+family.ID, tr("downloads.engine_drawer.select_platform"), "", syncDrawerSelect("downloads-drawer-plat-sel-"+family.ID, activePlatform, func(next string) { st.selectedPlatform[family.ID], st.selectedBuild[family.ID] = next, "" }), mapTo(platforms, func(p string) richSelectOption[string] {
					return richSelectOption[string]{Value: p, Label: core.PlatformLabel(p), Leading: func() { renderBrandOSIcon(p, 14, t.Color.FgPrimary) }}
				}))
			})
			drawerSel("engine-drawer-variant-ctrl-", "downloads-drawer-variant-", "downloads-drawer-variant-sel-", "downloads.engine_drawer.select_variant", build.ID, len(builds) > 1, mapTo(builds, func(c core.EnginePlatformBuild) design.NativeSelectOption[string] {
				lbl := cmp.Or(c.Variant, c.ID)
				setIf(&lbl, c.Variant != "" && core.ComputeBackendClass(lbl) == "gpu" && !strings.Contains(strings.ToLower(lbl), "gpu"), "GPU · "+lbl)
				return design.NativeSelectOption[string]{Value: c.ID, Label: lbl}
			}), func(next string) { st.selectedBuild[family.ID] = next })
			chState := pick(isStable(rel), design.StateSuccess, pick(rel.Channel == core.ReleasePreRelease, design.StateWarning, design.StateNeutral))
			items := []factGridItem{
				{Label: tr("downloads.engine_drawer.field.channel"), ValueNode: func() { smBadge(core.ChannelLabel(rel.Channel), chState, badgeSoft) }},
				{Label: tr("downloads.engine_drawer.field.distribution"), Value: core.DistributionLabel(rel.Distribution)},
				{Label: tr("downloads.engine_drawer.field.platform"), Value: core.PlatformLabel(build.Platform), Leading: func() { renderBrandOSIcon(build.Platform, 14, t.Color.FgPrimary) }, Subtext: pick(len(rel.Platforms()) > 1, enginePlatformSummary(rel), "")},
			}
			callIf(build.Variant != "", func() {
				svg, _ := resolveBrandBackendIcon(build.Variant)
				v := build.Variant
				items = append(items, factGridItem{Label: tr("downloads.engine_drawer.field.variant"), Value: v, Leading: pick(svg != nil, func() { renderBrandBackendIcon(v, 14, t.Color.FgPrimary) }, (func())(nil))})
			})
			items = append(items, factGridItem{Label: tr("downloads.engine_drawer.field.acquire_mode"), Value: core.AcquireModeLabel(build.AcquireMode)})
			pushIf(&items, build.TotalBytes() > 0, factGridItem{Label: tr("downloads.engine_drawer.field.total_size"), Value: catalogHumanSize(build.TotalBytes()), Monospace: true})
			factGridWell(items, factGridOptions{MaxCols: 3, MinColWidth: 152})
			compactNoticeReveal("engine-drawer-platform-mismatch-"+family.ID, build.Platform != "any" && build.Platform != hostPlatform, 0, design.StateWarning, trf("downloads.engine_drawer.platform_mismatch", "platform", core.PlatformLabel(hostPlatform)))
		})
		vStack(t.Space.Rel.Tight, func() {
			heading(tr(pick(len(build.Artifacts) == 1 && build.Artifacts[0].Role == "release_page", "downloads.engine_drawer.section.urls", "downloads.engine_drawer.section.files")), 3)
			host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
			cols := pick(len(build.Artifacts) > 1, responsiveColumns(host, 240, 2), 1)
			host.Children(func() {
				ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
					for i, art := range build.Artifacts {
						s.renderEngineDrawerArtifactTile(build, i, art)
					}
				})
			})
		}).Key("engine-drawer-artifacts-" + build.ID).Style(sizeHeightTransition())
		note, cmd := trim(build.Note), trim(build.InstallCommand)
		if isRemote && cmd != "" {
			root := pick(strings.HasPrefix(hostPlatform, "windows/"), `$HOME\.inferyard\node\workspace\engines`, `$HOME/.inferyard/node/workspace/engines`)
			if r, ok := findOne(nodeAssetScan(node).Roots, func(r inferyard.ScannedRoot) bool { return r.Kind == "engines" && trim(r.Path) != "" }); ok {
				root = strings.TrimRight(trim(r.Path), `\/`)
			}
			target := root + pick(strings.HasPrefix(hostPlatform, "windows/") || strings.Contains(root, `\`), `\`, "/") + "polystrata"
			setIf(&target, strings.ContainsAny(target, " \t$()"), `"`+target+`"`)
			if ph, ok := findOne([]string{`--out .\polystrata`, `--out ./polystrata`}, func(p string) bool { return strings.Contains(cmd, p) }); ok {
				cmd = strings.Replace(cmd, ph, "--out "+target, 1)
			}
		}
		collapseReveal("engine-drawer-instructions", note != "" || cmd != "", t.Space.Rel.Tight, func() {
			heading(tr("downloads.engine_drawer.section.instructions"), 3)
			callIf(note != "", func() { mutedCaption(note) })
			callIf(cmd != "", func() { s.copyCmdWell(cmd, "downloads.action.copy_cmd", "downloads.copy_subject.install_cmd") })
		})
	})
}

// Unified local + remote catalog model drawer & catalog helpers.
func modelSourceSegmented(label string, source *string, mirrorLabel string, onChange func(string)) {
	callIf(onChange != nil && source != nil, func() { bindSignal(source, true, onChange) })
	hWrapCenter(design.TokensOf().Space.Rel.Tight, func() {
		secondaryCaption(tr("downloads.models.source_label")).Style(style.NoShrink(true), style.SingleLine(true)).Role(ui.RoleNone)
		segmentedControl(label, source, []design.NativeSelectOption[string]{{Value: core.DownloadSourceModelScope, Label: cmp.Or(mirrorLabel, "ModelScope")}, {Value: core.DownloadSourceHuggingFace, Label: "Hugging Face"}})
	}).Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0))
}

type catalogModelDrawerOpts struct {
	drawerKey, scrollKey, hostPlatform string
	entry                              core.CatalogEntry
	source                             *string
	onSourceChange                     func(string)
	isRemote                           bool
	copyURL, copySHA, renderCTA        func(string)
}

func (s *viewState) renderCatalogModelDrawer(open *bool, opts catalogModelDrawerOpts) {
	s.renderCatalogModelDrawerSig(bindSignal(open, true), opts)
}
func (s *viewState) renderCatalogModelDrawerSig(open *ui.Signal[bool], opts catalogModelDrawerOpts) {
	entry, title, local, drawerTitle := opts.entry, modelCatalogTitle(opts.entry), !opts.isRemote, tr("downloads.model_drawer.title")
	isStrataPack := local && entry.Format == "strata_pack"
	activeURL, activeSourceLabel := modelCatalogSource(entry, *opts.source)
	versionText, repoURL := cmp.Or(core.PinnedSourceRevision(activeURL), entry.Revision, tr("downloads.model_drawer.auto_resolve")), cmp.Or(modelCatalogRepoURL(activeURL), pick(local, trim(entry.HomepageURL), ""))
	drawerSig(open, drawerOptions{
		Key: opts.drawerKey, Label: drawerTitle, Title: cmp.Or(title, drawerTitle), Subtitle: pick(local, entry.Publisher, ""), ID: entry.ID, CopyableID: true, ScrollKey: opts.scrollKey, Width: currentTheme().Space(145),
		HeaderToolsKey: [2]string{repoURL, pick(isStrataPack, "", activeURL)},
		HeaderTools: func() {
			callIf(repoURL != "" && repoURL != activeURL, func() {
				cardGhostIconButton(remixicon.Globe, tr("downloads.model_drawer.open_repo")).OnClick(s.act(func() { s.openDownloadURL(title, repoURL) }))
			})
			callIf(!isStrataPack && activeURL != "", func() {
				cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(s.act(func() { opts.copyURL(activeURL) }))
			})
		},
		Footer: func() {
			callIf(opts.isRemote, func() { button(tr("common.close")).OnClick(func() { callIf(open != nil, func() { open.Set(false) }) }) })
			ui.Box().Style(style.Grow(1))
			callIf(opts.renderCTA != nil, func() { opts.renderCTA(activeURL) })
		},
	}, func(ui.Element) {
		t := design.TokensOf()
		if entry.MirrorURL != "" || isStrataPack {
			modelSourceSegmented(tr("downloads.model_drawer.source_label"), opts.source, pick(opts.isRemote, remoteDownloadSourceLabel(core.DownloadSourceModelScope), modelCatalogMirrorLabel(entry)), opts.onSourceChange)
		} else if entry.Kind == core.CatalogModel && entry.Format != "strata_pack" && trim(entry.MirrorURL) == "" && isHuggingFaceURL(entry.URL) {
			compactNotice(design.StateWarning, tr("downloads.model_drawer.hf_only_notice"))
		}
		callIf(local && entry.Summary != "", func() { mutedCaption(entry.Summary) })
		var items []factGridItem
		add := func(ok bool, k, v string, mono bool) {
			pushIf(&items, ok, factGridItem{Label: tr(k), Value: v, Monospace: mono})
		}
		add(true, "downloads.model_drawer.field.format", core.ModelFormatLabel(modelCatalogFormat(entry)), false)
		add(local && entry.Parameters != "", "downloads.model_drawer.field.parameters", entry.Parameters, true)
		add(local && entry.Quantization != "", "downloads.model_drawer.field.quantization", entry.Quantization, false)
		add(true, "downloads.model_drawer.field.engines", modelCatalogEngineLabel(entry), false)
		items = append(items, factGridItem{Label: tr("downloads.model_drawer.field.platform"), Value: core.PlatformLabel(entry.Platform), Leading: func() { renderBrandOSIcon(entry.Platform, 14, t.Color.FgPrimary) }})
		add(entry.Bytes > 0, "downloads.model_drawer.field.file_size", catalogHumanSize(entry.Bytes), true)
		add(local && entry.MinRAMBytes > 0, "downloads.model_drawer.field.recommended_ram", formatDownloadBytes(entry.MinRAMBytes), true)
		add(local && entry.RecommendedContext > 0, "downloads.model_drawer.field.recommended_context", starterContextShort(entry.RecommendedContext), true)
		items = append(items, factGridItem{Label: tr("downloads.model_drawer.field.version"), Value: versionText, Monospace: local, SingleLine: true, Copyable: local && versionText != "" && versionText != tr("downloads.model_drawer.auto_resolve")})
		factGridWell(items, factGridOptions{MaxCols: 3, MinColWidth: 152})
		callIf(local && entry.Platform != "any" && entry.Platform != opts.hostPlatform, func() {
			compactNotice(design.StateWarning, trf("downloads.model_drawer.platform_mismatch", "platform", core.PlatformLabel(entry.Platform)))
		})
		if isStrataPack {
			cliPath := "./polystrata/installation.json"
			if eng, ok := findFirstMatch(s.registry.Engines,
				func(e core.EngineAsset) bool {
					return e.Family == "polystrata" && trim(e.Path) != "" && s.eligibility(e.Name).State == core.EngineCheckEligible
				},
				func(e core.EngineAsset) bool { return e.Family == "polystrata" && trim(e.Path) != "" }); ok {
				p := trim(eng.Path)
				cliPath = pick(strings.ContainsAny(p, " \t"), fmt.Sprintf("%q", p), p)
			}
			heading(tr("downloads.model_drawer.cli_acquire"), 3)
			s.copyCmdWell(fmt.Sprintf("inferyard model acquire-polystrata --installation %s --family %s --model %s --context %d --model-source %s", cliPath, entry.PolystrataFamily, entry.PolystrataModel, entry.RecommendedContext, *opts.source), "downloads.action.copy_cmd", "downloads.copy_subject.install_cmd")
			return
		}
		heading(tr("downloads.engine_drawer.section.urls"), 3)
		hasSHA := !(entry.MirrorURL != "" && *opts.source == core.DownloadSourceModelScope) && activeURL == entry.URL && entry.SHA256 != ""
		cardInsetWell(ui.Column().Key(opts.drawerKey+"-source-inset-"+entry.ID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), sizeHeightTransition())).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					balancedText(activeSourceLabel).Style(style.FontWeight(style.Bold))
					callIf(local && entry.Bytes > 0, func() { captionNum(catalogHumanSize(entry.Bytes)).Style(style.SingleLine(true)) })
				}).Style(style.Grow(1), style.MinWidth(0))
				tooltipRow(t.Space.Rel.Atomic, func() {
					cardGhostIconButton(remixicon.Copy, tr("common.copy_url")).Label(trf("downloads.model_drawer.copy_url_label", "id", entry.ID)).OnClick(s.act(func() { opts.copyURL(activeURL) }))
					if opts.isRemote || entry.SHA256 != "" {
						moreMenuButton(moreMenuOptions{ID: opts.drawerKey + "-source-more-" + entry.ID, Tooltip: tr("common.more") + " · " + entry.ID, Items: []moreMenuItem{
							{Label: tr("downloads.action.copy_sha256"), Icon: remixicon.Copy, Disabled: !hasSHA, OnClick: func() { opts.copySHA(entry.SHA256) }},
							{Label: tr("downloads.action.open_link"), Icon: remixicon.ExternalLink, OnClick: func() { s.openDownloadURL(title, activeURL) }},
						}})
					} else {
						cardGhostIconButton(remixicon.ExternalLink, tr("downloads.action.open_link")).Label(trf("downloads.model_drawer.open_link_label", "id", entry.ID)).OnClick(s.act(func() { s.openDownloadURL(title, activeURL) }))
					}
				})
			})
			ui.Text(activeURL).Style(style.MinWidth(0), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary)).Selectable()
			collapseReveal(opts.drawerKey+"-sha-"+entry.ID, hasSHA, 0, func() {
				factGrid([]factGridItem{{Label: "SHA-256", Value: entry.SHA256, Monospace: true, SingleLine: true, Copyable: true}}, factGridOptions{MaxCols: 1})
			})
		})
	})
}
func (s *viewState) renderModelDetailDrawer(isRemote bool, node core.NodeSnapshot, assets inferyard.AssetScan) {
	st := s.ensureDownloadsUI()
	entry, ok := core.CatalogEntryByID(pick(isRemote, s.nodes.remoteModelDetails, st.modelDrawerID))
	valid, openSig := ok && entry.Kind == core.CatalogModel, (*ui.Signal[bool])(nil)
	if isRemote {
		openSig = s.syncRemoteDrawerOpen("remote-model-detail-drawer", valid, func() { s.nodes.remoteModelDetails = "" })
	} else {
		setIf(&st.modelDrawerOpen, !valid, false)
		openSig = bindSignal(&st.modelDrawerOpen, true)
		if !st.modelDrawerOpen {
			title := tr("downloads.model_drawer.title")
			drawerSig(openSig, drawerOptions{Key: "downloads-model-detail-drawer", Label: title, Title: title}, nil)
			return
		}
	}
	platform, title := pick(isRemote, nodeTargetPlatform(node), s.downloadsHostPlatform()), modelCatalogTitle(entry)
	s.renderCatalogModelDrawerSig(openSig, catalogModelDrawerOpts{
		drawerKey: pick(isRemote, "remote-model-detail-drawer", "downloads-model-detail-drawer"), scrollKey: pick(isRemote, "remote-model-drawer-scroll", "downloads-model-drawer-scroll"), entry: entry, source: pick(isRemote, &s.nodes.remoteModelSource, &st.modelSource), onSourceChange: pick(isRemote, (func(string))(nil), st.setDirectModelSource), hostPlatform: platform, isRemote: isRemote, copyURL: pick(isRemote, s.copyNodeText, func(u string) { s.copyDownloadText(tr("downloads.engine_drawer.section.urls"), u) }), copySHA: pick(isRemote, s.copyNodeText, func(sha string) { s.copyDownloadText("SHA-256", sha) }),
		renderCTA: func(activeURL string) {
			if isRemote {
				installed := remoteModelInstalled(assets, title) || remoteModelInstalled(assets, remoteModelURLTitle(entry.URL))
				callIf(entry.Platform == "any" || entry.Platform == platform, func() {
					primaryButton(tr("nodes.lib.download_to_node")).Disabled(!node.Online || s.busy || installed || remoteDownloadInFlight(node, title, activeURL)).OnClick(s.act(func() {
						s.nodes.remoteModelDetails = ""
						s.requestModelDownload(remoteCatalogEntryDownloadIntent(node, entry, s.nodes.remoteModelSource))
					}))
				})
				return
			}
			dl := s.isModelEntryDownloading(entry)
			btn := morphingLabelButton("model-drawer-download-cta", pick(dl, design.ButtonSecondary, design.ButtonPrimary), design.SizeMD, tr(pick(dl, "downloads.action.downloading", "downloads.model_drawer.download_this"))).Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID)).Disabled(dl || s.busy)
			callIf(!dl, func() {
				btn.OnClick(s.act(func() {
					st.modelDrawerOpen = false
					s.requestModelDownload(localCatalogEntryDownloadIntent(entry, st.modelSource, activeURL))
				}))
			})
		},
	})
}
func modelTaskMatchesEntry(task core.DownloadTask, entry core.CatalogEntry) bool {
	if entry.Format == "strata_pack" {
		want := "polystrata://" + trim(entry.PolystrataFamily) + "/" + trim(entry.PolystrataModel)
		return (task.Kind == "polystrata_model" && strings.EqualFold(trim(task.SourceUrl), want)) ||
			(task.Kind == "polystrata" && task.State == "downloading" && task.RequestedSourceUrl != "" && strings.EqualFold(trim(task.RequestedSourceUrl), want))
	}
	return task.Kind == "model" && slices.ContainsFunc([]string{task.SourceUrl, task.RequestedSourceUrl}, func(src string) bool {
		return src != "" && (src == entry.URL || (entry.MirrorURL != "" && src == entry.MirrorURL))
	})
}
func modelAssetMatchesOutDir(assetPath, outDir string) bool {
	asset, dir := filepath.Clean(trim(assetPath)), filepath.Clean(trim(outDir))
	if asset == "" || dir == "" || asset == "." || dir == "." {
		return false
	}
	rel, err := filepath.Rel(dir, asset)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)))
}
func (s *viewState) isModelEntryDownloaded(entry core.CatalogEntry) bool {
	if entry.Format == "strata_pack" {
		fam, size, availByPath := lowerTrim(entry.PolystrataFamily), lowerTrim(entry.PolystrataModel), map[string]bool{}
		for _, m := range s.registry.Models {
			if m.Available && m.Format == "strata_pack" {
				callIf(cleanMatchPath(m.Path) != "", func() { availByPath[cleanMatchPath(m.Path)] = true })
				if strataAssetMatches(strings.ToLower(m.Name+" "+pick(len(m.CoveredPaths) > 0, strings.Join(m.CoveredPaths, " "), m.Path)), fam, size) {
					return true
				}
			}
		}
		return slices.ContainsFunc(s.downloads, func(t core.DownloadTask) bool {
			return t.State == "done" && t.ModelConfigPath != nil && modelTaskMatchesEntry(t, entry) && availByPath[cleanMatchPath(*t.ModelConfigPath)]
		})
	}
	return slices.ContainsFunc(s.downloads, func(t core.DownloadTask) bool {
		return t.State == "done" && modelTaskMatchesEntry(t, entry) && slices.ContainsFunc(s.registry.Models, func(m core.ModelAsset) bool { return m.Available && modelAssetMatchesOutDir(m.Path, t.OutDir) })
	})
}
func (s *viewState) isModelEntryDownloading(entry core.CatalogEntry) bool {
	return slices.ContainsFunc(s.downloads, func(t core.DownloadTask) bool {
		return t.State == "downloading" && modelTaskMatchesEntry(t, entry) && s.downloadTaskInCurrentWorkspace(t)
	})
}
func modelCatalogMirrorLabel(entry core.CatalogEntry) string {
	return cmp.Or(entry.MirrorLabel, "ModelScope")
}
func modelCatalogSource(entry core.CatalogEntry, source string) (string, string) {
	if entry.Format == "strata_pack" {
		return entry.HomepageURL, pick(source == "modelscope", "ModelScope", "Hugging Face")
	}
	useMirror := source == "modelscope" && entry.MirrorURL != ""
	return pick(useMirror, entry.MirrorURL, entry.URL), pick(useMirror, modelCatalogMirrorLabel(entry), "Hugging Face")
}
func modelCatalogTitle(entry core.CatalogEntry) string {
	title := entry.Title
	for _, key := range []string{"downloads.model.title_suffix.gguf", "downloads.model.title_suffix.directory", "downloads.model.title_suffix.ninfer"} {
		title = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(title, l10n.TR(key)), l10n.T(l10n.LanguageZhHans, key)), l10n.T(l10n.LanguageEn, key))
	}
	return strings.TrimSuffix(strings.TrimSuffix(title, " (Directory Model)"), " (NInfer Container)")
}
func modelCatalogFormat(entry core.CatalogEntry) string {
	return pick(entry.Format == "directory" || entry.Format == "ninfer" || entry.Format == "strata_pack", entry.Format, "gguf")
}
func modelCatalogEngineLabel(entry core.CatalogEntry) string {
	if entry.Family == "vllm" {
		return pick(entry.Platform == "darwin/arm64", "vllm-metal", "vLLM")
	}
	if entry.Family == "llama-cpp" {
		return pick(hasAnySubstring(strings.ToLower(entry.URL), "ptq1_0", "pq2_0"), l10n.TR("downloads.engine.label.llama_prismml"), "llama.cpp")
	}
	return engineFamilyTitle(entry.Family, entry.Family)
}
func modelCatalogRepoURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if strings.EqualFold(u.Host, "modelscope.cn") && len(parts) >= 3 && parts[0] == "models" {
		return u.Scheme + "://" + u.Host + "/models/" + parts[1] + "/" + parts[2]
	}
	return pick(len(parts) >= 2, u.Scheme+"://"+u.Host+"/"+strings.Join(parts[:min(2, len(parts))], "/"), "")
}

// Download source guidance, HF mirror & error formatting.
func downloadErrorCauseCopy(code string, directMirror bool) (string, bool) {
	if directMirror && code == "connection_error" {
		return l10n.TR("downloads.error.connection_error_direct"), true
	}
	return humanKnown(code)
}
func resolveDownloadErrorHeadline(e *core.ApiError, blockers []preflightBlockerItem, blockerCodes map[string]bool, failureStage string, directMirror bool) (string, bool) {
	if e == nil {
		return "", false
	}
	if e.Code == "cli_blocked" {
		if len(blockers) > 0 && failureStage == "preflight" {
			return human("polystrata_preflight_blocked"), true
		}
		for _, v := range append(slices.Clone(e.Limitations), stringDetail(e.Details, "failure_cause")) {
			if v = trim(v); v != "" && v != e.Code && !blockerCodes[v] {
				if line, ok := downloadErrorCauseCopy(v, directMirror); ok && trim(line) != "" {
					return trim(line), true
				}
			}
		}
	}
	if directMirror && e.Code == "connection_error" {
		return l10n.TR("downloads.error.connection_error_direct"), true
	}
	return resolveErrorHeadline(e)
}
func buildPreflightBlockerIndex(blockers []preflightBlockerItem) (codes, lines map[string]bool) {
	codes, lines = map[string]bool{}, map[string]bool{}
	for _, b := range blockers {
		callIf(b.code != "", func() { codes[b.code] = true })
		for _, s := range []string{trim(preflightBlockerBaseText(b)), trim(formatPreflightBlockerText(b))} {
			callIf(s != "", func() { lines[s] = true })
		}
	}
	return codes, lines
}
func collectDownloadErrorLines(e *core.ApiError, headline string, blockerCodes, blockerLines map[string]bool, directMirror bool) []string {
	seen, out := map[string]bool{}, []string{}
	add := func(line string) {
		callIf(line != "" && !seen[line], func() { seen[line] = true; out = append(out, line) })
	}
	add(headline)
	add(contextLimitLine(e))
	for _, raw := range e.Limitations {
		if v := trim(raw); v != "" && v != e.Code && !blockerCodes[v] {
			if line, ok := downloadErrorCauseCopy(v, directMirror); ok && !blockerLines[trim(line)] {
				add(trim(line))
			}
		}
	}
	if cause := trim(stringDetail(e.Details, "failure_cause")); cause != "" && !blockerCodes[cause] {
		line, ok := downloadErrorCauseCopy(cause, directMirror)
		setIf(&line, !ok, human(cause))
		callIf(!blockerLines[trim(line)], func() { add(trim(line)) })
	}
	return out
}
func (s *viewState) renderDownloadPreflightBlockers(blockers []preflightBlockerItem, shownLines map[string]bool) {
	t, seen, idx := design.TokensOf(), map[string]bool{}, 0
	for _, item := range blockers {
		text, dedup := trim(formatPreflightBlockerText(item)), trim(formatPreflightBlockerText(item))+"\x00"+item.fixCommand
		if text == "" || seen[dedup] || (item.fixCommand == "" && shownLines[text]) {
			continue
		}
		seen[dedup], shownLines[text] = true, true
		i, it := idx, item
		idx++
		insetColumn(fmt.Sprintf("download-blocker-%d-%s", i, it.code), func() {
			prettyText(text).Style(style.FontSize(t.Type.Caption), style.TextColor(stateCol(design.StateDanger)))
			callIf(it.fixCommand != "", func() {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					ui.Text(it.fixCommand).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Caption)).Selectable()
					outlineButton(tr("downloads.error.copy_fix_cmd")).Label(trf("downloads.error.copy_fix_cmd_label", "index", strconv.Itoa(i))).OnClick(func() { s.copyDownloadText(tr("downloads.copy_subject.fix_cmd"), it.fixCommand) })
				}).Style(style.Width(style.Fill))
			})
		})
	}
}
func renderDownloadErrorSnippets(e *core.ApiError, matchedKnown bool, shownLines map[string]bool) {
	show := func(cap, text string) {
		callIf(text != "" && !shownLines[text], func() { renderDownloadLogSnippet(cap, text); shownLines[text] = true })
	}
	detail := trim(stringDetail(e.Details, "detail"))
	setIf(&detail, detail == "" && matchedKnown && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details), trim(e.Message))
	show("", detail)
	show(tr("services.exited.log_tail"), trim(stringDetail(e.Details, "log_tail")))
	show(tr("downloads.error.output_tail"), cmp.Or(trim(stringDetail(e.Details, "output_tail")), trim(stringDetail(e.Details, "output"))))
	if extra := remainingDownloadErrorDetails(e.Details); len(extra) > 0 {
		design.FoldKeyed("dl-error-details-"+e.Code, tr("common.error.details"), func() { kvview("kv-error-details", extra) })
	}
}

type hfMirrorMode int

const (
	hfMirrorOff hfMirrorMode = iota
	hfMirrorBySetting
	hfMirrorByEnv
)

func hfHostKind(raw string) (origin, hf bool) {
	u, err := url.Parse(trim(raw))
	if err != nil || u.Host == "" {
		return false, false
	}
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	origin = h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co") || h == "hf.co" || strings.HasSuffix(h, ".hf.co")
	return origin, origin || h == provisioning.HFMirrorHost || provisioning.PlatformForHost(u.Host) == "huggingface"
}
func effectiveHFMirrorMode(settings core.SettingsResponse) hfMirrorMode {
	if settings.Effective.UseHFMirror || derefOr(settings.Settings.UseHFMirror) || settings.Effective.HFEndpointSource == core.HFEndpointSourceMirrorSetting || settings.Effective.HFEndpointSource == core.HFEndpointSourceDefaultMirror {
		return hfMirrorBySetting
	}
	if ep := trim(settings.Effective.EffectiveHFEndpoint); settings.Effective.HFEndpointSource == core.HFEndpointSourceEnv && ep != "" {
		if orig, _ := hfHostKind(ep); !orig {
			if u, err := url.Parse(ep); err == nil && u.Hostname() != "" {
				return hfMirrorByEnv
			}
		}
	}
	return hfMirrorOff
}
func isHFMirrorURL(raw string) bool    { orig, hf := hfHostKind(raw); return !orig && hf }
func isHuggingFaceURL(raw string) bool { _, hf := hfHostKind(raw); return hf }
func isHuggingFaceOnlyVariant(v inferyard.ModelCatalogVariant) bool {
	return v.Format != "strata_pack" && trim(v.MirrorURL) == "" && isHuggingFaceURL(v.URL)
}
func lookupCatalogModelEntry(urls ...string) (core.CatalogEntry, bool) {
	for _, raw := range urls {
		if entry, ok := core.CatalogEntryByURL(raw); ok {
			return entry, true
		}
		if isHFMirrorURL(raw) {
			if u, err := url.Parse(trim(raw)); err == nil {
				u.Host = "huggingface.co"
				if entry, ok := core.CatalogEntryByURL(u.String()); ok {
					return entry, true
				}
			}
		}
	}
	return core.CatalogEntry{}, false
}
func modelDownloadSourceState(task core.DownloadTask) (fromHF, hfOnly, hasModelScopeMirror bool) {
	if task.Kind != "model" || (!isHuggingFaceURL(task.SourceUrl) && !isHuggingFaceURL(task.RequestedSourceUrl)) {
		return false, false, false
	}
	entry, ok := lookupCatalogModelEntry(task.SourceUrl, task.RequestedSourceUrl)
	if !ok {
		return true, false, false
	}
	hasMirror := entry.Format == "strata_pack" || trim(entry.MirrorURL) != ""
	return true, !hasMirror, hasMirror
}
func isModelNetworkFailure(e *core.ApiError) bool {
	isNet := func(s string) bool { s = trim(s); return s == "network_timeout" || s == "connection_error" }
	return e != nil && (isNet(stringDetail(e.Details, "failure_cause")) || isNet(e.Code) || slices.ContainsFunc(e.Limitations, isNet) || hasAnySubstring(strings.ToLower(e.Message+" "+stringDetail(e.Details, "detail")), "network_timeout", "connection_error"))
}
func modelDownloadSourceHint(task core.DownloadTask, proxyConfigured bool, mirrorMode hfMirrorMode) string {
	fromHF, hfOnly, hasMirror := modelDownloadSourceState(task)
	if task.Kind != "model" || task.State != "failed" || !isModelNetworkFailure(task.Error) || !fromHF {
		return ""
	}
	if mirrorMode == hfMirrorBySetting {
		return l10n.TR(pick(hfOnly, "downloads.model.hf_only_mirror_active_hint", pick(hasMirror, "downloads.model.hf_mirror_active_ms_hint", "downloads.model.hf_mirror_active_hint")))
	}
	if mirrorMode == hfMirrorByEnv {
		return l10n.TR(pick(hfOnly, "downloads.model.hf_only_mirror_env_hint", pick(hasMirror, "downloads.model.hf_mirror_env_ms_hint", "downloads.model.hf_mirror_env_hint")))
	}
	return l10n.TR(pick(hfOnly, pick(proxyConfigured, "downloads.model.hf_only_proxy_hint.configured", "downloads.model.hf_only_proxy_hint.unconfigured"), pick(hasMirror, "downloads.model.hf_mirror_hint", pick(proxyConfigured, "downloads.model.hf_proxy_hint.configured", "downloads.model.hf_proxy_hint.unconfigured"))))
}
func renderHuggingFaceOnlyBadge() {
	design.Tooltip(smBadge(tr("models.catalog.hf_only_badge"), design.StateWarning, badgeOutline), tr("models.catalog.hf_only_tooltip"))
}
func (s *viewState) modelMirrorFallbackNotice(task core.DownloadTask) {
	if (task.Kind != "model" && task.Kind != "polystrata" && task.Kind != "polystrata_model") || task.State != "done" || task.Result == nil || !task.Result.MirrorFallback {
		return
	}
	code := cmp.Or(trim(task.Result.MirrorFallbackCause), "-")
	k := "downloads.model.mirror_fallback_cause." + code
	hint := trf("downloads.model.mirror_fallback_hint", "cause", pick(code != "-" && tr(k) != k, tr(k), code))
	collapseReveal("model-mirror-fallback-"+task.TaskId, hint != "", 0, func() { insetColumn("model-mirror-fallback-"+task.TaskId, func() { secondaryCaption(hint) }) })
}
func (s *viewState) modelDownloadSourceGuidance(task core.DownloadTask) {
	s.modelMirrorFallbackNotice(task)
	mm := effectiveHFMirrorMode(s.settings)
	hint := modelDownloadSourceHint(task, emptyTrim(s.settings.Settings.DownloadProxy) != "", mm)
	collapseReveal("model-source-guidance-reveal-"+task.TaskId, hint != "", 0, func() {
		insetColumn("model-source-guidance-"+task.TaskId, func() {
			secondaryCaption(hint)
			outlineButton(tr(pick(mm != hfMirrorOff, "downloads.model.hf_mirror_active.action", "downloads.polystrata.proxy_hint.action"))).Label(trf(pick(mm != hfMirrorOff, "downloads.model.hf_mirror_active.action_label", "downloads.polystrata.proxy_hint.action_label"), "taskId", task.TaskId)).OnClick(s.openGeneralSettings)
		})
	})
}

// Starter recommendations, matching & actions.
type starterOption = core.StarterAlternative

func starterOptions(rec core.StarterRecommendation) (opts []starterOption) {
	pushIf(&opts, rec.Status != "blocked" && trim(rec.Engine) != "" && trim(rec.ModelID) != "", starterOption{Engine: rec.Engine, Backend: rec.Backend, ModelID: rec.ModelID, ModelTitle: rec.ModelTitle, Family: rec.Family, Size: rec.Size, EngineCore: rec.EngineCore, ModelFormat: rec.ModelFormat, FitLevel: rec.FitLevel, Tier: rec.Tier, RecommendedContext: rec.RecommendedContext, EstimatedDownloadBytes: rec.EstimatedDownloadBytes, EstimatedRAMBytes: rec.EstimatedRAMBytes, Benchmark: rec.Benchmark, RecommendedArgs: slices.Clone(rec.RecommendedArgs)})
	for _, alt := range rec.Alternatives {
		callIf(trim(alt.Engine) != "" && trim(alt.ModelID) != "", func() { alt.RecommendedArgs = slices.Clone(alt.RecommendedArgs); opts = append(opts, alt) })
	}
	for i := range opts {
		t := trim(opts[i].Tier)
		setIf(&opts[i].Tier, t != "best" && t != "balanced" && t != "lightweight" && t != "fallback", pick(i == 0, "best", pick(opts[i].Engine == "llama-cpp", "fallback", pick(emptyText(opts[i].EngineCore) == "strata-poly", "lightweight", "balanced"))))
	}
	return opts
}
func starterEngineLabel(engine string) string { return engineFamilyTitle(engine, engine) }
func starterContextShort(ctx int64) string {
	return pick(ctx <= 0, "—", pick(ctx%1024 == 0, fmt.Sprintf("%dK", ctx/1024), fmt.Sprintf("%d", ctx)))
}
func (s *viewState) starterHardwareSummary(rec core.StarterRecommendation) string {
	var parts []string
	hasUnified := rec.GPU != nil && derefOr(rec.GPU.UnifiedMemoryBytes) > 0
	if rec.GPU != nil && trim(rec.GPU.Name) != "" {
		b := cmp.Or(derefOr(rec.GPU.VRAMBytes), derefOr(rec.GPU.UnifiedMemoryBytes))
		gpuText := trim(rec.GPU.Name) + pick(b > 0, " · "+formatDownloadBytes(b), "")
		parts = append(parts, pick(hasUnified, l10n.TRf("downloads.starter.hw.unified_memory", "gpu", gpuText), gpuText))
	}
	validBytes := func(v any) string {
		if n, ok := v.(json.Number); ok {
			if _, err := n.Int64(); err == nil {
				return deviceBytes(n)
			}
		}
		return ""
	}
	if snap, err := parseDeviceSnapshot(s.device.Snapshot); err == nil && snap != nil {
		hw := snap.object("hardware")
		mem, disk := validBytes(hw["memory_total_bytes"]), validBytes(hw["disk_free_bytes"])
		pushIf(&parts, !hasUnified && mem != "", l10n.TRf("downloads.starter.hw.memory", "size", mem))
		_, hasModDisk := hw["models_disk_free_bytes"]
		pushIf(&parts, rec.DiskFreeBytes == nil && !hasModDisk && hw.object("missing")["models_disk_free_bytes"] == nil && disk != "", l10n.TRf("downloads.starter.hw.disk_free", "size", disk))
	}
	pushIf(&parts, derefOr(rec.DiskFreeBytes) > 0, l10n.TRf("downloads.starter.hw.disk_free", "size", formatDownloadBytes(derefOr(rec.DiskFreeBytes))))
	return joinParts(parts)
}
func (s *viewState) renderStarterInstalledCTAs(chosen starterOption) {
	svc, running := core.EngineState{}, false
	if model, ok := s.matchStarterModelIn(s.activeRegistry(), chosen, !s.remoteView(), true); ok {
		eng, _ := s.matchStarterEngineIn(s.activeRegistry(), chosen, !s.remoteView(), true)
		if svc, running = s.findRunningServiceByModelEngine(model.Name, eng.Name); !running {
			svc, running = s.findRunningServiceByModelEngine(model.Name, "")
		}
	}
	s.renderInstalledServiceActions(svc, running, func(configure bool) {
		model, hasM := s.matchStarterModelIn(s.activeRegistry(), chosen, !s.remoteView(), true)
		eng, hasE := s.matchStarterEngineIn(s.activeRegistry(), chosen, !s.remoteView(), true)
		if !hasM || !hasE {
			s.openServiceParamsDrawerForNew()
		} else {
			s.launchStarterPair(chosen, model, eng, configure)
		}
	})
}
func (s *viewState) renderInstalledServiceActions(svc core.EngineState, running bool, launch func(bool)) {
	if running {
		if usageURL, ok := serviceLocalURL(svc); ok {
			morphingLabelButton("starter-secondary-cta", design.ButtonOutline, design.SizeMD, tr("common.usage_examples")).OnClick(s.act(func() { s.openServiceUsageDrawer(usageURL, s.serviceModelTitle(svc), serviceEngineTitle(svc)) }))
		}
		morphingLabelButton("starter-primary-cta", design.ButtonPrimary, design.SizeMD, tr("overview.rec.action.view_service")).OnClick(s.act(func() { s.navigateTo("services", "") }))
		return
	}
	canStart := !s.busy && (!s.remoteView() || s.activeNodeOnline())
	morphingLabelButton("starter-secondary-cta", design.ButtonOutline, design.SizeMD, tr("overview.rec.action.configure_run")).Disabled(!canStart).OnClick(s.act(func() { launch(true) }))
	morphingLabelButton("starter-primary-cta", design.ButtonPrimary, design.SizeMD, tr("overview.rec.action.run_now")).Disabled(!canStart).OnClick(s.act(func() { launch(false) }))
}
func (s *viewState) starterContext(opt starterOption, model core.ModelAsset) int64 {
	ctx := cmp.Or(opt.RecommendedContext, s.recommendedStandaloneContext(model), int64(8192))
	return pick(derefOr(model.ContextLength) > 0 && ctx > derefOr(model.ContextLength), derefOr(model.ContextLength), ctx)
}
func (s *viewState) launchStarterPair(opt starterOption, model core.ModelAsset, eng core.EngineAsset, configure bool) {
	ctx, extra := s.starterContext(opt, model), slices.Clone(opt.RecommendedArgs)
	if configure {
		s.openServiceParamsDrawerForPreset(core.ServicePreset{Model: model.Name, Engine: eng.Name, ContextSize: ctx, ExtraArgs: extra})
		return
	}
	s.launchOrRestartService(core.StandaloneStartRequest{Model: model.Name, Engine: eng.Name, ContextSize: ctx, ExtraArgs: extra}, "")
}
func normalizeMatchToken(raw string) string {
	return strings.Map(func(r rune) rune { return pick((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'), r, -1) }, lowerTrim(raw))
}
func strataAssetMatches(hay, fam, size string) bool {
	if fam == "" || size == "" {
		return false
	}
	if strings.Contains(hay, fam) && strings.Contains(hay, size) {
		return true
	}
	nh, nf, ns := normalizeMatchToken(hay), normalizeMatchToken(fam), normalizeMatchToken(size)
	return nf != "" && ns != "" && strings.Contains(nh, nf) && strings.Contains(nh, ns)
}

var polystrataKnownQuantSizes = []string{"ud-q4_k_m", "ud-q3_k_m", "ud-q2_k_xl", "ud-q3_k_xl", "ud-q4_k_xl", "iq1_m", "q2_0", "iq3_xxs", "iq3_s"}

func (s *viewState) matchStarterEngineIn(reg core.Registry, opt starterOption, checkLocal, matchNamePath bool) (core.EngineAsset, bool) {
	wantBackend, modelHay, direct := lowerTrim(opt.Backend), strings.ToLower(opt.ModelID+" "+opt.ModelTitle), opt.Engine == "polystrata" || opt.Engine == "mlx-lm" || opt.Engine == "omlx" || opt.Engine == "vllm" || opt.Engine == "ninfer"
	return findOne(orderEnginesWithinTracks(reg.Engines), func(eng core.EngineAsset) bool {
		if direct {
			return (eng.Family == opt.Engine || (matchNamePath && strings.Contains(strings.ToLower(eng.Name+" "+eng.Path), opt.Engine))) && !(opt.Engine == "vllm" && wantBackend == "metal" && core.NormalizeComputeBackend(eng.Backend) == "cpu") && !(opt.Engine == "mlx-lm" && engines.ModelNeedsMLXVLMByMeta(opt.ModelID, opt.ModelTitle, "") && core.EngineNeedsMLXVLMRepair(eng))
		}
		nameHay := strings.ToLower(pick(matchNamePath, eng.Name+" "+eng.Path, eng.Name))
		if (eng.Family != "llama-cpp" && !(eng.Family == "" && strings.Contains(nameHay, "llama"))) || (hasAnySubstring(modelHay, "ptq1_0", "pq2_0", "ptq1", "pq2") && core.IsNonPrismLlamaEngine(eng)) {
			return false
		}
		if checkLocal {
			check, checked := s.checks.Engines[eng.Name]
			if (checked && check.State == core.EngineCheckIneligible) || (strings.Contains(modelHay, "qwen4") && !core.SupportsQwen4LlamaEngine(pick(checked, core.EngineWithVerifiedVersion(eng, check), eng))) {
				return false
			}
			if wantBackend == "" || wantBackend == "cpu" {
				return true
			}
			if checked && check.State == core.EngineCheckEligible {
				if strings.EqualFold(trim(check.Mode), wantBackend) || check.Modes[wantBackend] {
					return true
				}
				if trim(check.Mode) != "" || len(check.Modes) > 0 {
					return false
				}
			}
		}
		return wantBackend != "cuda" || strings.Contains(strings.ToLower(eng.Name+" "+eng.Path), "cuda")
	})
}
func (s *viewState) matchPolystrataStarterModel(reg core.Registry, opt starterOption, checkDownloads bool) (core.ModelAsset, bool) {
	fam, size, availStrata := lowerTrim(emptyText(opt.Family)), lowerTrim(emptyText(opt.Size)), map[string]core.ModelAsset{}
	strataText := func(m core.ModelAsset) string {
		return strings.ToLower(m.Name + " " + pick(len(m.CoveredPaths) > 0, strings.Join(m.CoveredPaths, " "), m.Path))
	}
	for _, m := range reg.Models {
		if m.Available && m.Format == "strata_pack" {
			callIf(cleanMatchPath(m.Path) != "", func() { availStrata[cleanMatchPath(m.Path)] = m })
			if strataAssetMatches(strataText(m), fam, size) {
				return m, true
			}
		}
	}
	if !checkDownloads || len(availStrata) == 0 {
		return core.ModelAsset{}, false
	}
	seenCfg := map[string]bool{}
	for _, task := range s.downloads {
		cfg := cleanMatchPath(emptyText(task.ModelConfigPath))
		if (task.Kind != "polystrata" && task.Kind != "polystrata_model") || task.State != "done" || cfg == "" || seenCfg[cfg] {
			continue
		}
		seenCfg[cfg] = true
		if asset, ok := availStrata[cfg]; ok && strataAssetMatches(strings.ToLower(task.DisplayName), fam, size) {
			hay, nw, nh := strataText(asset), normalizeMatchToken(size), normalizeMatchToken(strataText(asset))
			if !(size != "" && !strings.Contains(hay, size) && (nw == "" || !strings.Contains(nh, nw)) && slices.ContainsFunc(polystrataKnownQuantSizes, func(o string) bool {
				return o != size && (strings.Contains(hay, o) || (normalizeMatchToken(o) != "" && strings.Contains(nh, normalizeMatchToken(o))))
			})) {
				return asset, true
			}
		}
	}
	return core.ModelAsset{}, false
}
func starterRepoParts(u *url.URL) (string, string) {
	if u == nil {
		return "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	callIf(strings.Contains(strings.ToLower(u.Host), "modelscope") && len(parts) >= 3 && strings.EqualFold(parts[0], "models"), func() { parts = parts[1:] })
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return strings.ToLower(parts[0] + "/" + parts[1]), normalizeMatchToken(parts[1])
}
func matchDirectoryStarterByRepo(reg core.Registry, u *url.URL) (core.ModelAsset, bool) {
	wantRepo, repoTok := starterRepoParts(u)
	if wantRepo == "" || repoTok == "" {
		return core.ModelAsset{}, false
	}
	return findOne(reg.Models, func(m core.ModelAsset) bool {
		if !m.Available || m.Format != "directory" {
			return false
		}
		gotRepo := ""
		if parsed, err := url.Parse(trim(m.SourceURL)); err == nil {
			gotRepo, _ = starterRepoParts(parsed)
		}
		return (gotRepo != "" && gotRepo == wantRepo) || (gotRepo == "" && strings.Contains(normalizeMatchToken(m.Name+" "+m.Path), repoTok))
	})
}
func matchSingleFileStarterByBase(reg core.Registry, u *url.URL) (core.ModelAsset, bool) {
	base := lowerTrim(path.Base(u.Path))
	if !strings.HasSuffix(base, ".gguf") && !strings.HasSuffix(base, ".ninfer") {
		return core.ModelAsset{}, false
	}
	return findOne(reg.Models, func(m core.ModelAsset) bool {
		return m.Available && (strings.EqualFold(trim(m.Name), base) || strings.EqualFold(remotePathBase(trim(m.Path)), base))
	})
}
func (s *viewState) matchStarterModelIn(reg core.Registry, opt starterOption, checkDownloads, allowFuzzyTitle bool) (core.ModelAsset, bool) {
	if opt.Engine == "polystrata" {
		return s.matchPolystrataStarterModel(reg, opt, checkDownloads)
	}
	if entry, ok := core.CatalogEntryByID(opt.ModelID); ok {
		isDir := opt.ModelFormat == "directory" || opt.Engine == "mlx-lm" || opt.Engine == "omlx" || opt.Engine == "vllm"
		if u, err := url.Parse(trim(entry.URL)); err != nil {
			if !allowFuzzyTitle && isDir {
				return core.ModelAsset{}, false
			}
		} else if isDir {
			return matchDirectoryStarterByRepo(reg, u)
		} else if m, matched := matchSingleFileStarterByBase(reg, u); matched {
			return m, true
		}
	}
	if wantNorm := normalizeMatchToken(strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(cmp.Or(trim(opt.ModelTitle), opt.ModelID)), " (gguf)"), ".gguf")); allowFuzzyTitle && wantNorm != "" {
		return findOne(reg.Models, func(m core.ModelAsset) bool {
			mn := normalizeMatchToken(strings.TrimSuffix(strings.ToLower(m.Name), ".gguf"))
			return m.Available && (mn == wantNorm || strings.Contains(mn, wantNorm))
		})
	}
	return core.ModelAsset{}, false
}
func (s *viewState) isStarterOptionInstalled(opt starterOption) bool {
	if _, ok := s.matchStarterEngineIn(s.registry, opt, true, false); !ok {
		return false
	}
	if entry, ok := core.CatalogEntryByID(opt.ModelID); opt.Engine != "polystrata" && ok && s.isModelEntryDownloaded(entry) {
		return true
	}
	_, ok := s.matchStarterModelIn(s.registry, opt, true, false)
	return ok
}
func starterNinferEngineIDForGPU(gpu *core.StarterRecommendationGPU) string {
	if gpu == nil {
		return ""
	}
	cc, name := trim(gpu.ComputeCap), lowerTrim(gpu.Name)
	return pick(strings.HasPrefix(cc, "12.") || strings.Contains(name, "rtx 50"), "engine-ninfer-win-cuda-rtx50-x64", pick(cc == "8.9" || hasAnySubstring(name, "rtx 40", "l40", " l4"), "engine-ninfer-win-cuda-rtx40-x64", pick(cc == "8.6" || cc == "8.0" || hasAnySubstring(name, "rtx 30", "a10"), "engine-ninfer-win-cuda-rtx30-x64", pick(cc == "7.5" || hasAnySubstring(name, "rtx 20", "gtx 16", "t4"), "engine-ninfer-win-cuda-rtx20-x64", ""))))
}

// Download completion matching & routing.
type downloadCompletionMode uint8
type taskSelectionKind uint8

const (
	completionNone downloadCompletionMode = iota
	completionGoBenchmark
	completionDownloadModels
	completionViewInstalled
	taskSelectionKindEngine taskSelectionKind = iota - 4
	taskSelectionKindModel
)

type downloadCompletionAction struct {
	mode                        downloadCompletionMode
	cardLabelKey, notifLabelKey string
	onClick                     func()
}
type pendingTaskBenchmarkSelection struct {
	task                        core.DownloadTask
	kind                        taskSelectionKind
	initialEngine, initialModel string
}

func (s *viewState) switchToLocalNode() {
	if !s.remoteView() {
		return
	}
	if s.nodes.setActiveNodeFn != nil || s.service != nil {
		s.selectViewNode(core.LocalNodeID)
		return
	}
	s.nodes.activeID = core.LocalNodeID
	s.resetTargetTransientSelections()
}
func (s *viewState) matchRegisteredEngineForTask(task core.DownloadTask) (core.EngineAsset, bool) {
	wantInst, wantEng, outDir, outName, dispName := cleanMatchPath(emptyText(task.InstallationPath)), cleanMatchPath(emptyText(task.EnginePath)), cleanMatchPath(task.OutDir), trim(task.OutName), trim(task.DisplayName)
	engRoot := pick(emptyTrim(s.settings.Effective.WorkspaceRoot) != "", cleanMatchPath(filepath.Join(emptyTrim(s.settings.Effective.WorkspaceRoot), "engines")), "")
	callIf(s.service != nil && s.service.BoundPaths() != nil, func() { engRoot = cleanMatchPath(s.service.BoundPaths().Engines) })
	e, ok := findFirstMatch(s.registry.Engines, func(e core.EngineAsset) bool {
		p := cleanMatchPath(e.Path)
		return p != "" && ((wantInst != "" && p == wantInst) || (wantEng != "" && p == wantEng))
	}, func(e core.EngineAsset) bool {
		return outDir != "" && outDir != engRoot && pathEqualsOrContains(outDir, cleanMatchPath(e.Path))
	}, func(e core.EngineAsset) bool {
		return (outName != "" && e.Name == outName) || (dispName != "" && e.Name == dispName)
	})
	return pick(ok, s.localEngineAssetForCompat(e), core.EngineAsset{}), ok
}
func (s *viewState) resolveLocalEngineForTask(task core.DownloadTask) (core.EngineAsset, bool) {
	if eng, ok := s.matchRegisteredEngineForTask(task); ok {
		return eng, true
	}
	var eng core.EngineAsset
	if synth, ok := catalogEngineAssetForTask(s.engineCatalogRegistry().Families(), task.RequestedSourceUrl, task.SourceUrl); ok {
		eng = synth
		eng.Name, eng.Path = cmp.Or(trim(task.DisplayName), trim(task.OutName), synth.Name), cmp.Or(cleanMatchPath(emptyText(task.EnginePath)), cleanMatchPath(emptyText(task.InstallationPath)), task.SourceUrl)
	} else {
		eng = inferEngineAssetFromText(task.Kind, cmp.Or(trim(task.DisplayName), trim(task.OutName)), trim(task.SourceUrl+" "+task.RequestedSourceUrl))
		eng.Path = cmp.Or(cleanMatchPath(emptyText(task.EnginePath)), cleanMatchPath(emptyText(task.InstallationPath)), eng.Path)
	}
	eng.Family = cmp.Or(normalizeCatalogEngineFamily(core.EngineFamilyKey(eng.Family, eng.Name)), eng.Family)
	setIf(&eng.Backend, eng.Backend == "" && eng.Family != "", core.DetectEngineBackend(core.EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution, Platform: s.downloadsHostPlatform()}))
	return eng, false
}
func (s *viewState) matchRegisteredModelForTask(task core.DownloadTask) (core.ModelAsset, bool) {
	cfg, srcURL, reqURL, outDir, fileName, outName := cleanMatchPath(emptyText(task.ModelConfigPath)), trim(task.SourceUrl), trim(task.RequestedSourceUrl), cleanMatchPath(task.OutDir), emptyTrim(task.FileName), trim(task.OutName)
	modelsRoot, wantFile := cleanMatchPath(emptyText(s.settings.Effective.ModelsRoot)), pick(outDir != "" && fileName != "", cleanMatchPath(filepath.Join(outDir, fileName)), "")
	return findFirstMatch(keepWhere(s.registry.Models, func(m core.ModelAsset) bool { return m.Available }), func(m core.ModelAsset) bool { return cfg != "" && cleanMatchPath(m.Path) == cfg }, func(m core.ModelAsset) bool {
		return m.SourceURL != "" && ((srcURL != "" && m.SourceURL == srcURL) || (reqURL != "" && m.SourceURL == reqURL))
	}, func(m core.ModelAsset) bool { return wantFile != "" && cleanMatchPath(m.Path) == wantFile }, func(m core.ModelAsset) bool {
		p := cleanMatchPath(m.Path)
		return outDir != "" && outDir != modelsRoot && (p == outDir || (pathEqualsOrContains(outDir, p) && (fileName == "" || filepath.Base(p) == fileName)))
	}, func(m core.ModelAsset) bool {
		return (outName != "" && m.Name == outName) || (fileName != "" && (m.Name == fileName || filepath.Base(m.Path) == fileName))
	})
}

var catalogArchMap = map[string]string{"gemma4-moe": "gemma4", "qwen3.5-moe": "qwen35moe", "qwen3.6-moe": "qwen35moe", "qwen4-moe": "qwen4exp", "lfm2-moe": "lfm2moe", "lfm2.5-moe": "lfm2moe", "flint-moe": "flint"}

func inferModelAssetFromTask(task core.DownloadTask) core.ModelAsset {
	fileName := emptyTrim(task.FileName)
	baseName := cmp.Or(fileName, trim(task.OutName), trim(task.DisplayName))
	model := core.ModelAsset{Name: baseName, Path: cmp.Or(cleanMatchPath(emptyText(task.ModelConfigPath)), cleanMatchPath(task.OutDir)), SourceURL: cmp.Or(trim(task.SourceUrl), trim(task.RequestedSourceUrl)), Available: true}
	if task.Kind == "polystrata_model" {
		model.Format, model.PackFamily = "strata_pack", inferyard.PolystrataFamily
		return model
	}
	for _, u := range []string{trim(task.SourceUrl), trim(task.RequestedSourceUrl)} {
		if entry, ok := core.CatalogEntryByURL(u); ok && entry.Kind == core.CatalogModel {
			model.Format, model.Name = entry.Format, strings.Join(nonEmptyStrings(entry.ID, entry.Title, entry.Quantization, baseName), " ")
			switch entry.Format {
			case "strata_pack":
				model.PackFamily = cmp.Or(entry.Family, inferyard.PolystrataFamily)
			case "directory":
				q := lowerTrim(entry.Quantization)
				model.QuantFormat = pick(q == "pytorch_bin", "pytorch_bin", pick(q == "hf_quant" || strings.Contains(q, "awq") || strings.Contains(q, "gptq"), "hf_quant", pick(entry.Family == "mlx-lm" || entry.Family == "omlx" || entry.Publisher == "mlx-community" || q == "mlx", "mlx", catalogEntryQuantFormat(entry, entry.Format))))
			case "gguf":
				arch := lowerTrim(entry.Architecture)
				model.Architecture = cmp.Or(catalogArchMap[arch], arch)
			}
			return model
		}
	}
	hay, urlHay := strings.ToLower(strings.Join(nonEmptyStrings(fileName, task.OutName, task.DisplayName, task.SourceUrl, task.RequestedSourceUrl), " ")), strings.ToLower(task.SourceUrl+" "+task.RequestedSourceUrl)
	switch {
	case strings.Contains(hay, ".gguf"):
		model.Format = "gguf"
	case strings.Contains(hay, ".ninfer"):
		model.Format = "ninfer"
	case hasAnySubstring(urlHay, "/tree/", "/files/") || hasAnySubstring(hay, "mlx", "safetensors"):
		model.Format, model.QuantFormat = "directory", pick(hasAnySubstring(hay, "awq", "gptq"), "hf_quant", pick(strings.Contains(hay, "mlx"), "mlx", ""))
	default:
		model.Format = "gguf"
	}
	return model
}
func (s *viewState) resolveLocalCompatibleEngineForModelTask(task core.DownloadTask, model core.ModelAsset) (core.EngineAsset, bool) {
	usable := func(e core.EngineAsset) bool {
		el := s.eligibility(e.Name)
		return e.Name != "" && pick(s.checks.Supported, el.State == core.EngineCheckEligible, el.State != core.EngineCheckIneligible) && compatibleBenchmarkEngine(model, s.localEngineAssetForCompat(e))
	}
	wantInst := cleanMatchPath(emptyText(task.InstallationPath))
	if e, ok := findFirstMatch(s.registry.Engines, func(e core.EngineAsset) bool {
		return task.Kind == "polystrata_model" && wantInst != "" && cleanMatchPath(e.Path) == wantInst && usable(e)
	}, func(e core.EngineAsset) bool { return s.engine != "" && e.Name == s.engine && usable(e) }); ok {
		return e, true
	}
	return findOne(orderEnginesWithinTracks(s.registry.Engines), usable)
}
func (s *viewState) downloadCompletionActionFor(task core.DownloadTask) downloadCompletionAction {
	if task.Kind == "engine_update" {
		return downloadCompletionAction{}
	}
	if core.IsEngineDownloadKind(task.Kind) {
		eng, reg := s.resolveLocalEngineForTask(task)
		hasCompat := slices.ContainsFunc(s.registry.Models, func(m core.ModelAsset) bool {
			return m.Available && compatibleBenchmarkEngine(m, s.localEngineAssetForCompat(eng))
		})
		if !(reg && s.eligibility(eng.Name).State == core.EngineCheckIneligible) && ((task.Kind == "polystrata" && emptyTrim(task.ModelConfigPath) != "") || hasCompat) {
			return downloadCompletionAction{mode: completionGoBenchmark, cardLabelKey: "downloads.polystrata.go_benchmark", notifLabelKey: "notif.action.go_benchmark", onClick: func() { s.openLocalBenchmarkForTask(task, taskSelectionKindEngine) }}
		}
		return downloadCompletionAction{mode: completionDownloadModels, cardLabelKey: "downloads.action.download_compatible_models", notifLabelKey: "downloads.action.download_compatible_models", onClick: func() {
			run := func() {
				s.switchToLocalNode()
				e, registered := s.resolveLocalEngineForTask(task)
				callIf(!registered && s.service != nil, func() { go s.refresh(true) })
				s.browseModels(s.engineCatalogFamilyFor(e, true), pick(registered, e.Name, ""))
			}
			callIf(!s.guardLeaveSettings("models", run), run)
		}}
	}
	model, ok := s.matchRegisteredModelForTask(task)
	callIf(!ok, func() { model = inferModelAssetFromTask(task) })
	if _, ok := s.resolveLocalCompatibleEngineForModelTask(task, model); ok {
		return downloadCompletionAction{mode: completionGoBenchmark, cardLabelKey: "downloads.polystrata.go_benchmark", notifLabelKey: "notif.action.go_benchmark", onClick: func() { s.openLocalBenchmarkForTask(task, taskSelectionKindModel) }}
	}
	return downloadCompletionAction{mode: completionViewInstalled, cardLabelKey: "downloads.action.view_installed", notifLabelKey: "downloads.action.view_installed", onClick: func() {
		run := func() { s.switchToLocalNode(); s.browseInstalledModels("all", "") }
		callIf(!s.guardLeaveSettings("models", run), run)
	}}
}
func (s *viewState) renderDownloadCompletionAction(task core.DownloadTask) {
	if act := s.downloadCompletionActionFor(task); act.mode != completionNone && act.cardLabelKey != "" && act.onClick != nil {
		button(tr(act.cardLabelKey)).Disabled(s.busy).OnClick(s.act(act.onClick))
	}
}
func downloadCompletionSlotWidth(taskKind string) float32 {
	if taskKind == "engine_update" {
		return 0
	}
	return max(measuredMDButtonWidth(tr("downloads.polystrata.go_benchmark")), measuredMDButtonWidth(tr(pick(core.IsEngineDownloadKind(taskKind), "downloads.action.download_compatible_models", "downloads.action.view_installed"))))
}
func (s *viewState) pushDownloadDoneNotification(key string, task core.DownloadTask) {
	act := s.downloadCompletionActionFor(task)
	if act.mode == completionNone {
		return
	}
	var title, body string
	if task.Kind == "polystrata" {
		lbl := cmp.Or(trim(task.DisplayName), "PolyStrata")
		title, body = l10n.TR("desktop.notif.download.polystrata.done.title"), pick(act.mode == completionGoBenchmark, l10n.TRf("notif.download.polystrata.done.body", "label", lbl), l10n.TRf("notif.download.engine_done_need_models.body", "target", lbl))
	} else {
		kindLbl, name := l10n.TR(pick(core.IsEngineDownloadKind(task.Kind), "common.engine", "common.model")), cmp.Or(trim(task.DisplayName), trim(task.OutName))
		target := pick(name != "", l10n.TRf("desktop.notif.download.target", "kind", kindLbl, "name", name), kindLbl)
		title, body = l10n.TRf("desktop.notif.download.done.title", "kind", kindLbl), l10n.TRf(pick(act.mode == completionDownloadModels, "notif.download.engine_done_need_models.body", pick(act.mode == completionViewInstalled, "notif.download.model_done_installed.body", "notif.download.done.body")), "target", target)
	}
	s.pushActionNotification(key, title, body, design.StateSuccess, false, l10n.TR(act.notifLabelKey), act.onClick)
}
func (s *viewState) openLocalBenchmarkForTask(task core.DownloadTask, selKind taskSelectionKind) {
	run := func() {
		s.clearModelsReturn()
		s.switchToLocalNode()
		if s.roundWorkActive() || s.running() != nil {
			s.benchFlowOpen, s.benchmarksTab = true, benchmarksTabTasks
			s.navigateToNow("benchmarks", "")
			return
		}
		s.clearBenchmark()
		callIf(s.speed != nil, func() {
			s.speed.current, s.speed.opened, s.speed.selected, s.speed.sweep, s.speed.typeTab, s.speed.typeTabSeen = nil, nil, false, false, 0, 0
		})
		s.task.stage, s.focusedRun, s.resumeSource, s.failure = "prepare_candidate", "", nil, nil
		s.detailMu.Lock()
		s.requestedDetail = ""
		s.detailMu.Unlock()
		_, done := s.applyTaskBenchmarkSelection(task, selKind)
		s.recordCandidateSelection()
		s.skipAutoModelAdopt, s.pendingTaskSelection = !done, pick(!done, &pendingTaskBenchmarkSelection{task: task, kind: selKind, initialEngine: s.engine, initialModel: s.model}, (*pendingTaskBenchmarkSelection)(nil))
		callIf(!done && s.service != nil, func() { go s.refresh(true) })
		s.benchFlowOpen, s.benchmarksTab = true, benchmarksTabTasks
		s.navigateToNow("benchmarks", "")
	}
	callIf(!s.guardLeaveSettings("benchmarks", run), run)
}
func (s *viewState) applyPendingTaskBenchmarkSelection(prevEngineName, prevModelName, prevEnginePath, prevModelPath string) bool {
	pending := s.pendingTaskSelection
	if pending == nil || s.remoteView() || s.running() != nil {
		return false
	}
	if prevEngineName != pending.initialEngine || prevModelName != pending.initialModel {
		s.skipAutoModelAdopt, s.pendingTaskSelection = false, nil
		return false
	}
	applied, done := s.applyTaskBenchmarkSelection(pending.task, pending.kind)
	if done {
		s.skipAutoModelAdopt, s.pendingTaskSelection = false, nil
		callIf(applied, s.recordCandidateSelection)
		return applied
	}
	callIf(!applied, func() {
		s.reconcileSelectedEngine(prevEnginePath)
		s.reconcileSelectedModel(prevModelPath)
		setIf(&s.model, s.engine == "", "")
	})
	s.recordCandidateSelection()
	pending.initialEngine, pending.initialModel = s.engine, s.model
	return true
}
func (s *viewState) applyTaskBenchmarkSelection(task core.DownloadTask, selKind taskSelectionKind) (bool, bool) {
	if s.running() != nil {
		return false, false
	}
	if selKind == taskSelectionKindModel {
		if model, found := s.matchRegisteredModelForTask(task); found {
			if eng, ok := s.resolveLocalCompatibleEngineForModelTask(task, model); ok {
				s.engine, s.model = eng.Name, model.Name
				return true, true
			}
			return false, true
		}
		if eng, ok := s.resolveLocalCompatibleEngineForModelTask(task, inferModelAssetFromTask(task)); ok {
			s.engine, s.model = eng.Name, ""
			return true, false
		}
		return false, false
	}
	eng, matched := s.matchRegisteredEngineForTask(task)
	if !matched && task.Kind == "polystrata" && cleanMatchPath(emptyText(task.InstallationPath)) == "" && cleanMatchPath(emptyText(task.EnginePath)) == "" && cleanMatchPath(task.OutDir) == "" && trim(task.OutName) == "" {
		if e, ok := findFirstMatch(s.registry.Engines,
			func(e core.EngineAsset) bool {
				return e.Family == inferyard.PolystrataFamily && s.eligibility(e.Name).State == core.EngineCheckEligible
			},
			func(e core.EngineAsset) bool {
				return e.Family == inferyard.PolystrataFamily && s.eligibility(e.Name).State != core.EngineCheckIneligible
			}); ok {
			eng, matched = s.localEngineAssetForCompat(e), true
		}
	}
	if !matched || s.eligibility(eng.Name).State == core.EngineCheckIneligible {
		return false, matched
	}
	s.engine = eng.Name
	if wantModel := cleanMatchPath(emptyText(task.ModelConfigPath)); wantModel != "" {
		if m, ok := findOne(s.registry.Models, func(m core.ModelAsset) bool { return m.Available && cleanMatchPath(m.Path) == wantModel }); ok {
			s.model = pick(compatibleBenchmarkEngine(m, s.localEngineAssetForCompat(eng)), m.Name, "")
			return true, true
		}
		s.model = ""
		return true, false
	}
	compat := keepWhere(s.registry.Models, func(m core.ModelAsset) bool {
		return m.Available && compatibleBenchmarkEngine(m, s.localEngineAssetForCompat(eng))
	})
	setIf(&s.model, len(compat) == 1, orDefault(compat, nil).Name)
	setIf(&s.model, len(compat) != 1 && (s.model == "" || !slices.ContainsFunc(compat, func(m core.ModelAsset) bool { return m.Name == s.model })), "")
	return true, true
}

// Shared helpers used across engines, downloads, nodes & target_adapter.
func trim(s string) string                    { return strings.TrimSpace(s) }
func emptyTrim(p *string) string              { return strings.TrimSpace(emptyText(p)) }
func lowerTrim(s string) string               { return strings.ToLower(strings.TrimSpace(s)) }
func clampUnit(v float64) float64             { return math.Max(0, math.Min(1, v)) }
func stateCol(k design.StateKind) style.Color { return design.TokensOf().State.ForKind(k) }
func (s *viewState) act(fn func()) func()     { return func() { callIf(fn != nil, fn); s.notify() } }
func pushIf[T any](dst *[]T, ok bool, v T) {
	if ok {
		*dst = append(*dst, v)
	}
}
func setIf[T any](dst *T, ok bool, v T) {
	if ok {
		*dst = v
	}
}
func findOne[T any](xs []T, pred func(T) bool) (z T, ok bool) {
	if i := slices.IndexFunc(xs, pred); i >= 0 {
		return xs[i], true
	}
	return z, false
}
func findFirstMatch[T any](xs []T, preds ...func(T) bool) (z T, ok bool) {
	for _, p := range preds {
		if x, hit := findOne(xs, p); hit {
			return x, true
		}
	}
	return z, false
}
func orDefault[T any](xs []T, pred func(T) bool) (z T) {
	if len(xs) == 0 {
		return z
	}
	if pred != nil {
		if x, ok := findOne(xs, pred); ok {
			return x
		}
	}
	return xs[0]
}
func keepWhere[T any](xs []T, pred func(T) bool) (out []T) {
	for _, x := range xs {
		pushIf(&out, pred(x), x)
	}
	return out
}
func mapTo[T, U any](xs []T, fn func(T) U) []U {
	out := make([]U, len(xs))
	for i, x := range xs {
		out[i] = fn(x)
	}
	return out
}
func countWhere[T any](xs []T, pred func(T) bool) (n int) {
	for _, x := range xs {
		callIf(pred(x), func() { n++ })
	}
	return n
}
func hoverPressFg(c style.Color) []style.Attr {
	return []style.Attr{style.GroupHover(style.TextColor(c)), style.GroupPressed(style.TextColor(c))}
}
func mutedCaption(text string) ui.Element {
	t := design.TokensOf()
	return prettyText(text).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
}
func centerBox(w, h float32, child func()) ui.Element {
	return ui.Box().Style(style.Width(w), style.Height(h), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(child)
}
func decorIcon(icon func() *ui.SVG, sz float32, col style.Color) ui.Element {
	return design.Icon(icon).Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.TextColor(col)).Role(ui.RoleNone)
}
func tooltipRow(gap float32, fn func()) ui.Element {
	return design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(gap)), fn)
}
func keyedWrap(key string, tr style.Attr, fn func()) ui.Element {
	return ui.Box().Key(key).Style(style.NoShrink(true), tr).Children(fn)
}
func insetColumn(key string, fn func()) ui.Element {
	t := design.TokensOf()
	return design.ApplyMaterial(ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), design.MaterialInset).Children(fn)
}
func (s *viewState) copyCmdWell(cmd, tipKey, subject string) {
	t := design.TokensOf()
	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
		ui.Text(cmd).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Caption)).Selectable()
		cardGhostIconButton(remixicon.Copy, tr(tipKey)).OnClick(s.act(func() { s.copyDownloadText(tr(subject), cmd) }))
	})
}

// Guided install (PolyStrata / Strata / managed engine / engine_update) task cards & helpers.
func cleanMatchPath(p string) string { return pick(trim(p) != "", filepath.Clean(trim(p)), "") }
func isGuidedInstallTask(task core.DownloadTask) bool {
	return task.Kind == "polystrata" || task.Kind == "polystrata_model" || task.Kind == core.ManagedStrataInstallMode || task.Kind == "engine_update" || core.IsManagedEngineInstallTask(task)
}

var (
	polystrataPhaseLabelKeys      = []string{"downloads.polystrata.phase.preflight", "downloads.polystrata.phase.runtime", "downloads.polystrata.phase.setup", "downloads.polystrata.phase.verify"}
	polystrataModelPhaseLabelKeys = []string{"downloads.polystrata.phase.preflight", "common.action.download_model", "downloads.polystrata.phase.verify"}
	downloadFailureStageKeys      = map[string]string{
		"token": "downloads.failure_stage.token", "listing": "downloads.failure_stage.listing",
		"download_open": "downloads.failure_stage.download_open", "download_body": "downloads.failure_stage.download_body",
		"disk_write": "downloads.failure_stage.disk_write", "checksum": "downloads.failure_stage.checksum", "verify": "downloads.failure_stage.checksum",
	}
	polystrataStageMap      = map[string]int{"preflight": 0, "downloading_runtime": 1, "extracting": 1, "setup_engine": 2, "downloading_model": 3, "verifying": 3, "verifying_installation": 3}
	polystrataModelStageMap = map[string]int{"preflight": 0, "downloading_model": 1, "setup_engine": 1, "verifying": 2, "verifying_installation": 2}
	polystrataTaskKindKeys  = map[string]string{core.ManagedStrataInstallMode: "downloads.strata.task_kind", "polystrata_model": "common.model", "engine": "common.engine", "engine_update": "downloads.kind.engine_update"}
)

func polystrataTaskPhaseKeys(task core.DownloadTask) []string {
	if task.Kind == "engine" || task.Kind == "engine_update" {
		return mapTo(pick(task.Kind == "engine", core.ManagedEngineInstallStages, core.VenvEngineUpdateStages), func(s string) string { return "downloads.stage." + s })
	}
	return pick(task.Kind == "polystrata_model", polystrataModelPhaseLabelKeys, polystrataPhaseLabelKeys)
}
func polystrataStageIndex(kind, stage string) (int, bool) {
	if kind == "engine" || kind == "engine_update" {
		i := pick(kind == "engine_update" && stage == "upgrading", 1, slices.Index(pick(kind == "engine", core.ManagedEngineInstallStages, core.VenvEngineUpdateStages), stage))
		return i, i >= 0
	}
	idx, ok := pick(kind == "polystrata_model", polystrataModelStageMap, polystrataStageMap)[stage]
	return idx, ok
}
func polystrataPhaseIndex(task core.DownloadTask) int {
	n := len(polystrataTaskPhaseKeys(task))
	if task.State == "done" {
		return n
	}
	if task.Step != nil && (task.StepTotal == nil || *task.StepTotal == n) && *task.Step >= 1 && *task.Step <= n {
		return *task.Step - 1
	}
	if idx, ok := polystrataStageIndex(task.Kind, task.Stage); ok {
		return idx
	}
	return pick(task.Step != nil && derefOr(task.Step) > 0, min(max(derefOr(task.Step)-1, 0), n-1), 0)
}
func downloadFailureStageLabel(stage string) string {
	return pick(downloadFailureStageKeys[stage] != "", l10n.TR(downloadFailureStageKeys[stage]), cmp.Or(downloadStageLabel(stage), stage))
}
func remainingDownloadErrorDetails(details map[string]any) map[string]any {
	fs, extra := stringDetail(details, "failure_stage"), map[string]any{}
	for k, v := range details {
		s, isStr := v.(string)
		if k == "failure_cause" || k == "failure_stage" || k == "blockers" || k == "detail" || k == "log_tail" || k == "output_tail" || k == "output" || k == internalErrorScopeKey || (k == "stage" && fs != "" && isStr && s == fs) {
			continue
		}
		if k == "reason" && isStr && s != "" {
			extra[l10n.TR("downloads.error.reason_key")] = cmp.Or(conflictReasonLabel(s), human(s))
		} else {
			extra[k] = v
		}
	}
	return pick(len(details) == 0, (map[string]any)(nil), extra)
}

type preflightBlockerItem struct {
	code, message, fixCommand string
	requiredBytes, freeBytes  *int64
}

func blockerBytesPtr(v any) *int64 {
	var f float64
	switch n := v.(type) {
	case int64:
		return pick(n >= 0, &n, (*int64)(nil))
	case int:
		v64 := int64(n)
		return pick(n >= 0, &v64, (*int64)(nil))
	case float64:
		f = n
	case json.Number:
		if p, err := n.Int64(); err == nil && p >= 0 {
			return &p
		}
		nf, err := n.Float64()
		if err != nil {
			return nil
		}
		f = nf
	default:
		return nil
	}
	val := int64(f)
	return pick(!math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= math.MaxInt64, &val, (*int64)(nil))
}
func extractPreflightBlockers(details map[string]any) (out []preflightBlockerItem) {
	add := func(m map[string]any) {
		msg, code := trim(stringDetail(m, "message")), trim(stringDetail(m, "code"))
		pushIf(&out, msg != "" || code != "", preflightBlockerItem{code: code, message: msg, fixCommand: trim(stringDetail(m, "fix_command")), requiredBytes: blockerBytesPtr(m["required_bytes"]), freeBytes: blockerBytesPtr(m["free_bytes"])})
	}
	if list, ok := details["blockers"].([]map[string]any); ok {
		for _, m := range list {
			add(m)
		}
	} else if list, ok := details["blockers"].([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				add(m)
			}
		}
	}
	return out
}
func preflightBlockerBaseText(item preflightBlockerItem) string {
	if item.code != "" {
		if msg, ok := humanKnown(item.code); ok {
			return msg
		}
		if label := deviceLabel(item.code); label != "" && label != item.code {
			return label
		}
	}
	return cmp.Or(item.message, item.code)
}
func formatPreflightBlockerText(item preflightBlockerItem) string {
	base := trim(preflightBlockerBaseText(item))
	if item.requiredBytes == nil && item.freeBytes == nil {
		return base
	}
	p := strings.TrimSuffix(strings.TrimSuffix(base, "."), l10n.T(l10n.LanguageZhHans, "downloads.punctuation.period"))
	if item.freeBytes != nil && item.requiredBytes != nil {
		return l10n.TRf("downloads.blocker.disk_free_and_required", "prefix", p, "free", formatDownloadBytes(*item.freeBytes), "required", formatDownloadBytes(*item.requiredBytes))
	}
	return pick(item.requiredBytes != nil,
		l10n.TRf("downloads.blocker.disk_required", "prefix", p, "required", formatDownloadBytes(derefOr(item.requiredBytes))),
		l10n.TRf("downloads.blocker.disk_free", "prefix", p, "free", formatDownloadBytes(derefOr(item.freeBytes))))
}
func polystrataTaskKindLabel(kind string) string {
	return tr(cmp.Or(polystrataTaskKindKeys[kind], "downloads.polystrata.task_kind"))
}
func downloadLogTailKey(taskID, logPath string) string {
	return pick(trim(logPath) != "", "download:"+taskID+"\x00"+trim(logPath), "")
}
func (s *viewState) readDownloadLogSnippet(taskID, logPath string) string {
	if key := downloadLogTailKey(taskID, logPath); key != "" {
		snippet, _, _ := s.cachedLogTail(key, func() (string, error) { return readLogTail(logPath, 4096), nil })
		return snippet
	}
	return ""
}
func (s *viewState) polystrataInstallLogSection(taskID, logPath string, running bool) {
	t, open, follow := design.TokensOf(), pageWindowState("polystrata-log-open-"+taskID, func() bool { return false }), pageWindowState("polystrata-log-follow-"+taskID, newStreamFollowState)
	ui.Column().Key("polystrata-live-log-"+taskID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		ui.ButtonBase().Key("polystrata-log-toggle-"+taskID).Style(style.AlignSelf(style.Start), style.MinHeight(24), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, 0)).
			Group().Label(tr(pick(*open, "downloads.polystrata.log.hide", "downloads.polystrata.log.view"))).OnClick(s.act(func() { *open = !*open; callIf(*open, follow.jumpToLatest) })).Children(func() {
			hCenter(t.Space.Rel.Atomic, func() {
				decorIcon(pick(*open, remixicon.ChevronDown, remixicon.ChevronRight), 13, t.Color.FgSecondary).Style(hoverPressFg(t.Color.FgPrimary)...)
				ui.Text(tr("downloads.polystrata.log.title")).Style(append([]style.Attr{style.FontWeight(500), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.SingleLine(true)}, hoverPressFg(t.Color.FgPrimary)...)...)
			})
		})
		collapseReveal("polystrata-live-log-body-"+taskID, *open, 0, func() {
			snippet := s.readDownloadLogSnippet(taskID, logPath)
			logBuf := s.streams.Sync("log-polystrata-"+taskID, snippet, running)
			streaming := logBuf.Streaming() || !logBuf.Settled()
			follow.sync(streaming)
			follow.watchScroll(func() bool { return streaming })
			ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.SM), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Children(func() {
				fillRow(t.Space.Rel.Tight, func() {
					logBase, sz := filepath.Base(logPath), max(11, t.Type.Caption-1)
					design.TooltipIfTruncated(ui.Text(logBase).Style(style.FontSize(sz), style.TextColor(t.Color.FgTertiary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), logBase, logPath, sz, false)
					callIf(snippet != "", func() {
						copyBtn := ui.ButtonBase().Style(style.NoShrink(true), style.MinHeight(24), style.Padding(t.Space.Inset.ControlY), style.Radius(t.Radius.XS)).Group().Label(tr("downloads.polystrata.log.copy_label"))
						applyHoverPressBg(copyBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
							hCenter(t.Space.Rel.Atomic, func() {
								decorIcon(remixicon.Copy, 11, t.Color.FgTertiary).Style(hoverPressFg(t.Color.FgSecondary)...)
								ui.Text(tr("common.copy")).Style(append([]style.Attr{style.FontSize(sz), style.TextColor(t.Color.FgTertiary), style.SingleLine(true)}, hoverPressFg(t.Color.FgSecondary)...)...)
							})
						}).OnClick(s.act(func() { s.copyDownloadText(tr("downloads.copy_subject.install_log"), snippet) }))
					})
				}).Style(style.MinHeight(24), style.Justify(style.SpaceBetween))
				logHost := ui.Column().Key("polystrata-log-host-"+taskID).Style(style.Width(style.Fill), style.Height(168)).Busy(streaming)
				logHost.Children(func() {
					sc := ui.ScrollView().Key("polystrata-log-scroll-"+taskID).TrackScroll(follow.scrollState()).Scrollbars(false).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Padding(0, scrollbarGutter, 0, 0))
					sc.Children(func() {
						if snippet == "" {
							prettyText(tr("downloads.polystrata.log.empty")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary))
						} else {
							design.StreamText(logBuf.VisibleText(), design.StreamTextOptions{Key: "polystrata-log-" + taskID, Font: ui.Font{Family: "monospace", Size: max(11, t.Type.Caption-0.5), Lang: uiLang()}, Color: t.Color.FgSecondary, Dark: currentTheme().Dark, Reduced: !design.MotionAnimated(), Selectable: true, Buffer: logBuf})
						}
					})
					design.RenderOverlayScrollbars(logHost, sc, design.OverlayScrollbarOptions{Key: "polystrata-log-" + taskID, Scroll: follow.scrollState(), Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: t.Color.Sunken})
					ui.Show(follow.showJumpButton, func() { renderJumpToLatestPill("jump-polystrata-log-"+taskID, follow.jumpToLatest) })
				})
			})
		})
	})
}

type cancellingDownloadsState struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (c *cancellingDownloadsState) set(id string, active bool) {
	callIf(c != nil && id != "", func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		callIf(active, func() { setMap(&c.ids, id, true) })
		callIf(!active, func() { delete(c.ids, id) })
	})
}
func (c *cancellingDownloadsState) has(id string) bool {
	if c == nil || id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[id]
}
func cancellingDownloadsStore() *cancellingDownloadsState {
	return pageWindowState("pages.cancelling_downloads", func() cancellingDownloadsState { return cancellingDownloadsState{ids: map[string]bool{}} })
}
func (s *viewState) polystrataDownloadTaskCard(task core.DownloadTask) {
	c, t, name, loc := ui.Current(), design.TokensOf(), downloadDisplayName(task), design.ContextLocale()
	running, cancelStore := !terminal(task.State) || (s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == task.TaskId), cancellingDownloadsStore()
	callIf(terminal(task.State), func() { cancelStore.set(task.TaskId, false) })
	cancelling, logPath, hasTotal := !terminal(task.State) && cancelStore.has(task.TaskId), emptyTrim(task.LogPath), derefOr(task.TotalBytes) > 0
	ratio, barLabel := pick(hasTotal, progressValue(task.DownloadedBytes, task.TotalBytes), -1.0), tr(pick(hasTotal, "downloads.progress.download_label", "common.task.download_activity"))
	callIf(task.OverallPercent != nil || task.Percent != nil, func() {
		isOverall := task.OverallPercent != nil
		ratio = clampUnit(pick(isOverall, derefOr(task.OverallPercent), derefOr(task.Percent)) / 100)
		barLabel = tr(pick(!isOverall && hasTotal, "downloads.progress.download_label", "downloads.progress.install_label"))
	})
	stateMinW := dotBadgeMinWidth(c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2, tr("downloads.badge.installing"), tr("downloads.badge.installed"), stateLabelFor(loc, "cancelling"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"))
	dismissW, cancelW, retryW := squareIconButtonSize(), measuredMDButtonWidth(tr("downloads.polystrata.cancel_install")), max(measuredMDButtonWidth(tr("downloads.polystrata.resume_install")), measuredMDButtonWidth(tr("downloads.polystrata.retry_install")))
	slotW, phaseLabels := pick(task.Kind != "engine_update", max(cancelW, max(retryW, downloadCompletionSlotWidth(task.Kind))+t.Space.Rel.Tight+dismissW), max(cancelW, dismissW)), mapTo(polystrataTaskPhaseKeys(task), tr)
	ui.Column().Key(task.TaskId).Label(name).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			renderDownloadIconAndDot("dl-dots-"+task.TaskId, pick(task.Kind == "polystrata_model", "model", "engine"), name, task.Stage, task.State, running, ratio)
			truncTextMiddle(name, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			smBadge(polystrataTaskKindLabel(task.Kind), design.StateNeutral, badgeOutline)
			bs := pick(cancelling, "cancelling", task.State)
			smBadge(pick(bs == "done", l10n.TR("downloads.badge.installed"), pick(bs == "cancelling" || bs == "failed" || bs == "cancelled", stateLabel(bs), l10n.TR("downloads.badge.installing"))),
				pick(bs == "done", design.StateSuccess, pick(bs == "cancelling", design.StateWarning, pick(bs == "failed" || bs == "cancelled", downloadStateKind(bs), design.StateActive))), badgeSoft).Style(style.MinWidth(stateMinW))
			ui.Box().Style(style.Grow(1))
			hShrink(t.Space.Rel.Tight, func() {
				if running {
					s.destructiveDialog(destructiveOption{kind: destructiveCancelDownload, id: task.TaskId, label: tr("downloads.polystrata.cancel_install"), confirmLabel: tr("downloads.polystrata.cancel_install_confirm"), dismissLabel: tr("downloads.polystrata.resume_install"), prompt: tr("downloads.polystrata.cancel_install_prompt"), disabled: s.busy || cancelling}, s.act(func() {
						cancelStore.set(task.TaskId, true)
						s.workDownload(func() (string, *core.ApiError) {
							_, e := s.service.CancelDownload(task.TaskId)
							callIf(e != nil, func() { cancelStore.set(task.TaskId, false) })
							return l10n.TR("downloads.polystrata.toast.cancel_requested"), e
						})
					}))
					return
				}
				switch task.State {
				case "done":
					s.renderDownloadCompletionAction(task)
				case "failed", "cancelled":
					callIf(task.Kind != "engine_update", func() {
						cancelled := task.State == "cancelled"
						button(tr(pick(cancelled, "downloads.polystrata.resume_install", "downloads.polystrata.retry_install"))).Disabled(s.busy || s.downloadRetryActive(task)).OnClick(s.act(func() {
							s.workDownload(func() (string, *core.ApiError) {
								_, e := s.service.RetryDownload(task.TaskId)
								return l10n.TR(pick(cancelled, "downloads.polystrata.toast.resumed", "downloads.polystrata.toast.retried")), e
							})
						}))
					})
				default:
					return
				}
				dismissLabel := tr("downloads.action.dismiss")
				outlineIconButton(remixicon.X, dismissLabel).Label(dismissLabel + " · " + name).OnClick(s.act(func() { s.dismissDownloadTask(task) }))
			}).Style(style.MinWidth(slotW), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Justify(style.End))
		}).Style(style.Width(style.Fill), style.MinWidth(0))
		collapseReveal("polystrata-running-"+task.TaskId, running, t.Space.Rel.Tight, func() {
			phaseProgress(phaseProgressOptions{Labels: phaseLabels, Current: polystrataPhaseIndex(task), RowLabel: tr("downloads.polystrata.phase_row_label")})
			byteParts := nonEmptyStrings(pick(hasTotal, formatDownloadBytes(task.DownloadedBytes)+" / "+formatDownloadBytes(derefOr(task.TotalBytes)), pick(task.DownloadedBytes > 0, formatDownloadBytes(task.DownloadedBytes), "")))
			if len(byteParts) > 0 && derefOr(task.BytesPerSecond) > 0 {
				byteParts = append(byteParts, formatRate(*task.BytesPerSecond))
				pushIf(&byteParts, hasTotal && task.DownloadedBytes < derefOr(task.TotalBytes), trf("downloads.eta.remaining", "eta", formatDownloadETA(float64(max(0, derefOr(task.TotalBytes)-task.DownloadedBytes))/(*task.BytesPerSecond))))
			}
			hRow(0, func() {
				attrs := []style.Attr{style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)}
				if status := strings.Join(byteParts, " · "); status != "" {
					design.TooltipIfTruncated(ui.Text(status).Style(attrs...), status, status, t.Type.ShellLabel, false)
					return
				}
				sig, initial := liveElapsedSignal(safeCurrentContext(), cmp.Or(task.StageStartedAt, task.StartedAt), func(elapsed time.Duration) string {
					return l10n.Tf(loc, "common.elapsed.running", "duration", formatDownloadETA(max(1, elapsed.Seconds())))
				}, nil)
				if sig != nil {
					design.TooltipIfTruncated(ui.Textf("%s", sig).Style(attrs...), initial, initial, t.Type.ShellLabel, false)
				} else if initial != "" {
					design.TooltipIfTruncated(ui.Text(initial).Style(attrs...), initial, initial, t.Type.ShellLabel, false)
				}
			}).Style(style.MinWidth(0), style.MinHeight(shellLabelLineHeight()))
			progressBar(ratio, barLabel).Style(style.Height(4))
			live := emptyTrim(task.Detail)
			for lines, i := strings.Split(pick(live == "", s.readDownloadLogSnippet(task.TaskId, logPath), ""), "\n"), 0; live == "" && i < len(lines); i++ {
				live = trim(lines[len(lines)-1-i])
			}
			hRow(0, func() {
				callIf(live != "", func() {
					sz := max(10, t.Type.ShellLabel-1)
					design.TooltipIfTruncated(ui.Text(live).Style(style.Font("monospace"), style.FontSize(sz), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true)), live, live, sz, false)
				})
			}).Style(style.MinWidth(0), style.MinHeight(shellLabelLineHeight()))
		})
		collapseReveal("polystrata-failed-phase-"+task.TaskId, !running && task.State == "failed", 0, func() {
			failedIdx := min(polystrataPhaseIndex(task), len(phaseLabels)-1)
			if task.Error != nil {
				if idx, ok := polystrataStageIndex(task.Kind, stringDetail(task.Error.Details, "failure_stage")); ok {
					failedIdx = idx
				}
			}
			phaseProgress(phaseProgressOptions{Labels: phaseLabels, Current: failedIdx, Failed: true, RowLabel: tr("downloads.polystrata.phase_row_label")})
		})
		collapseReveal("polystrata-error-"+task.TaskId, task.Error != nil, 0, func() { err, k := s.downloadErrorForTask(task); s.downloadErrorViewWithOptions(err, false, false, k) })
		collapseReveal("polystrata-log-"+task.TaskId, logPath != "" && (running || task.State == "failed") && s.readDownloadLogSnippet(task.TaskId, logPath) != "", 0, func() { s.polystrataInstallLogSection(task.TaskId, logPath, running) })
		if task.Kind == "polystrata" {
			hint := ""
			if task.State == "failed" && task.Error != nil {
				stage, cause := stringDetail(task.Error.Details, "failure_stage"), stringDetail(task.Error.Details, "failure_cause")
				inRuntime := task.Stage == "downloading_runtime" || stage == "downloading_runtime" || stage == "download_open" || stage == "download_body" || slices.Contains(task.Error.Limitations, "engine_acquire_incomplete")
				setIf(&hint, inRuntime && (cause == "connection_error" || cause == "network_timeout"), l10n.TR(pick(emptyTrim(s.settings.Settings.DownloadProxy) != "", "downloads.polystrata.proxy_hint.configured", "downloads.polystrata.proxy_hint.unconfigured")))
			}
			collapseReveal("polystrata-proxy-guidance-reveal-"+task.TaskId, hint != "", 0, func() {
				insetColumn("polystrata-proxy-guidance-"+task.TaskId, func() {
					secondaryCaption(hint)
					outlineButton(tr("downloads.polystrata.proxy_hint.action")).Label(trf("downloads.polystrata.proxy_hint.action_label", "taskId", task.TaskId)).OnClick(s.act(s.openGeneralSettings))
				})
			})
		}
		s.modelMirrorFallbackNotice(task)
	})
}
