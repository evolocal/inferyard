package pages

import (
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type (
	controlSize        = design.ControlSize
	designTokens       = design.Tokens
	controlTokens      = design.ControlTokens
	spaceTokens        = design.SpaceTokens
	spaceScale         = design.SpaceScale
	relationshipTokens = design.RelationshipTokens
	insetTokens        = design.InsetTokens
	typeTokens         = design.TypeTokens
	radiusTokens       = design.RadiusTokens
	shadowSpec         = design.ShadowSpec
	elevationTokens    = design.ElevationTokens
	materialKind       = design.MaterialKind
	cardTokens         = design.CardTokens
	metricTokens       = design.MetricTokens
	stateKind          = design.StateKind
	stateColors        = design.StateColors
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
	bg, surface, hover, pressed ui.Color
	border, text, textMuted     ui.Color
	focus, selection            ui.Color
	tAccent, accentText         ui.Color
	accentHover, accentPressed  ui.Color
	success, warning, danger    ui.Color
}

type tokensCacheEntry struct {
	valid  bool
	key    tokensCacheKey
	tokens designTokens
}

func tokens(c *ui.Context) designTokens {
	if c == nil {
		return design.TokensOf(c)
	}
	root := c.Root()
	if !root.Valid() {
		return design.TokensOf(c)
	}
	t := c.Theme()
	key := tokensCacheKey{
		dark:          t.Dark,
		highContrast:  c.Preferences().HighContrast,
		accent:        design.AccentFor(c),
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
	cache := ui.Local(root, "pages.tokens_cache", func() tokensCacheEntry { return tokensCacheEntry{} })
	if cache.valid && cache.key == key {
		return cache.tokens
	}
	toks := design.TokensOf(c)
	cache.valid, cache.key, cache.tokens = true, key, toks
	return toks
}

func concentricRadius(outer, padding float32) float32 { return design.ConcentricRadius(outer, padding) }
func applyShadow(el ui.Element, s shadowSpec) ui.Element {
	return design.ApplyShadow(el, s)
}
func applyMaterial(c *ui.Context, el ui.Element, kind materialKind) ui.Element {
	t := tokens(c)
	switch kind {
	case materialCanvas:
		return el.Background(t.Color.Canvas).Radius(t.Radius.None).NoShadow()
	case materialSunken:
		return el.Background(t.Color.Sunken).Radius(t.Radius.Inset).Border(1, t.Color.BorderSubtle).NoShadow()
	case materialCard:
		return applyShadow(el.Background(t.Color.Surface).Radius(t.Radius.Surface).Border(t.Card.Edge, t.Color.BorderDefault), t.Elevation.XS)
	case materialInset:
		return el.Background(t.Color.Surface).Radius(t.Radius.Inset).Border(t.Card.Border, t.Color.BorderSubtle).NoShadow()
	case materialControl:
		return el.Background(t.Color.Surface).Radius(t.Radius.Control).Border(1, t.Color.BorderDefault).NoShadow()
	case materialFloating:
		return applyShadow(el.Background(t.Color.Elevated).Radius(t.Radius.Floating).Border(1, t.Color.BorderDefault), t.Elevation.MD)
	case materialModal:
		return applyShadow(el.Background(t.Color.Elevated).Radius(t.Radius.Modal).Border(1, t.Color.BorderDefault), t.Elevation.LG)
	default:
		return el
	}
}
func stateColor(c *ui.Context, kind stateKind) ui.Color { return tokens(c).State.ForKind(kind) }
func stateScale(c *ui.Context, kind stateKind) stateColorScale {
	colors := tokens(c).Color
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
