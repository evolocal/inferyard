package pages

import (
	"net/url"
	"strings"

	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func isCommunityWebsiteHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	if h == "evolocal.ai" || h == "www.evolocal.ai" {
		return true
	}
	if base, err := url.Parse(community.WebsiteURL()); err == nil && base.Host != "" {
		return strings.EqualFold(h, base.Host)
	}
	return false
}

func localizedCommunityWebURLFor(locale, rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || l10n.NormalizeLanguage(locale) != l10n.LanguageZhHans {
		return rawURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || !isCommunityWebsiteHost(parsed.Host) {
		return rawURL
	}
	path := parsed.Path
	if path == "/zh" || strings.HasPrefix(path, "/zh/") {
		return parsed.String()
	}
	if path == "" || path == "/" {
		parsed.Path = "/zh"
	} else if strings.HasPrefix(path, "/") {
		parsed.Path = "/zh" + path
	} else {
		parsed.Path = "/zh/" + path
	}
	return parsed.String()
}

func localizedCommunityWebURL(rawURL string) string {
	loc := design.ContextLocale()
	if loc == "" {
		loc = l10n.CurrentLocale()
	}
	return localizedCommunityWebURLFor(loc, rawURL)
}

func leaderboardTabWebURL(lb *leaderboardUIState) string {
	if lb == nil {
		return localizedCommunityWebURL(community.WebsiteURL() + "/benchmarks")
	}
	switch lb.tab {
	case leaderboardTabPelican:
		return localizedCommunityWebURL(community.PelicanWebURL())
	case leaderboardTabSubmissions:
		raw := community.WebsiteURL() + "/benchmarks/submissions"
		if hw := community.NormalizeHardwareClass(lb.filters.Hardware); hw != "" && hw != "all" && hw != "unknown" && hw != "unknown-hardware" {
			raw += "?hw=" + url.QueryEscape(hw)
		}
		return localizedCommunityWebURL(raw)
	default:
		return localizedCommunityWebURL(community.BenchmarksTrackWebURL(lb.filters.Suite, lb.filters.Hardware))
	}
}

func spaceTabWebURL(sp *spaceUIState) string {
	raw := community.MySpaceWebURL()
	if sp != nil && sp.tab == spaceTabFeedback {
		raw += "#feedback"
	}
	return localizedCommunityWebURL(raw)
}
