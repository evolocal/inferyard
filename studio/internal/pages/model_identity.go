package pages

import (
	"cmp"
	"encoding/json"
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

type brandOrgIconSpec struct {
	icon       *lazyBrandSVG
	monochrome bool
}

func buildBrandOrgIconMap() map[string]brandOrgIconSpec {
	m := map[string]brandOrgIconSpec{}
	add := func(file string, mono bool, aliases string) {
		spec := brandOrgIconSpec{icon: brandSVG(file), monochrome: mono}
		for _, alias := range strings.Split(aliases, "|") {
			if alias != "" {
				m[alias] = spec
			}
		}
	}
	add("unsloth-color.svg", false, "unsloth|unsloth ai|unslothai")
	add("google-color.svg", false, "google|google deepmind|deepmind")
	add("qwen-color.svg", false, "qwen|alibaba|alibaba cloud|alibaba-nlp|tongyi|tongyi lab")
	add("meta-color.svg", false, "meta|meta ai|meta-models|meta-llama|facebook|facebookresearch")
	add("openai.svg", true, "openai")
	add("zai.svg", true, "zhipu|zhipu ai|zhipuai|zai|zai-org|z.ai|thudm")
	add("liquid.svg", true, "liquidai|liquid-ai|liquid ai")
	add("huggingface-color.svg", false, "huggingface|hugging face|huggingfacetb|huggingfaceh4|hf")
	add("polystrata-color.svg", false, "polystrata|simplexai")
	add("mlx.svg", true, "mlx|mlx-community|ml-explore")
	add("llamacpp.svg", true, "ggml|ggml-org|ggerganov|llama.cpp|llama-cpp")
	add("lmstudio.svg", true, "lmstudio|lmstudio-community|lm studio")
	add("deepseek-color.svg", false, "deepseek|deepseek-ai")
	add("nvidia-color.svg", false, "nvidia")
	add("microsoft-color.svg", false, "microsoft")
	add("mistral-color.svg", false, "mistral|mistralai|mistral ai")
	add("openbmb-color.svg", false, "openbmb|modelbest")
	add("kimi-color.svg", false, "moonshot|moonshotai|moonshot ai|kimi")
	add("minimax-color.svg", false, "minimax|minimaxai")
	add("hunyuan-color.svg", false, "tencent|hunyuan|tencent-hunyuan")
	add("doubao-color.svg", false, "bytedance|bytedance-seed|doubao")
	add("baidu-color.svg", false, "baidu")
	add("stepfun-color.svg", false, "stepfun|stepfun-ai")
	add("baichuan-color.svg", false, "baichuan|baichuan-inc")
	add("internlm-color.svg", false, "internlm|opencompass|shanghai ai laboratory|shanghai ai lab")
	add("cohere-color.svg", false, "cohere|cohereforai|coherelabs|cohere labs|c4ai")
	add("ibm.svg", true, "ibm|ibm-granite")
	add("tii-color.svg", false, "tii|tiiuae")
	add("xiaomimimo.svg", true, "xiaomi|xiaomimimo")
	add("longcat-color.svg", false, "meituan|meituan-longcat")
	add("ling-color.svg", false, "inclusionai")
	add("yi-color.svg", false, "01-ai|01ai")
	add("anthropic.svg", true, "anthropic")
	add("xai.svg", true, "xai|xai-org|x.ai")
	add("ollama.svg", true, "ollama")
	return m
}

type orgAvatarManifest struct {
	Aliases map[string]string `json:"aliases"`
}

func buildBrandOrgAvatarMap(builtin map[string]brandOrgIconSpec) map[string]*lazyBrandBitmap {
	raw, err := brandIconsFS.ReadFile("brand_icons/org_avatars/manifest.json")
	if err != nil {
		return nil
	}
	var manifest orgAvatarManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil
	}
	out := make(map[string]*lazyBrandBitmap, len(manifest.Aliases))
	for alias, file := range manifest.Aliases {
		key := strings.ToLower(strings.TrimSpace(alias))
		cleanFile := strings.TrimSpace(file)
		if key == "" || cleanFile == "" {
			continue
		}
		if _, hasSVG := builtin[key]; hasSVG {
			continue
		}
		out[key] = brandBitmap(cleanFile)
	}
	return out
}

var (
	// Strict publishing-organization icon lookup: exact normalized org/publisher aliases only,
	// preventing community handles (e.g. LiquidYurii) from substring-matching official org logos.
	brandOrgIconByAlias   = buildBrandOrgIconMap()
	brandOrgAvatarByAlias = buildBrandOrgAvatarMap(brandOrgIconByAlias)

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
	spec, ok := brandOrgIconByAlias[strings.ToLower(clean)]
	if !ok {
		return nil, false, false
	}
	return spec.icon.get(), spec.monochrome, true
}

