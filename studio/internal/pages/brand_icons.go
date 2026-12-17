package pages

import (
	"embed"
	"inferyard/studio/internal/design"
	"runtime"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

//go:embed brand_icons/*.svg
var brandIconsFS embed.FS

func mustBrandSVG(file string) *ui.SVG {
	b, err := brandIconsFS.ReadFile("brand_icons/" + file)
	if err != nil {
		panic(err)
	}
	return ui.MustParseSVG(b)
}

var (
	svgBrandLlamaCpp    = mustBrandSVG("llamacpp.svg")
	svgBrandPolyStrata  = mustBrandSVG("polystrata-color.svg")
	svgBrandStrataLight = mustBrandSVG("strata-light.svg")
	svgBrandStrataDark  = mustBrandSVG("strata-dark.svg")
	svgBrandMLX         = mustBrandSVG("mlx.svg")
	svgBrandOMLX        = mustBrandSVG("omlx.svg")
	svgBrandVLLM        = mustBrandSVG("vllm-color.svg")
	svgBrandOllama      = mustBrandSVG("ollama.svg")
	svgBrandMagpie      = mustBrandSVG("magpie.svg")

	svgBrandQwen        = mustBrandSVG("qwen-color.svg")
	svgBrandGemma       = mustBrandSVG("gemma-color.svg")
	svgBrandMeta        = mustBrandSVG("meta-color.svg")
	svgBrandDeepSeek    = mustBrandSVG("deepseek-color.svg")
	svgBrandHuggingFace = mustBrandSVG("huggingface-color.svg")
	svgBrandZai         = mustBrandSVG("zai.svg")
	svgBrandLiquid      = mustBrandSVG("liquid.svg")
	svgBrandMistral     = mustBrandSVG("mistral-color.svg")
	svgBrandOpenAI      = mustBrandSVG("openai.svg")
	svgBrandMicrosoft   = mustBrandSVG("microsoft-color.svg")
	svgBrandKimi        = mustBrandSVG("kimi-color.svg")
	svgBrandMiniMax     = mustBrandSVG("minimax-color.svg")
	svgBrandHunyuan     = mustBrandSVG("hunyuan-color.svg")
	svgBrandNvidia      = mustBrandSVG("nvidia-color.svg")
	svgBrandYi          = mustBrandSVG("yi-color.svg")
	svgBrandOpenBMB     = mustBrandSVG("openbmb-color.svg")
	svgBrandInternLM    = mustBrandSVG("internlm-color.svg")
	svgBrandCohere      = mustBrandSVG("cohere-color.svg")
	svgBrandDoubao      = mustBrandSVG("doubao-color.svg")
	svgBrandBaidu       = mustBrandSVG("baidu-color.svg")
	svgBrandStepFun     = mustBrandSVG("stepfun-color.svg")
	svgBrandBaichuan    = mustBrandSVG("baichuan-color.svg")
	svgBrandIBM         = mustBrandSVG("ibm.svg")
	svgBrandTII         = mustBrandSVG("tii-color.svg")
	svgBrandXiaomiMiMo  = mustBrandSVG("xiaomimimo.svg")
	svgBrandLing        = mustBrandSVG("ling-color.svg")
	svgBrandLongCat     = mustBrandSVG("longcat-color.svg")
	svgBrandModelScope  = mustBrandSVG("modelscope-color.svg")

	svgBrandApple   = mustBrandSVG("apple.svg")
	svgBrandWindows = mustBrandSVG("windows-color.svg")
	svgBrandLinux   = mustBrandSVG("linux.svg")
	svgBrandAMD     = mustBrandSVG("amd.svg")
	svgBrandIntel   = mustBrandSVG("intel-color.svg")
	svgBrandVulkan  = mustBrandSVG("vulkan-color.svg")
)

type brandIconRule struct {
	svg        *ui.SVG
	monochrome bool
	subs       []string
	tokens     []string
}

func magpieBrandIcon() *ui.SVG { return svgBrandMagpie }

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
			return r.svg, r.monochrome, true
		}
		for _, tok := range r.tokens {
			if hasBrandToken(lower, tok) {
				return r.svg, r.monochrome, true
			}
		}
	}
	return nil, false, false
}

