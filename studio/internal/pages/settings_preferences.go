package pages

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

const (
	mainFontSizeFactor = design.MainFontSizeFactor
	fontSizeStepScale  = design.FontSizeStepScale
)

type studioFontSizeSpec = design.FontSizeSpec

var (
	languageOptions = []struct{ value, labelKey string }{
		{core.LanguageSystem, "common.follow_system"},
		{core.LanguageEn, "settings.language.en"},
		{core.LanguageZhHans, "settings.language.zh_hans"},
	}

	downloadSourceOptions = []struct{ value, label string }{
		{core.DownloadSourceModelScope, "ModelScope"},
		{core.DownloadSourceHuggingFace, "Hugging Face"},
	}
)

func setActiveFontSize(size string)                      { design.SetDefaultFontSize(size) }
func activeFontSize() string                             { return design.DefaultFontSize() }
func studioFontSizeSpecs() []studioFontSizeSpec          { return design.AllFontSizeSpecs() }
func studioFontSizeSpecFor(id string) studioFontSizeSpec { return design.FontSizeSpecFor(id) }
func applyStudioFontSize(paletteFontSize float32) float32 {
	return design.ApplyFontSize(paletteFontSize)
}

func fontSizeFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.FontSize, v.Settings.FontSize, core.NormalizeFontSize)
}

func (s *viewState) loadFontSizeSettings(v core.SettingsResponse) {
	if !s.fontSizePersist.saving {
		s.fontSizeMode = fontSizeFromSettings(v)
		setActiveFontSize(s.fontSizeMode)
	}
}

func (s *viewState) fontSizeRow(c *ui.Context) {
	t := tokens(c)
	selected := core.NormalizeFontSize(s.fontSizeMode)
	chosen, fieldLabel := selected, tr(c, "settings.appearance.font_size_label")
	specs := studioFontSizeSpecs()
	options := make([]components.NativeSelectOption[string], len(specs))
	for i, spec := range specs {
		options[i] = components.NativeSelectOption[string]{Value: spec.ID, Label: tr(c, spec.LabelKey)}
	}
	hWrap(c, t.Density.Row, func() {
		lblEl := ui.Text(c, fieldLabel).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(120).SingleLine()
		studioTooltipIfTruncated(c, lblEl, fieldLabel, fieldLabel, t.Type.Body, false)
		segmentedControl(c, fieldLabel, &chosen, options)
		if chosen != selected {
			s.changeFontSizeMode(chosen)
		}
	}).MinWidth(0).Padding(t.Density.Tight, 0, 0, 0)
}

func (s *viewState) changeFontSizeMode(size string) {
	next := core.NormalizeFontSize(size)
	if next == core.NormalizeFontSize(s.fontSizeMode) {
		return
	}
	s.fontSizeMode = next
	setActiveFontSize(next)
	if s.win != nil {
		s.win.Invalidate()
	}
	s.fontSizePersist.persist(s, settingPersistSpec[string]{
		key: "font_size", value: next, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.FontSize, s.settings.Effective.FontSize = saved.Settings.FontSize, fontSizeFromSettings(saved)
		},
		apply: func(resp core.SettingsResponse) {
			s.fontSizeMode = fontSizeFromSettings(resp)
			setActiveFontSize(s.fontSizeMode)
		},
		rollback: func(*core.SettingsResponse, string) {
			s.fontSizeMode = fontSizeFromSettings(s.settings)
			setActiveFontSize(s.fontSizeMode)
		},
	})
}

func normalizeLanguageMode(mode string) string { return core.NormalizeLanguage(mode) }

func languageFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.Language, v.Settings.Language, normalizeLanguageMode)
}

func (s *viewState) syncNativeLocaleIfNeeded() {
	mode := normalizeLanguageMode(s.languageMode)
	if s.appliedLanguageMode == mode {
		return
	}
	if s.applyNativeLocale != nil {
		s.appliedLanguageMode = mode
		s.applyNativeLocale(mode)
		return
	}
	if s.win == nil {
		return
	}
	s.appliedLanguageMode = mode
	syncNativeLocale(mode)
}

