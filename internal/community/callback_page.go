package community

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"sync"
)

var (
	callbackTranslatorMu sync.RWMutex
	callbackTranslator   func(locale, key string) string
)

var builtinCallbackStrings = map[string]map[string]string{
	"en": {
		"settings.community.callback.success_title":   "InferYard — Authorization Received",
		"settings.community.callback.success_heading": "Authorization Received",
		"settings.community.callback.success_body":    "Return to InferYard to finish signing in. You can close this tab.",
		"settings.community.callback.open_workspace":  "Open My Workspace",
		"settings.community.callback.error_title":     "InferYard — Sign-In Incomplete",
		"settings.community.callback.error_heading":   "Sign-in did not complete",
		"settings.community.callback.error_body":      "Please return to InferYard and try signing in again.",
	},
	"zh-Hans": {
		"settings.community.callback.success_title":   "InferYard — 已收到授权",
		"settings.community.callback.success_heading": "已收到 GitHub 授权",
		"settings.community.callback.success_body":    "请返回 InferYard 查看登录结果，您可以关闭此标签页。",
		"settings.community.callback.open_workspace":  "打开我的空间",
		"settings.community.callback.error_title":     "InferYard — 登录未完成",
		"settings.community.callback.error_heading":   "登录未完成",
		"settings.community.callback.error_body":      "请返回 InferYard 重新尝试登录。",
	},
}

// SetCallbackTranslator installs an optional locale lookup hook (e.g. Studio l10n)
// for OAuth callback HTML rendering. Pass nil to restore built-in strings.
func SetCallbackTranslator(fn func(locale, key string) string) {
	callbackTranslatorMu.Lock()
	callbackTranslator = fn
	callbackTranslatorMu.Unlock()
}

func translateCallback(locale, key string) string {
	callbackTranslatorMu.RLock()
	fn := callbackTranslator
	callbackTranslatorMu.RUnlock()
	if fn != nil {
		if translated := fn(locale, key); translated != "" && translated != key {
			return translated
		}
	}
	if tbl, ok := builtinCallbackStrings[locale]; ok {
		if val, found := tbl[key]; found {
			return val
		}
	}
	if val, found := builtinCallbackStrings["en"][key]; found {
		return val
	}
	return key
}

func parseAcceptLangEntry(part string) (string, float64) {
	seg := strings.Split(strings.TrimSpace(part), ";")
	tag := strings.ToLower(strings.TrimSpace(seg[0]))
	q := 1.0
	for _, p := range seg[1:] {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && parsed >= 0 && parsed <= 1 {
				q = parsed
			}
		}
	}
	return tag, q
}

func callbackLocale(acceptLang string) string {
	bestLoc, bestQ := "en", -1.0
	for _, part := range strings.Split(acceptLang, ",") {
		tag, q := parseAcceptLangEntry(part)
		if q <= 0 {
			continue
		}
		var cand string
		switch {
		case tag == "zh" || strings.HasPrefix(tag, "zh-"):
			cand = "zh-Hans"
		case tag == "en" || strings.HasPrefix(tag, "en-"):
			cand = "en"
		default:
			continue
		}
		if q > bestQ {
			bestLoc, bestQ = cand, q
		}
	}
	return bestLoc
}

func renderOAuthCallbackPage(acceptLang string, success bool, workspaceURL, errDetail string) string {
	loc := callbackLocale(acceptLang)
	htmlLang := "en"
	if loc == "zh-Hans" {
		htmlLang = "zh-CN"
	}
	title := html.EscapeString(translateCallback(loc, "settings.community.callback.success_title"))
	heading := html.EscapeString(translateCallback(loc, "settings.community.callback.success_heading"))
	body := html.EscapeString(translateCallback(loc, "settings.community.callback.success_body"))
	sub := ""
	accent := "#16a34a"
	iconPath := `<path d="M20 6 9 17l-5-5" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/>`
	actionHTML := fmt.Sprintf(
		`<a class="btn" href="%s" rel="noopener noreferrer">%s</a>`,
		html.EscapeString(workspaceURL),
		html.EscapeString(translateCallback(loc, "settings.community.callback.open_workspace")),
	)
	if !success {
		title = html.EscapeString(translateCallback(loc, "settings.community.callback.error_title"))
		heading = html.EscapeString(translateCallback(loc, "settings.community.callback.error_heading"))
		body = html.EscapeString(translateCallback(loc, "settings.community.callback.error_body"))
		if strings.TrimSpace(errDetail) != "" {
			sub = fmt.Sprintf(`<p class="detail">%s</p>`, html.EscapeString(errDetail))
		}
		accent = "#dc2626"
		iconPath = `<path d="M18 6 6 18M6 6l12 12" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"/>`
		actionHTML = ""
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="%s">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s</title>
<style>
  :root {
    color-scheme: light dark;
    --bg: #f6f7f9; --card: #ffffff; --border: #e5e7eb; --fg: #111827; --muted: #6b7280; --btn-bg: #111827; --btn-fg: #ffffff;
    --space-rel-tight: 8px; --space-rel-group: 12px; --space-rel-section: 16px; --space-rel-chapter: 24px;
    --space-inset-page: 24px; --space-inset-nested-y: 8px; --space-inset-control-large-x: 16px; --space-inset-empty: 32px;
  }
  @media (prefers-color-scheme: dark) {
    :root { --bg: #0f1115; --card: #171a21; --border: #262b36; --fg: #f3f4f6; --muted: #9ca3af; --btn-bg: #f3f4f6; --btn-fg: #111827; }
  }
  * { box-sizing: border-box; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; padding: var(--space-inset-page); background: var(--bg); color: var(--fg); font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", Roboto, sans-serif; -webkit-font-smoothing: antialiased; }
  .card { width: 100%%; max-width: 400px; background: var(--card); border: 1px solid var(--border); border-radius: 14px; padding: var(--space-inset-empty) var(--space-inset-page); text-align: center; box-shadow: 0 12px 32px rgba(0, 0, 0, .06); }
  .badge { width: 52px; height: 52px; margin: 0 auto var(--space-rel-section); border-radius: 999px; display: grid; place-items: center; color: %s; background: color-mix(in srgb, %s 12%%, transparent); }
  h1 { margin: 0 0 var(--space-rel-tight); font-size: 20px; font-weight: 650; letter-spacing: -.01em; }
  p { margin: 0; font-size: 14px; line-height: 1.6; color: var(--muted); }
  .detail { margin-top: var(--space-rel-group); font-size: 12px; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; opacity: .85; word-break: break-word; }
  .btn { display: inline-block; margin-top: var(--space-rel-chapter); padding: var(--space-inset-nested-y) var(--space-inset-control-large-x); border-radius: 8px; background: var(--btn-bg); color: var(--btn-fg); text-decoration: none; font-size: 13px; font-weight: 500; }
  .btn:hover { opacity: .88; }
</style>
</head>
<body>
  <main class="card">
    <div class="badge"><svg width="24" height="24" viewBox="0 0 24 24">%s</svg></div>
    <h1>%s</h1>
    <p>%s</p>
    %s
    %s
  </main>
</body>
</html>`, htmlLang, title, accent, accent, iconPath, heading, body, sub, actionHTML)
}
