package pages

import (
	"cmp"
	"math"
	"net/url"
	"path"
	"strings"
	"unicode"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type modelBaseOrigin struct {
	ModelName string
	Publisher string
}

type modelDisplayIdentity struct {
	Org     string
	Derived *modelBaseOrigin
}

var (
	// Strict publishing-organization icon rules: matched ONLY against an org/publisher
	// identifier, never against arbitrary model names or base-model architectures.
	brandOrgIconRules = []brandIconRule{
		bRule("unsloth-color.svg", false, "unsloth", ""),
		bRule("google-color.svg", false, "google", ""),
		bRule("qwen-color.svg", false, "qwen|alibaba|tongyi", ""),
		bRule("meta-color.svg", false, "meta-models|meta-llama|facebook", "meta"),
		bRule("openai.svg", true, "openai", ""),
		bRule("zai.svg", true, "zhipu|zai-org|z.ai", "zai"),
		bRule("liquid.svg", true, "liquidai|liquid-ai|liquid", ""),
		bRule("huggingface-color.svg", false, "huggingface|huggingfacetb", "hf"),
		bRule("polystrata-color.svg", false, "polystrata|simplexai", ""),
		bRule("mlx.svg", true, "mlx-community|ml-explore", "mlx"),
		bRule("llamacpp.svg", true, "ggml-org|ggerganov|llama.cpp|llama-cpp", "ggml"),
		bRule("lmstudio.svg", true, "lmstudio-community|lmstudio|lm studio", ""),
		bRule("deepseek-color.svg", false, "deepseek|deepseek-ai", ""),
		bRule("nvidia-color.svg", false, "nvidia", ""),
		bRule("microsoft-color.svg", false, "microsoft", ""),
		bRule("mistral-color.svg", false, "mistral|mistralai", ""),
		bRule("openbmb-color.svg", false, "openbmb|modelbest", ""),
		bRule("kimi-color.svg", false, "moonshot|moonshotai|kimi", ""),
		bRule("minimax-color.svg", false, "minimax", ""),
		bRule("hunyuan-color.svg", false, "tencent|hunyuan", ""),
		bRule("doubao-color.svg", false, "bytedance|doubao", ""),
		bRule("baidu-color.svg", false, "baidu", ""),
		bRule("stepfun-color.svg", false, "stepfun", ""),
		bRule("baichuan-color.svg", false, "baichuan", ""),
		bRule("internlm-color.svg", false, "internlm|opencompass|shanghai ai", ""),
		bRule("cohere-color.svg", false, "cohere|cohereforai|c4ai", ""),
		bRule("ibm.svg", true, "ibm-granite", "ibm"),
		bRule("tii-color.svg", false, "tiiuae", "tii"),
		bRule("xiaomimimo.svg", true, "xiaomi", ""),
		bRule("longcat-color.svg", false, "meituan", ""),
		bRule("ling-color.svg", false, "inclusionai", ""),
		bRule("yi-color.svg", false, "01-ai|01ai", ""),
		bRule("anthropic.svg", true, "anthropic", ""),
		bRule("xai.svg", true, "xai-org|x.ai", "xai"),
		bRule("ollama.svg", true, "ollama", ""),
	}

	// Base-model icon rules: used exclusively for the small secondary "Based on <model>"
	// indicator, never for the primary publishing-org logo slot.
	brandBaseModelIconRules = []brandIconRule{
		bRule("deepseek-color.svg", false, "deepseek|janus|dsv3|dsv4", ""),
		bRule("nvidia-color.svg", false, "nemotron|nvidia", ""),
		bRule("openbmb-color.svg", false, "minicpm|openbmb", ""),
		bRule("liquid.svg", true, "lfm|liquid", ""),
		bRule("zai.svg", true, "glm|chatglm|zhipu|codegeex|cogvlm", "zai"),
		bRule("hunyuan-color.svg", false, "hunyuan|hy4-flash", "hy4"),
		bRule("kimi-color.svg", false, "kimi|moonshot|moonlight", ""),
		bRule("minimax-color.svg", false, "minimax", ""),
		bRule("mistral-color.svg", false, "mistral|mixtral|ministral|codestral|devstral|pixtral|mathstral|magistral", ""),
		bRule("gemma-color.svg", false, "gemma", ""),
		bRule("openai.svg", true, "gpt-oss|openai|gpt-4|gpt-3|gpt4", "gpt"),
		bRule("microsoft-color.svg", false, "phi-|phi2|phi3|phi4|bitnet|wizardlm|orca-2|microsoft", "phi"),
		bRule("internlm-color.svg", false, "internlm|internvl", ""),
		bRule("cohere-color.svg", false, "command-r|command_r|c4ai|aya-|aya_|cohere", "aya"),
		bRule("doubao-color.svg", false, "doubao|seed-oss|seed-coder|bytedance|ui-tars", ""),
		bRule("baidu-color.svg", false, "ernie|paddleocr|baidu", ""),
		bRule("stepfun-color.svg", false, "stepfun|step-1|step-2|step-3|step1|step2|step3|step-audio", ""),
		bRule("baichuan-color.svg", false, "baichuan", ""),
		bRule("ibm.svg", true, "granite", "ibm"),
		bRule("tii-color.svg", false, "falcon|tiiuae", ""),
		bRule("xiaomimimo.svg", true, "mimo|xiaomi", ""),
		bRule("longcat-color.svg", false, "longcat|meituan", ""),
		bRule("ling-color.svg", false, "bailing|inclusionai", "ling|ring"),
		bRule("yi-color.svg", false, "01-ai", "yi"),
		bRule("qwen-color.svg", false, "qwen|qwq|tongyi|marco-o1", ""),
		bRule("huggingface-color.svg", false, "smollm|smolvlm|starcoder|zephyr|huggingface", ""),
		bRule("meta-color.svg", false, "muse-glimmer|muse|meta", ""),
		bRule("anthropic.svg", true, "claude", ""),
		bRule("xai.svg", true, "grok", ""),
	}
)

func isGenericPublisher(pub string) bool {
	low := strings.ToLower(strings.TrimSpace(pub))
	return low == "" || low == "community"
}

func extractRepoOwnerFromURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Host)
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch {
	case strings.Contains(host, "huggingface.co") || strings.Contains(host, "hf-mirror.com"):
		if len(segs) >= 2 && segs[0] != "" && !strings.EqualFold(segs[0], "datasets") && !strings.EqualFold(segs[0], "spaces") {
			return segs[0]
		}
	case strings.Contains(host, "modelscope.cn"):
		if len(segs) >= 3 && strings.EqualFold(segs[0], "models") && segs[1] != "" {
			return segs[1]
		}
		if len(segs) >= 2 && segs[0] != "" && !strings.EqualFold(segs[0], "models") {
			return segs[0]
		}
	}
	return ""
}

