package pages

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func formatCompactDurationMS(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	sec := int64(math.Round(float64(ms) / 1000.0))
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	minTotal := sec / 60
	remSec := sec % 60
	if minTotal < 60 {
		if remSec == 0 {
			return fmt.Sprintf("%dm", minTotal)
		}
		return fmt.Sprintf("%dm %ds", minTotal, remSec)
	}
	hours := minTotal / 60
	remMin := minTotal % 60
	return fmt.Sprintf("%dh %dm", hours, remMin)
}

func formatCompactDurationFloatMS(ms float64) string {
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return ""
	}
	if ms < 1000 {
		return fmt.Sprintf("%.0fms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.1fs", ms/1000.0)
	}
	return formatCompactDurationMS(int64(math.Round(ms)))
}

func localizeCaseErrorCategory(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if trimmed == core.CaseSkipErrorCategory {
		return tr("detail.error_category.user_skipped")
	}
	if trimmed == "thinking_tag_leak" || trimmed == "thinking_budget_exhausted" {
		if msg, ok := humanKnown(trimmed); ok {
			return msg
		}
	}
	return trimmed
}

func renderRuleCheckDiffChip(label, val string, kind design.StateKind) {
	t := design.TokensOf()
	sc := design.StateScale(kind)
	hc := currentPreferences().HighContrast
	bg := pick(kind == design.StateNeutral, t.Color.Surface, pick(hc, t.Color.Surface, sc.SubtleBg))
	bdr := pick(kind == design.StateNeutral, t.Color.BorderSubtle, sc.Border)
	valFg := pick(kind == design.StateNeutral, t.Color.FgPrimary, sc.Fg)
	ui.Row().Style(
		s.Align(s.Center), s.Wrap(true), s.Gap(t.Space.Rel.Atomic),
		s.Padding(t.Space.Inset.MicroY, t.Space.Inset.NestedY),
		s.Radius(t.Radius.SM), s.Background(bg), border1(bdr),
		s.MaxWidth(s.Percent(100)), s.MinWidth(0),
	).Children(func() {
		txtOf(label+":", t.Type.ShellLabel, t.Color.FgTertiary, s.FontWeight(600), noShrink, s.SingleLine(true))
		txtOf(val, t.Type.Caption, valFg, s.FontFeatures("tnum"), s.Pretty(true), s.MinWidth(0)).Selectable()
	})
}

func renderRuleChecksPanel(key string, checks []core.RuleCheck, showLegacyFallback bool) {
	renderRuleChecksPanelBounded(key, checks, showLegacyFallback, 0)
}

