package l10n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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

type lazyLocaleEntry struct {
	once   sync.Once
	loaded atomic.Bool
	msgs   map[string]string
	err    error
}

type catalogStore struct {
	fsys fs.FS

	mu      sync.RWMutex
	entries map[string]*lazyLocaleEntry
}

func newCatalogStore(fsys fs.FS) *catalogStore {
	return &catalogStore{
		fsys:    fsys,
		entries: make(map[string]*lazyLocaleEntry, 2),
	}
}

func isSupportedCatalogLang(lang string) bool {
	return lang == LanguageEn || lang == LanguageZhHans
}

func (s *catalogStore) entryFor(lang string) *lazyLocaleEntry {
	s.mu.RLock()
	entry := s.entries[lang]
	s.mu.RUnlock()
	if entry != nil {
		return entry
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry = s.entries[lang]; entry == nil {
		entry = &lazyLocaleEntry{}
		s.entries[lang] = entry
	}
	return entry
}

func (s *catalogStore) loadLanguage(lang string) (map[string]string, error) {
	if s == nil || s.fsys == nil || !isSupportedCatalogLang(lang) {
		return nil, nil
	}
	entry := s.entryFor(lang)
	entry.once.Do(func() {
		entry.msgs, entry.err = loadLanguageCatalog(s.fsys, lang)
		if entry.err == nil {
			entry.loaded.Store(true)
		}
	})
	return entry.msgs, entry.err
}

func (s *catalogStore) mustLoad(lang string) map[string]string {
	msgs, err := s.loadLanguage(lang)
	if err != nil {
		panic(fmt.Sprintf("l10n: failed to load embedded %s catalog: %v", lang, err))
	}
	return msgs
}

func (s *catalogStore) loadedLanguages() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.entries))
	for lang, entry := range s.entries {
		if entry.loaded.Load() {
			out = append(out, lang)
		}
	}
	sort.Strings(out)
	return out
}

func loadLanguageCatalog(fsys fs.FS, lang string) (map[string]string, error) {
	entries, err := fs.Glob(fsys, "locales/*/"+lang+".json")
	if err != nil {
		return nil, err
	}
	sort.Strings(entries)
	if len(entries) == 0 {
		return nil, nil
	}
	msgs := map[string]string{}
	seenSource := map[string]string{}
	for _, file := range entries {
		if err := mergeLanguageFile(fsys, file, lang, msgs, seenSource); err != nil {
			return nil, err
		}
	}
	return msgs, nil
}

func mergeLanguageFile(fsys fs.FS, file, lang string, msgs, seenSource map[string]string) error {
	raw, err := fs.ReadFile(fsys, file)
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	var doc map[string]string
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse %s: %w", file, err)
	}
	for k, v := range doc {
		if strings.HasPrefix(k, "@") {
			continue
		}
		if prev, exists := seenSource[k]; exists {
			return fmt.Errorf("duplicate key %q for %s in %s and %s", k, lang, prev, file)
		}
		seenSource[k] = file
		msgs[k] = v
	}
	return nil
}

var (
	defaultCatalog = newCatalogStore(localeFiles)
	overrideMu     sync.RWMutex
	overrideTag    string
	localeProvider func() string
)

// LoadedLanguages reports which embedded locale catalogs have been parsed into memory so far.
func LoadedLanguages() []string {
	return defaultCatalog.loadedLanguages()
}

// BuildLocaleJSON lazily loads and encodes a single merged locale catalog for GUI i18n consumers.
func BuildLocaleJSON(lang string) ([]byte, error) {
	msgs, err := defaultCatalog.loadLanguage(lang)
	if err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("l10n: unknown locale %q", lang)
	}
	payload := make(map[string]string, len(msgs)+1)
	payload["@@locale"] = lang
	for k, v := range msgs {
		payload[k] = v
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal merged %s: %w", lang, err)
	}
	return encoded, nil
}

// BuildLocaleJSONMap encodes each supported merged locale catalog for GUI i18n registration or tests.
func BuildLocaleJSONMap() (map[string][]byte, error) {
	langs := SupportedLanguages()
	out := make(map[string][]byte, len(langs))
	for _, lang := range langs {
		encoded, err := BuildLocaleJSON(lang)
		if err != nil {
			return nil, err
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
	msgs := defaultCatalog.mustLoad(locale)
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
	return defaultCatalog.lookupTemplate(locale, key)
}

func (s *catalogStore) lookupTemplate(locale, key string) (string, string, bool) {
	resolved := resolveDisplayLocale(locale)
	if msgs := s.mustLoad(resolved); msgs != nil {
		if tmpl, ok := msgs[key]; ok {
			return tmpl, resolved, true
		}
	}
	if resolved != LanguageEn {
		if msgs := s.mustLoad(LanguageEn); msgs != nil {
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