func (s *viewState) loadLanguageSettings(v core.SettingsResponse) {
	if !s.languagePersist.saving {
		s.languageMode = languageFromSettings(v)
		s.syncNativeLocaleIfNeeded()
	}
}

func (s *viewState) languageSettingRow(c *ui.Context) {
	selected, idx := normalizeLanguageMode(s.languageMode), 0
	options := make([]components.NativeSelectOption[int], len(languageOptions))
	for i, opt := range languageOptions {
		if opt.value == selected {
			idx = i
		}
		options[i] = components.NativeSelectOption[int]{Label: tr(c, opt.labelKey), Value: i}
	}
	desc := ""
	if selected == core.LanguageSystem {
		desc = trf(c, "settings.language.current", "language", l10n.ResolvedLanguageName(contextLocale(c)))
	}
	prev, t := idx, tokens(c)
	hWrap(c, t.Density.Section, func() {
		ui.Column(c).Grow(1).MinWidth(180).Gap(t.Density.Hairline).Children(func() {
			balancedText(c, tr(c, "settings.language.heading")).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
			ui.Box(c).FillWidth().MinWidth(0).MinHeight(captionLineHeight(c)).Children(func() {
				if desc != "" {
					descEl := ui.Text(c, desc).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
					studioTooltipIfTruncated(c, descEl, desc, desc, t.Type.Caption, false)
				}
			})
		})
		segmentedControl(c, tr(c, "settings.language.label"), &idx, options)
	}).MinWidth(0)
	if idx != prev && idx >= 0 && idx < len(languageOptions) {
		s.changeLanguageMode(languageOptions[idx].value)
	}
}

func (s *viewState) changeLanguageMode(mode string) {
	next := normalizeLanguageMode(mode)
	if next == normalizeLanguageMode(s.languageMode) {
		return
	}
	s.languageMode = next
	s.syncNativeLocaleIfNeeded()
	s.languagePersist.persist(s, settingPersistSpec[string]{
		key: "language", value: next, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.Language, s.settings.Effective.Language = saved.Settings.Language, languageFromSettings(saved)
		},
		apply: func(resp core.SettingsResponse) {
			s.languageMode = languageFromSettings(resp)
			s.syncNativeLocaleIfNeeded()
		},
		rollback: func(*core.SettingsResponse, string) {
			s.languageMode = languageFromSettings(s.settings)
			s.syncNativeLocaleIfNeeded()
		},
	})
}

func downloadSourceFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.DownloadSource, v.Settings.DownloadSource, core.NormalizeDownloadSource)
}

func (s *viewState) effectiveDownloadSource() string {
	if strings.TrimSpace(s.downloadSource) != "" {
		return core.NormalizeDownloadSource(s.downloadSource)
	}
	return downloadSourceFromSettings(s.settings)
}

func (s *viewState) syncDefaultDownloadSource(source string) {
	s.downloadSource = source
	if s.downloadsUI != nil && !s.downloadsUI.sourceCustomized {
		s.downloadsUI.applyDefaultModelSource(source)
	}
}

func (s *viewState) loadDownloadSourceSettings(v core.SettingsResponse) {
	if !s.downloadSourcePersist.saving {
		s.syncDefaultDownloadSource(downloadSourceFromSettings(v))
	}
}

func (s *viewState) downloadSourceSettingRow(c *ui.Context) {
	selected, idx := s.effectiveDownloadSource(), 0
	options := make([]components.NativeSelectOption[int], len(downloadSourceOptions))
	for i, opt := range downloadSourceOptions {
		if opt.value == selected {
			idx = i
		}
		options[i] = components.NativeSelectOption[int]{Label: opt.label, Value: i}
	}
	prev := idx
	cardSettingRow(c, tr(c, "settings.download_source.heading"), tr(c, "settings.download_source.description"), func() {
		segmentedControl(c, tr(c, "settings.download_source.label"), &idx, options)
	})
	if idx != prev && idx >= 0 && idx < len(downloadSourceOptions) {
		s.changeDownloadSource(downloadSourceOptions[idx].value)
	}
}

