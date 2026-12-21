package pages

import (
	"cmp"
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

// --- Brand SVGs & Icon Boxes ---

//go:embed brand_icons/*.svg
var brandIconsFS embed.FS

type lazyBrandSVG struct {
	file   string
	once   sync.Once
	loaded atomic.Bool
	svg    *ui.SVG
}

func newLazyBrandSVG(file string) *lazyBrandSVG { return &lazyBrandSVG{file: file} }

func (l *lazyBrandSVG) get() *ui.SVG {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		b, err := brandIconsFS.ReadFile("brand_icons/" + l.file)
		if err != nil {
			panic(err)
		}
		l.svg = ui.MustParseSVG(b)
		l.loaded.Store(true)
	})
	return l.svg
}

var (
	svgBrandLlamaCpp    = &lazyBrandSVG{file: "llamacpp.svg"}
	svgBrandPolyStrata  = &lazyBrandSVG{file: "polystrata-color.svg"}
	svgBrandStrataLight = &lazyBrandSVG{file: "strata-light.svg"}
	svgBrandStrataDark  = &lazyBrandSVG{file: "strata-dark.svg"}
	svgBrandMLX         = &lazyBrandSVG{file: "mlx.svg"}
	svgBrandOMLX        = &lazyBrandSVG{file: "omlx.svg"}
	svgBrandVLLM        = &lazyBrandSVG{file: "vllm-color.svg"}
	svgBrandOllama      = &lazyBrandSVG{file: "ollama.svg"}
	svgBrandMagpie      = &lazyBrandSVG{file: "magpie.svg"}
	svgBrandQwen        = &lazyBrandSVG{file: "qwen-color.svg"}
	svgBrandGemma       = &lazyBrandSVG{file: "gemma-color.svg"}
	svgBrandMeta        = &lazyBrandSVG{file: "meta-color.svg"}
	svgBrandDeepSeek    = &lazyBrandSVG{file: "deepseek-color.svg"}
	svgBrandHuggingFace = &lazyBrandSVG{file: "huggingface-color.svg"}
	svgBrandZai         = &lazyBrandSVG{file: "zai.svg"}
	svgBrandLiquid      = &lazyBrandSVG{file: "liquid.svg"}
	svgBrandMistral     = &lazyBrandSVG{file: "mistral-color.svg"}
	svgBrandOpenAI      = &lazyBrandSVG{file: "openai.svg"}
	svgBrandMicrosoft   = &lazyBrandSVG{file: "microsoft-color.svg"}
	svgBrandKimi        = &lazyBrandSVG{file: "kimi-color.svg"}
	svgBrandMiniMax     = &lazyBrandSVG{file: "minimax-color.svg"}
	svgBrandHunyuan     = &lazyBrandSVG{file: "hunyuan-color.svg"}
	svgBrandNvidia      = &lazyBrandSVG{file: "nvidia-color.svg"}
	svgBrandYi          = &lazyBrandSVG{file: "yi-color.svg"}
	svgBrandOpenBMB     = &lazyBrandSVG{file: "openbmb-color.svg"}
	svgBrandInternLM    = &lazyBrandSVG{file: "internlm-color.svg"}
	svgBrandCohere      = &lazyBrandSVG{file: "cohere-color.svg"}
	svgBrandDoubao      = &lazyBrandSVG{file: "doubao-color.svg"}
	svgBrandBaidu       = &lazyBrandSVG{file: "baidu-color.svg"}
	svgBrandStepFun     = &lazyBrandSVG{file: "stepfun-color.svg"}
	svgBrandBaichuan    = &lazyBrandSVG{file: "baichuan-color.svg"}
	svgBrandIBM         = &lazyBrandSVG{file: "ibm.svg"}
	svgBrandTII         = &lazyBrandSVG{file: "tii-color.svg"}
	svgBrandXiaomiMiMo  = &lazyBrandSVG{file: "xiaomimimo.svg"}
	svgBrandLing        = &lazyBrandSVG{file: "ling-color.svg"}
	svgBrandLongCat     = &lazyBrandSVG{file: "longcat-color.svg"}
	svgBrandModelScope  = &lazyBrandSVG{file: "modelscope-color.svg"}
	svgBrandApple       = &lazyBrandSVG{file: "apple.svg"}
	svgBrandWindows     = &lazyBrandSVG{file: "windows-color.svg"}
	svgBrandLinux       = &lazyBrandSVG{file: "linux.svg"}
	svgBrandAMD         = &lazyBrandSVG{file: "amd.svg"}
	svgBrandIntel       = &lazyBrandSVG{file: "intel-color.svg"}
	svgBrandVulkan      = &lazyBrandSVG{file: "vulkan-color.svg"}

	allLazyBrandSVGs = []*lazyBrandSVG{
		svgBrandLlamaCpp, svgBrandPolyStrata, svgBrandStrataLight, svgBrandStrataDark,
		svgBrandMLX, svgBrandOMLX, svgBrandVLLM, svgBrandOllama, svgBrandMagpie,
		svgBrandQwen, svgBrandGemma, svgBrandMeta, svgBrandDeepSeek, svgBrandHuggingFace,
		svgBrandZai, svgBrandLiquid, svgBrandMistral, svgBrandOpenAI, svgBrandMicrosoft,
		svgBrandKimi, svgBrandMiniMax, svgBrandHunyuan, svgBrandNvidia, svgBrandYi,
		svgBrandOpenBMB, svgBrandInternLM, svgBrandCohere, svgBrandDoubao, svgBrandBaidu,
		svgBrandStepFun, svgBrandBaichuan, svgBrandIBM, svgBrandTII, svgBrandXiaomiMiMo,
		svgBrandLing, svgBrandLongCat, svgBrandModelScope,
		svgBrandApple, svgBrandWindows, svgBrandLinux, svgBrandAMD, svgBrandIntel, svgBrandVulkan,
	}
)

