package pages

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func compactDisplayPath(raw string, maxTailSegs int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if maxTailSegs < 1 {
		maxTailSegs = 2
	}
	sep := "/"
	if strings.Contains(s, "\\") && !strings.Contains(s, "/") {
		sep = "\\"
	}
	s = trimTrailingPathSep(s, sep)
	s = collapseHomePrefix(s, sep)
	if s == "~" || s == "/" || (sep == "\\" && len(s) == 3 && s[1] == ':' && s[2] == '\\') {
		return s
	}
	anchor, rest := splitCompactPathParts(s, sep)
	if len(rest) == 0 {
		return compactPathLeaf(s, 28)
	}
	rest[len(rest)-1] = compactPathLeaf(rest[len(rest)-1], 28)
	full := joinCompactPath(anchor, rest, sep)
	if len(rest) <= maxTailSegs {
		return full
	}
	tail := append([]string{"…"}, rest[len(rest)-maxTailSegs:]...)
	compact := joinCompactPath(anchor, tail, sep)
	fullLen := utf8.RuneCountInString(full)
	if fullLen <= 42 {
		return full
	}
	if utf8.RuneCountInString(compact)+4 > fullLen {
		return full
	}
	return compact
}

func trimTrailingPathSep(s, sep string) string {
	for len(s) > 1 && strings.HasSuffix(s, sep) {
		if sep == "\\" && len(s) == 3 && s[1] == ':' {
			break
		}
		s = strings.TrimSuffix(s, sep)
	}
	return s
}

func collapseHomePrefix(s, sep string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return s
	}
	home = trimTrailingPathSep(strings.TrimSpace(home), sep)
	if home == "" || home == "/" {
		return s
	}
	if s == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(s, home+sep); ok {
		return "~" + sep + rest
	}
	if sep == "/" {
		slashHome := trimTrailingPathSep(filepath.ToSlash(home), "/")
		if s == slashHome {
			return "~"
		}
		if rest, ok := strings.CutPrefix(s, slashHome+"/"); ok {
			return "~/" + rest
		}
	}
	return s
}

func splitCompactPathParts(s, sep string) (string, []string) {
	if rest, ok := strings.CutPrefix(s, "~"+sep); ok {
		return "~", nonEmptyPathSegs(rest, sep)
	}
	if sep == "/" && strings.HasPrefix(s, "/") {
		parts := nonEmptyPathSegs(s[1:], "/")
		if len(parts) == 0 {
			return "/", nil
		}
		return "/" + parts[0], parts[1:]
	}
	if sep == "\\" && len(s) >= 2 && s[1] == ':' {
		return s[:2], nonEmptyPathSegs(strings.TrimLeft(s[2:], "\\"), "\\")
	}
	parts := nonEmptyPathSegs(s, sep)
	if len(parts) <= 1 {
		return "", parts
	}
	return parts[0], parts[1:]
}

func nonEmptyPathSegs(s, sep string) []string {
	raw := strings.Split(s, sep)
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func joinCompactPath(anchor string, segs []string, sep string) string {
	if anchor == "" {
		return strings.Join(segs, sep)
	}
	if len(segs) == 0 {
		return anchor
	}
	if anchor == "/" {
		return "/" + strings.Join(segs, "/")
	}
	return anchor + sep + strings.Join(segs, sep)
}

func compactPathLeaf(seg string, maxRunes int) string {
	r := []rune(seg)
	if len(r) <= maxRunes || maxRunes < 12 {
		return seg
	}
	ext := filepath.Ext(seg)
	extR := []rune(ext)
	if len(extR) >= 2 && len(extR) <= 7 && len(extR) < len(r)-8 {
		stem := r[:len(r)-len(extR)]
		keep := maxRunes - len(extR) - 1
		if keep >= 8 {
			tail := min(4, keep/3)
			head := keep - tail
			return string(stem[:head]) + "…" + string(stem[len(stem)-tail:]) + ext
		}
	}
	tail := min(6, (maxRunes-1)/3)
	head := maxRunes - 1 - tail
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

func renderCompactPathChip(key, label, rawPath string, maxTailSegs int, onCopy func()) ui.Element {
	t, dark := design.TokensOf(), ui.Current().Theme().Dark
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	disp := compactDisplayPath(rawPath, maxTailSegs)
	copyAria := tr("common.copy")
	if label != "" {
		copyAria = copyAria + " " + label
	}
	chip := ui.Row().Key(key).Style(
		sy.Align(sy.Center), sy.Gap(g.Tight), sy.MinWidth(0), sy.MaxWidth(sy.Percent(100)),
		sy.MinHeight(t.Control.SM), sy.Padding(in.ControlY, in.ControlCompact),
		sy.Radius(t.Radius.Control), sy.Background(pick(dark, c.Sunken, c.Canvas)),
		border1(c.BorderSubtle),
	).Children(func() {
		svgGlyph(remixicon.Folder, 13, c.FgTertiary)
		emitIf(label != "", func() {
			ui.Text(label).Style(sy.FontSize(ty.ShellLabel), sy.FontWeight(500), sy.TextColor(c.FgTertiary), noShrink, sy.SingleLine(true))
		})
		pathEl := ui.Text(disp).Style(
			sy.FontSize(ty.Caption), sy.TextColor(c.FgPrimary), sy.Font("monospace"),
			sy.FontFeatures("tnum"), sy.MinWidth(0), sy.Shrink(1), sy.SingleLine(true),
		).TruncateMiddle().Selectable()
		design.Tooltip(pathEl, rawPath)
		emitIf(onCopy != nil, func() {
			cardGhostIconButton(remixicon.Copy, copyAria).Style(sy.AlignSelf(sy.Center)).OnClick(onCopy)
		})
	})
	return chip
}

func attachCompactPathTip(el ui.Element, shown, rawPath string) {
	if rawPath == "" || strings.Contains(shown, rawPath) {
		return
	}
	design.Tooltip(el.Label(strings.Replace(shown, compactDisplayPath(rawPath, 2), rawPath, 1)), rawPath)
}