func extractRepoOwnerFromSlug(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "://") {
		return ""
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, ".") || strings.Contains(trimmed, `\`) {
		return ""
	}
	owner, rest, ok := strings.Cut(trimmed, "/")
	if !ok || owner == "" || rest == "" || strings.Contains(owner, " ") {
		return ""
	}
	return owner
}

func extractRepoOwnerFromPath(rawPath string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(rawPath), `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if after, ok := strings.CutPrefix(seg, "models--"); ok {
			if owner, _, ok2 := strings.Cut(after, "--"); ok2 && owner != "" {
				return owner
			}
		}
	}
	return ""
}

func normalizeOrgHint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if owner := extractRepoOwnerFromURL(trimmed); owner != "" {
		return owner
	}
	if owner := extractRepoOwnerFromSlug(trimmed); owner != "" {
		return owner
	}
	return trimmed
}

func resolveBrandOrgIcon(org string) (*ui.SVG, bool, bool) {
	clean := normalizeOrgHint(org)
	if clean == "" {
		return nil, false, false
	}
	return matchBrandRules(strings.ToLower(clean), brandOrgIconRules)
}

func resolveBrandModelIcon(orgHint string) (*ui.SVG, bool) {
	if svg, mono, ok := resolveBrandOrgIcon(orgHint); ok {
		return svg, mono
	}
	return nil, true
}

func resolveBaseModelIcon(origin modelBaseOrigin) (*ui.SVG, bool, bool) {
	lowerModel := strings.ToLower(strings.TrimSpace(origin.ModelName))
	if lowerModel != "" {
		if svg, mono, ok := matchBrandRules(lowerModel, brandBaseModelIconRules); ok {
			return svg, mono, true
		}
		if hasAnySubstring(strings.ReplaceAll(lowerModel, "ollama", ""), "llama", "codellama", "vicuna") {
			return svgBrandMeta.get(), false, true
		}
	}
	if origin.Publisher != "" {
		if svg, mono, ok := resolveBrandOrgIcon(origin.Publisher); ok {
			return svg, mono, true
		}
	}
	return nil, false, false
}