func loadedBrandSVGCount() int {
	n := 0
	for _, e := range allLazyBrandSVGs {
		if e.loaded.Load() {
			n++
		}
	}
	return n
}

func magpieBrandIcon() *ui.SVG { return svgBrandMagpie.get() }

type brandIconRule struct {
	icon         *lazyBrandSVG
	monochrome   bool
	subs, tokens []string
}

func hasAnySubstring(lower string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

func hasBrandToken(lower, tok string) bool {
	isWord := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') }
	for off := 0; tok != ""; {
		idx := strings.Index(lower[off:], tok)
		if idx < 0 {
			return false
		}
		start, end := off+idx, off+idx+len(tok)
		if (start == 0 || !isWord(lower[start-1])) && (end == len(lower) || !isWord(lower[end])) {
			return true
		}
		off = start + 1
	}
	return false
}

func matchBrandRules(lower string, rules []brandIconRule) (*ui.SVG, bool, bool) {
	for _, r := range rules {
		if hasAnySubstring(lower, r.subs...) {
			return r.icon.get(), r.monochrome, true
		}
		for _, tok := range r.tokens {
			if hasBrandToken(lower, tok) {
				return r.icon.get(), r.monochrome, true
			}
		}
	}
	return nil, false, false
}

var (
	brandModelIconRules = []brandIconRule{
		{icon: svgBrandDeepSeek, subs: []string{"deepseek", "janus", "dsv3", "dsv4"}},
		{icon: svgBrandNvidia, subs: []string{"nemotron", "nvidia"}},
		{icon: svgBrandOpenBMB, subs: []string{"minicpm", "openbmb"}},
		{icon: svgBrandLiquid, monochrome: true, subs: []string{"lfm", "liquid"}},
		{icon: svgBrandZai, monochrome: true, subs: []string{"glm", "chatglm", "zhipu", "codegeex", "cogvlm"}, tokens: []string{"zai"}},
		{icon: svgBrandHunyuan, subs: []string{"hunyuan", "hy4-flash"}, tokens: []string{"hy4"}},
		{icon: svgBrandKimi, subs: []string{"kimi", "moonshot", "moonlight"}},
		{icon: svgBrandMiniMax, subs: []string{"minimax"}},
		{icon: svgBrandMistral, subs: []string{"mistral", "mixtral", "ministral", "codestral", "devstral", "pixtral", "mathstral", "magistral"}},
		{icon: svgBrandGemma, subs: []string{"gemma"}},
		{icon: svgBrandOpenAI, monochrome: true, subs: []string{"gpt-oss", "openai", "gpt-4", "gpt-3", "gpt4"}, tokens: []string{"gpt"}},
		{icon: svgBrandMicrosoft, subs: []string{"phi-", "phi2", "phi3", "phi4", "bitnet", "wizardlm", "orca-2", "microsoft"}, tokens: []string{"phi"}},
		{icon: svgBrandInternLM, subs: []string{"internlm", "internvl"}},
		{icon: svgBrandCohere, subs: []string{"command-r", "command_r", "c4ai", "aya-", "aya_", "cohere"}, tokens: []string{"aya"}},
		{icon: svgBrandDoubao, subs: []string{"doubao", "seed-oss", "seed-coder", "bytedance", "ui-tars"}},
		{icon: svgBrandBaidu, subs: []string{"ernie", "paddleocr", "baidu"}},
		{icon: svgBrandStepFun, subs: []string{"stepfun", "step-1", "step-2", "step-3", "step1", "step2", "step3", "step-audio"}},
		{icon: svgBrandBaichuan, subs: []string{"baichuan"}},
		{icon: svgBrandIBM, monochrome: true, subs: []string{"granite"}, tokens: []string{"ibm"}},
		{icon: svgBrandTII, subs: []string{"falcon", "tiiuae"}},
		{icon: svgBrandXiaomiMiMo, monochrome: true, subs: []string{"mimo", "xiaomi"}},
		{icon: svgBrandLongCat, subs: []string{"longcat", "meituan"}},
		{icon: svgBrandLing, subs: []string{"bailing", "inclusionai", "ling-", "ring-"}, tokens: []string{"ling"}},
		{icon: svgBrandYi, subs: []string{"01-ai"}, tokens: []string{"yi"}},
		{icon: svgBrandQwen, subs: []string{"qwen", "qwq", "tongyi", "marco-o1"}},
		{icon: svgBrandHuggingFace, subs: []string{"smollm", "smolvlm", "starcoder", "zephyr", "huggingface"}},
	}
	brandOSIconRules = []brandIconRule{
		{icon: svgBrandApple, monochrome: true, subs: []string{"darwin", "macos", "mac os", "osx", "apple"}},
		{icon: svgBrandWindows, subs: []string{"windows", "win32", "win64"}, tokens: []string{"win"}},
		{icon: svgBrandLinux, monochrome: true, subs: []string{"linux", "ubuntu", "debian", "arch", "fedora", "centos", "rhel", "alpine", "nixos", "omarchy", "manjaro", "suse"}},
	}
	brandHardwareIconRules = []brandIconRule{
		{icon: svgBrandNvidia, subs: []string{"nvidia", "geforce", "rtx", "gtx", "quadro", "tesla", "cuda", "hopper", "ada lovelace", "blackwell", "ampere", "turing", "gb10", "h100", "h200", "a100", "l40"}},
		{icon: svgBrandApple, monochrome: true, subs: []string{"apple", "metal", "darwin", "macos", "m1 ", "m2 ", "m3 ", "m4 ", "m5 "}, tokens: []string{"m1", "m2", "m3", "m4", "m5"}},
		{icon: svgBrandAMD, monochrome: true, subs: []string{"amd", "radeon", "ryzen", "epyc", "threadripper", "instinct", "rocm", "rdna", "cdna"}, tokens: []string{"hip"}},
		{icon: svgBrandIntel, subs: []string{"intel", "xeon", "pentium", "celeron", "sycl", "oneapi", "iris", "uhd graphics", "core(tm)", "core ultra"}, tokens: []string{"arc", "core"}},
		{icon: svgBrandVulkan, subs: []string{"vulkan"}},
	}
	brandBackendIcons = map[string]struct {
		icon       *lazyBrandSVG
		monochrome bool
	}{
		"cuda": {svgBrandNvidia, false}, "metal": {svgBrandApple, true},
		"hip": {svgBrandAMD, true}, "sycl": {svgBrandIntel, false}, "vulkan": {svgBrandVulkan, false},
	}
)

func resolveBrandModelIcon(modelName string) (*ui.SVG, bool) {
	lower := strings.ToLower(strings.TrimSpace(modelName))
	if svg, mono, ok := matchBrandRules(lower, brandModelIconRules); ok {
		return svg, mono
	}
	if hasAnySubstring(strings.ReplaceAll(lower, "ollama", ""), "llama", "codellama", "vicuna") {
		return svgBrandMeta.get(), false
	}
	return svgBrandHuggingFace.get(), false
}

func renderBrandModelIcon(modelName string, size float32) {
	svg, mono := resolveBrandModelIcon(modelName)
	fg := func() style.Color { return design.TokensOf().Color.FgPrimary }
	if mono {
		ui.Icon(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(fg))
	} else {
		ui.Image(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(fg))
	}
}

func renderBrandEngineIcon(engineName string, size float32, tint style.Color) {
	c, lower := ui.Current(), strings.ToLower(strings.TrimSpace(engineName))
	if !strings.Contains(lower, "polystrata") && strings.Contains(lower, "strata") {
		ui.Image(func() ui.ImageSource {
			return pick(c != nil && c.Theme().Dark, svgBrandStrataDark.get(), svgBrandStrataLight.get())
		}).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
		return
	}
	var svg *ui.SVG
	var colorImg bool
	switch {
	case strings.Contains(lower, "polystrata"):
		svg, colorImg = svgBrandPolyStrata.get(), true
	case strings.Contains(lower, "vllm"):
		svg, colorImg = svgBrandVLLM.get(), true
	case strings.Contains(lower, "ollama"):
		svg = svgBrandOllama.get()
	case strings.Contains(lower, "omlx"):
		svg = svgBrandOMLX.get()
	case strings.Contains(lower, "mlx"):
		svg = svgBrandMLX.get()
	case strings.Contains(lower, "llama"):
		svg = svgBrandLlamaCpp.get()
	}
	switch {
	case svg == nil:
		design.Icon(remixicon.Server).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	case colorImg:
		ui.Image(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	default:
		ui.Icon(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	}
}

func renderBrandIconWithFallback(svg *ui.SVG, mono bool, size float32, fallback func() *ui.SVG, tint style.Color) {
	switch {
	case svg == nil:
		design.Icon(fallback).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	case mono:
		ui.Icon(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	default:
		ui.Image(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true))
	}
}

func resolveBrandOSIcon(osHint string) (*ui.SVG, bool) {
	svg, mono, _ := matchBrandRules(strings.ToLower(strings.TrimSpace(osHint)), brandOSIconRules)
	return svg, mono
}
func renderBrandOSIcon(osHint string, size float32, tint style.Color) {
	svg, mono := resolveBrandOSIcon(osHint)
	renderBrandIconWithFallback(svg, mono, size, remixicon.Monitor, tint)
}
func resolveBrandHardwareIcon(hwHint string) (*ui.SVG, bool) {
	svg, mono, _ := matchBrandRules(strings.ToLower(strings.TrimSpace(hwHint)), brandHardwareIconRules)
	return svg, mono
}
func renderBrandHardwareIcon(hwHint string, size float32, fallback func() *ui.SVG, tint style.Color) {
	svg, mono := resolveBrandHardwareIcon(hwHint)
	renderBrandIconWithFallback(svg, mono, size, fallback, tint)
}
func resolveBrandBackendIcon(backend string) (*ui.SVG, bool) {
	e := brandBackendIcons[core.NormalizeComputeBackend(backend)]
	return e.icon.get(), e.monochrome
}
func renderBrandBackendIcon(backend string, size float32, tint style.Color) bool {
	svg, mono := resolveBrandBackendIcon(backend)
	if svg == nil {
		return false
	}
	if mono {
		ui.Icon(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	} else {
		ui.Image(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true))
	}
	return true
}

func hardwarePrimaryBrandHint(hw deviceObject) string {
	if hw == nil {
		return ""
	}
	if hw.flag("apple_silicon") {
		return "apple"
	}
	if gpu := hw.object("gpu"); gpu != nil {
		for _, item := range gpu.list("devices") {
			if name := strings.TrimSpace(deviceItem(item).valueWithMissing("name", "")); name != "" {
				if svg, _ := resolveBrandHardwareIcon(name); svg != nil {
					return name
				}
			}
		}
	}
	return cmp.Or(strings.TrimSpace(hw.valueWithMissing("cpu_model", "")), strings.TrimSpace(hw.valueWithMissing("architecture", "")))
}

func nodeOSHint(node core.NodeSnapshot) string {
	if hint := strings.TrimSpace(node.Record.OS + " " + node.Record.Platform); hint != "" {
		return hint
	}
	return pick(node.Record.NodeID == "" || node.Record.NodeID == core.LocalNodeID, runtime.GOOS, "")
}

func nodeGPUHint(node core.NodeSnapshot, hwLabel string) string {
	if len(node.DeviceSnapshot.Snapshot) > 0 {
		if snap, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot); err == nil {
			if hint := hardwarePrimaryBrandHint(snap.object("hardware")); hint != "" {
				return hint
			}
		}
	}
	if s := strings.TrimSpace(node.Record.HardwareSummary); s != "" {
		if svg, _ := resolveBrandHardwareIcon(s); svg != nil {
			return s
		}
	}
	return strings.TrimSpace(hwLabel)
}

func distinctNodeGPUHint(node core.NodeSnapshot, hwLabel string) string {
	gpuHint := nodeGPUHint(node, hwLabel)
	gpuSVG, _ := resolveBrandHardwareIcon(gpuHint)
	if gpuSVG == nil {
		return ""
	}
	if osSVG, _ := resolveBrandOSIcon(nodeOSHint(node)); osSVG != nil && gpuSVG == osSVG {
		return ""
	}
	return gpuHint
}

func renderModelSourceLogo(rawURL, sourceLabel string, size float32, fallbackTint style.Color) {
	hint := strings.ToLower(strings.TrimSpace(rawURL + " " + sourceLabel))
	switch {
	case strings.Contains(hint, "huggingface"):
		ui.Image(svgBrandHuggingFace.get()).Style(style.Width(size), style.Height(size), style.NoShrink(true))
	case strings.Contains(hint, "modelscope"):
		ui.Image(svgBrandModelScope.get()).Style(style.Width(size), style.Height(size), style.NoShrink(true))
	default:
		design.Icon(remixicon.Globe).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(fallbackTint))
	}
}

func brandIconTileBg() style.Color {
	c, t := ui.Current(), design.TokensOf()
	return pick(c != nil && c.Theme().Dark, t.Color.Elevated, t.Color.Sunken)
}

func brandIconBox(size, radius float32, render func()) {
	t := design.TokensOf()
	ui.Box().Style(
		style.Width(size), style.Height(size), style.Radius(pick(radius > 0, radius, t.Radius.SM)), style.NoShrink(true),
		style.Background(brandIconTileBg), style.BorderWidth(1),
		style.BorderColor(func() style.Color { return design.TokensOf().Color.BorderSubtle }),
		style.Align(style.Center), style.Justify(style.Center),
	).Children(render)
}

func modelIconBox(modelName string, size, radius float32) {
	brandIconBox(size, radius, func() { renderBrandModelIcon(modelName, size*0.64) })
}

func engineIconBox(name string, size, radius float32) {
	brandIconBox(size, radius, func() { renderBrandEngineIcon(name, size*0.62, design.TokensOf().Color.FgPrimary) })
}

func engineBadge(label, hint string, kind design.StateKind, weight int) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	scale, fontSize := design.StateScale(kind), ui.Untrack(c.Theme).Rem(.86)
	pill := ui.Row().Style(
		style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.AlignSelf(style.Center), style.Align(style.Center),
		style.MinHeight(22), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Full),
		style.Background(func() style.Color { return design.StateScale(kind).SubtleBg }), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			return pick(c != nil && c.Preferences().HighContrast, design.StateScale(kind).Border, style.Transparent)
		}),
	).Label(label)
	var txtEl ui.Element
	pill.Children(func() {
		renderBrandEngineIcon(hint, 12, scale.Fg)
		txtEl = ui.Text(label).Style(
			style.FontSize(func() float32 { return c.Theme().Rem(.86) }), style.FontWeight(style.Weight(weight)),
			style.FontFeatures("tnum"), style.TextColor(func() style.Color { return design.StateScale(kind).Fg }),
			style.MinWidth(0), style.SingleLine(true),
		).TruncateMiddle()
	})
	tooltipOnParentIfTruncated(pill, txtEl, label, fontSize, weight)
	return pill
}