var brandModelIconRules = []brandIconRule{
	{svg: svgBrandDeepSeek, subs: []string{"deepseek", "janus", "dsv3", "dsv4"}},
	{svg: svgBrandNvidia, subs: []string{"nemotron", "nvidia"}},
	{svg: svgBrandOpenBMB, subs: []string{"minicpm", "openbmb"}},
	{svg: svgBrandLiquid, monochrome: true, subs: []string{"lfm", "liquid"}},
	{svg: svgBrandZai, monochrome: true, subs: []string{"glm", "chatglm", "zhipu", "codegeex", "cogvlm"}, tokens: []string{"zai"}},
	{svg: svgBrandHunyuan, subs: []string{"hunyuan", "hy4-flash"}, tokens: []string{"hy4"}},
	{svg: svgBrandKimi, subs: []string{"kimi", "moonshot", "moonlight"}},
	{svg: svgBrandMiniMax, subs: []string{"minimax"}},
	{svg: svgBrandMistral, subs: []string{"mistral", "mixtral", "ministral", "codestral", "devstral", "pixtral", "mathstral", "magistral"}},
	{svg: svgBrandGemma, subs: []string{"gemma"}},
	{svg: svgBrandOpenAI, monochrome: true, subs: []string{"gpt-oss", "openai", "gpt-4", "gpt-3", "gpt4"}, tokens: []string{"gpt"}},
	{svg: svgBrandMicrosoft, subs: []string{"phi-", "phi2", "phi3", "phi4", "bitnet", "wizardlm", "orca-2", "microsoft"}, tokens: []string{"phi"}},
	{svg: svgBrandInternLM, subs: []string{"internlm", "internvl"}},
	{svg: svgBrandCohere, subs: []string{"command-r", "command_r", "c4ai", "aya-", "aya_", "cohere"}, tokens: []string{"aya"}},
	{svg: svgBrandDoubao, subs: []string{"doubao", "seed-oss", "seed-coder", "bytedance", "ui-tars"}},
	{svg: svgBrandBaidu, subs: []string{"ernie", "paddleocr", "baidu"}},
	{svg: svgBrandStepFun, subs: []string{"stepfun", "step-1", "step-2", "step-3", "step1", "step2", "step3", "step-audio"}},
	{svg: svgBrandBaichuan, subs: []string{"baichuan"}},
	{svg: svgBrandIBM, monochrome: true, subs: []string{"granite"}, tokens: []string{"ibm"}},
	{svg: svgBrandTII, subs: []string{"falcon", "tiiuae"}},
	{svg: svgBrandXiaomiMiMo, monochrome: true, subs: []string{"mimo", "xiaomi"}},
	{svg: svgBrandLongCat, subs: []string{"longcat", "meituan"}},
	{svg: svgBrandLing, subs: []string{"bailing", "inclusionai", "ling-", "ring-"}, tokens: []string{"ling"}},
	{svg: svgBrandYi, subs: []string{"01-ai"}, tokens: []string{"yi"}},
	{svg: svgBrandQwen, subs: []string{"qwen", "qwq", "tongyi", "marco-o1"}},
	{svg: svgBrandHuggingFace, subs: []string{"smollm", "smolvlm", "starcoder", "zephyr", "huggingface"}},
}

var brandOSIconRules = []brandIconRule{
	{svg: svgBrandApple, monochrome: true, subs: []string{"darwin", "macos", "mac os", "osx", "apple"}},
	{svg: svgBrandWindows, subs: []string{"windows", "win32", "win64"}, tokens: []string{"win"}},
	{svg: svgBrandLinux, monochrome: true, subs: []string{"linux", "ubuntu", "debian", "arch", "fedora", "centos", "rhel", "alpine", "nixos", "omarchy", "manjaro", "suse"}},
}

var brandHardwareIconRules = []brandIconRule{
	{svg: svgBrandNvidia, subs: []string{"nvidia", "geforce", "rtx", "gtx", "quadro", "tesla", "cuda", "hopper", "ada lovelace", "blackwell", "ampere", "turing", "gb10", "h100", "h200", "a100", "l40"}},
	{svg: svgBrandApple, monochrome: true, subs: []string{"apple", "metal", "darwin", "macos", "m1 ", "m2 ", "m3 ", "m4 ", "m5 "}, tokens: []string{"m1", "m2", "m3", "m4", "m5"}},
	{svg: svgBrandAMD, monochrome: true, subs: []string{"amd", "radeon", "ryzen", "epyc", "threadripper", "instinct", "rocm", "rdna", "cdna"}, tokens: []string{"hip"}},
	{svg: svgBrandIntel, subs: []string{"intel", "xeon", "pentium", "celeron", "sycl", "oneapi", "iris", "uhd graphics", "core(tm)", "core ultra"}, tokens: []string{"arc", "core"}},
	{svg: svgBrandVulkan, subs: []string{"vulkan"}},
}

var brandBackendIcons = map[string]struct {
	svg        *ui.SVG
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
		return svgBrandMeta, false
	}
	return svgBrandHuggingFace, false
}

func renderBrandModelIcon(modelName string, size float32) {
	svg, monochrome := resolveBrandModelIcon(modelName)
	fg := func() style.Color { return tokens().Color.FgPrimary }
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
		return svgBrandPolyStrata, true
	case strings.Contains(lower, "strata"):
		if dark {
			return svgBrandStrataDark, true
		}
		return svgBrandStrataLight, true
	case strings.Contains(lower, "vllm"):
		return svgBrandVLLM, true
	case strings.Contains(lower, "ollama"):
		return svgBrandOllama, false
	case strings.Contains(lower, "omlx"):
		return svgBrandOMLX, false
	case strings.Contains(lower, "mlx"):
		return svgBrandMLX, false
	case strings.Contains(lower, "llama"):
		return svgBrandLlamaCpp, false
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
				return svgBrandStrataDark
			}
			return svgBrandStrataLight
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
	return entry.svg, entry.monochrome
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
