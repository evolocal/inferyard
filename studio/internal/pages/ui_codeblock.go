package pages

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type studioCodeBlockOptions struct {
	Key        string
	Title      string
	Lang       string
	LangLabel  string
	Code       string
	CopyText   string
	CopyLabel  string
	OnCopy     func(string)
	OnCanvas   bool
	MinHeight  float32
	MaxHeight  float32
	Compact    bool
	HideHeader bool
}

type codeCopyFeedbackState struct {
	key   string
	until time.Time
	seq   uint64
}

func studioCodeSurfaceColors(onCanvas bool) (headBg, bodyBg, borderCol s.Color) {
	c, t := ui.Current(), design.TokensOf()
	dark, hc := c.Theme().Dark, c.Preferences().HighContrast
	borderCol = pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)
	if dark {
		return t.Color.Surface, t.Color.Sunken, borderCol
	}
	if onCanvas {
		return t.Color.Sunken, t.Color.Surface, borderCol
	}
	return t.Color.Sunken, t.Color.Canvas, borderCol
}

func (v *viewState) studioCodeCopyButton(copyKey, label, text string, onCopy func(string)) {
	t := design.TokensOf()
	st := pageWindowState("pages.code_copy_feedback", func() codeCopyFeedbackState { return codeCopyFeedbackState{} })
	now := v.currentClock()
	copied := st != nil && st.key == copyKey && !st.until.IsZero() && now.Before(st.until)
	fg := pick(copied, design.StateScale(design.StateSuccess).Fg, t.Color.FgTertiary)
	tip := pick(copied, tr("chat.action.copied"), cmp.Or(label, tr("common.copy")))
	markCopied := func() {
		if st == nil {
			return
		}
		st.key, st.until, st.seq = copyKey, time.Now().Add(1500*time.Millisecond), st.seq+1
		seq := st.seq
		time.AfterFunc(1500*time.Millisecond, func() {
			v.updateViewIfActive(func() {
				if st.seq == seq && st.key == copyKey {
					st.key, st.until = "", time.Time{}
				}
			})
		})
	}
	action := func() {
		if strings.TrimSpace(text) == "" {
			return
		}
		if onCopy != nil {
			markCopied()
			onCopy(text)
			return
		}
		v.copyToClipboard(text, tr("chat.toast.copied"), tr("chat.toast.copy_failed"), markCopied)
	}
	chatGhostBtn(pick(copied, remixicon.Check, remixicon.Copy), tip, 24, 13, t.Radius.SM, fg, pick(copied, fg, t.Color.FgPrimary), strings.TrimSpace(text) == "").
		Key("code-copy-" + copyKey).OnClick(v.withNotify(action))
}