func (s *viewState) modelIconHint(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	base := displayName(trimmed)
	for _, m := range s.activeRegistry().Models {
		if m.Name == trimmed || modelLabel(m) == trimmed || (base != "" && m.Name == base) {
			return trimmed + " " + m.Name + " " + displayName(m.Path) + " " + m.Architecture
		}
	}
	return trimmed
}

func (s *viewState) engineIconHint(name string) string {
	trimmed := strings.TrimSpace(name)
	for _, e := range s.activeRegistry().Engines {
		if e.Name == trimmed {
			return engineFamilyTitle(e.Family, e.Name) + " " + e.Family + " " + trimmed
		}
	}
	return trimmed
}

func (s *viewState) enginePill(name string) {
	hint := cmp.Or(strings.TrimSpace(s.engineIconHint(name)), name)
	lower := strings.ToLower(hint)
	kind := design.StateNeutral
	switch {
	case hasAnySubstring(lower, "polystrata", "strata"):
		kind = design.StateSuccess
	case strings.Contains(lower, "mlx"):
		kind = design.StateActive
	case strings.Contains(lower, "llama"):
		kind = design.StateInfo
	}
	engineBadge(name, hint, kind, 400)
}

func chevronBox(expanded bool) {
	ui.Box().Style(style.Width(20), style.Height(20), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		design.Icon(pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)).Style(style.Width(14), style.Height(14), style.TextColor(func() style.Color { return design.TokensOf().Color.FgSecondary }))
	})
}