func (s *viewState) changeDownloadSource(source string) {
	next := core.NormalizeDownloadSource(source)
	if next == s.effectiveDownloadSource() {
		return
	}
	s.downloadSource = next
	if s.downloadsUI != nil {
		s.downloadsUI.applyDefaultModelSource(next)
	}
	s.downloadSourcePersist.persist(s, settingPersistSpec[string]{
		key: "download_source", value: next, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.DownloadSource, s.settings.Effective.DownloadSource = saved.Settings.DownloadSource, downloadSourceFromSettings(saved)
		},
		apply: func(resp core.SettingsResponse) { s.syncDefaultDownloadSource(downloadSourceFromSettings(resp)) },
		rollback: func(*core.SettingsResponse, string) {
			s.syncDefaultDownloadSource(downloadSourceFromSettings(s.settings))
		},
	})
}

func (s *viewState) loadHFMirrorSettings(v core.SettingsResponse) {
	if !s.hfMirrorPersist.saving {
		s.useHFMirror = v.Effective.UseHFMirror || v.Settings.UseHFMirror
	}
}

func (s *viewState) hfMirrorSettingRow(c *ui.Context) {
	enabled := s.useHFMirror
	labeledSwitchRow(c, tr(c, "settings.hf_mirror.label"), tr(c, "settings.hf_mirror.description"), tr(c, "settings.hf_mirror.switch_label"), &enabled)
	if enabled != s.useHFMirror {
		s.changeHFMirror(enabled)
	}
}

func (s *viewState) changeHFMirror(enabled bool) {
	if enabled == s.useHFMirror {
		return
	}
	s.useHFMirror = enabled
	s.hfMirrorPersist.persist(s, settingPersistSpec[bool]{
		key: "use_hf_mirror", value: enabled, flushOnCancel: true, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.UseHFMirror, s.settings.Effective.UseHFMirror = saved.Settings.UseHFMirror, saved.Effective.UseHFMirror
		},
		apply:    func(resp core.SettingsResponse) { s.useHFMirror = resp.Effective.UseHFMirror },
		rollback: func(*core.SettingsResponse, bool) { s.useHFMirror = s.settings.Effective.UseHFMirror },
	})
}

type settingPersistSpec[T any] struct {
	key           string
	value         T
	fallback      T
	flushOnCancel bool
	commit        func(saved core.SettingsResponse)
	apply         func(resp core.SettingsResponse)
	rollback      func(lastSaved *core.SettingsResponse, fallback T)
	clearSettings bool
}

type settingPersister[T any] struct {
	mu            sync.Mutex
	wanted        T
	baseVal       T
	wantedSeq     uint64
	workerRunning bool
	workerDone    chan struct{}
	saving        bool
	persistFn     func(map[string]json.RawMessage) (core.SettingsResponse, *core.ApiError)
}

func (p *settingPersister[T]) currentSeq() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wantedSeq
}