func orgMonogram(org string) string {
	clean := strings.TrimSpace(normalizeOrgHint(org))
	if clean == "" {
		return ""
	}
	parts := strings.FieldsFunc(clean, func(r rune) bool {
		return unicode.IsSpace(r) || r == '-' || r == '_' || r == '.' || r == '/'
	})
	firstAlnum := func(s string) (rune, bool) {
		for _, r := range s {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToUpper(r), true
			}
		}
		return 0, false
	}
	if len(parts) >= 2 {
		r1, ok1 := firstAlnum(parts[0])
		r2, ok2 := firstAlnum(parts[1])
		if ok1 && ok2 {
			return string([]rune{r1, r2})
		}
	}
	runes := []rune(clean)
	// Prefer CamelCase initials (e.g. PrismML -> PM, AtomicChat -> AC, WaveCut -> WC).
	if len(runes) >= 2 {
		var first, second rune
		for i, r := range runes {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				continue
			}
			if first == 0 {
				first = unicode.ToUpper(r)
				continue
			}
			if i > 0 && unicode.IsUpper(r) && unicode.IsLower(runes[i-1]) {
				second = r
				break
			}
		}
		if first != 0 && second != 0 {
			return string([]rune{first, second})
		}
	}
	out := make([]rune, 0, 2)
	for _, r := range runes {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, unicode.ToUpper(r))
			if len(out) == 2 {
				break
			}
		}
	}
	return string(out)
}

func renderOrgMonogram(label string, size float32) {
	t := design.TokensOf()
	mono := orgMonogram(label)
	if mono == "" {
		design.Icon(remixicon.Cpu).Style(style.Width(size), style.Height(size), noShrink, style.TextColor(t.Color.FgSecondary))
		return
	}
	boxSz := max(float32(14), float32(math.Round(float64(size))))
	fontSz := max(float32(8), float32(math.Round(float64(boxSz*0.44))))
	rad := pick(boxSz <= 18, t.Radius.XS, t.Radius.SM)
	ui.Box().Style(
		style.Width(boxSz), style.Height(boxSz), noShrink, centerXY,
		style.Radius(rad),
		style.Background(func() style.Color { return design.TokensOf().Color.Sunken }),
		style.BorderWidth(1),
		style.BorderColor(func() style.Color { return design.TokensOf().Color.BorderSubtle }),
	).Children(func() {
		ui.Text(mono).Style(
			style.FontSize(fontSz), style.FontWeight(style.Weight(600)),
			style.SingleLine(true), style.TextColor(func() style.Color { return design.TokensOf().Color.FgSecondary }),
		)
	})
}

func renderBrandModelIcon(orgHint string, size float32) {
	clean := normalizeOrgHint(orgHint)
	if svg, mono, ok := resolveBrandOrgIcon(clean); ok {
		sz := style.Of(style.Width(size), style.Height(size), noShrink, style.TextColor(func() style.Color { return design.TokensOf().Color.FgPrimary }))
		if mono {
			ui.Icon(svg).Style(sz)
		} else {
			ui.Image(svg).Style(sz)
		}
		return
	}
	if clean != "" {
		renderOrgMonogram(clean, size)
		return
	}
	design.Icon(remixicon.Cpu).Style(style.Width(size), style.Height(size), noShrink, style.TextColor(func() style.Color { return design.TokensOf().Color.FgPrimary }))
}

func modelIconBox(orgHint string, size, _ float32) {
	clean := normalizeOrgHint(orgHint)
	_, _, hasSVG := resolveBrandOrgIcon(clean)
	brandIconBox(size, 0, func() {
		renderBrandModelIcon(clean, pick(hasSVG || clean == "", size*0.72, size*0.86))
	})
}

func renderBaseModelIcon(origin modelBaseOrigin, size float32) {
	if svg, mono, ok := resolveBaseModelIcon(origin); ok {
		sz := style.Of(style.Width(size), style.Height(size), noShrink, style.TextColor(func() style.Color { return design.TokensOf().Color.FgSecondary }))
		if mono {
			ui.Icon(svg).Style(sz)
		} else {
			ui.Image(svg).Style(sz)
		}
		return
	}
	if fallback := cmp.Or(strings.TrimSpace(origin.Publisher), strings.TrimSpace(origin.ModelName)); fallback != "" {
		renderOrgMonogram(fallback, max(size, 14))
		return
	}
	design.Icon(remixicon.Cpu).Style(style.Width(size), style.Height(size), noShrink, style.TextColor(func() style.Color { return design.TokensOf().Color.FgTertiary }))
}

