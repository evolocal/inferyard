package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type (
	controlSize     = design.ControlSize
	designTokens    = design.Tokens
	controlTokens   = design.ControlTokens
	typeTokens      = design.TypeTokens
	radiusTokens    = design.RadiusTokens
	shadowSpec      = design.ShadowSpec
	elevationTokens = design.ElevationTokens
	materialKind    = design.MaterialKind
	cardTokens      = design.CardTokens
	metricTokens    = design.MetricTokens
	stateKind       = design.StateKind
	stateColors     = design.StateColors
)

const (
	sizeMD = design.SizeMD
	sizeSM = design.SizeSM
	sizeLG = design.SizeLG

	materialCanvas   = design.MaterialCanvas
	materialSunken   = design.MaterialSunken
	materialCard     = design.MaterialCard
	materialInset    = design.MaterialInset
	materialControl  = design.MaterialControl
	materialFloating = design.MaterialFloating
	materialModal    = design.MaterialModal

	stateNeutral = design.StateNeutral
	stateActive  = design.StateActive
	stateInfo    = design.StateInfo
	stateSuccess = design.StateSuccess
	stateWarning = design.StateWarning
	stateDanger  = design.StateDanger
)

type tokensCacheKey struct {
	dark, highContrast          bool
	accent                      string
	rem, space                  float32
	bg, surface, hover, pressed style.Color
	border, text, textMuted     style.Color
	focus, selection            style.Color
	tAccent, accentText         style.Color
	accentHover, accentPressed  style.Color
	success, warning, danger    style.Color
}

type tokensCacheEntry struct {
	valid  bool
	key    tokensCacheKey
	tokens designTokens
}

func tokens() designTokens {
	c := ui.Current()
	if c == nil {
		return design.TokensOf()
	}
	t := c.Theme()
	key := tokensCacheKey{
		dark:          t.Dark,
		highContrast:  c.Preferences().HighContrast,
		accent:        design.AccentFor(),
		rem:           t.Rem(1),
		space:         t.Space(1),
		bg:            t.Background,
		surface:       t.Surface,
		hover:         t.SurfaceHover,
		pressed:       t.SurfacePressed,
		border:        t.Border,
		text:          t.Text,
		textMuted:     t.TextMuted,
		focus:         t.Focus,
		selection:     t.Selection,
		tAccent:       t.Accent,
		accentText:    t.AccentText,
		accentHover:   t.AccentHover,
		accentPressed: t.AccentPressed,
		success:       t.Success,
		warning:       t.Warning,
		danger:        t.Danger,
	}
	cache := pageWindowState("pages.tokens_cache", func() tokensCacheEntry { return tokensCacheEntry{} })
	if cache != nil && cache.valid && cache.key == key {
		return cache.tokens
	}
	toks := design.TokensOf()
	if cache != nil {
		cache.valid, cache.key, cache.tokens = true, key, toks
	}
	return toks
}

func concentricRadius(outer, padding float32) float32 { return design.ConcentricRadius(outer, padding) }
func applyShadow(el ui.Element, s shadowSpec) ui.Element {
	return design.ApplyShadow(el, s)
}
func applyMaterial(el ui.Element, kind materialKind) ui.Element {
	t := tokens()
	switch kind {
	case materialCanvas:
		return el.Style(style.Background(t.Color.Canvas), style.Radius(t.Radius.None), style.Shadow(style.BoxShadow{}))
	case materialSunken:
		return el.Style(style.Background(t.Color.Sunken), style.Radius(t.Radius.Inset), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Shadow(style.BoxShadow{}))
	case materialCard:
		return applyShadow(el.Style(style.Background(t.Color.Surface), style.Radius(t.Radius.Surface), style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.BorderDefault)), t.Elevation.XS)
	case materialInset:
		return el.Style(style.Background(t.Color.Surface), style.Radius(t.Radius.Inset), style.BorderWidth(t.Card.Border), style.BorderColor(t.Color.BorderSubtle), style.Shadow(style.BoxShadow{}))
	case materialControl:
		return el.Style(style.Background(t.Color.Surface), style.Radius(t.Radius.Control), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Shadow(style.BoxShadow{}))
	case materialFloating:
		return applyShadow(el.Style(style.Background(t.Color.Elevated), style.Radius(t.Radius.Floating), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault)), t.Elevation.MD)
	case materialModal:
		return applyShadow(el.Style(style.Background(t.Color.Elevated), style.Radius(t.Radius.Modal), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault)), t.Elevation.LG)
	default:
		return el
	}
}
func stateColor(kind stateKind) style.Color { return tokens().State.ForKind(kind) }
func stateScale(kind stateKind) stateColorScale {
	colors := tokens().Color
	switch kind {
	case stateActive:
		return colors.Active
	case stateInfo:
		return colors.Info
	case stateSuccess:
		return colors.Success
	case stateWarning:
		return colors.Warning
	case stateDanger:
		return colors.Danger
	default:
		return colors.Neutral
	}
}