func resolveBrandOrgAvatar(org string) (*ui.Bitmap, bool) {
	clean := normalizeOrgHint(org)
	if clean == "" {
		return nil, false
	}
	entry, ok := brandOrgAvatarByAlias[strings.ToLower(clean)]
	if !ok {
		return nil, false
	}
	bmp := entry.get()
	return bmp, bmp != nil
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

func renderOrgAvatarBitmap(bmp *ui.Bitmap, size float32) {
	t := design.TokensOf()
	boxSz := max(float32(14), float32(math.Round(float64(size))))
	rad := pick(boxSz <= 18, t.Radius.XS, t.Radius.SM)
	ui.Box().Style(
		style.Width(boxSz), style.Height(boxSz), noShrink,
		style.Radius(rad),
		style.BorderWidth(1),
		style.BorderColor(func() style.Color { return design.TokensOf().Color.BorderSubtle }),
	).Draw(func(p *ui.Painter, r ui.Rect) {
		inner := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: max(float32(0), r.W-2), H: max(float32(0), r.H-2)}
		p.Clip(inner, max(float32(0), rad-1), func() {
			p.Image(bmp, inner, ui.Cover)
		})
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
	if bmp, ok := resolveBrandOrgAvatar(clean); ok {
		renderOrgAvatarBitmap(bmp, size)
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
	if origin.Publisher != "" {
		if bmp, ok := resolveBrandOrgAvatar(origin.Publisher); ok {
			renderOrgAvatarBitmap(bmp, max(size, 14))
			return
		}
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

func resolveCatalogEntryWithExplicitOrg(e core.CatalogEntry, explicitOrg string) modelDisplayIdentity {
	id := resolveCatalogEntryIdentity(e)
	if explicitOrg == "" || strings.EqualFold(id.Org, explicitOrg) {
		return id
	}
	derived := id.Derived
	if derived == nil {
		baseTitle := cmp.Or(strings.TrimSpace(e.ModelTitle), strings.TrimSpace(e.Title))
		if baseTitle != "" && !strings.EqualFold(explicitOrg, strings.TrimSpace(e.ModelPublisher)) {
			derived = &modelBaseOrigin{ModelName: baseTitle, Publisher: strings.TrimSpace(e.ModelPublisher)}
		}
	}
	return modelDisplayIdentity{Org: explicitOrg, Derived: derived}
}

func resolveModelIdentityByText(name, sourceURL string) modelDisplayIdentity {
	if u := strings.TrimSpace(sourceURL); u != "" {
		if e, ok := core.CatalogEntryByURL(u); ok {
			return resolveCatalogEntryIdentity(e)
		}
	}
	trimmed := strings.TrimSpace(name)
	explicitOrg := canonicalOrgDisplayName(cmp.Or(
		extractRepoOwnerFromURL(sourceURL),
		extractRepoOwnerFromURL(trimmed),
		extractRepoOwnerFromSlug(trimmed),
		extractRepoOwnerFromPath(trimmed),
	))
	if trimmed != "" {
		if e, ok := core.CatalogEntryByID(trimmed); ok && e.Kind == core.CatalogModel {
			return resolveCatalogEntryWithExplicitOrg(e, explicitOrg)
		}
		key := normalizeModelCatalogLookupKey(trimmed)
		baseKey := normalizeModelCatalogLookupKey(displayName(trimmed))
		catalog := core.Catalog()
		for _, e := range catalog {
			if catalogEntryMatchesLookupKey(e, key) || (baseKey != "" && baseKey != key && catalogEntryMatchesLookupKey(e, baseKey)) {
				return resolveCatalogEntryWithExplicitOrg(e, explicitOrg)
			}
		}
		// Match by family title only when all catalog variants share a single org (or an explicit org is known).
		var familyMatches []core.CatalogEntry
		for _, e := range catalog {
			if e.Kind == core.CatalogModel && e.ModelTitle != "" && strings.EqualFold(e.ModelTitle, trimmed) {
				familyMatches = append(familyMatches, e)
			}
		}
		if len(familyMatches) > 0 {
			if explicitOrg != "" {
				return resolveCatalogEntryWithExplicitOrg(familyMatches[0], explicitOrg)
			}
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
	return modelDisplayIdentity{Org: explicitOrg}
}

func (s *viewState) modelIdentityForAsset(m core.ModelAsset, catM *core.CatalogEntry) modelDisplayIdentity {
	explicitOrg := canonicalOrgDisplayName(cmp.Or(
		extractRepoOwnerFromURL(m.SourceURL),
		extractRepoOwnerFromSlug(m.Name),
		extractRepoOwnerFromPath(m.Path),
	))
	if m.SourceURL != "" {
		if e, ok := core.CatalogEntryByURL(m.SourceURL); ok {
			return resolveCatalogEntryIdentity(e)
		}
	}
	if catM != nil {
		return resolveCatalogEntryWithExplicitOrg(*catM, explicitOrg)
	}
	if e, ok := s.matchCatalogEntryForModel(m); ok {
		return resolveCatalogEntryWithExplicitOrg(e, explicitOrg)
	}
	if id := resolveModelIdentityByText(cmp.Or(strings.TrimSpace(m.Name), displayName(m.Path)), m.SourceURL); id.Org != "" || id.Derived != nil {
		return id
	}
	return modelDisplayIdentity{Org: explicitOrg}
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