func (p *settingPersister[T]) wait() {
	p.mu.Lock()
	done := p.workerDone
	p.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (p *settingPersister[T]) persist(s *viewState, spec settingPersistSpec[T]) {
	update := p.persistFn
	if update == nil && s.service != nil {
		update = s.service.UpdateSettings
	}
	if update == nil {
		return
	}
	p.saving = true
	s.bumpSettingsEpoch()

	p.mu.Lock()
	p.wantedSeq++
	p.wanted = spec.value
	startWorker := !p.workerRunning
	if startWorker {
		p.workerRunning, p.workerDone, p.baseVal = true, make(chan struct{}), spec.fallback
	}
	p.mu.Unlock()
	if startWorker {
		go p.runWorker(s, update, s.selected, spec)
	}
}

func (p *settingPersister[T]) runWorker(s *viewState, update func(map[string]json.RawMessage) (core.SettingsResponse, *core.ApiError), originPage string, spec settingPersistSpec[T]) {
	var lastSaved *core.SettingsResponse
	for {
		p.mu.Lock()
		val, seq, fallback := p.wanted, p.wantedSeq, p.baseVal
		p.mu.Unlock()

		if !spec.flushOnCancel && s.ctx != nil && s.ctx.Err() != nil {
			p.mu.Lock()
			p.workerRunning = false
			done := p.workerDone
			p.workerDone = nil
			p.mu.Unlock()
			if done != nil {
				close(done)
			}
			return
		}

		raw, _ := json.Marshal(val)
		resp, apiErr := update(map[string]json.RawMessage{spec.key: raw})
		if apiErr == nil {
			v := resp
			lastSaved = &v
		}

		p.mu.Lock()
		if seq == p.wantedSeq {
			p.workerRunning = false
			done := p.workerDone
			p.workerDone = nil
			p.mu.Unlock()
			if !spec.flushOnCancel || s.ctx == nil || s.ctx.Err() == nil {
				s.runOnUI(func() {
					if lastSaved != nil && spec.commit != nil {
						spec.commit(*lastSaved)
						s.bumpSettingsEpoch()
					}
					if seq != p.currentSeq() {
						return
					}
					p.saving = false
					if apiErr != nil {
						if spec.rollback != nil {
							spec.rollback(lastSaved, fallback)
						}
						s.failure, s.failurePage = apiErr, originPage
						return
					}
					if spec.apply != nil {
						spec.apply(resp)
					}
					if spec.clearSettings && s.failurePage == "settings" {
						s.failure, s.failurePage = nil, ""
					}
				})
			}
			if done != nil {
				close(done)
			}
			return
		}
		p.mu.Unlock()
	}
}

func effectiveSettingValue(effective, configured string, normalize func(string) string) string {
	return normalize(pick(strings.TrimSpace(effective) != "", effective, configured))
}

type settingsViewState struct {
	settings                              core.SettingsResponse
	settingsLoaded                        bool
	workspace                             string
	keepServicesOnQuit                    bool
	cleanArtifactsConfirm                 bool
	cleanArtifactsSeq                     atomic.Uint64
	cleanWorkspaceArtifactsFn             func() (core.WorkspaceCleanupResult, *core.ApiError)
	settingsLeaveConfirm                  bool
	settingsTab                           int
	buildInfo                             func() core.BuildInfo
	tokenEnv, downloadProxy               string
	downloadSource                        string
	downloadSourcePersist                 settingPersister[string]
	useHFMirror                           bool
	hfMirrorPersist                       settingPersister[bool]
	settingsEpochMu                       sync.Mutex
	settingsEpoch                         uint64
	themeMode, appliedThemeMode           string
	themePersist                          settingPersister[string]
	applyNativeTheme                      func(string)
	accentMode                            string
	accentPersist                         settingPersister[string]
	fontSizeMode                          string
	fontSizePersist                       settingPersister[string]
	languageMode, appliedLanguageMode     string
	languagePersist                       settingPersister[string]
	applyNativeLocale                     func(string)
	reasoningMode                         string
	reasoningModePersist                  settingPersister[string]
	minimizeToTray, appliedMinimizeToTray bool
	trayUnavailable                       bool
	minimizeToTrayPersist                 settingPersister[bool]
	applyMinimizeToTray                   func(bool) error
	minimizeToTrayNow                     func() error
	restoreFromTray                       func()
	keepServicesPersist                   settingPersister[bool]
	notificationMode                      string
	notificationModePersist               settingPersister[string]
	updateState                           core.UpdateState
	envState                              core.EnvironmentState
	envConfigOpen                         bool
	sidebarEnvOpen                        bool
	updateDialogOpen                      bool
	updateRPCBusy                         bool
	updateCheckFn                         func(context.Context) (core.UpdateState, error)
	updateStartFn                         func()
	updateCancelFn                        func() core.UpdateState
	updateApplyFn                         func(context.Context, bool) (core.UpdateState, error)
}

func (s *viewState) bumpSettingsEpoch() {
	s.settingsEpochMu.Lock()
	s.settingsEpoch++
	s.settingsEpochMu.Unlock()
}

func (s *viewState) settingsSequence() uint64 {
	s.settingsEpochMu.Lock()
	defer s.settingsEpochMu.Unlock()
	return s.settingsEpoch
}

func (s *viewState) runOnUI(fn func()) { s.updateView(fn) }

func (s *viewState) applySettingsPatch(actionKey string, patch map[string]json.RawMessage, savedMsg string) {
	submitted := s.settingsDraft()
	s.workAs(actionKey, func() (string, *core.ApiError) {
		return s.persistSettings(patch, submitted, savedMsg)
	})
}
