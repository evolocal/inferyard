package pages

import (
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/embedded"
	"inferyard/studio/internal/inferyard"
)

func TestResolveCatalogVariantIdentityUsesPublishingOrgAndDerivedBase(t *testing.T) {
	t.Run("third-party quantization shows packager org and original base model", func(t *testing.T) {
		fam := inferyard.ModelCatalogFamily{ID: "qwen4-35b-a3b", Title: "Qwen4-35B-A3B", Publisher: "Qwen"}
		v := inferyard.ModelCatalogVariant{ID: "model-qwen4-35b-a3b-ud-q4kxl", Publisher: "Unsloth", URL: "https://huggingface.co/unsloth/Qwen4-35B-A3B-GGUF/resolve/main/a.gguf"}
		id := resolveCatalogVariantIdentity(fam, v)
		if id.Org != "Unsloth" {
			t.Fatalf("org = %q, want Unsloth", id.Org)
		}
		if id.Derived == nil || id.Derived.ModelName != "Qwen4-35B-A3B" || id.Derived.Publisher != "Qwen" {
			t.Fatalf("derived = %+v, want Qwen4-35B-A3B / Qwen", id.Derived)
		}
		if svg, _, ok := resolveBrandOrgIcon(id.Org); !ok || svg == nil {
			t.Fatalf("expected Unsloth org SVG to resolve")
		}
	})

	t.Run("first-party official model has no derived origin", func(t *testing.T) {
		fam := inferyard.ModelCatalogFamily{ID: "qwen3-8b", Title: "Qwen3-8B", Publisher: "Qwen"}
		v := inferyard.ModelCatalogVariant{ID: "model-qwen3-8b-q4km", Publisher: "Qwen"}
		id := resolveCatalogVariantIdentity(fam, v)
		if id.Org != "Qwen" || id.Derived != nil {
			t.Fatalf("got org=%q derived=%+v, want Qwen with nil derived", id.Org, id.Derived)
		}
	})

	t.Run("derivative model uses derivative publisher org and explicit base model", func(t *testing.T) {
		fam := inferyard.ModelCatalogFamily{ID: "qwen4-27b-a3b-heretic-reap", Title: "Qwen4-27B-A3B-Heretic-REAP", Publisher: "Yanauto", BaseModel: "Qwen4-35B-A3B"}
		v := inferyard.ModelCatalogVariant{ID: "model-qwen4-27b-a3b-heretic-reap-iq4xs", Publisher: "Yanauto"}
		id := resolveCatalogVariantIdentity(fam, v)
		if id.Org != "Yanauto" {
			t.Fatalf("org = %q, want Yanauto", id.Org)
		}
		if id.Derived == nil || id.Derived.ModelName != "Qwen4-35B-A3B" {
			t.Fatalf("derived = %+v, want Qwen4-35B-A3B", id.Derived)
		}
		if _, _, ok := resolveBrandOrgIcon(id.Org); ok {
			t.Fatalf("unknown org Yanauto must NOT match any base-model brand SVG")
		}
		if got := orgMonogram(id.Org); got != "YA" {
			t.Fatalf("monogram(Yanauto) = %q, want YA", got)
		}
		if svg, _, ok := resolveBaseModelIcon(*id.Derived); !ok || svg == nil {
			t.Fatalf("expected base model Qwen4-35B-A3B to resolve base model SVG")
		}
	})

	t.Run("community collection resolves artifact org and explicit base model", func(t *testing.T) {
		fam := inferyard.ModelCatalogFamily{ID: "qwen4-35b-a3b-uncensored", Title: "Qwen4-35B-A3B-Uncensored", Publisher: "Community", BaseModel: "Qwen4-35B-A3B"}
		v := inferyard.ModelCatalogVariant{ID: "model-qwen4-35b-a3b-uncensored-atomicchat-ad-q4km", Publisher: "AtomicChat"}
		id := resolveCatalogVariantIdentity(fam, v)
		if id.Org != "AtomicChat" || id.Derived == nil || id.Derived.ModelName != "Qwen4-35B-A3B" {
			t.Fatalf("got org=%q derived=%+v", id.Org, id.Derived)
		}
		if got := orgMonogram(id.Org); got != "AC" {
			t.Fatalf("monogram(AtomicChat) = %q, want AC", got)
		}
	})

	t.Run("PrismML Ternary-Bonsai shows PrismML org monogram and Qwen3.8-27B base", func(t *testing.T) {
		fam := inferyard.ModelCatalogFamily{ID: "bonsai-2.5-27b", Title: "Ternary-Bonsai-2.5-27B", Publisher: "PrismML", BaseModel: "Qwen3.8-27B"}
		v := inferyard.ModelCatalogVariant{ID: "model-bonsai-2.5-27b-ptq1", Publisher: "PrismML"}
		id := resolveCatalogVariantIdentity(fam, v)
		if id.Org != "PrismML" || id.Derived == nil || id.Derived.ModelName != "Qwen3.8-27B" {
			t.Fatalf("got org=%q derived=%+v", id.Org, id.Derived)
		}
		if got := orgMonogram(id.Org); got != "PM" {
			t.Fatalf("monogram(PrismML) = %q, want PM", got)
		}
	})

	t.Run("Meta Muse-Glimmer quantized by Unsloth resolves Unsloth org and Meta base icon", func(t *testing.T) {
		fam := inferyard.ModelCatalogFamily{ID: "muse-glimmer-1.5-30b", Title: "Muse-Glimmer-1.5-30B", Publisher: "Meta"}
		v := inferyard.ModelCatalogVariant{ID: "model-muse-glimmer-1.5-30b-ud-q4kxl", Publisher: "Unsloth"}
		id := resolveCatalogVariantIdentity(fam, v)
		if id.Org != "Unsloth" || id.Derived == nil || id.Derived.ModelName != "Muse-Glimmer-1.5-30B" || id.Derived.Publisher != "Meta" {
			t.Fatalf("got org=%q derived=%+v", id.Org, id.Derived)
		}
		if svg, _, ok := resolveBaseModelIcon(*id.Derived); !ok || svg == nil {
			t.Fatalf("expected Muse-Glimmer base model to resolve Meta SVG")
		}
	})

	t.Run("Google org resolves Google SVG while Gemma base resolves Gemma SVG", func(t *testing.T) {
		gSVG, _, gOK := resolveBrandOrgIcon("Google")
		gemmaSVG, _, gemmaOK := resolveBaseModelIcon(modelBaseOrigin{ModelName: "Gemma-4-31B", Publisher: "Google"})
		if !gOK || !gemmaOK || gSVG == nil || gemmaSVG == nil {
			t.Fatalf("expected both Google org SVG and Gemma base SVG to resolve")
		}
		if gSVG == gemmaSVG {
			t.Fatalf("expected Google org SVG to be distinct from Gemma model SVG")
		}
	})
}