func renderDerivedFromInline(origin *modelBaseOrigin, fg style.Color) {
	if origin == nil || strings.TrimSpace(origin.ModelName) == "" {
		return
	}
	t := design.TokensOf()
	label := trf("models.derived_from", "model", origin.ModelName)
	rowOf(t.Space.Rel.Atomic, func() {
		renderBaseModelIcon(*origin, 12)
		el := ui.Text(label).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Weight(400)), style.TextColor(fg), singleMin0, style.Shrink(1)).TruncateMiddle()
		design.TooltipIfTruncated(el, label, label, t.Type.Caption, false)
	}, style.Align(style.Center), style.MinWidth(0), style.Shrink(1))
}

func baseModelPublisherFor(baseModel, fallbackModelPub string) string {
	lower := strings.ToLower(strings.TrimSpace(baseModel))
	if lower == "" {
		return ""
	}
	// If baseModel already matches a known family, avoid binding an unrelated derivative publisher.
	if _, _, ok := matchBrandRules(lower, brandBaseModelIconRules); ok {
		return ""
	}
	if hasAnySubstring(lower, "llama", "codellama", "vicuna") {
		return "Meta"
	}
	if !isGenericPublisher(fallbackModelPub) {
		return strings.TrimSpace(fallbackModelPub)
	}
	return ""
}

func canonicalOrgDisplayName(org string) string {
	trimmed := strings.TrimSpace(org)
	if strings.EqualFold(trimmed, "unsloth") {
		return "Unsloth"
	}
	return trimmed
}

func resolveModelIdentityFromMeta(modelTitle, modelPublisher, artifactPublisher, baseModel, sourceURL string) modelDisplayIdentity {
	mp := strings.TrimSpace(modelPublisher)
	ap := strings.TrimSpace(artifactPublisher)
	bm := strings.TrimSpace(baseModel)
	mt := strings.TrimSpace(modelTitle)
	urlOwner := extractRepoOwnerFromURL(sourceURL)

	org := ""
	switch {
	case !isGenericPublisher(ap):
		org = ap
	case !isGenericPublisher(urlOwner):
		org = urlOwner
	case !isGenericPublisher(mp):
		org = mp
	case ap != "":
		org = ap
	case mp != "":
		org = mp
	}
	org = canonicalOrgDisplayName(org)

	var derived *modelBaseOrigin
	switch {
	case bm != "":
		derived = &modelBaseOrigin{ModelName: bm, Publisher: baseModelPublisherFor(bm, mp)}
	case !isGenericPublisher(mp) && org != "" && !strings.EqualFold(org, mp) && mt != "":
		derived = &modelBaseOrigin{ModelName: mt, Publisher: mp}
	}
	return modelDisplayIdentity{Org: org, Derived: derived}
}

func resolveCatalogVariantIdentity(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant) modelDisplayIdentity {
	srcURL := cmp.Or(strings.TrimSpace(v.URL), strings.TrimSpace(v.MirrorURL), strings.TrimSpace(v.HomepageURL))
	return resolveModelIdentityFromMeta(fam.Title, fam.Publisher, v.Publisher, fam.BaseModel, srcURL)
}

func resolveCatalogEntryIdentity(e core.CatalogEntry) modelDisplayIdentity {
	srcURL := cmp.Or(strings.TrimSpace(e.URL), strings.TrimSpace(e.MirrorURL), strings.TrimSpace(e.HomepageURL))
	return resolveModelIdentityFromMeta(cmp.Or(e.ModelTitle, e.Title), e.ModelPublisher, e.Publisher, e.BaseModel, srcURL)
}

func catalogEntryMatchesLookupKey(e core.CatalogEntry, key string) bool {
	if key == "" || e.Kind != core.CatalogModel {
		return false
	}
	if strings.EqualFold(e.ID, key) || normalizeModelCatalogLookupKey(e.Title) == key {
		return true
	}
	for _, raw := range []string{e.URL, e.MirrorURL} {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Path == "" {
			continue
		}
		if normalizeModelCatalogLookupKey(path.Base(u.Path)) == key {
			return true
		}
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) >= 2 && normalizeModelCatalogLookupKey(segs[1]) == key {
			return true
		}
		if len(segs) >= 3 && strings.EqualFold(segs[0], "models") && normalizeModelCatalogLookupKey(segs[2]) == key {
			return true
		}
	}
	return false
}

