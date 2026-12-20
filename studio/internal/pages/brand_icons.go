package pages

import (
	"embed"
	"inferyard/studio/internal/design"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

//go:embed brand_icons/*.svg
var brandIconsFS embed.FS

type lazyBrandSVG struct {
	file   string
	once   sync.Once
	loaded atomic.Bool
	svg    *ui.SVG
}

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

func newLazyBrandSVG(file string) *lazyBrandSVG {
	return &lazyBrandSVG{file: file}
}

var (
	svgBrandLlamaCpp    = newLazyBrandSVG("llamacpp.svg")
	svgBrandPolyStrata  = newLazyBrandSVG("polystrata-color.svg")
	svgBrandStrataLight = newLazyBrandSVG("strata-light.svg")
	svgBrandStrataDark  = newLazyBrandSVG("strata-dark.svg")
	svgBrandMLX         = newLazyBrandSVG("mlx.svg")
	svgBrandOMLX        = newLazyBrandSVG("omlx.svg")
	svgBrandVLLM        = newLazyBrandSVG("vllm-color.svg")
	svgBrandOllama      = newLazyBrandSVG("ollama.svg")
	svgBrandMagpie      = newLazyBrandSVG("magpie.svg")

	svgBrandQwen        = newLazyBrandSVG("qwen-color.svg")
	svgBrandGemma       = newLazyBrandSVG("gemma-color.svg")
	svgBrandMeta        = newLazyBrandSVG("meta-color.svg")
	svgBrandDeepSeek    = newLazyBrandSVG("deepseek-color.svg")
	svgBrandHuggingFace = newLazyBrandSVG("huggingface-color.svg")
	svgBrandZai         = newLazyBrandSVG("zai.svg")
	svgBrandLiquid      = newLazyBrandSVG("liquid.svg")
	svgBrandMistral     = newLazyBrandSVG("mistral-color.svg")
	svgBrandOpenAI      = newLazyBrandSVG("openai.svg")
	svgBrandMicrosoft   = newLazyBrandSVG("microsoft-color.svg")
	svgBrandKimi        = newLazyBrandSVG("kimi-color.svg")
	svgBrandMiniMax     = newLazyBrandSVG("minimax-color.svg")
	svgBrandHunyuan     = newLazyBrandSVG("hunyuan-color.svg")
	svgBrandNvidia      = newLazyBrandSVG("nvidia-color.svg")
	svgBrandYi          = newLazyBrandSVG("yi-color.svg")
	svgBrandOpenBMB     = newLazyBrandSVG("openbmb-color.svg")
	svgBrandInternLM    = newLazyBrandSVG("internlm-color.svg")
	svgBrandCohere      = newLazyBrandSVG("cohere-color.svg")
	svgBrandDoubao      = newLazyBrandSVG("doubao-color.svg")
	svgBrandBaidu       = newLazyBrandSVG("baidu-color.svg")
	svgBrandStepFun     = newLazyBrandSVG("stepfun-color.svg")
	svgBrandBaichuan    = newLazyBrandSVG("baichuan-color.svg")
	svgBrandIBM         = newLazyBrandSVG("ibm.svg")
	svgBrandTII         = newLazyBrandSVG("tii-color.svg")
	svgBrandXiaomiMiMo  = newLazyBrandSVG("xiaomimimo.svg")
	svgBrandLing        = newLazyBrandSVG("ling-color.svg")
	svgBrandLongCat     = newLazyBrandSVG("longcat-color.svg")
	svgBrandModelScope  = newLazyBrandSVG("modelscope-color.svg")

	svgBrandApple   = newLazyBrandSVG("apple.svg")
	svgBrandWindows = newLazyBrandSVG("windows-color.svg")
	svgBrandLinux   = newLazyBrandSVG("linux.svg")
	svgBrandAMD     = newLazyBrandSVG("amd.svg")
	svgBrandIntel   = newLazyBrandSVG("intel-color.svg")
	svgBrandVulkan  = newLazyBrandSVG("vulkan-color.svg")
)

var allLazyBrandSVGs = []*lazyBrandSVG{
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

func loadedBrandSVGCount() int {
	n := 0
	for _, entry := range allLazyBrandSVGs {
		if entry.loaded.Load() {
			n++
		}
	}
	return n
}

type brandIconRule struct {
	icon       *lazyBrandSVG
	monochrome bool
	subs       []string
	tokens     []string
}

func magpieBrandIcon() *ui.SVG { return svgBrandMagpie.get() }

func isBrandTokenRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}

func hasBrandToken(lower, token string) bool {
	if token == "" {
		return false
	}
	for offset := 0; ; {
		idx := strings.Index(lower[offset:], token)
		if idx < 0 {
			return false
		}
		start, end := offset+idx, offset+idx+len(token)
		if (start == 0 || !isBrandTokenRune(rune(lower[start-1]))) &&
			(end == len(lower) || !isBrandTokenRune(rune(lower[end]))) {
			return true
		}
		offset = start + 1
	}
}

func hasAnySubstring(lower string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(lower, sub) {
			return true
		}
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

var brandModelIconRules = []brandIconRule{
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

var brandOSIconRules = []brandIconRule{
	{icon: svgBrandApple, monochrome: true, subs: []string{"darwin", "macos", "mac os", "osx", "apple"}},
	{icon: svgBrandWindows, subs: []string{"windows", "win32", "win64"}, tokens: []string{"win"}},
	{icon: svgBrandLinux, monochrome: true, subs: []string{"linux", "ubuntu", "debian", "arch", "fedora", "centos", "rhel", "alpine", "nixos", "omarchy", "manjaro", "suse"}},
}

var brandHardwareIconRules = []brandIconRule{
	{icon: svgBrandNvidia, subs: []string{"nvidia", "geforce", "rtx", "gtx", "quadro", "tesla", "cuda", "hopper", "ada lovelace", "blackwell", "ampere", "turing", "gb10", "h100", "h200", "a100", "l40"}},
	{icon: svgBrandApple, monochrome: true, subs: []string{"apple", "metal", "darwin", "macos", "m1 ", "m2 ", "m3 ", "m4 ", "m5 "}, tokens: []string{"m1", "m2", "m3", "m4", "m5"}},
	{icon: svgBrandAMD, monochrome: true, subs: []string{"amd", "radeon", "ryzen", "epyc", "threadripper", "instinct", "rocm", "rdna", "cdna"}, tokens: []string{"hip"}},
	{icon: svgBrandIntel, subs: []string{"intel", "xeon", "pentium", "celeron", "sycl", "oneapi", "iris", "uhd graphics", "core(tm)", "core ultra"}, tokens: []string{"arc", "core"}},
	{icon: svgBrandVulkan, subs: []string{"vulkan"}},
}

var brandBackendIcons = map[string]struct {
	icon       *lazyBrandSVG
	monochrome bool
}{
	"cuda":   {svgBrandNvidia, false},
	"metal":  {svgBrandApple, true},
	"hip":    {svgBrandAMD, true},
	"sycl":   {svgBrandIntel, false},
	"vulkan": {svgBrandVulkan, false},
}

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
	svg, monochrome := resolveBrandModelIcon(modelName)
	fg := func() style.Color { return design.TokensOf().Color.FgPrimary }
	if monochrome {
		ui.Icon(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(fg))
		return
	}
	ui.Image(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(fg))
}

func resolveBrandEngineIcon(engineName string, dark bool) (*ui.SVG, bool) {
	lower := strings.ToLower(strings.TrimSpace(engineName))
	switch {
	case strings.Contains(lower, "polystrata"):
		return svgBrandPolyStrata.get(), true
	case strings.Contains(lower, "strata"):
		if dark {
			return svgBrandStrataDark.get(), true
		}
		return svgBrandStrataLight.get(), true
	case strings.Contains(lower, "vllm"):
		return svgBrandVLLM.get(), true
	case strings.Contains(lower, "ollama"):
		return svgBrandOllama.get(), false
	case strings.Contains(lower, "omlx"):
		return svgBrandOMLX.get(), false
	case strings.Contains(lower, "mlx"):
		return svgBrandMLX.get(), false
	case strings.Contains(lower, "llama"):
		return svgBrandLlamaCpp.get(), false
	default:
		return nil, false
	}
}

func renderBrandEngineIcon(engineName string, size float32, tint style.Color) {
	c := ui.Current()
	lower := strings.ToLower(strings.TrimSpace(engineName))
	if !strings.Contains(lower, "polystrata") && strings.Contains(lower, "strata") {
		ui.Image(func() ui.ImageSource {
			if c != nil && c.Theme().Dark {
				return svgBrandStrataDark.get()
			}
			return svgBrandStrataLight.get()
		}).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
		return
	}
	svg, colorImage := resolveBrandEngineIcon(engineName, false)
	switch {
	case svg == nil:
		design.Icon(remixicon.Server).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	case colorImage:
		ui.Image(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	default:
		ui.Icon(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	}
}

func renderBrandIconWithFallback(svg *ui.SVG, monochrome bool, size float32, fallback func() *ui.SVG, tint style.Color) {
	switch {
	case svg == nil:
		design.Icon(fallback).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
	case monochrome:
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
	entry := brandBackendIcons[core.NormalizeComputeBackend(backend)]
	return entry.icon.get(), entry.monochrome
}

func renderBrandBackendIcon(backend string, size float32, tint style.Color) bool {
	svg, mono := resolveBrandBackendIcon(backend)
	if svg == nil {
		return false
	}
	if mono {
		ui.Icon(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true), style.TextColor(tint))
		return true
	}
	ui.Image(svg).Style(style.Width(size), style.Height(size), style.NoShrink(true))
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
	if cpu := strings.TrimSpace(hw.valueWithMissing("cpu_model", "")); cpu != "" {
		return cpu
	}
	return strings.TrimSpace(hw.valueWithMissing("architecture", ""))
}

func nodeOSHint(node core.NodeSnapshot) string {
	if hint := strings.TrimSpace(node.Record.OS + " " + node.Record.Platform); hint != "" {
		return hint
	}
	if node.Record.NodeID == "" || node.Record.NodeID == core.LocalNodeID {
		return runtime.GOOS
	}
	return ""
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
