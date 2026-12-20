package pages

import (
	"cmp"
	"context"
	"fmt"
	"inferyard/studio/internal/design"
	"net/url"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type downloadsUIState struct {
	activeTab                                        int
	hostPlatform                                     string
	selectedRelease, selectedPlatform, selectedBuild map[string]string
	drawerStableOnly, engineDrawerOpen               bool
	engineDrawerFamilyID                             string
	modelSource, polystrataModelSource               string
	sourceCustomized                                 bool
	modelDrawerOpen                                  bool
	modelDrawerID, customEngineURL, customModelURL   string
	customModelResolve                               *modelResolveState
	execHooks                                        *modelDownloadExecHooks
}

func (s *viewState) ensureDownloadsUI() *downloadsUIState {
	defaultSource := s.effectiveDownloadSource()
	if s.downloadsUI == nil {
		s.downloadsUI = &downloadsUIState{modelSource: defaultSource, polystrataModelSource: defaultSource}
	}
	st := s.downloadsUI
	if st.selectedRelease == nil {
		st.selectedRelease = map[string]string{}
	}
	if st.selectedPlatform == nil {
		st.selectedPlatform = map[string]string{}
	}
	if st.selectedBuild == nil {
		st.selectedBuild = map[string]string{}
	}
	if st.modelSource != core.DownloadSourceModelScope && st.modelSource != core.DownloadSourceHuggingFace {
		st.modelSource = defaultSource
	}
	if st.polystrataModelSource != core.DownloadSourceModelScope && st.polystrataModelSource != core.DownloadSourceHuggingFace && st.polystrataModelSource != "auto" {
		st.polystrataModelSource = defaultSource
	}
	if st.customModelResolve == nil {
		st.customModelResolve = &modelResolveState{mailbox: &modelResolveMailbox{}}
	} else if st.customModelResolve.mailbox == nil {
		st.customModelResolve.mailbox = &modelResolveMailbox{}
	}
	return st
}

func (s *viewState) downloadsHostPlatform() string {
	return cmp.Or(strings.TrimSpace(s.ensureDownloadsUI().hostPlatform), core.CurrentPlatform())
}

func (s *viewState) engineCatalogRegistry() *core.EngineCatalogRegistry {
	if s.engineCatalog != nil {
		return s.engineCatalog
	}
	return core.DefaultEngineCatalog()
}

func (st *downloadsUIState) openEngineDrawer(familyID, releaseID, platform, buildID string) {
	st.modelDrawerOpen, st.engineDrawerOpen, st.engineDrawerFamilyID = false, true, familyID
	if releaseID != "" {
		st.selectedRelease[familyID] = releaseID
	}
	if platform != "" {
		st.selectedPlatform[familyID] = platform
	}
	if buildID != "" {
		st.selectedBuild[familyID] = buildID
	}
}

func (st *downloadsUIState) openModelDrawer(entryID string) {
	st.engineDrawerOpen, st.modelDrawerOpen, st.modelDrawerID = false, true, entryID
}

func (st *downloadsUIState) applyDefaultModelSource(source string) {
	n := core.NormalizeDownloadSource(source)
	st.modelSource, st.polystrataModelSource, st.sourceCustomized = n, n, false
}

func (st *downloadsUIState) setDirectModelSource(source string) {
	n := core.NormalizeDownloadSource(source)
	st.modelSource, st.polystrataModelSource, st.sourceCustomized = n, n, true
}

func (st *downloadsUIState) setPolystrataModelSource(source string) {
	if source != core.DownloadSourceModelScope && source != core.DownloadSourceHuggingFace {
		source = "auto"
	} else {
		st.modelSource = source
	}
	st.polystrataModelSource, st.sourceCustomized = source, true
}

func (s *viewState) downloadActive(kind string) bool {
	for _, task := range s.downloads {
		if (task.Kind == kind || kind == "engine" && task.Kind == "engine_install") && task.State == "downloading" {
			return true
		}
	}
	return false
}

func (s *viewState) acquireModelSource(source, tokenEnv string) {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" || !core.IsSupportedModelURL(trimmed) || (tokenEnv != "" && !environmentName.MatchString(tokenEnv)) {
		return
	}
	s.workDownload(func() (string, *core.ApiError) {
		_, e := s.service.CreateOrResolveModelDownload(s.ctx, core.CreateDownloadRequest{SourceUrl: trimmed}, tokenEnv)
		return l10n.TR("downloads.toast.queued"), e
	})
}

func (s *viewState) acquireEngine(source, name string) {
	if downloadURLError(source) != "" {
		return
	}
	s.workDownload(func() (string, *core.ApiError) {
		_, e := s.service.CreateEngineDownload(source, name)
		return l10n.TR("downloads.toast.queued"), e
	})
}

