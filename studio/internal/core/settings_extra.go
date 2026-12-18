package core

import (
	"encoding/json"
	"inferyard/studio/internal/l10n"
	"path/filepath"
	"slices"
	"strings"
)

func (s *Service) allModelsRoots(u UserSettings) []string { return activeModelRoots(u, s.paths) }

func normalizeExtraModelsRoots(primary *string, raw []string) ([]string, *ApiError) {
	if raw == nil {
		return nil, Err("invalid_request")
	}
	primaryKey, seen, out := cleanOrCanonical(str(primary)), map[string]bool{}, make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if !isValidAbsCleanPath(trimmed) {
			return nil, Err("invalid_request")
		}
		clean := filepath.Clean(trimmed)
		if key := cleanOrCanonical(clean); key != primaryKey && !seen[key] {
			seen[key] = true
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func parseSettingEnum(raw, def string, lower bool, allowed ...string) (string, bool) {
	v := strings.TrimSpace(raw)
	if lower {
		v = strings.ToLower(v)
	}
	if v == "" || v == def {
		return def, true
	}
	if slices.Contains(allowed, v) {
		return v, true
	}
	return "", false
}

func normalizeSettingEnum(raw, def string, parse func(string) (string, bool)) string {
	if normalized, ok := parse(raw); ok {
		return normalized
	}
	return def
}

func parseThemeSetting(raw string) (string, bool) {
	return parseSettingEnum(raw, ThemeSystem, false, ThemeLight, ThemeDark)
}
func NormalizeTheme(mode string) string { return normalizeSettingEnum(mode, ThemeSystem, parseThemeSetting) }
func (s *Service) Theme() string        { return NormalizeTheme(s.userSettings().Theme) }

func parseAccentSetting(raw string) (string, bool) {
	return parseSettingEnum(raw, AccentCobalt, false, AccentIndigo, AccentTeal, AccentTerracotta, AccentMono)
}
func NormalizeAccent(accent string) string { return normalizeSettingEnum(accent, AccentCobalt, parseAccentSetting) }
func (s *Service) Accent() string          { return NormalizeAccent(s.userSettings().Accent) }

func ParseFontSize(raw string) (string, bool) {
	return parseSettingEnum(raw, FontSizeDefault, false, FontSizeSmaller, FontSizeSmall, FontSizeLarge, FontSizeLarger)
}
func NormalizeFontSize(raw string) string { return normalizeSettingEnum(raw, FontSizeDefault, ParseFontSize) }
func (s *Service) FontSize() string       { return NormalizeFontSize(s.userSettings().FontSize) }

func ParseReasoningMode(raw string) (string, bool) {
	return parseSettingEnum(raw, ReasoningModeOn, false, ReasoningModeOff)
}
func NormalizeReasoningMode(raw string) string { return normalizeSettingEnum(raw, ReasoningModeOn, ParseReasoningMode) }
func (s *Service) ReasoningMode() string       { return NormalizeReasoningMode(s.userSettings().ReasoningMode) }

func ParseNotificationMode(raw string) (string, bool) {
	return parseSettingEnum(raw, NotificationModeAll, true, NotificationModeErrors, NotificationModeMuted)
}
func NormalizeNotificationMode(raw string) string {
	return normalizeSettingEnum(raw, NotificationModeAll, ParseNotificationMode)
}
func (s *Service) NotificationMode() string {
	return NormalizeNotificationMode(s.userSettings().NotificationMode)
}

// ParseDownloadSource resolves the default model download source. An unset value means
// Hugging Face (routed through hf-mirror by default), so ModelScope is only used for
// catalog models that have no Hugging Face source at all.
func ParseDownloadSource(raw string) (string, bool) {
	return parseSettingEnum(raw, DownloadSourceHuggingFace, true, DownloadSourceModelScope)
}
func NormalizeDownloadSource(raw string) string {
	return normalizeSettingEnum(raw, DownloadSourceHuggingFace, ParseDownloadSource)
}
func (s *Service) DownloadSource() string { return NormalizeDownloadSource(s.userSettings().DownloadSource) }

// ParseInstallMirrorSource keeps the historical "unset means ModelScope" default for the
// uv/PyPI package mirror. Package installs are unrelated to the model download source, so
// changing the model default must not silently drop the domestic PyPI mirror.
func ParseInstallMirrorSource(raw string) (string, bool) {
	return parseSettingEnum(raw, DownloadSourceModelScope, true, DownloadSourceHuggingFace)
}
func NormalizeInstallMirrorSource(raw string) string {
	return normalizeSettingEnum(raw, DownloadSourceModelScope, ParseInstallMirrorSource)
}

// EffectiveUseHFMirrorValue resolves the tri-state mirror setting: an unset value means
// "never chosen", which defaults to routing Hugging Face downloads through hf-mirror.
// An explicit false keeps the official source and is persisted as such.
func EffectiveUseHFMirrorValue(u UserSettings) bool {
	return u.UseHFMirror == nil || *u.UseHFMirror
}

func (s *Service) UseHFMirror() bool { return EffectiveUseHFMirrorValue(s.userSettings()) }

// HFMirrorSetting exposes the raw tri-state value (nil = never chosen).
func (s *Service) HFMirrorSetting() *bool { return s.userSettings().UseHFMirror }

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func NormalizeLanguage(mode string) string { return l10n.NormalizeLanguage(mode) }
func (s *Service) Language() string        { return NormalizeLanguage(s.userSettings().Language) }
func (s *Service) MinimizeToTray() bool    { return s.userSettings().MinimizeToTray }

func EffectiveKeepServicesOnQuitValue(u UserSettings) bool {
	return u.KeepServicesOnQuit == nil || *u.KeepServicesOnQuit
}
func (s *Service) EffectiveKeepServicesOnQuit() bool {
	return EffectiveKeepServicesOnQuitValue(s.userSettings())
}

func isAllowedSettingKey(k string, pathsBound bool) bool {
	switch k {
	case "download_source", "download_proxy", "use_hf_mirror", "theme", "accent", "font_size", "language", "reasoning_mode", "minimize_to_tray", "keep_services_on_quit", "notification_mode":
		return true
	case "workspace_root", "extra_models_roots":
		return !pathsBound
	default:
		return false
	}
}

func patchStringEnum(raw json.RawMessage, dst *string, def string, parse func(string) (string, bool)) *ApiError {
	var val *string
	if json.Unmarshal(raw, &val) != nil {
		return Err("invalid_request")
	}
	if val == nil {
		*dst = def
		return nil
	}
	normalized, ok := parse(*val)
	if !ok {
		return Err("invalid_request")
	}
	*dst = normalized
	return nil
}

func applySettingsEnumPatch(u *UserSettings, key string, raw json.RawMessage) (bool, *ApiError) {
	switch key {
	case "download_source":
		return true, patchStringEnum(raw, &u.DownloadSource, DownloadSourceHuggingFace, ParseDownloadSource)
	case "theme":
		return true, patchStringEnum(raw, &u.Theme, ThemeSystem, parseThemeSetting)
	case "accent":
		return true, patchStringEnum(raw, &u.Accent, AccentCobalt, parseAccentSetting)
	case "font_size":
		return true, patchStringEnum(raw, &u.FontSize, FontSizeDefault, ParseFontSize)
	case "language":
		return true, patchStringEnum(raw, &u.Language, LanguageSystem, l10n.ParseLanguageSetting)
	case "reasoning_mode":
		return true, patchStringEnum(raw, &u.ReasoningMode, ReasoningModeOn, ParseReasoningMode)
	case "notification_mode":
		return true, patchStringEnum(raw, &u.NotificationMode, NotificationModeAll, ParseNotificationMode)
	default:
		return false, nil
	}
}

func patchDownloadProxy(u *UserSettings, raw json.RawMessage) *ApiError {
	var proxy *string
	if json.Unmarshal(raw, &proxy) != nil {
		return Err("invalid_request")
	}
	if proxy == nil || strings.TrimSpace(*proxy) == "" {
		u.DownloadProxy = nil
		return nil
	}
	trimmed := strings.TrimRight(strings.TrimSpace(*proxy), "/")
	if !ValidateDownloadProxy(trimmed) {
		return Err("invalid_request")
	}
	u.DownloadProxy = &trimmed
	return nil
}

func patchBoolValue(raw json.RawMessage, dst *bool) *ApiError {
	var enabled *bool
	if json.Unmarshal(raw, &enabled) != nil {
		return Err("invalid_request")
	}
	*dst = enabled != nil && *enabled
	return nil
}

func patchBoolPtr(raw json.RawMessage, dst **bool) *ApiError {
	var enabled *bool
	if json.Unmarshal(raw, &enabled) != nil {
		return Err("invalid_request")
	}
	*dst = enabled
	return nil
}

func (s *Service) applySettingsPatchExtra(u *UserSettings, key string, raw json.RawMessage) (bool, *ApiError) {
	if handled, err := applySettingsEnumPatch(u, key, raw); handled {
		return true, err
	}
	switch key {
	case "download_proxy":
		return true, patchDownloadProxy(u, raw)
	case "use_hf_mirror":
		return true, patchBoolPtr(raw, &u.UseHFMirror)
	case "minimize_to_tray":
		return true, patchBoolValue(raw, &u.MinimizeToTray)
	case "keep_services_on_quit":
		return true, patchBoolPtr(raw, &u.KeepServicesOnQuit)
	case "extra_models_roots":
		var roots []string
		if json.Unmarshal(raw, &roots) != nil || roots == nil {
			return true, Err("invalid_request")
		}
		normalized, err := normalizeExtraModelsRoots(s.modelsRoot(*u), roots)
		if err != nil {
			return true, err
		}
		u.ExtraModelsRoots = normalized
		return true, nil
	default:
		return false, nil
	}
}

func (s *Service) AddExtraModelsRoot(dir string) (SettingsResponse, *ApiError) {
	trimmed := strings.TrimSpace(dir)
	if !isValidAbsCleanPath(trimmed) {
		return SettingsResponse{}, Err("invalid_request")
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if s.paths != nil {
		return SettingsResponse{}, Conflict("paths_bound")
	}
	u := s.userSettings()
	normalized, err := normalizeExtraModelsRoots(s.modelsRoot(u), append(slices.Clone(u.ExtraModelsRoots), trimmed))
	if err != nil {
		return SettingsResponse{}, err
	}
	u.ExtraModelsRoots = normalized
	return s.saveSettings(u)
}

func (s *Service) RemoveExtraModelsRoot(dir string) (SettingsResponse, *ApiError) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return SettingsResponse{}, Err("invalid_request")
	}
	targetKey := cleanOrCanonical(trimmed)
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if s.paths != nil {
		return SettingsResponse{}, Conflict("paths_bound")
	}
	u := s.userSettings()
	kept := slices.DeleteFunc(slices.Clone(u.ExtraModelsRoots), func(root string) bool { return cleanOrCanonical(root) == targetKey })
	if len(kept) == 0 {
		u.ExtraModelsRoots = nil
	} else {
		u.ExtraModelsRoots = kept
	}
	return s.saveSettings(u)
}
