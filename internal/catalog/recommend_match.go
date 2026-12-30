package catalog

import (
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/engine"
)

var (
	deviceMemoryRe  = regexp.MustCompile(`(?i)\b\d+(?:\.\d+)?\s*(?:gb|gib|tb|tib|mb|mib)\b`)
	deviceFreqRe    = regexp.MustCompile(`(?i)(?:@\s*)?\d+(?:\.\d+)?\s*(?:ghz|mhz)\b`)
	deviceTokenRe   = regexp.MustCompile(`[a-z0-9]+`)
	baseModelSlugRe = regexp.MustCompile(`[^a-z0-9.]+`)

	deviceNoiseTokens = map[string]bool{
		"ram": true, "vram": true, "memory": true, "unified": true, "system": true,
	}
	nvidiaSeriesPrefixes = map[string]bool{
		"rtx": true, "gtx": true, "quadro": true, "tesla": true,
	}
)

func normalizeBaseModelKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	return strings.Trim(baseModelSlugRe.ReplaceAllString(s, "-"), "-.")
}

func resolveIDPrefixGroup(id string, knownIDs map[string]bool) string {
	best := id
	for other := range knownIDs {
		if len(other) < len(best) && strings.HasPrefix(id, other+"-") {
			best = other
		}
	}
	return best
}

func resolveBaseModelGroup(id, baseModel string, knownIDs map[string]bool, baseLookup map[string]string) string {
	if normBase := normalizeBaseModelKey(baseModel); normBase != "" {
		if targetID, ok := baseLookup[normBase]; ok {
			return resolveIDPrefixGroup(targetID, knownIDs)
		}
		return normBase
	}
	return resolveIDPrefixGroup(id, knownIDs)
}

func buildRawBaseModelLookup(models []RawModel) (map[string]bool, map[string]string) {
	allIDs := make(map[string]bool, len(models))
	lookup := make(map[string]string, len(models)*2)
	for _, fam := range models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		allIDs[fam.ID] = true
		if k := normalizeBaseModelKey(fam.ID); k != "" {
			if _, exists := lookup[k]; !exists || strings.TrimSpace(fam.BaseModel) == "" {
				lookup[k] = fam.ID
			}
		}
		if k := normalizeBaseModelKey(fam.Title); k != "" {
			if _, exists := lookup[k]; !exists || strings.TrimSpace(fam.BaseModel) == "" {
				lookup[k] = fam.ID
			}
		}
	}
	return allIDs, lookup
}

func buildRecommendedBaseModelLookup(families []RecommendedModel) (map[string]bool, map[string]string) {
	knownIDs := make(map[string]bool, len(families))
	lookup := make(map[string]string, len(families)*2)
	for _, fam := range families {
		knownIDs[fam.ID] = true
		if k := normalizeBaseModelKey(fam.ID); k != "" {
			if _, exists := lookup[k]; !exists || strings.TrimSpace(fam.BaseModel) == "" {
				lookup[k] = fam.ID
			}
		}
		if k := normalizeBaseModelKey(fam.Title); k != "" {
			if _, exists := lookup[k]; !exists || strings.TrimSpace(fam.BaseModel) == "" {
				lookup[k] = fam.ID
			}
		}
	}
	return knownIDs, lookup
}

func isNVIDIASeriesToken(tok string) bool {
	return nvidiaSeriesPrefixes[tok] || (strings.HasPrefix(tok, "mx") && len(tok) >= 4 && tok[2] >= '0' && tok[2] <= '9')
}

func normalizeDeviceTokens(raw string) []string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return nil
	}
	s = strings.NewReplacer("(r)", " ", "(tm)", " ").Replace(s)
	s = deviceMemoryRe.ReplaceAllString(s, " ")
	s = deviceFreqRe.ReplaceAllString(s, " ")
	rawTokens := deviceTokenRe.FindAllString(s, -1)
	tokens := make([]string, 0, len(rawTokens))
	for _, tok := range rawTokens {
		if !deviceNoiseTokens[tok] {
			tokens = append(tokens, tok)
		}
	}
	for len(tokens) >= 2 {
		switch {
		case tokens[0] == "nvidia" && tokens[1] == "geforce":
			tokens = tokens[2:]
		case (tokens[0] == "nvidia" || tokens[0] == "geforce") && isNVIDIASeriesToken(tokens[1]):
			tokens = tokens[1:]
		case len(tokens) >= 3 && tokens[0] == "amd" && tokens[1] == "radeon" && tokens[2] == "rx":
			tokens = tokens[2:]
		case tokens[0] == "radeon" && tokens[1] == "rx":
			tokens = tokens[1:]
		default:
			goto donePrefix
		}
	}
donePrefix:
	for len(tokens) > 1 {
		last := tokens[len(tokens)-1]
		if last == "gpu" || last == "cpu" || last == "graphics" {
			tokens = tokens[:len(tokens)-1]
			continue
		}
		break
	}
	return tokens
}

func deviceMatchesLabel(device, hardwareLabel string) bool {
	dev := normalizeDeviceTokens(device)
	if len(dev) == 0 || strings.TrimSpace(hardwareLabel) == "" {
		return false
	}
	segments := strings.FieldsFunc(hardwareLabel, func(r rune) bool {
		return r == '+' || r == '·'
	})
	for _, part := range segments {
		seg := normalizeDeviceTokens(part)
		if len(seg) >= len(dev) && slices.Equal(seg[len(seg)-len(dev):], dev) {
			return true
		}
	}
	return false
}

func (v RecommendedVariant) DirectoryQuant() string {
	hw, hasHW := engine.HardwareOf(v.Engine)
	switch quant := strings.ToLower(v.Quantization); {
	case quant == "pytorch_bin":
		return "pytorch_bin"
	case quant == "hf_quant", strings.Contains(quant, "awq"), strings.Contains(quant, "gptq"):
		return "hf_quant"
	case (hasHW && hw.AppleSiliconOnly), v.Publisher == "mlx-community", quant == "mlx":
		return "mlx"
	}
	return ""
}

func DirectoryEngineCompatible(quant, engineName string, metal bool) bool {
	caps, ok := engine.CapabilitiesOf(engineName)
	if !ok || caps.RequiresRuntimeConfig || !engine.SupportsFormat(engineName, engine.ModelFormatDirectory) {
		return false
	}
	hw, _ := engine.HardwareOf(engineName)
	if hw.AppleSiliconOnly {
		return quant != "hf_quant" && quant != "pytorch_bin"
	}
	return quant != "mlx" || (metal && hw.SupportsAppleMetalVenv)
}

func (v RecommendedVariant) hasEvidenceForEngine(engineName, backend string) bool {
	if len(v.measurements) == 0 {
		if !v.Evidence.UsableForRecommendation() {
			return false
		}
		if backend != "" {
			return v.Evidence.matches(engineName, backend)
		}
		return v.Evidence.matchesEngine(engineName)
	}
	for i := range v.measurements {
		ev := &v.measurements[i]
		if !ev.UsableForRecommendation() {
			continue
		}
		if backend != "" && ev.matches(engineName, backend) {
			return true
		}
		if backend == "" && ev.matchesEngine(engineName) {
			return true
		}
	}
	return false
}