func TestOrgIconDoesNotFallbackToBaseModelName(t *testing.T) {
	if _, _, ok := resolveBrandOrgIcon("gemma-4-31b"); ok {
		t.Fatalf("model family name gemma-4-31b must not match an org icon rule")
	}
	if _, _, ok := resolveBrandOrgIcon("banyohavlusu23"); ok {
		t.Fatalf("individual publisher banyohavlusu23 must not match a built-in org SVG")
	}
	if _, _, ok := resolveBaseModelIcon(modelBaseOrigin{ModelName: "Inkling-2-Mini", Publisher: "Thinking Machines Lab"}); ok {
		t.Fatalf("Inkling-2-Mini must not false-match ling-color.svg")
	}
	if got := orgMonogram("Thinking Machines Lab"); got != "TM" {
		t.Fatalf("monogram(Thinking Machines Lab) = %q, want TM", got)
	}
	if got := orgMonogram("ISTA-DASLab"); got != "ID" {
		t.Fatalf("monogram(ISTA-DASLab) = %q, want ID", got)
	}
	if got := extractRepoOwnerFromURL("https://huggingface.co/mlx-community/gemma-4-31b-it-4bit/tree/main"); got != "mlx-community" {
		t.Fatalf("owner = %q, want mlx-community", got)
	}
	if got := extractRepoOwnerFromURL("https://modelscope.cn/models/unsloth/Qwen4-35B-A3B-GGUF/resolve/master/a.gguf"); got != "unsloth" {
		t.Fatalf("owner = %q, want unsloth", got)
	}
}