func resolveModelIdentityByText(name, sourceURL string) modelDisplayIdentity {
	if u := strings.TrimSpace(sourceURL); u != "" {
		if e, ok := core.CatalogEntryByURL(u); ok {
			return resolveCatalogEntryIdentity(e)
		}
	}
	trimmed := strings.TrimSpace(name)
	if trimmed != "" {
		if e, ok := core.CatalogEntryByID(trimmed); ok && e.Kind == core.CatalogModel {
			return resolveCatalogEntryIdentity(e)
		}
		key := normalizeModelCatalogLookupKey(trimmed)
		baseKey := normalizeModelCatalogLookupKey(displayName(trimmed))
		catalog := core.Catalog()
		for _, e := range catalog {
			if catalogEntryMatchesLookupKey(e, key) || (baseKey != "" && baseKey != key && catalogEntryMatchesLookupKey(e, baseKey)) {
				return resolveCatalogEntryIdentity(e)
			}
		}
		// Match by family title only when all catalog variants share a single org.
		var familyMatches []core.CatalogEntry
		for _, e := range catalog {
			if e.Kind == core.CatalogModel && e.ModelTitle != "" && strings.EqualFold(e.ModelTitle, trimmed) {
				familyMatches = append(familyMatches, e)
			}
		}
		if len(familyMatches) > 0 {
			first := resolveCatalogEntryIdentity(familyMatches[0])
			sameOrg := true
			for _, other := range familyMatches[1:] {
				if !strings.EqualFold(resolveCatalogEntryIdentity(other).Org, first.Org) {
					sameOrg = false
					break
				}
			}
			if sameOrg {
				return first
			}
		}
	}
	org := canonicalOrgDisplayName(cmp.Or(
		extractRepoOwnerFromURL(sourceURL),
		extractRepoOwnerFromURL(trimmed),
		extractRepoOwnerFromSlug(trimmed),
		extractRepoOwnerFromPath(trimmed),
	))
	return modelDisplayIdentity{Org: org}
}

func (s *viewState) modelIdentityForAsset(m core.ModelAsset, catM *core.CatalogEntry) modelDisplayIdentity {
	if catM != nil {
		id := resolveCatalogEntryIdentity(*catM)
		if id.Org == "" {
			id.Org = canonicalOrgDisplayName(cmp.Or(extractRepoOwnerFromURL(m.SourceURL), extractRepoOwnerFromSlug(m.Name), extractRepoOwnerFromPath(m.Path)))
		}
		return id
	}
	if m.SourceURL != "" {
		if e, ok := core.CatalogEntryByURL(m.SourceURL); ok {
			return resolveCatalogEntryIdentity(e)
		}
	}
	if e, ok := s.matchCatalogEntryForModel(m); ok {
		return resolveCatalogEntryIdentity(e)
	}
	if id := resolveModelIdentityByText(cmp.Or(strings.TrimSpace(m.Name), displayName(m.Path)), m.SourceURL); id.Org != "" || id.Derived != nil {
		return id
	}
	return modelDisplayIdentity{Org: canonicalOrgDisplayName(cmp.Or(extractRepoOwnerFromURL(m.SourceURL), extractRepoOwnerFromSlug(m.Name), extractRepoOwnerFromPath(m.Path)))}
}

func (s *viewState) modelIdentityForName(name string) modelDisplayIdentity {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return modelDisplayIdentity{}
	}
	base := displayName(trimmed)
	for _, m := range s.activeRegistry().Models {
		if m.Name == trimmed || modelLabel(m) == trimmed || (base != "" && (m.Name == base || displayName(m.Path) == base)) {
			return s.modelIdentityForAsset(m, nil)
		}
	}
	return resolveModelIdentityByText(trimmed, "")
}

func (s *viewState) modelIconHint(name string) string {
	return s.modelIdentityForName(name).Org
}

func resolveDownloadTaskOrgHint(kind, title, sourceURL, requestedURL string) string {
	if kind == "engine" || kind == "engine_update" {
		return title
	}
	if id := resolveModelIdentityByText(title, cmp.Or(strings.TrimSpace(sourceURL), strings.TrimSpace(requestedURL))); id.Org != "" {
		return id.Org
	}
	return ""
}