func sidebarIconSlot(fn func()) {
	ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center)).Children(fn)
}

// --- Resource Chart & Sample Table ---

type resourceSeries struct {
	source core.ResourceSource
	id     string
	points []core.ResourceSample
}

type resourceChartState struct {
	source string
	chart  design.ChartState
}

var resourceMetricAllowed = map[string]bool{
	"system_mem_available": true, "service_rss": true, "service_cpu_percent": true,
	"service_gpu_memory": true, "temperature": true,
}

func finite(v *float64) bool { return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) }

func collectResourceSeries(samples []core.ResourceSample) ([]resourceSeries, []core.ResourceSample) {
	groups := map[core.ResourceSource][]core.ResourceSample{}
	for _, sample := range samples {
		if _, err := time.Parse(time.RFC3339Nano, sample.Utc); err == nil {
			groups[sample.Source] = append(groups[sample.Source], sample)
		}
	}
	all := make([]resourceSeries, 0, len(groups))
	for src, pts := range groups {
		sort.SliceStable(pts, func(i, j int) bool {
			if pts[i].ReadStartedNs != pts[j].ReadStartedNs {
				return pts[i].ReadStartedNs < pts[j].ReadStartedNs
			}
			return pts[i].Seq < pts[j].Seq
		})
		raw, _ := json.Marshal(src)
		all = append(all, resourceSeries{source: src, id: string(raw), points: pts})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id < all[j].id })
	var valid []resourceSeries
	var selected []core.ResourceSample
	for _, sr := range all {
		hasZero, hasWDDM, ok := false, false, false
		for _, pt := range sr.points {
			if finite(pt.Value) && pt.MissingReason == nil {
				if sr.source.Metric != "service_gpu_memory" || *pt.Value > 0 {
					ok = true
					break
				}
				hasZero = true
			} else if pt.MissingReason != nil && *pt.MissingReason == "per_process_memory_unavailable" {
				hasWDDM = true
			}
		}
		if !ok && (!hasZero || hasWDDM) {
			continue
		}
		valid = append(valid, sr)
		if resourceMetricAllowed[sr.source.Metric] {
			selected = append(selected, sr.points...)
		}
	}
	sort.SliceStable(selected, func(i, j int) bool { return selected[i].Seq < selected[j].Seq })
	return valid, selected
}