func (s *viewState) acquireManagedEngine(family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild) {
	req := core.ManagedEngineInstallRequest{Family: family.ID, ReleaseID: release.ID, BuildID: build.ID}
	s.workDownload(func() (string, *core.ApiError) {
		_, e := s.service.CreateManagedEngineInstall(s.ctx, req)
		return l10n.TR("downloads.toast.queued"), e
	})
}

func (s *viewState) copyDownloadText(label, value string) {
	s.copyDownloadTextThen(label, value, nil)
}

func (s *viewState) copyDownloadTextThen(label, value string, onCopied func()) {
	s.copyToClipboard(value, l10n.TRf("downloads.toast.copied", "label", label), l10n.TRf("downloads.toast.copy_failed", "label", label), onCopied)
}

func (s *viewState) openDownloadURL(_, rawURL string) {
	c := ui.Current()
	if !strings.HasPrefix(rawURL, "https://") {
		return
	}
	c.OpenURLThen(rawURL, func(err error) {
		if err != nil {
			s.enqueueErrorToast(l10n.TR("downloads.toast.open_url_failed"))
		}
	})
}

func downloadURLError(value string) string {
	if value == "" {
		return ""
	}
	if u, err := url.Parse(strings.TrimSpace(value)); err != nil || u.Scheme != "https" || u.Host == "" {
		return l10n.TR("downloads.validation.https_url")
	}
	return ""
}

func catalogHumanSize(bytes int64) string {
	switch {
	case bytes <= 0:
		return l10n.TR("downloads.size.unknown")
	case bytes >= 1073741824:
		return fmt.Sprintf("%.2f GiB", float64(bytes)/1073741824)
	case bytes >= 1048576:
		return fmt.Sprintf("%.2f MiB", float64(bytes)/1048576)
	case bytes >= 1024:
		return fmt.Sprintf("%.1f KiB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%d B", bytes)
}

func (s *viewState) downloadsModelsTab() {
	st, t := s.ensureDownloadsUI(), design.TokensOf()
	vStack(t.Space.Rel.Section, func() {
		s.renderLocalUnifiedModelCatalog(st)
		s.customModelURLFold(st)
	}).Key("downloads-models-tab")
}

func (s *viewState) customModelURLFold(st *downloadsUIState) {
	t, resState := design.TokensOf(), st.customModelResolve
	urlSig := bindSignal(&st.customModelURL, false)
	tokenSig := bindSignal(&s.tokenEnv, false)
	design.FoldKeyed("downloads-custom-model-url", tr("downloads.models.custom_url_fold"), func() {
		syncResolve := func(trimmed, tokenEnv string) {
			if resState.source != trimmed || resState.tokenEnv != tokenEnv {
				resState.invalidate(trimmed, tokenEnv)
			}
			resState.mailbox.mu.Lock()
			pending := resState.mailbox.pending
			resState.mailbox.pending = nil
			resState.mailbox.mu.Unlock()
			if pending != nil && pending.reqID == resState.reqID && pending.source == trimmed && pending.tokenEnv == tokenEnv {
				resState.resolving, resState.resolved, resState.errText = false, pending.resolved, pending.errText
			}
		}

		vStack(t.Space.Rel.Tight, func() {
			submitCustomModel := func() {
				trimmed, tokenEnv := strings.TrimSpace(urlSig.Peek()), tokenSig.Peek()
				st.customModelURL, s.tokenEnv = urlSig.Peek(), tokenEnv
				syncResolve(trimmed, tokenEnv)
				urlValid := trimmed != "" && customModelURLError(trimmed) == "" && tokenNameError(tokenEnv) == ""
				if s.busy || !urlValid {
					s.notify()
					return
				}
				src := trimmed
				if resState.resolved != nil && resState.resolved.PinnedURL != "" {
					src = resState.resolved.PinnedURL
				}
				s.requestModelDownload(localCustomModelDownloadIntent(src, tokenEnv, resState.resolved))
				s.notify()
			}
			monoFieldWithSubmit(tr("downloads.models.custom_url_label"), tr("downloads.models.custom_url_desc"), "", customModelURLError(st.customModelURL), &st.customModelURL, submitCustomModel)
			design.FoldKeyed("downloads-custom-model-auth", tr("downloads.models.auth_fold"), func() {
				monoFieldWithSubmit(tr("downloads.models.token_env_label"), tr("downloads.models.token_env_desc"), "", tokenNameError(s.tokenEnv), &s.tokenEnv, submitCustomModel)
			})
			syncCustomModelInputs := func() (string, string) {
				rawURL, tokenEnv := urlSig.Get(), tokenSig.Get()
				st.customModelURL, s.tokenEnv = rawURL, tokenEnv
				trimmed := strings.TrimSpace(rawURL)
				syncResolve(trimmed, tokenEnv)
				return trimmed, tokenEnv
			}
			ui.Dynamic(func() {
				trimmed, tokenEnv := syncCustomModelInputs()
				tokenOK := tokenNameError(tokenEnv) == ""
				urlValid := trimmed != "" && customModelURLError(trimmed) == "" && tokenOK
				canResolve := !s.busy && !resState.resolving && trimmed != "" && core.IsResolvableModelURL(trimmed) && tokenOK
				dialogActionsRow(func() {
					outlineButton(tr("downloads.models.resolve_url")).Disabled(!canResolve).OnClick(func() {
						s.triggerModelResolve(resState, trimmed, tokenEnv)
						s.notify()
					})
					primaryButton(tr("common.action.download_model")).Label(tr("downloads.models.download_custom_label")).Disabled(s.busy || !urlValid).OnClick(submitCustomModel)
				})
			})
			ui.DynamicOn(func() bool {
				syncCustomModelInputs()
				return resState.resolving || resState.errText != "" || resState.resolved != nil
			}, func(show bool) {
				collapseReveal("custom-model-resolution-reveal", show, 0, func() {
					ui.Dynamic(func() {
						syncCustomModelInputs()
						ui.Column().Key("custom-model-resolution-body").Style(style.Width(style.Fill), sizeHeightTransition()).Children(func() {
							switch {
							case resState.resolving:
								prettyText(tr("downloads.models.resolving")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
							case resState.errText != "":
								prettyText(resState.errText).Style(style.FontSize(t.Type.Caption), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)))
							case resState.resolved != nil:
								sizeText := tr("downloads.size.unknown")
								if resState.resolved.Bytes != nil && *resState.resolved.Bytes > 0 {
									sizeText = catalogHumanSize(*resState.resolved.Bytes)
								}
								design.ApplyMaterial(ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), design.MaterialInset).Children(func() {
									ui.Text(trf("downloads.models.resolved_revision", "revision", resState.resolved.Revision)).Selectable().Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"))
									captionNum(trf("downloads.models.resolved_file", "filename", resState.resolved.Filename, "size", sizeText))
									hRow(t.Space.Rel.Atomic, func() {
										secondaryCaption(trf("downloads.models.resolved_pinned_url", "url", resState.resolved.PinnedURL)).Style(style.Grow(1), style.MinWidth(0)).Selectable()
										outlineIconButton(remixicon.Copy, tr("downloads.models.copy_pinned_url")).Style(style.NoShrink(true)).OnClick(func() {
											s.copyDownloadText(tr("downloads.copy_subject.pinned_url"), resState.resolved.PinnedURL)
											s.notify()
										})
									})
								})
							}
						})
					})
				})
			})
		})
	})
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
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
	st.reqID++
	st.source, st.tokenEnv, st.resolving, st.resolved, st.errText = source, tokenEnv, false, nil, ""
	if st.mailbox != nil {
		st.mailbox.mu.Lock()
		st.mailbox.latest, st.mailbox.pending = st.reqID, nil
		st.mailbox.mu.Unlock()
	}
}