func renderRuleChecksPanelBounded(key string, checks []core.RuleCheck, showLegacyFallback bool, maxListH float32) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	if len(checks) == 0 {
		emitIf(showLegacyFallback, func() {
			capTxt(tr("detail.rules.legacy_fallback"), c.FgTertiary, s.Pretty(true))
		})
		return
	}
	var passedChecks, failedChecks []core.RuleCheck
	for _, chk := range checks {
		if chk.Passed {
			passedChecks = append(passedChecks, chk)
		} else {
			failedChecks = append(failedChecks, chk)
		}
	}
	passed := len(passedChecks)
	allPassed := len(failedChecks) == 0
	sumKind := pick(allPassed, design.StateSuccess, design.StateDanger)
	baseKey := cmp.Or(key, "rc")

	renderRow := func(chk core.RuleCheck, rowKey string, padX float32) {
		rowKind := pick(chk.Passed, design.StateSuccess, design.StateDanger)
		rowScale := design.StateScale(rowKind)
		mark := pick(chk.Passed, "✓", "✗")
		ruleLabel := localizeRuleCheckLabel(chk.Rule, chk.Label)
		statusLabel := tr(pick(chk.Passed, "detail.rules.pass", "detail.rules.fail"))

		ui.Row().Key(rowKey).Style(
			fillMin0, s.Align(s.Start), s.Gap(g.Tight), s.Padding(in.NestedY, padX),
		).Children(func() {
			ui.Box().Style(noShrink, s.MinHeight(badgeRowMinHeight()), centerXY).Children(func() {
				centeredSlot(18, 18, func() {
					txtOf(mark, ty.Caption, rowScale.Fg, s.FontWeight(700), s.SingleLine(true))
				}).Style(
					s.Radius(t.Radius.XS),
					s.Background(pick(currentPreferences().HighContrast, c.Surface, rowScale.SubtleBg)),
					border1(rowScale.Border),
				)
			})
			ui.Column().Style(growMin0, s.Gap(g.Atomic)).Children(func() {
				hWrapCenter(g.Tight, func() {
					bodyTxt(ruleLabel, c.FgPrimary, s.FontWeight(600), s.Pretty(true), s.MinWidth(0))
					inlineBadge(statusLabel, rowKind, badgeOptions{Size: design.SizeSM, Style: badgeDot})
					emitIf(chk.Rule != "" && !strings.EqualFold(strings.TrimSpace(chk.Rule), ruleLabel), func() {
						capTxt("· "+chk.Rule, c.FgTertiary, s.SingleLine(true))
					})
				}).Style(fillMin0, s.MinHeight(badgeRowMinHeight()))
				expVal, actVal := localizeRuleCheckExpected(chk.Rule, chk.Expected), localizeRuleCheckActual(chk.Rule, chk.Actual)
				emitIf(expVal != "" || actVal != "", func() {
					hWrapCenter(g.Tight, func() {
						emitIf(expVal != "", func() {
							renderRuleCheckDiffChip(tr("detail.rules.expected"), expVal, design.StateNeutral)
						})
						emitIf(actVal != "", func() {
							renderRuleCheckDiffChip(tr("detail.rules.actual"), actVal, rowKind)
						})
					}).Style(fillMin0)
				})
				if msg := localizeRuleCheckMessage(chk.Message); msg != "" {
					msgFg := pick(chk.Passed, c.FgSecondary, rowScale.Fg)
					prettyText(msg).Style(s.FontSize(ty.Caption), s.TextColor(msgFg)).Selectable()
				}
			})
		})
	}

	renderList := func(listKey, prefix string, items []core.RuleCheck, padX float32) {
		rowsFn := func() {
			for i, chk := range items {
				if i > 0 {
					cardDivider()
				}
				renderRow(chk, fmt.Sprintf("%s-item-%s-%d", baseKey, prefix, i), padX)
			}
		}
		if maxListH > 0 && len(items) > 4 {
			ui.ScrollView().Key(listKey).Style(wFill, s.MaxHeight(maxListH)).Children(func() {
				ui.Column().Style(fillMin0, s.Gap(0)).Children(rowsFn)
			})
			return
		}
		rowsFn()
	}

	keyCol(cmp.Or(key, "rule-checks-panel"), g.Tight, func() {
		hWrapCenter(g.Tight, func() {
			txtOf(tr("detail.rules.title"), ty.Caption, c.FgSecondary, s.FontWeight(700), s.SingleLine(true))
			smBadge(trf("detail.rules.summary", "passed", passed, "total", len(checks)), sumKind, badgeSoft)
		})
		emitIf(len(failedChecks) > 0, func() {
			capTxt(ruleCheckFailureSummary(failedChecks), c.Danger.Fg, s.FontWeight(600), s.Pretty(true), s.MinWidth(0))
		})
		design.ApplyMaterial(ui.Column().Style(fillMin0, s.Gap(0), s.Overflow(s.Clip)), design.MaterialSunken).Children(func() {
			if allPassed {
				renderList(baseKey+"-scroll", "pass", passedChecks, in.NestedX)
				return
			}
			renderList(baseKey+"-fail-scroll", "fail", failedChecks, in.NestedX)
			emitIf(len(passedChecks) > 0, func() {
				cardDivider()
				ui.Box().Style(fillMin0, s.Padding(in.ControlY, in.NestedX)).Children(func() {
					design.FoldKeyedWith(baseKey+"-passed-fold", trf("detail.rules.passed_fold", "count", len(passedChecks)), true, false, func() {
						renderList(baseKey+"-pass-scroll", "pass", passedChecks, 0)
					})
				})
			})
		})
	})
}