func (v *viewState) studioCodeBlock(opts studioCodeBlockOptions) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	dark, hc := c.Theme().Dark, c.Preferences().HighContrast
	in, rel, clr, ty := t.Space.Inset, t.Space.Rel, t.Color, t.Type
	headBg, bodyBg, bdrCol := studioCodeSurfaceColors(opts.OnCanvas)
	copyPayload := cmp.Or(opts.CopyText, opts.Code)
	codeText := strings.ReplaceAll(opts.Code, "\t", "    ")
	spans := highlightStudioCode(codeText, opts.Lang, dark, clr.FgPrimary)
	padY := pick(opts.Compact, in.NestedY, in.NestedX)
	padX := pick(opts.Compact, in.NestedX, in.Surface)

	renderSpans := func() {
		ui.Spans(spans).Style(
			s.Font("monospace"),
			s.FontSize(ty.Caption),
			s.LineHeight(1.58),
			s.FontFeatures("tnum"),
			s.TextColor(clr.FgPrimary),
			s.NoWrap(true),
		).Selectable()
	}

	renderBody := func() {
		if opts.MaxHeight > 0 {
			type codeScrollKey struct{ key string }
			st := *pageStateOr(codeScrollKey{opts.Key}, ui.NewScrollState)
			host := ui.Column().Key("code-scroll-host-" + opts.Key).Style(fillMin0, styleIf(opts.MinHeight > 0, s.MinHeight(opts.MinHeight)), s.MaxHeight(opts.MaxHeight))
			host.Children(func() {
				sc := ui.ScrollView().Key("code-scroll-"+opts.Key).Style(
					fillMin0, s.Overflow(s.ScrollBoth),
					styleIf(opts.MinHeight > 0, s.MinHeight(opts.MinHeight)),
					s.MaxHeight(opts.MaxHeight),
				).TrackScroll(st).Scrollbars(false)
				ui.Effect(func() {
					x, maxX, hostW := st.X(), st.MaxX(), host.Size().Get().Width
					if g, ok := horizontalFadeMask(x > 1, maxX > 1 && x < maxX-1, pick(hostW > 0, min(0.14, max(0.04, 24/max(1, hostW))), float32(0.08))); ok {
						sc.Mask(ui.Mask{Image: g})
					} else {
						sc.Mask()
					}
				})
				sc.Children(func() {
					ui.Box().Style(noShrink, s.Padding(func() s.Edges {
						bPad := pick(st.MaxX() > 0.5, padY+scrollbarGutter, padY)
						rPad := pick(st.MaxY() > 0.5, padX+scrollbarGutter, padX)
						return s.Pad(padY, rPad, bPad, padX)
					})).Children(renderSpans)
				})
				design.RenderOverlayScrollbars(host, sc, design.OverlayScrollbarOptions{
					Key: "cb-" + opts.Key, Scroll: st, Vertical: true, Horizontal: true, SurfaceColor: bodyBg,
				})
			})
			return
		}
		studioHorizontalOverlayScroll("cb-"+opts.Key, horizontalOverlayOptions{
			SurfaceColor: bodyBg, StickyHorizontal: true, ReserveBottomPad: true,
		}, func() {
			boxOf(renderSpans, noShrink, s.Padding(padY, padX))
		})
	}

	col := ui.Column().Key("code-block-"+opts.Key).Style(
		fillMin0, s.Gap(t.Space.Scale.Zero), s.Radius(t.Radius.Floating),
		s.Overflow(s.Clip), s.Background(bodyBg),
	)
	if hc {
		design.ApplyBorderOverlay(col, 1.5, bdrCol, t.Radius.Floating)
	} else {
		col.Style(border1(bdrCol))
	}

	langTag := cmp.Or(strings.TrimSpace(opts.LangLabel), strings.TrimSpace(opts.Lang))
	showLangPill := langTag != "" && !strings.EqualFold(langTag, strings.TrimSpace(opts.Title))
	headerText := cmp.Or(strings.TrimSpace(opts.Title), langTag)
	showCopy := strings.TrimSpace(copyPayload) != "" && (opts.CopyLabel != "" || opts.OnCopy != nil || !opts.HideHeader)

	col.Children(func() {
		if !opts.HideHeader && (headerText != "" || showCopy) {
			ui.Row().Style(
				fillMin0, s.MinHeight(t.Control.MD), s.Align(s.Center), s.Gap(rel.Tight),
				s.Background(headBg), s.Padding(in.ControlY, in.NestedY, in.ControlY, in.NestedX),
			).Children(func() {
				svgGlyph(remixicon.Code, 13, clr.FgTertiary)
				if headerText != "" {
					titleEl := shellTxt(headerText, clr.FgSecondary, s.FontWeight(500), singleMin0, styleIf(opts.Title == "", s.Font("monospace")))
					tipTrunc(titleEl, headerText, ty.ShellLabel, false)
				}
				emitIf(showLangPill, func() {
					boxOf(func() {
						txtOf(langTag, ty.ShellDetail, clr.FgTertiary, s.Font("monospace"), s.FontWeight(500), s.SingleLine(true))
					}, noShrink, s.MinHeight(18), centerXY, s.Padding(t.Space.Scale.Zero, in.MicroX), s.Radius(t.Radius.XS), s.Background(pick(dark, clr.SurfaceHover, clr.Canvas)), border1(clr.BorderSubtle))
				})
				ui.Spacer()
				emitIf(showCopy, func() {
					v.studioCodeCopyButton(opts.Key, opts.CopyLabel, copyPayload, opts.OnCopy)
				})
			})
			cardDivider()
		}
		renderBody()
	})
	return col
}

