package pages

import (
	"cmp"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
	"weak"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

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
	head, i := escaped[0], 1
	baseBin := strings.ToLower(filepath.Base(strings.ReplaceAll(args[0], "\\", "/")))
	if strings.HasPrefix(baseBin, "python") && i+1 < len(args) && args[i] == "-m" {
		head += " " + escaped[i] + " " + escaped[i+1]
		i += 2
	} else if i < len(args) && !strings.HasPrefix(args[i], "-") {
		head += " " + escaped[i]
		i++
	}
	lines = append(lines, head)
	isFlagValue := func(tok string) bool {
		return !strings.HasPrefix(tok, "-") || (len(tok) >= 2 && tok[0] == '-' && tok[1] >= '0' && tok[1] <= '9')
	}
	for i < len(args) {
		tok := args[i]
		if strings.HasPrefix(tok, "-") && !strings.Contains(tok, "=") && i+1 < len(args) && isFlagValue(args[i+1]) {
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
	return strings.Join(lines, pick(win, " ^\n", " \\\n"))
}

type studioCodeBlockOptions struct {
	Key             string
	Title           string
	Lang            string
	LangLabel       string
	Code            string
	CopyText        string
	CopyLabel       string
	OnCopy          func(string)
	OnCanvas        bool
	MinHeight       float32
	MaxHeight       float32
	Compact         bool
	HideHeader      bool
	Wrap            bool
	AllowWrapToggle bool
	ResetToken      uint64
}

type (
	studioCodeScrollKey  struct{ key string }
	studioCodeResetKey   struct{ key string }
	studioCodeWrapKey    struct{ key string }
	studioUsageActiveKey struct{}
	studioUsageActiveVal struct {
		key     string
		openSeq uint64
	}
)

func studioCodeBlockScrollState(key string) *ui.ScrollState {
	return *pageStateOr(studioCodeScrollKey{key}, ui.NewScrollState)
}

func resetStudioCodeBlockScroll(key string) {
	if st := pageWindowState(studioCodeScrollKey{key}, ui.NewScrollState); st != nil && *st != nil {
		(*st).ScrollTo(0, 0, ui.Animation{})
	}
}

func serviceUsageCodeBlockKey(baseURL, model, tab string) string {
	return "usage-snippet-" + strings.TrimSpace(baseURL) + "|" + strings.TrimSpace(model) + "-" + cmp.Or(strings.TrimSpace(tab), "curl")
}

func resetServiceUsageCodeScrolls(baseURL, model string) {
	for _, tab := range []string{"curl", "python", "env"} {
		resetStudioCodeBlockScroll(serviceUsageCodeBlockKey(baseURL, model, tab))
	}
}

func syncServiceUsageCodeBlockScroll(key string, openSeq uint64) {
	prev := pageStateOr(studioUsageActiveKey{}, func() studioUsageActiveVal { return studioUsageActiveVal{} })
	if prev.key != key || prev.openSeq != openSeq {
		prev.key, prev.openSeq = key, openSeq
		resetStudioCodeBlockScroll(key)
	}
}

type studioCommandStripOptions struct {
	Key       string
	Command   string
	Lang      string
	CopyLabel string
	CopyAria  string
	OnCopy    func(string)
	PadY      float32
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
	return t.Color.Canvas, t.Color.Sunken, borderCol
}

func renderStudioCodeCopyButton(copyKey, label, ariaLabel, text string, onCopy func(string)) {
	c, t := safeCurrentContext(), design.TokensOf()
	v := activeFrameViewState()
	st := pageWindowState("pages.code_copy_feedback", func() codeCopyFeedbackState { return codeCopyFeedbackState{} })
	now := pick(v != nil, func() time.Time { return v.currentClock() }, time.Now)()
	copied := st != nil && st.key == copyKey && !st.until.IsZero() && now.Before(st.until)
	fg := pick(copied, design.StateScale(design.StateSuccess).Fg, t.Color.FgTertiary)
	tip := pick(copied, tr("chat.action.copied"), cmp.Or(label, tr("common.copy")))
	var wp weak.Pointer[ui.Context]
	if c != nil {
		wp = weak.Make(c)
	}
	markCopied := func() {
		if st == nil {
			return
		}
		st.key, st.until, st.seq = copyKey, time.Now().Add(1500*time.Millisecond), st.seq+1
		seq := st.seq
		time.AfterFunc(1500*time.Millisecond, func() {
			reset := func() {
				if st.seq == seq && st.key == copyKey {
					st.key, st.until = "", time.Time{}
				}
			}
			if v != nil {
				v.updateViewIfActive(reset)
				return
			}
			if ctx := wp.Value(); ctx != nil {
				ctx.Post(func() { reset(); notifyActiveView() })
			}
		})
	}
	action := func() {
		if strings.TrimSpace(text) == "" {
			return
		}
		if onCopy != nil {
			markCopied()
			onCopy(text)
			notifyActiveView()
			return
		}
		if v != nil {
			v.copyToClipboard(text, tr("chat.toast.copied"), tr("chat.toast.copy_failed"), markCopied)
			return
		}
		if ctx := safeCurrentContext(); ctx != nil {
			ctx.WriteClipboardThen(text, func(err error) {
				if err == nil {
					markCopied()
					notifyActiveView()
				}
			})
		}
	}
	btn := chatGhostBtn(pick(copied, remixicon.Check, remixicon.Copy), tip, 24, 13, t.Radius.SM, fg, pick(copied, fg, t.Color.FgPrimary), strings.TrimSpace(text) == "").
		Key("code-copy-" + copyKey).OnClick(action)
	emitIf(ariaLabel != "", func() { btn.Label(ariaLabel) })
}

func (v *viewState) studioCodeCopyButton(copyKey, label, text string, onCopy func(string)) {
	renderStudioCodeCopyButton(copyKey, label, "", text, onCopy)
}

func (v *viewState) studioCodeBlock(opts studioCodeBlockOptions) ui.Element {
	return renderStudioCodeBlock(opts)
}

func renderStudioCodeBlock(opts studioCodeBlockOptions) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	dark, hc := c.Theme().Dark, c.Preferences().HighContrast
	in, rel, clr, ty := t.Space.Inset, t.Space.Rel, t.Color, t.Type
	headBg, bodyBg, bdrCol := studioCodeSurfaceColors(opts.OnCanvas)
	copyPayload := cmp.Or(opts.CopyText, opts.Code)
	wrap := opts.Wrap
	if opts.AllowWrapToggle {
		wrap = *pageStateOr(studioCodeWrapKey{opts.Key}, func() bool { return opts.Wrap })
	}
	codeText := strings.ReplaceAll(opts.Code, "\t", "    ")
	resolvedLang := detectCodeLanguage(codeText, opts.Lang)
	spans := highlightStudioCode(codeText, resolvedLang, dark, clr.FgPrimary)
	padY := pick(opts.Compact, in.NestedY, in.NestedX)
	padX := pick(opts.Compact, in.NestedX, in.Surface)

	renderSpans := func() {
		ui.Spans(spans).Style(
			s.Font("monospace"),
			s.FontSize(ty.Caption),
			s.LineHeight(1.58),
			s.FontFeatures("tnum"),
			s.TextColor(clr.FgPrimary),
			styleIf(!wrap, s.NoWrap(true)),
		).Selectable()
	}

	renderBody := func() {
		if opts.MaxHeight > 0 {
			st := studioCodeBlockScrollState(opts.Key)
			if opts.ResetToken > 0 {
				tok := pageStateOr(studioCodeResetKey{opts.Key}, func() uint64 { return 0 })
				if *tok != opts.ResetToken {
					*tok = opts.ResetToken
					st.ScrollTo(0, 0, ui.Animation{})
				}
			}
			host := ui.Column().Key("code-scroll-host-"+opts.Key).Style(fillMin0, styleIf(opts.MinHeight > 0, s.MinHeight(opts.MinHeight)), s.MaxHeight(opts.MaxHeight))
			host.Children(func() {
				sc := ui.ScrollView().Key("code-scroll-"+opts.Key).Style(
					fillMin0, styleIf(!wrap, s.Overflow(s.ScrollBoth)),
					styleIf(opts.MinHeight > 0, s.MinHeight(opts.MinHeight)),
					s.MaxHeight(opts.MaxHeight),
				).TrackScroll(st).Scrollbars(false)
				if !wrap {
					ui.Effect(func() {
						x, maxX, hostW := st.X(), st.MaxX(), host.Size().Get().Width
						if g, ok := horizontalFadeMask(x > 1, maxX > 1 && x < maxX-1, pick(hostW > 0, min(0.14, max(0.04, 24/max(1, hostW))), float32(0.08))); ok {
							sc.Mask(ui.Mask{Image: g})
						} else {
							sc.Mask()
						}
					})
				}
				sc.Children(func() {
					ui.Box().Style(pick(wrap, fillMin0, noShrink), s.Padding(func() s.Edges {
						bPad := pick(!wrap && st.MaxX() > 0.5, padY+scrollbarGutter, padY)
						rPad := pick(st.MaxY() > 0.5, padX+scrollbarGutter, padX)
						return s.Pad(padY, rPad, bPad, padX)
					})).Children(renderSpans)
				})
				design.RenderOverlayScrollbars(host, sc, design.OverlayScrollbarOptions{
					Key: "cb-" + opts.Key, Scroll: st, Vertical: true, Horizontal: !wrap, HorizontalAlwaysVisible: !wrap, SurfaceColor: bodyBg,
				})
			})
			return
		}
		if wrap {
			boxOf(renderSpans, fillMin0, s.Padding(padY, padX))
			return
		}
		studioHorizontalOverlayScroll("cb-"+opts.Key, horizontalOverlayOptions{
			SurfaceColor: bodyBg, StickyHorizontal: true, ReserveBottomPad: true, AlwaysVisible: true,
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

	langTag := cmp.Or(strings.TrimSpace(opts.LangLabel), resolvedLang)
	headerText := cmp.Or(strings.TrimSpace(opts.Title), langTag)
	showLangPill := langTag != "" && !strings.EqualFold(langTag, headerText)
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
					}, noShrink, s.MinHeight(18), centerXY, s.Padding(t.Space.Scale.Zero, in.MicroX), s.Radius(t.Radius.XS), s.Background(pick(dark, clr.SurfaceHover, pick(opts.OnCanvas, clr.Canvas, clr.Sunken))), border1(clr.BorderSubtle))
				})
				ui.Spacer()
				emitIf(opts.AllowWrapToggle, func() {
					wrapLbl := pick(wrap, tr("common.codeblock.wrap_mode"), tr("common.codeblock.single_line_mode"))
					aria := pick(wrap, tr("common.codeblock.switch_to_single_line"), tr("common.codeblock.switch_to_wrap"))
					inlineButton(design.ButtonGhost, wrapLbl).Key("code-wrap-" + opts.Key).Label(aria).OnClick(func() {
						st := pageStateOr(studioCodeWrapKey{opts.Key}, func() bool { return opts.Wrap })
						*st = !*st
						notifyActiveView()
					})
				})
				emitIf(showCopy, func() {
					renderStudioCodeCopyButton(opts.Key, opts.CopyLabel, "", copyPayload, opts.OnCopy)
				})
			})
			cardDivider()
		}
		renderBody()
	})
	return col
}