func renderOutputReferencePaneCard(title, body, emptyFallback string, accentKind design.StateKind, copyLabel string, onCopy func()) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	trimmed := strings.TrimSpace(body)
	display := cmp.Or(body, emptyFallback)
	muted := trimmed == ""
	sc := design.StateScale(accentKind)

	design.ApplyMaterial(ui.Column().Role(ui.RoleGroup).Label(title).Style(fillMin0, s.Gap(g.Atomic), s.Padding(in.NestedY, in.NestedX)), design.MaterialSunken).Children(func() {
		fillRow(g.Tight, func() {
			colorDot(6, sc.Solid)
			txtOf(title, ty.Caption, c.FgSecondary, s.FontWeight(700), growMin0, s.SingleLine(true))
			emitIf(onCopy != nil && copyLabel != "", func() {
				caseModalIconButton(design.ButtonGhost, remixicon.Copy, 13, copyLabel, muted, onCopy)
			})
		})
		ui.Text(display).Style(
			s.FontSize(ty.Caption),
			s.TextColor(pick(muted, c.FgTertiary, c.FgPrimary)),
			s.Pretty(true),
			s.MaxLines(12),
			s.MinWidth(0),
		).Selectable()
	})
}

func renderOutputReferenceSideBySide(
	key string,
	responseText, expectedText string,
	showExpected bool,
	responseKind design.StateKind,
	onCopyResp, onCopyExp func(),
) {
	t := design.TokensOf()
	g := t.Space.Rel
	hasExp := showExpected && strings.TrimSpace(expectedText) != ""
	respCard := func() {
		renderOutputReferencePaneCard(
			tr("detail.case_drawer.response_title"),
			responseText,
			tr("detail.case_drawer.response_empty"),
			responseKind,
			tr("detail.case_drawer.copy_response"),
			onCopyResp,
		)
	}
	expCard := func() {
		renderOutputReferencePaneCard(
			tr("detail.case_drawer.expected_title"),
			expectedText,
			"",
			design.StateSuccess,
			tr("detail.case_drawer.copy_expected"),
			onCopyExp,
		)
	}
	keyCol(cmp.Or(key, "output-ref-diff"), g.Tight, func() {
		emitIf(hasExp, func() {
			txtOf(tr("detail.diff.title"), t.Type.Caption, t.Color.FgSecondary, s.FontWeight(700), s.SingleLine(true))
		})
		if !hasExp {
			respCard()
			return
		}
		effW := estimatedContentWidth()
		if compactForWidth(effW, 520) {
			vStack(g.Tight, func() { respCard(); expCard() })
			return
		}
		ui.Box().Style(fillMin0, s.Columns(s.Tracks(s.Fr(1), s.Fr(1))), s.Gap(g.Tight)).Children(func() {
			respCard()
			expCard()
		})
	})
}

func (v *viewState) caseLiveElapsedText(startedAt *string, fallbackMS *int64, live bool) (*ui.Signal[string], string) {
	if live && startedAt != nil && strings.TrimSpace(*startedAt) != "" {
		if sig, init := liveElapsedSignal(safeCurrentContext(), *startedAt, func(d time.Duration) string {
			return trf("detail.timing.current_elapsed", "duration", formatCompactDurationMS(d.Milliseconds()))
		}, nil); sig != nil || init != "" {
			return sig, init
		}
	}
	if fallbackMS != nil {
		return nil, trf("detail.timing.current_elapsed", "duration", formatCompactDurationMS(*fallbackMS))
	}
	return nil, ""
}
