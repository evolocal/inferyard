package l10n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
)

const (
	LanguageSystem = "system"
	LanguageEn     = "en"
	LanguageZhHans = "zh-Hans"
)

//go:embed locales/chat/*.json
//go:embed locales/common/*.json
//go:embed locales/community/*.json
//go:embed locales/core/*.json
//go:embed locales/core_catalog/*.json
//go:embed locales/core_update/*.json
//go:embed locales/dashboard/*.json
//go:embed locales/device/*.json
//go:embed locales/downloads/*.json
//go:embed locales/engines/*.json
//go:embed locales/errors/*.json
//go:embed locales/errors_engines/*.json
//go:embed locales/feedback/*.json
//go:embed locales/models/*.json
//go:embed locales/nodes/*.json
//go:embed locales/notifications/*.json
//go:embed locales/reports/*.json
//go:embed locales/services/*.json
//go:embed locales/services_magpie/*.json
//go:embed locales/services_recent/*.json
//go:embed locales/settings/*.json
//go:embed locales/share_card/*.json
//go:embed locales/speed/*.json
//go:embed locales/sweep/*.json
var localeFiles embed.FS

var (
	mergedData     map[string]map[string]string
	overrideMu     sync.RWMutex
	overrideTag    string
	localeProvider func() string
)

func init() {
	data, err := loadCatalogData(localeFiles)
	if err != nil {
		panic(fmt.Sprintf("l10n: failed to load embedded catalogs: %v", err))
	}
	mergedData = data
}

func loadCatalogData(fsList ...fs.FS) (map[string]map[string]string, error) {
	byLang := map[string]map[string]string{}
	seenSource := map[string]map[string]string{}
	for _, fsys := range fsList {
		if fsys == nil {
			continue
		}
		if err := mergeCatalogFS(fsys, byLang, seenSource); err != nil {
			return nil, err
		}
	}
	return byLang, nil
}

func mergeCatalogFS(fsys fs.FS, byLang, seenSource map[string]map[string]string) error {
	entries, err := fs.Glob(fsys, "locales/*/*.json")
	if err != nil {
		return err
	}
	sort.Strings(entries)
	for _, file := range entries {
		if err := mergeLocaleFile(fsys, file, byLang, seenSource); err != nil {
			return err
		}
	}
	return nil
}

func mergeLocaleFile(fsys fs.FS, file string, byLang, seenSource map[string]map[string]string) error {
	lang := strings.TrimSuffix(path.Base(file), ".json")
	raw, err := fs.ReadFile(fsys, file)
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	var doc map[string]string
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", file, err)
	}
	if byLang[lang] == nil {
		byLang[lang] = map[string]string{}
		seenSource[lang] = map[string]string{}
	}
	for k, v := range doc {
		if strings.HasPrefix(k, "@") {
			continue
		}
		if prev, exists := seenSource[lang][k]; exists {
			return fmt.Errorf("duplicate key %q for %s in %s and %s", k, lang, prev, file)
		}
		seenSource[lang][k] = file
		byLang[lang][k] = v
	}
	return nil
}

// BuildLocaleJSONMap encodes each merged locale catalog for GUI i18n registration.
func BuildLocaleJSONMap() (map[string][]byte, error) {
	out := make(map[string][]byte, len(mergedData))
	for lang, msgs := range mergedData {
		payload := make(map[string]string, len(msgs)+1)
		payload["@@locale"] = lang
		for k, v := range msgs {
			payload[k] = v
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal merged %s: %w", lang, err)
		}
		out[lang+".json"] = encoded
	}
	return out, nil
}

// SetLocaleProvider registers an optional host runtime locale reader (e.g. GUI bridge).
func SetLocaleProvider(fn func() string) {
	overrideMu.Lock()
	localeProvider = fn
	overrideMu.Unlock()
}

func SupportedLanguages() []string {
	return []string{LanguageEn, LanguageZhHans}
}

// HasMessage reports whether key exists in the specified locale catalog.
func HasMessage(locale, key string) bool {
	msgs := mergedData[locale]
	if msgs == nil {
		return false
	}
	_, ok := msgs[key]
	return ok
}

func NormalizeLanguage(value string) string {
	switch strings.TrimSpace(value) {
	case "", LanguageSystem, "auto":
		return LanguageSystem
	}
	if matched := matchSupportedLocale(normalizeTag(value)); matched != "" {
		return matched
	}
	return LanguageSystem
}

func ParseLanguageSetting(value string) (string, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || trimmed == LanguageSystem {
		return LanguageSystem, true
	}
	if matched := matchSupportedLocale(normalizeTag(trimmed)); matched != "" {
		return matched, true
	}
	return "", false
}

func LocaleForSetting(setting string) string {
	switch NormalizeLanguage(setting) {
	case LanguageEn:
		return LanguageEn
	case LanguageZhHans:
		return LanguageZhHans
	default:
		return ""
	}
}

func ResolvedLanguageName(locale string) string {
	if resolveDisplayLocale(locale) == LanguageZhHans {
		return "简体中文"
	}
	return "English"
}

func resolveDisplayLocale(locale string) string {
	if strings.TrimSpace(locale) == "" {
		locale = CurrentLocale()
	}
	norm := normalizeTag(locale)
	if norm == "" {
		return LanguageEn
	}
	if isPseudoLocale(norm) {
		return norm
	}
	if matched := matchSupportedLocale(norm); matched != "" {
		return matched
	}
	return LanguageEn
}

func CurrentLocale() string {
	overrideMu.RLock()
	tag := overrideTag
	provider := localeProvider
	overrideMu.RUnlock()
	if tag != "" {
		return tag
	}
	if provider != nil {
		if loc := strings.TrimSpace(provider()); loc != "" {
			return loc
		}
	}
	return LanguageEn
}

func SetTestLocale(locale string) func() {
	overrideMu.Lock()
	prev := overrideTag
	overrideTag = strings.TrimSpace(locale)
	overrideMu.Unlock()
	return func() {
		overrideMu.Lock()
		overrideTag = prev
		overrideMu.Unlock()
	}
}

func lookupTemplate(locale, key string) (string, string, bool) {
	resolved := resolveDisplayLocale(locale)
	if msgs := mergedData[resolved]; msgs != nil {
		if tmpl, ok := msgs[key]; ok {
			return tmpl, resolved, true
		}
	}
	if resolved != LanguageEn {
		if msgs := mergedData[LanguageEn]; msgs != nil {
			if tmpl, ok := msgs[key]; ok {
				return tmpl, LanguageEn, true
			}
		}
	}
	return "", resolved, false
}

func T(locale, key string) string {
	tmpl, resolved, ok := lookupTemplate(locale, key)
	if !ok {
		return key
	}
	return formatMessage(tmpl, resolved, nil)
}

func Tf(locale, key string, kv ...any) string {
	tmpl, resolved, ok := lookupTemplate(locale, key)
	if !ok {
		return key
	}
	if len(kv) == 0 {
		return formatMessage(tmpl, resolved, nil)
	}
	args := make(map[string]any, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		if name, ok := kv[i].(string); ok {
			args[name] = kv[i+1]
		}
	}
	return formatMessage(tmpl, resolved, args)
}

func TR(key string) string {
	return T("", key)
}

func TRf(key string, kv ...any) string {
	return Tf("", key, kv...)
}