func formatShellCommandMultiline(args []string, win, placeholders bool) string {
	mode := pick(win, 1, 0)
	escaped := make([]string, len(args))
	for i, a := range args {
		escaped[i] = formatCommandToken(a, mode, placeholders)
	}
	if len(escaped) <= 2 {
		return strings.Join(escaped, " ")
	}
	lines := make([]string, 0, len(escaped))
	i := 0
	// Group executable + initial subcommand (e.g. "omlx serve", "python -m mlx_lm.server", "python serve/server.py").
	head := escaped[0]
	i = 1
	baseBin := strings.ToLower(filepath.Base(strings.ReplaceAll(args[0], "\\", "/")))
	isPython := strings.HasPrefix(baseBin, "python")
	if isPython && i+1 < len(args) && args[i] == "-m" {
		head += " " + escaped[i] + " " + escaped[i+1]
		i += 2
	} else if i < len(args) && !strings.HasPrefix(args[i], "-") {
		head += " " + escaped[i]
		i++
	}
	lines = append(lines, head)
	for i < len(args) {
		tok := args[i]
		if strings.HasPrefix(tok, "-") && !strings.Contains(tok, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			lines = append(lines, "  "+escaped[i]+" "+escaped[i+1])
			i += 2
			continue
		}
		lines = append(lines, "  "+escaped[i])
		i++
	}
	if len(lines) == 1 {
		return lines[0]
	}
	cont := pick(win, " ^\n", " \\\n")
	return strings.Join(lines, cont)
}

func studioCodePalette(dark bool) [6]s.Color {
	// [0] keyword/flag, [1] string/path, [2] number/host, [3] command/type, [4] comment/muted, [5] json-key/placeholder
	if dark {
		return [6]s.Color{
			s.Hex("#c4b5fd"),
			s.Hex("#5eead4"),
			s.Hex("#fcd34d"),
			s.Hex("#93c5fd"),
			s.Hex("#6c7789"),
			s.Hex("#60a5fa"),
		}
	}
	return [6]s.Color{
		s.Hex("#4f46e5"),
		s.Hex("#0f766e"),
		s.Hex("#b45309"),
		s.Hex("#1d4ed8"),
		s.Hex("#64748b"),
		s.Hex("#2563eb"),
	}
}

func isShellCodeLang(lang string) bool {
	return slices.Contains([]string{"sh", "bash", "shell", "zsh", "cmd", "powershell", "ps1", "curl", "env", "cli"}, strings.ToLower(strings.TrimSpace(lang)))
}

func highlightStudioCode(code, lang string, dark bool, baseFg s.Color) []ui.Span {
	if isShellCodeLang(lang) {
		return highlightShellCode(code, dark, baseFg)
	}
	return highlightGenericCode(code, lang, dark, baseFg)
}