func TestBundledCatalogModelIdentities(t *testing.T) {
	doc, _, err := catalog.LoadFromFS(embedded.ModelsFS())
	if err != nil || doc == nil {
		t.Fatalf("missing bundled catalog: err=%v", err)
	}
	seen := map[string]catalog.RawModel{}
	for _, m := range doc.Models {
		seen[m.ID] = m
	}
	for id, wantBase := range map[string]string{
		"bonsai-2.5-27b":               "Qwen3.8-27B",
		"glm-5.3-flash-152e":           "GLM-5.3-Flash",
		"qwen4-35b-a3b-uncensored":     "Qwen4-35B-A3B",
		"qwen4-27b-a3b-heretic-reap":   "Qwen4-35B-A3B",
		"qwen4-35b-a3b-fable-5-coding": "Qwen4-35B-A3B",
	} {
		m, ok := seen[id]
		if !ok {
			t.Fatalf("missing model %q in bundled catalog", id)
		}
		if m.BaseModel != wantBase {
			t.Fatalf("model %q base_model = %q, want %q", id, m.BaseModel, wantBase)
		}
	}
	// Verify exact org alias matching rejects community handles containing org substrings.
	for _, handle := range []string{"LiquidYurii", "qwen-fan", "unsloth-mirror", "Qwen4-35B-A3B"} {
		if _, _, ok := resolveBrandOrgIcon(handle); ok {
			t.Fatalf("expected community/model string %q not to match an official org SVG", handle)
		}
	}
	if got := orgMonogram("LiquidYurii"); got != "LY" {
		t.Fatalf("expected LiquidYurii monogram LY, got %q", got)
	}
	// Verify explicit source URL repo owner wins over same-filename catalog entry while keeping derived base model.
	unslothURL := "https://huggingface.co/unsloth/Qwen3-4B-GGUF/resolve/main/Qwen3-4B-Q4_K_M.gguf"
	sameFileID := resolveModelIdentityByText("Qwen3-4B-Q4_K_M.gguf", unslothURL)
	if sameFileID.Org != "Unsloth" {
		t.Fatalf("expected explicit repo owner Unsloth, got %q", sameFileID.Org)
	}
	if sameFileID.Derived == nil || sameFileID.Derived.ModelName != "Qwen3-4B" {
		t.Fatalf("expected derived Qwen3-4B, got %+v", sameFileID.Derived)
	}
	// Verify lowercase "unsloth" publisher / repo owner normalizes to "Unsloth".
	unslothID := resolveModelIdentityFromMeta("Inkling-2-Mini", "Thinking Machines Lab", "unsloth", "", "https://huggingface.co/unsloth/Inkling-2-Mini-GGUF")
	if unslothID.Org != "Unsloth" {
		t.Fatalf("expected canonical org Unsloth, got %q", unslothID.Org)
	}
	if unslothID.Derived == nil || unslothID.Derived.ModelName != "Inkling-2-Mini" {
		t.Fatalf("expected derived Inkling-2-Mini, got %+v", unslothID.Derived)
	}
	// Verify share card resolves publishing org rather than model name.
	if got := scResolveBrandOrg("Qwen4-35B-A3B-Q4_K_M"); got != "ggml-org" {
		t.Fatalf("expected share card brand org ggml-org, got %q", got)
	}
	// Verify new org SVGs parse cleanly.
	for _, org := range []string{"Google", "Unsloth", "lmstudio-community", "mlx-community", "ggml-org", "Meta", "PolyStrata", "Anthropic", "xAI", "LiquidAI"} {
		if svg, _, ok := resolveBrandOrgIcon(org); !ok || svg == nil {
			t.Fatalf("expected org %q to resolve a valid SVG", org)
		}
	}
	// Verify synced static org avatars decode cleanly and unknown handles still fall back to monograms.
	if len(brandOrgAvatarByAlias) == 0 {
		t.Fatalf("expected synced org avatar manifest to register aliases")
	}
	for alias := range brandOrgAvatarByAlias {
		if bmp, ok := resolveBrandOrgAvatar(alias); !ok || bmp == nil {
			t.Fatalf("expected synced org avatar %q to decode a valid bitmap", alias)
		}
	}
	for _, org := range []string{"AtomicChat", "PrismML", "prism-ml", "Yanauto", "ISTA-DASLab", "lethalbeats", "Thinking Machines Lab"} {
		if bmp, ok := resolveBrandOrgAvatar(org); !ok || bmp == nil {
			t.Fatalf("expected %q to resolve a synced org avatar bitmap", org)
		}
	}
	for _, fallback := range []string{"LiquidYurii", "lapadatbogdan", "Recursive Superintelligence"} {
		if _, ok := resolveBrandOrgAvatar(fallback); ok {
			t.Fatalf("expected %q not to match any synced avatar", fallback)
		}
	}
}