func customModelURLError(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	if err := downloadURLError(trimmed); err != "" {
		return err
	}
	return pick(core.IsSupportedModelURL(trimmed), "", l10n.TR("downloads.validation.model_url"))
}

func (s *viewState) triggerModelResolve(st *modelResolveState, source, tokenEnv string) {
	if st.mailbox == nil {
		st.mailbox = &modelResolveMailbox{}
	}
	st.invalidate(source, tokenEnv)
	if s.service == nil {
		st.errText = l10n.TR("downloads.resolve.service_not_ready")
		return
	}
	parent := s.ctx
	if parent == nil {
		parent = context.Background()
	}
	reqCtx, cancel := context.WithCancel(parent)
	st.cancel, st.resolving = cancel, true
	reqID, mailbox := st.reqID, st.mailbox
	go func() {
		defer cancel()
		res, apiErr := s.service.ResolveModelURL(reqCtx, source, tokenEnv)
		outcome := &modelResolveOutcome{reqID: reqID, source: source, tokenEnv: tokenEnv}
		if apiErr != nil {
			msg := cmp.Or(apiErr.Message, human(apiErr.Code))
			if cause, ok := apiErr.Details["failure_cause"].(string); ok && cause != "" {
				msg = l10n.TRf("downloads.resolve.error_with_cause", "message", msg, "cause", human(cause))
			}
			outcome.errText = msg
		} else {
			outcome.resolved = &res
		}
		mailbox.mu.Lock()
		stale := mailbox.latest != reqID
		if !stale {
			mailbox.pending = outcome
		}
		mailbox.mu.Unlock()
		if !stale && reqCtx.Err() == nil {
			s.updateViewIfActive(func() {})
		}
	}()
}