func resourceLineData(series resourceSeries, color style.Color) design.ChartData {
	data := design.ChartData{Labels: make([]string, len(series.points))}
	values := make([]float64, len(series.points))
	var origin int64
	for i, pt := range series.points {
		mid := pt.ReadStartedNs + (pt.ReadFinishedNs-pt.ReadStartedNs)/2
		if i == 0 {
			origin = mid
		}
		el := max(int64(0), (mid-origin+50_000_000)/100_000_000)
		data.Labels[i] = fmt.Sprintf("%02d:%02d", el/600, el/10%60)
		if el%10 != 0 {
			data.Labels[i] += fmt.Sprintf(".%d", el%10)
		}
		values[i] = math.NaN()
		if finite(pt.Value) && pt.MissingReason == nil {
			values[i] = *pt.Value
			if series.source.Unit == "bytes" {
				values[i] /= 1073741824
			}
		}
	}
	data.Series = []design.ChartSeries{{ID: series.id, Label: series.source.Name, Color: color, Values: values}}
	return data
}

func (s *viewState) resourceViewForTask(task core.RunTask, samples []core.ResourceSample) {
	type hoverGrpKey struct{}
	type chartKey struct{ metricID string }
	c, t := ui.Current(), design.TokensOf()
	active := !terminal(task.State) && task.State != "cancelling" && !task.Queued
	cardBox := design.ApplyMaterial(ui.Column().Key("detail-resource-card").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard)
	cardInnerW := max(float32(200), containerWidth(cardBox, 0)-t.Card.Padding*2-2)
	cardBox.Children(func() {
		withContainerWidthHint(cardInnerW, func() {
			series, selected := collectResourceSeries(samples)
			sampleCount := pick(len(series) == 0, len(samples), len(selected))
			sampleBadgeMinW := tabularSampleWidth(trf("chart.resource.sample_count", "count", 9999), c.Theme().Rem(.86), 400) + t.Space.Rel.Tight*2 + 2
			hWrapCenter(t.Space.Rel.Tight, func() {
				heading(tr("common.loading.resource_chart_title"), 2)
				ui.Box().Style(style.Grow(1))
				smBadge(trf("chart.resource.sample_count", "count", sampleCount), design.StateNeutral, badgeSoft).Style(style.MinWidth(sampleBadgeMinW))
			}).Style(style.Width(style.Fill))
			colors := design.ColorTokensFor(c.Theme(), design.AccentFor(), false).Chart
			type metricDef struct {
				id, label string
				color     style.Color
			}
			allMetrics := []metricDef{
				{"system_mem_available", tr("chart.metric.system_mem_available"), colors[0]},
				{"service_rss", tr("chart.metric.service_rss"), colors[1]},
				{"service_cpu_percent", tr("chart.metric.service_cpu_percent"), colors[2]},
				{"service_gpu_memory", tr("chart.metric.service_gpu_memory"), colors[3]},
				{"temperature", tr("chart.metric.temperature"), colors[4]},
			}
			var visible []metricDef
			for _, m := range allMetrics {
				if slices.ContainsFunc(series, func(sr resourceSeries) bool { return sr.source.Metric == m.id }) {
					visible = append(visible, m)
				}
			}
			chartHost := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(200), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
			chartCols := gridColumnsForWidth(containerWidth(chartHost, 0), 300, t.Space.Rel.Group, 2)
			chartHost.Children(func() {
				if len(visible) == 0 {
					cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.MinHeight(184), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() {
						if active && len(samples) == 0 {
							design.DotMatrix(design.DotMatrixOptions{Key: "resource-waiting-dots-" + task.TaskId, Pattern: dots.PatternHeartbeat, Lattice: dots.LatticeBar, Size: 18, Grid: 5, Color: t.Color.Active.Solid, Decorative: true})
						} else {
							design.Icon(remixicon.Activity).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary))
						}
						prettyText(tr(pick(len(samples) > 0, "chart.resource.no_valid_samples", "chart.resource.waiting"))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
					})
					return
				}
				grp := pageWindowState(hoverGrpKey{}, func() design.ResourceHoverGroupState { return design.ResourceHoverGroupState{} })
				if grp == nil {
					grp = &design.ResourceHoverGroupState{}
				}
				subLineH := shellLabelLineHeight()
				ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(chartCols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
					for _, metric := range visible {
						var opts []resourceSeries
						for _, sr := range series {
							if sr.source.Metric == metric.id {
								opts = append(opts, sr)
							}
						}
						if len(opts) == 0 {
							continue
						}
						chosen, data := opts[0], resourceLineData(opts[0], metric.color)
						hasVals := func(d design.ChartData) bool {
							for _, sr := range d.Series {
								for _, v := range sr.Values {
									if !math.IsNaN(v) && !math.IsInf(v, 0) {
										return true
									}
								}
							}
							return false
						}
						if !hasVals(data) {
							for _, opt := range opts[1:] {
								if d := resourceLineData(opt, metric.color); hasVals(d) {
									chosen, data = opt, d
									break
								}
							}
						}
						state := pageWindowState(chartKey{metricID: metric.id}, func() resourceChartState { return resourceChartState{chart: design.ChartState{Index: -1}} })
						if state == nil {
							state = &resourceChartState{chart: design.ChartState{Index: -1}}
						}
						if state.source != chosen.id {
							state.source, state.chart.Index = chosen.id, -1
						}
						cardInsetWell(ui.Column().Key("resource-metric-"+metric.id).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX))).Children(func() {
							hCenter(t.Space.Rel.Atomic, func() {
								ui.Box().Style(style.Width(7), style.Height(7), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(metric.color))
								truncText(metric.label, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
								ui.Row().Style(style.MinWidth(tabularSampleWidth("999.99 GiB", t.Type.Caption, 700)), style.Justify(style.End), style.NoShrink(true)).Children(func() {
									for i := len(chosen.points) - 1; i >= 0; i-- {
										if pt := chosen.points[i]; finite(pt.Value) && pt.MissingReason == nil {
											v, u := formatResourceSample(pt)
											ui.Text(pick(u == "%" || u == "", v+u, v+" "+u)).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
											break
										}
									}
								})
							}).Style(style.Width(style.Fill))
							ui.Box().Style(style.Width(style.Fill), style.MinHeight(subLineH)).Children(func() {
								lbl := ""
								if metric.id == "service_cpu_percent" {
									lbl = tr("chart.resource.service_cpu_note")
								} else if name := cmp.Or(chosen.source.Name, tr("chart.source.unrecorded")); metric.id == "temperature" || !strings.Contains(name, ":") {
									lbl = name
								}
								if lbl != "" {
									truncText(lbl, t.Type.ShellLabel, 400, t.Color.FgTertiary, false)
								}
							})
							design.ResourceLinePlot(grp, &state.chart, data, design.ResourcePlotOptions{
								ID: metric.id, Label: trf("chart.resource.curve_label", "metric", metric.label), Description: tr("chart.resource.curve_description"), Height: 140,
								Detail: func(idx int) {
									ui.Column().Children(func() {
										if idx >= 0 && idx < len(chosen.points) {
											pt := chosen.points[idx]
											stamp := formatTimestamp(pt.Utc)
											var detail string
											if pt.MissingReason != nil {
												detail = stamp + " · " + trf("chart.resource.missing_reason", "reason", formatResourceMissingReason(pt.MissingReason))
											} else {
												v, u := formatResourceSample(pt)
												detail = stamp + " · " + pick(u == "%" || u == "", v+u, v+" "+u)
											}
											ui.Text(detail).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum")).Selectable()
										}
									})
								},
							})
						})
					}
				})
				collapseReveal("resource-sample-fold", len(selected) > 0, 0, func() {
					design.Fold(tr("chart.table.fold_title"), func() { s.resourceTable(selected) })
				})
			})
		})
	})
}

