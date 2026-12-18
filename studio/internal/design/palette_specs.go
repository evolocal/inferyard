package design

import (
	"strings"

	"github.com/egoist/mygo/style"
)

const (
	AccentCobalt     = "cobalt"
	AccentIndigo     = "indigo"
	AccentTeal       = "teal"
	AccentTerracotta = "terracotta"
	AccentMono       = "mono"

	FontSizeSmaller = "smaller"
	FontSizeSmall   = "small"
	FontSizeDefault = "default"
	FontSizeLarge   = "large"
	FontSizeLarger  = "larger"

	MainFontSizeFactor = float32(0.96)
	FontSizeStepScale  = (14.0/(13.0*MainFontSizeFactor) - 1.0) / 2.0
)

func NormalizeAccent(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AccentIndigo:
		return AccentIndigo
	case AccentTeal:
		return AccentTeal
	case AccentTerracotta:
		return AccentTerracotta
	case AccentMono:
		return AccentMono
	default:
		return AccentCobalt
	}
}

func NormalizeFontSize(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case FontSizeSmaller:
		return FontSizeSmaller
	case FontSizeSmall:
		return FontSizeSmall
	case FontSizeLarge:
		return FontSizeLarge
	case FontSizeLarger:
		return FontSizeLarger
	default:
		return FontSizeDefault
	}
}

type ButtonPalette struct {
	SecondaryBg, SecondaryHover, SecondaryPressed, SecondaryBorder, SecondaryBorderHover style.Color
	DangerBg, DangerHover, DangerPressed, DangerBorder, DangerFg                         style.Color
	DangerSolid, DangerSolidHover, DangerSolidPressed                                    style.Color
	EngineRunning, EngineRunningPressed                                                  style.Color
	SelectionBg, FocusRing                                                               style.Color
}

type PaletteColors struct {
	Background, Sunken, Surface, SurfaceHover, SurfacePressed, Elevated style.Color
	BorderSubtle, Border, BorderStrong                                  style.Color
	Text, Muted, Tertiary                                               style.Color
	Accent, AccentHover, AccentPressed, AccentText                      style.Color
	Info, Success, Warning, Danger                                      style.Color
	Chart                                                               [6]style.Color
	Buttons                                                             ButtonPalette
}

type AccentSpec struct {
	ID, LabelKey, DescKey string
	Light, Dark           PaletteColors
}

type FontSizeSpec struct {
	ID       string
	LabelKey string
	Scale    float32
}

type rawPalette struct {
	s       [9]string
	c       [11]string
	ch      [6]string
	sb      [5]string
	db      [9]string
	dngBdrA float32
	selHex  string
	selA    float32
	focHex  string
	focA    float32
}

func (r rawPalette) build() PaletteColors {
	var ch [6]style.Color
	for i, h := range r.ch {
		ch[i] = style.Hex(h)
	}
	dng := style.Hex(r.c[10])
	return PaletteColors{
		Background: style.Hex(r.s[0]), Sunken: style.Hex(r.s[1]), Surface: style.Hex(r.s[2]),
		SurfaceHover: style.Hex(r.s[3]), SurfacePressed: style.Hex(r.s[4]), Elevated: style.Hex(r.s[5]),
		BorderSubtle: style.Hex(r.s[6]), Border: style.Hex(r.s[7]), BorderStrong: style.Hex(r.s[8]),
		Text: style.Hex(r.c[0]), Muted: style.Hex(r.c[1]), Tertiary: style.Hex(r.c[2]),
		Accent: style.Hex(r.c[3]), AccentHover: style.Hex(r.c[4]), AccentPressed: style.Hex(r.c[5]), AccentText: style.Hex(r.c[6]),
		Info: style.Hex(r.c[7]), Success: style.Hex(r.c[8]), Warning: style.Hex(r.c[9]), Danger: dng,
		Chart: ch,
		Buttons: ButtonPalette{
			SecondaryBg: style.Hex(r.sb[0]), SecondaryHover: style.Hex(r.sb[1]), SecondaryPressed: style.Hex(r.sb[2]),
			SecondaryBorder: style.Hex(r.sb[3]), SecondaryBorderHover: style.Hex(r.sb[4]),
			DangerBg: style.Hex(r.db[0]), DangerHover: style.Hex(r.db[1]), DangerPressed: style.Hex(r.db[2]),
			DangerBorder: dng.Alpha(r.dngBdrA), DangerFg: style.Hex(r.db[3]),
			DangerSolid: style.Hex(r.db[4]), DangerSolidHover: style.Hex(r.db[5]), DangerSolidPressed: style.Hex(r.db[6]),
			EngineRunning: style.Hex(r.db[7]), EngineRunningPressed: style.Hex(r.db[8]),
			SelectionBg: style.Hex(r.selHex).Alpha(r.selA), FocusRing: style.Hex(r.focHex).Alpha(r.focA),
		},
	}
}

