package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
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

func (s *viewState) notificationModeSettingRow(c *ui.Context) {
	selected, idx := core.NormalizeNotificationMode(s.notificationMode), 0
	options := make([]components.NativeSelectOption[int], len(notificationModeOptions))
	for i, opt := range notificationModeOptions {
		if opt.value == selected {
			idx = i
		}
		options[i] = components.NativeSelectOption[int]{Label: tr(c, opt.labelKey), Value: i}
	}
	prev, t := idx, tokens(c)
	hWrap(c, t.Space.Rel.Section, func() {
		ui.Column(c).Grow(1).MinWidth(180).Gap(t.Space.Rel.Atomic).Children(func() {
			balancedText(c, tr(c, "settings.notifications.heading")).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary)
			balancedText(c, tr(c, "settings.notifications.desc")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		})
		segmentedControl(c, tr(c, "settings.notifications.label"), &idx, options)
	}).MinWidth(0)
	if idx != prev && idx >= 0 && idx < len(notificationModeOptions) {
		s.changeNotificationMode(notificationModeOptions[idx].value)
	}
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
