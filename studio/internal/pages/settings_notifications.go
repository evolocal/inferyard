package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

var notificationModeOptions = []struct{ value, labelKey string }{
	{core.NotificationModeAll, "settings.notifications.all"},
	{core.NotificationModeErrors, "settings.notifications.errors_only"},
	{core.NotificationModeMuted, "settings.notifications.muted"},
}

func notificationModeFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.NotificationMode, v.Settings.NotificationMode, core.NormalizeNotificationMode)
}

func (s *viewState) loadNotificationSettings(v core.SettingsResponse) {
	if !s.notificationModePersist.saving {
		s.notificationMode = notificationModeFromSettings(v)
		s.syncWindowTitle()
	}
}

func (s *viewState) notificationModeSettingRow() {
	selected, idx := core.NormalizeNotificationMode(s.notificationMode), 0
	options := make([]design.NativeSelectOption[int], len(notificationModeOptions))
	for i, opt := range notificationModeOptions {
		if opt.value == selected {
			idx = i
		}
		options[i] = design.NativeSelectOption[int]{Label: tr(opt.labelKey), Value: i}
	}
	idxDraft := bindSettingDraft(idx, func(next int) {
		if next >= 0 && next < len(notificationModeOptions) {
			s.changeNotificationMode(notificationModeOptions[next].value)
		}
	})
	t := design.TokensOf()
	hWrap(t.Space.Rel.Section, func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(tr("settings.notifications.heading")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			balancedText(tr("settings.notifications.desc")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		segmentedControl(tr("settings.notifications.label"), idxDraft, options)
	}).Style(style.MinWidth(0))
}

func (s *viewState) changeNotificationMode(mode string) {
	next := core.NormalizeNotificationMode(mode)
	if next == core.NormalizeNotificationMode(s.notificationMode) {
		return
	}
	s.notificationMode = next
	if next == core.NotificationModeMuted {
		s.notifications().hideScreenItems()
	}
	s.syncWindowTitle()
	s.notificationModePersist.persist(s, settingPersistSpec[string]{
		key: "notification_mode", value: next, flushOnCancel: true, clearSettings: true,
		commit: func(saved core.SettingsResponse) {
			s.settings.Settings.NotificationMode, s.settings.Effective.NotificationMode = saved.Settings.NotificationMode, notificationModeFromSettings(saved)
		},
		apply: func(resp core.SettingsResponse) {
			s.notificationMode = notificationModeFromSettings(resp)
			s.syncWindowTitle()
		},
		rollback: func(*core.SettingsResponse, string) {
			s.notificationMode = notificationModeFromSettings(s.settings)
			s.syncWindowTitle()
		},
	})
}

func (s *viewState) waitNotificationModePersist() { s.notificationModePersist.wait() }