func renderStudioCommandStrip(opts studioCommandStripOptions) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	dark, hc := c.Theme().Dark, c.Preferences().HighContrast
	in, rel, clr, ty := t.Space.Inset, t.Space.Rel, t.Color, t.Type
	_, bodyBg, bdrCol := studioCodeSurfaceColors(false)
	padY := pick(opts.PadY > 0, opts.PadY, in.NestedY)
	cmd := strings.TrimSpace(opts.Command)
	lang := cmp.Or(strings.TrimSpace(opts.Lang), "sh")

	row := ui.Row().Key("cmd-strip-"+opts.Key).Style(
		fillMin0, s.Align(s.Center), s.Gap(rel.Tight),
		s.Padding(padY, in.NestedY, padY, in.NestedX),
		s.Radius(t.Radius.Control), s.Background(bodyBg), s.Overflow(s.Clip),
	)
	if hc {
		design.ApplyBorderOverlay(row, 1.5, bdrCol, t.Radius.Control)
	} else {
		row.Style(border1(bdrCol))
	}

	row.Children(func() {
		svgGlyph(remixicon.Code, 13, clr.FgTertiary)
		boxOf(func() {
			if cmd == "" {
				txtOf("—", ty.Caption, clr.FgTertiary, s.Font("monospace"), s.SingleLine(true))
				return
			}
			spans := highlightStudioCode(cmd, lang, dark, clr.FgPrimary)
			horizontalFadeStrip("cmd-strip-"+opts.Key, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: false, FadeWidth: 20}, func() {
				el := ui.Spans(spans).Style(s.Font("monospace"), s.FontSize(ty.Caption), s.FontFeatures("tnum"), s.TextColor(clr.FgPrimary), s.NoWrap(true)).Selectable()
				design.TooltipIfTruncatedStyled(el, cmd, cmd, design.TooltipStyleOptions{FontSize: ty.Caption, Monospace: true, AlignStart: true, ShowArrow: true})
			}).Style(fillMin0)
		}, growMin0)
		renderStudioCodeCopyButton("strip-"+opts.Key, opts.CopyLabel, opts.CopyAria, cmd, opts.OnCopy)
	})
	return row
}

func renderStudioStreamCode(key, text, lang string, font ui.Font, lh float32, color s.Color, noWrap bool, buf *design.StreamBuffer) ui.Element {
	dark := ui.Current() != nil && ui.Current().Theme().Dark
	spans := highlightStudioCode(text, lang, dark, color)
	offs := make([]int, len(spans))
	cursor := 0
	for i, sp := range spans {
		offs[i] = cursor
		cursor += utf8.RuneCountInString(sp.Text)
	}
	return design.StreamRichText(design.StreamTextOptions{
		Key:             key,
		Spans:           spans,
		SpanRuneOffsets: offs,
		Font:            font,
		LineHeight:      lh,
		Color:           color,
		Dark:            dark,
		Reduced:         !design.MotionAnimated(),
		NoWrap:          noWrap,
		Selectable:      true,
		Buffer:          buf,
	})
}