func makeAccentSpec(id string, light, dark rawPalette) AccentSpec {
	return AccentSpec{
		ID: id, LabelKey: "settings.appearance.accent." + id, DescKey: "settings.appearance.accent." + id + "_desc",
		Light: light.build(), Dark: dark.build(),
	}
}

var (
	accentSpecs = [...]AccentSpec{
		makeAccentSpec(AccentCobalt,
			rawPalette{
				[9]string{"#f5f7fa", "#edf0f5", "#ffffff", "#f1f4f9", "#e5eaf2", "#ffffff", "#eaedf3", "#dce1ea", "#bfc8d8"},
				[11]string{"#111827", "#505e73", "#828fa3", "#1d5bbf", "#174da6", "#123f8a", "#ffffff", "#1d5bbf", "#157a4c", "#9a5b08", "#c42336"},
				[6]string{"#1d5bbf", "#157a4c", "#c26d0a", "#6d4cd1", "#c42336", "#64748b"},
				[5]string{"#ffffff", "#f8fafc", "#f1f4f9", "#dadfe8", "#c2cad8"},
				[9]string{"#fff6f7", "#fee9ec", "#fdd8de", "#b41f31", "#c42336", "#a81c2d", "#8e1624", "#157a4c", "#0f5c39"},
				.34, "#1d5bbf", .10, "#1d5bbf", .70,
			},
			rawPalette{
				[9]string{"#15181e", "#0f1217", "#1d2129", "#262b36", "#2f3643", "#242934", "#2e3442", "#343b49", "#4b5568"},
				[11]string{"#f1f5f9", "#9ca7b8", "#6c7789", "#2563eb", "#2f6ef0", "#1d4ed8", "#ffffff", "#60a5fa", "#4ade80", "#fbbf24", "#f87171"},
				[6]string{"#60a5fa", "#4ade80", "#fbbf24", "#a78bfa", "#f87171", "#94a3b8"},
				[5]string{"#262b35", "#303643", "#3a4252", "#3e4656", "#535e73"},
				[9]string{"#371f24", "#47252b", "#582c34", "#fda4af", "#c22b3d", "#d13648", "#a62131", "#1c8050", "#15663f"},
				.48, "#3b82f6", .18, "#60a5fa", .82,
			},
		),
		makeAccentSpec(AccentIndigo,
			rawPalette{
				[9]string{"#f7f7fb", "#eeeef6", "#ffffff", "#f3f3fa", "#e8e8f4", "#ffffff", "#ececf4", "#dedfe9", "#c3c5d9"},
				[11]string{"#141521", "#555870", "#878ba3", "#4338ca", "#3730a3", "#2e278c", "#ffffff", "#2563a8", "#147a52", "#9a5b08", "#c4233a"},
				[6]string{"#4338ca", "#147a52", "#2563a8", "#c26d0a", "#c4233a", "#6e7187"},
				[5]string{"#ffffff", "#f8f8fc", "#f1f1f8", "#dcdde8", "#c4c6da"},
				[9]string{"#fff6f7", "#fee9ec", "#fdd8de", "#b41f35", "#c4233a", "#a81c30", "#8d1627", "#147a52", "#0e5c3d"},
				.34, "#4338ca", .10, "#4338ca", .70,
			},
			rawPalette{
				[9]string{"#12131a", "#0c0d12", "#1b1c26", "#242634", "#2d3042", "#222432", "#2c2f42", "#33364a", "#4a4f6b"},
				[11]string{"#f2f3fa", "#a0a4bd", "#6f738f", "#4f46e5", "#5b54ee", "#4338ca", "#ffffff", "#60a5fa", "#34d399", "#fbbf24", "#fb7185"},
				[6]string{"#818cf8", "#34d399", "#60a5fa", "#fbbf24", "#fb7185", "#9498b3"},
				[5]string{"#242634", "#2e3142", "#393d52", "#3e4259", "#555a78"},
				[9]string{"#371e26", "#47242f", "#582c39", "#fda4af", "#c22943", "#d1344e", "#a61f36", "#198057", "#136645"},
				.48, "#6366f1", .20, "#818cf8", .82,
			},
		),
		makeAccentSpec(AccentTeal,
			rawPalette{
				[9]string{"#f5f8f8", "#ebf0f0", "#ffffff", "#f0f5f5", "#e3ebeb", "#ffffff", "#e7eeee", "#d7e1e1", "#b8c8c8"},
				[11]string{"#121b1b", "#4e6060", "#7f9292", "#0f766e", "#0c625b", "#094f4a", "#ffffff", "#1f639c", "#16794b", "#9a5b08", "#c02636"},
				[6]string{"#0f766e", "#1f639c", "#c26d0a", "#704cc7", "#c02636", "#657878"},
				[5]string{"#ffffff", "#f6fafa", "#eef4f4", "#d5e0e0", "#bccdcd"},
				[9]string{"#fff6f7", "#fee9ec", "#fdd8dd", "#ad2030", "#c02636", "#a51e2c", "#8b1724", "#15784d", "#0e5b3a"},
				.34, "#0f766e", .11, "#0f766e", .70,
			},
			rawPalette{
				[9]string{"#141819", "#0e1112", "#1d2224", "#262c2f", "#30383b", "#242a2c", "#2d363a", "#343e42", "#4b595e"},
				[11]string{"#eef4f4", "#99abab", "#697c7c", "#14b8a6", "#2dd4bf", "#0d9488", "#071a18", "#60a5fa", "#4ade80", "#fbbf24", "#f87171"},
				[6]string{"#2dd4bf", "#60a5fa", "#fbbf24", "#a78bfa", "#f87171", "#8fa3a3"},
				[5]string{"#252c2e", "#2f383b", "#3a4448", "#3e4a4e", "#536368"},
				[9]string{"#372024", "#47262b", "#582d34", "#fda4af", "#c22b3d", "#d13648", "#a62131", "#1b8052", "#146641"},
				.48, "#14b8a6", .17, "#2dd4bf", .82,
			},
		),
		makeAccentSpec(AccentTerracotta,
			rawPalette{
				[9]string{"#f8f6f2", "#eeeae2", "#fdfcfa", "#f3efe8", "#e8e3d9", "#ffffff", "#ece7de", "#dfd9ce", "#c7bfb1"},
				[11]string{"#24211d", "#635c52", "#91897d", "#b8441e", "#a13a18", "#882f12", "#ffffff", "#2b5e8f", "#1c7852", "#9d5b10", "#b42d38"},
				[6]string{"#b8441e", "#1c7852", "#2b5e8f", "#b57416", "#7b5399", "#7d7569"},
				[5]string{"#fdfcfa", "#f8f5f0", "#f0ebe2", "#ded8cd", "#c7bfb1"},
				[9]string{"#fff6f6", "#fce8e9", "#f8d5d7", "#9f232e", "#b42d38", "#99242e", "#7f1d25", "#1c7852", "#145b3e"},
				.34, "#b8441e", .10, "#b8441e", .70,
			},
			rawPalette{
				[9]string{"#1b1917", "#131210", "#24211e", "#2e2a26", "#38332e", "#2c2824", "#37332d", "#403b34", "#595248"},
				[11]string{"#f2eee7", "#b3aba0", "#7d756a", "#e07b4f", "#ea8e66", "#cd693e", "#1c120d", "#79addc", "#69c69d", "#e6b25c", "#e88088"},
				[6]string{"#e07b4f", "#69c69d", "#79addc", "#e6b25c", "#bc9be0", "#a69e92"},
				[5]string{"#2d2925", "#37322d", "#423c36", "#49433b", "#61594e"},
				[9]string{"#392223", "#48292a", "#573132", "#f4a4aa", "#bc303c", "#ca3a46", "#a12530", "#217e58", "#196446"},
				.48, "#e07b4f", .17, "#e07b4f", .82,
			},
		),
		makeAccentSpec(AccentMono,
			rawPalette{
				[9]string{"#f6f6f7", "#ededf0", "#ffffff", "#f2f2f5", "#e7e7ec", "#ffffff", "#ececef", "#dedee3", "#c4c4cc"},
				[11]string{"#141518", "#595c66", "#8b8f9b", "#1f2228", "#323640", "#111317", "#ffffff", "#235ea6", "#16794b", "#94590a", "#be2436"},
				[6]string{"#235ea6", "#16794b", "#c26d0a", "#6d4aa6", "#be2436", "#6b7280"},
				[5]string{"#ffffff", "#f7f7f9", "#efeff3", "#dcdde4", "#c4c6d0"},
				[9]string{"#fff6f7", "#fee9ec", "#fdd8dd", "#ae1f30", "#be2436", "#a31c2c", "#891624", "#16794b", "#0f5434"},
				.36, "#141518", .08, "#2563eb", .72,
			},
			rawPalette{
				[9]string{"#17181b", "#101114", "#202227", "#292c33", "#333740", "#272a30", "#31353e", "#393d46", "#525763"},
				[11]string{"#f2f3f5", "#a3a7b0", "#717682", "#e4e7ec", "#f3f4f7", "#cfd4dd", "#14161a", "#70aef2", "#56cf96", "#edb84d", "#f78c94"},
				[6]string{"#70aef2", "#56cf96", "#edb84d", "#b59be8", "#f78c94", "#9aa0ab"},
				[5]string{"#2a2d34", "#343841", "#3f444f", "#434854", "#596070"},
				[9]string{"#392125", "#49272d", "#592e36", "#fba4ab", "#c22b3d", "#d13648", "#a62131", "#1e8253", "#176842"},
				.48, "#e4e7ec", .13, "#60a5fa", .82,
			},
		),
	}

	fontSizeSpecs = [...]FontSizeSpec{
		{ID: FontSizeSmaller, LabelKey: "settings.appearance.font_size.smaller", Scale: 1 - 2*FontSizeStepScale},
		{ID: FontSizeSmall, LabelKey: "settings.appearance.font_size.small", Scale: 1 - FontSizeStepScale},
		{ID: FontSizeDefault, LabelKey: "common.default", Scale: 1},
		{ID: FontSizeLarge, LabelKey: "settings.appearance.font_size.large", Scale: 1 + FontSizeStepScale},
		{ID: FontSizeLarger, LabelKey: "settings.appearance.font_size.larger", Scale: 1 + 2*FontSizeStepScale},
	}
)

func AllAccentSpecs() []AccentSpec {
	out := make([]AccentSpec, len(accentSpecs))
	copy(out, accentSpecs[:])
	return out
}

func AccentSpecFor(id string) AccentSpec {
	normalized := NormalizeAccent(id)
	for _, spec := range accentSpecs {
		if spec.ID == normalized {
			return spec
		}
	}
	return accentSpecs[0]
}

func AllFontSizeSpecs() []FontSizeSpec {
	out := make([]FontSizeSpec, len(fontSizeSpecs))
	copy(out, fontSizeSpecs[:])
	return out
}

func FontSizeSpecFor(id string) FontSizeSpec {
	normalized := NormalizeFontSize(id)
	for _, spec := range fontSizeSpecs {
		if spec.ID == normalized {
			return spec
		}
	}
	return fontSizeSpecs[2]
}