func (s *viewState) resourceTable(samples []core.ResourceSample) {
	t := design.TokensOf()
	pageSamples, page, pages := paginateSlice(samples, &s.resourceTablePage, 50)
	vStack(t.Space.Rel.Tight, func() {
		renderPagerBar(&s.resourceTablePage, pages, trf("chart.table.page_status", "page", page+1, "totalPages", pages, "count", len(samples)), tr("chart.table.prev_page"), tr("chart.table.next_page"), 0)
		cols := []ui.TableColumn{
			{Title: tr("chart.table.col_time"), Width: 220}, {Title: tr("common.source"), Width: 250},
			numericColumnOf(ui.TableColumn{Title: tr("chart.table.col_value"), Width: 140}), {Title: tr("chart.table.col_unit"), Width: 80},
			{Title: tr("chart.table.col_missing_reason"), Width: 240, MinWidth: 220},
		}
		tableLabel := tr("chart.table.aria_label")
		s.samplesTable.Key = func(i int) any { return pageSamples[i].Seq }
		insetTableBox("", false, func() {
			pageTable(&s.samplesTable, tableLabel, cols, len(pageSamples), func(row, col int) {
				p := pageSamples[row]
				val, unit := formatResourceSample(p)
				missing := formatResourceMissingReason(p.MissingReason)
				txt := []string{formatTimestamp(p.Utc), cmp.Or(p.Source.Name, tr("chart.source.unrecorded")), val, unit, missing}[col]
				attrs := []style.Attr{style.MinWidth(0), style.SingleLine(true)}
				switch col {
				case 0:
					attrs = append(attrs, style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary))
				case 2:
					attrs = append(attrs, style.FontFeatures("tnum"))
					if !finite(p.Value) || p.MissingReason != nil {
						attrs = append(attrs, style.TextColor(t.Color.FgTertiary))
					}
				case 3:
					attrs = append(attrs, style.TextColor(t.Color.FgSecondary))
				case 4:
					attrs = append(attrs, style.TextColor(pick(missing == "", t.Color.FgTertiary, design.StateScale(design.StateWarning).Fg)))
				}
				cell := ui.Text(txt).Style(attrs...).Selectable()
				if col == 1 || (col == 4 && missing != "") {
					design.TooltipIfTruncated(cell, txt, txt, t.Type.Body, false)
				}
			}).Style(style.MaxHeight(220)).Label(tableLabel)
		})
	})
}

func formatResourceSample(sample core.ResourceSample) (value, unit string) {
	switch sample.Source.Unit {
	case "bytes":
		unit = "GiB"
	case "celsius":
		unit = "°C"
	default:
		unit = sample.Source.Unit
	}
	if !finite(sample.Value) || sample.MissingReason != nil {
		return tr("common.missing"), unit
	}
	v := *sample.Value
	if sample.Source.Unit == "bytes" {
		v /= 1073741824
	}
	if rounded := math.Round(v*100) / 100; rounded != 0 {
		return fmt.Sprintf("%.2f", rounded), unit
	}
	return "0.00", unit
}

func formatResourceMissingReason(reason *string) string {
	raw := strings.TrimSpace(emptyText(reason))
	if raw == "" {
		return ""
	}
	if raw == "invalid_counter" || raw == "invalid_memory_value" || raw == "invalid_sensor_value" {
		return tr("chart.reason.invalid_reading")
	}
	if strings.HasPrefix(raw, "smc_") {
		return tr("chart.reason.sensor_unavailable")
	}
	if msg, ok := l10nLookupPrefix(design.ContextLocale(), "chart.reason.", raw); ok {
		return msg
	}
	return raw
}