func highlightShellCode(code string, dark bool, baseFg s.Color) []ui.Span {
	pal := studioCodePalette(dark)
	baseSt := s.TextColor(baseFg)
	var spans []ui.Span
	appendSpan := func(txt string, st s.Attr) {
		if txt != "" {
			spans = append(spans, ui.Span{Text: txt, Style: st})
		}
	}
	isNumericOrHost := func(tok string) bool {
		if tok == "" {
			return false
		}
		hasDigitChar := false
		for _, r := range tok {
			if r >= '0' && r <= '9' {
				hasDigitChar = true
			} else if r != '.' && r != ':' && r != '-' && r != '_' {
				return false
			}
		}
		return hasDigitChar
	}
	isPathToken := func(tok string) bool {
		return strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "../") ||
			strings.HasPrefix(tok, "~/") || strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") ||
			(len(tok) > 2 && unicode.IsLetter(rune(tok[0])) && tok[1] == ':' && (tok[2] == '\\' || tok[2] == '/'))
	}
	emitExecutable := func(tok string) {
		sepIdx := max(strings.LastIndexByte(tok, '/'), strings.LastIndexByte(tok, '\\'))
		if sepIdx >= 0 && sepIdx+1 < len(tok) {
			appendSpan(tok[:sepIdx+1], s.TextColor(pal[4]))
			appendSpan(tok[sepIdx+1:], s.Of(s.TextColor(pal[3]), s.FontWeight(600)))
			return
		}
		appendSpan(tok, s.Of(s.TextColor(pal[3]), s.FontWeight(600)))
	}

	lines := strings.Split(code, "\n")
	continued, inSingleQuote := false, false
	for li, line := range lines {
		if li > 0 {
			appendSpan("\n", baseSt)
		}
		if inSingleQuote {
			if end := strings.IndexByte(line, '\''); end >= 0 {
				if end > 0 {
					spans = append(spans, highlightGenericCode(line[:end], "json", dark, baseFg)...)
				}
				appendSpan("'", s.TextColor(pal[1]))
				inSingleQuote = false
				if end+1 < len(line) {
					appendSpan(line[end+1:], baseSt)
				}
			} else {
				spans = append(spans, highlightGenericCode(line, "json", dark, baseFg)...)
			}
			continued = false
			continue
		}
		i, firstTokOnCmd := 0, !continued
		nextContinued := false
		for i < len(line) {
			if line[i] == ' ' || line[i] == '\t' {
				j := i + 1
				for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
					j++
				}
				appendSpan(line[i:j], baseSt)
				i = j
				continue
			}
			// Shell comment
			if line[i] == '#' {
				appendSpan(line[i:], s.Of(s.TextColor(pal[4]), s.Italic(true)))
				break
			}
			// Quoted string (supports multiline single-quoted JSON payloads like curl -d '{...}')
			if line[i] == '"' || line[i] == '\'' {
				q, j, closed := line[i], i+1, false
				for j < len(line) {
					if line[j] == '\\' && q == '"' && j+1 < len(line) {
						j += 2
						continue
					}
					if line[j] == q {
						j++
						closed = true
						break
					}
					j++
				}
				if !closed && q == '\'' {
					appendSpan("'", s.TextColor(pal[1]))
					if i+1 < len(line) {
						spans = append(spans, highlightGenericCode(line[i+1:], "json", dark, baseFg)...)
					}
					inSingleQuote = true
					firstTokOnCmd = false
					break
				}
				appendSpan(line[i:j], s.TextColor(pal[1]))
				firstTokOnCmd = false
				i = j
				continue
			}
			// Read whitespace-delimited token
			j := i
			for j < len(line) && line[j] != ' ' && line[j] != '\t' {
				if line[j] == '"' || line[j] == '\'' {
					break
				}
				j++
			}
			if j == i {
				appendSpan(line[i:i+1], baseSt)
				i++
				continue
			}
			tok := line[i:j]
			restTrim := strings.TrimSpace(line[j:])
			switch {
			case (tok == `\` || tok == "^") && restTrim == "":
				appendSpan(tok, s.TextColor(pal[4]))
				nextContinued = true
			case firstTokOnCmd && (tok == "export" || tok == "set" || tok == "sudo"):
				appendSpan(tok, s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
				firstTokOnCmd = false
			case firstTokOnCmd:
				if eq := strings.IndexByte(tok, '='); eq > 0 && !strings.HasPrefix(tok, "-") && !isPathToken(tok) {
					appendSpan(tok[:eq], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
					appendSpan("=", s.TextColor(pal[4]))
					appendSpan(tok[eq+1:], s.TextColor(pal[1]))
				} else {
					emitExecutable(tok)
				}
				firstTokOnCmd = false
			case strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">") && len(tok) > 2:
				appendSpan(tok, s.Of(s.TextColor(pal[5]), s.Italic(true)))
			case strings.HasPrefix(tok, "-") && len(tok) > 1:
				if eq := strings.IndexByte(tok, '='); eq > 1 {
					appendSpan(tok[:eq], s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
					appendSpan("=", s.TextColor(pal[4]))
					val := tok[eq+1:]
					valColor := pick(isNumericOrHost(val), pal[2], pick(isPathToken(val), pal[1], baseFg))
					appendSpan(val, s.TextColor(valColor))
				} else {
					appendSpan(tok, s.Of(s.TextColor(pal[0]), s.FontWeight(500)))
				}
			case strings.Contains(tok, "=") && !isPathToken(tok) && !strings.HasPrefix(tok, "="):
				eq := strings.IndexByte(tok, '=')
				appendSpan(tok[:eq], s.Of(s.TextColor(pal[3]), s.FontWeight(500)))
				appendSpan("=", s.TextColor(pal[4]))
				appendSpan(tok[eq+1:], s.TextColor(pal[1]))
			case isNumericOrHost(tok):
				appendSpan(tok, s.TextColor(pal[2]))
			case isPathToken(tok):
				appendSpan(tok, s.TextColor(pal[1]))
			default:
				appendSpan(tok, baseSt)
			}
			i = j
		}
		continued = nextContinued
	}
	if len(spans) == 0 {
		return []ui.Span{{Text: code, Style: baseSt}}
	}
	return spans
}

func highlightGenericCode(code, lang string, dark bool, baseFg s.Color) []ui.Span {
	pal := studioCodePalette(dark)
	l, spans, i, baseSt := strings.ToLower(strings.TrimSpace(lang)), []ui.Span(nil), 0, s.TextColor(baseFg)
	isJSON, isHash := l == "json", slices.Contains([]string{"python", "py", "yaml", "yml", "toml"}, l)
	isSt := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' }
	isId := func(b byte) bool { return isSt(b) || (b >= '0' && b <= '9') }
	var plain strings.Builder
	doFl := func() { spans = append(spans, ui.Span{Text: plain.String(), Style: baseSt}); plain.Reset() }
	flush := func() { emitIf(plain.Len() > 0, doFl) }
	emit := func(st s.Attr, j int) { flush(); spans, i = append(spans, ui.Span{Text: code[i:j], Style: st}), j }
	for i < len(code) {
		b, j := code[i], i+1
		switch {
		case (!isJSON && j < len(code) && b == '/' && code[j] == '/') || (isHash && b == '#'):
			end := strings.IndexByte(code[i:], '\n')
			emit(s.Of(s.TextColor(pal[4]), s.Italic(true)), i+pick(end < 0, len(code)-i, end))
		case b == '"' || b == '\'' || b == '`':
			for j < len(code) && (code[j] != '\n' || b == '`') {
				if code[j] == '\\' && b != '`' && j+1 < len(code) {
					j += 2
				} else if j++; code[j-1] == b {
					break
				}
			}
			emit(s.TextColor(pick(isJSON && b == '"' && strings.HasPrefix(strings.TrimLeft(code[j:], " \t"), ":"), pal[5], pal[1])), j)
		case b >= '0' && b <= '9' && (i == 0 || !isId(code[i-1])):
			for ; j < len(code) && ((code[j] >= '0' && code[j] <= '9') || code[j] == '.' || code[j] == '_'); j++ {
			}
			emit(s.TextColor(pal[2]), j)
		case isSt(b):
			for ; j < len(code) && isId(code[j]); j++ {
			}
			w := code[i:j]
			kw, ty := strings.Contains(chatKWSet, " "+w+" "), strings.Contains(chatTypeSet, " "+w+" ") || (len(w) > 1 && unicode.IsUpper(rune(w[0])) && !isJSON)
			st := pick(kw, s.Of(s.TextColor(pal[0]), s.FontWeight(500)), s.TextColor(pal[3]))
			swpElse(kw || ty, func() { emit(st, j) }, func() { plain.WriteString(w); i = j })
		default:
			_, i = plain.WriteByte(b), i+1
		}
	}
	flush()
	return pick(len(spans) > 0, spans, []ui.Span{{Text: code, Style: baseSt}})
}
