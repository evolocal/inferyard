package adapters

import (
	"strings"
	"testing"

	"inferyard/internal/evidence"
	"pgregory.net/rapid"
)

func TestPropPrismTemplateSourceNormalization(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tokenGen := rapid.SampledFrom([]string{
			"{{ messages }}",
			" ",
			"\t",
			"line",
			"中文",
			"\n",
			"\r",
			"\r\n",
		})
		parts := rapid.SliceOfN(tokenGen, 0, 12).Draw(t, "parts")
		trailing := rapid.SampledFrom([]string{
			"", "\n", "\r\n", "\r", "\n\n", "\r\n\r\n", "\r\r", "\n\n\n", " \t ",
		}).Draw(t, "trailing")
		src := strings.Join(parts, "") + trailing

		got := prismTemplateSource(src)

		if strings.ContainsRune(got, '\r') {
			t.Fatalf("prismTemplateSource(%q) still contains CR: %q", src, got)
		}

		expected := strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
		if strings.HasSuffix(src, "\n") && len(expected) > 0 {
			expected = expected[:len(expected)-1]
		}
		if got != expected {
			t.Fatalf("prismTemplateSource(%q) = %q, want %q", src, got, expected)
		}

		if strings.HasSuffix(src, "\r") && !strings.HasSuffix(got, "\n") {
			t.Fatalf("prismTemplateSource(%q) stripped trailing converted CR: %q", src, got)
		}
		if strings.HasSuffix(src, "\n\n") || strings.HasSuffix(src, "\r\n\r\n") {
			if !strings.HasSuffix(got, "\n") {
				t.Fatalf("prismTemplateSource(%q) stripped more than one trailing LF: %q", src, got)
			}
		}
	})
}

func TestPropMatchesTemplatePrismContract(t *testing.T) {
	otherBuildGen := rapid.SampledFrom([]string{
		"b11146-7fe450e19",
		"b12000-upstream",
		"llama-cpp-other",
	})
	rapid.Check(t, func(t *rapid.T) {
		bodyParts := rapid.SliceOfN(rapid.SampledFrom([]string{
			"{{ messages }}", "a", " ", "\t", "\n", "\r", "\r\n", "模板",
		}), 1, 10).Draw(t, "bodyParts")
		src := strings.Join(bodyParts, "")
		normSrc := prismTemplateSource(src)
		srcSHA := evidence.SHA256Bytes([]byte(src))

		useBinding := rapid.IntRange(0, 3).Draw(t, "useBinding") != 0
		buildMode := rapid.SampledFrom([]string{"prism", "prism", "other", "other", "empty", "missing"}).Draw(t, "buildMode")
		shaMatches := rapid.IntRange(0, 3).Draw(t, "shaMatches") != 0
		svcMode := rapid.SampledFrom([]string{"normalized", "normalized", "raw", "raw", "mutated", "non_string"}).Draw(t, "svcMode")

		modelSHA := srcSHA
		if !shaMatches {
			modelSHA = evidence.SHA256Bytes([]byte(src + "x"))
		}
		model := map[string]any{"template_sha256": modelSHA}

		props := map[string]any{}
		switch buildMode {
		case "prism":
			props["build_info"] = PrismBuild
		case "other":
			props["build_info"] = otherBuildGen.Draw(t, "otherBuild")
		case "empty":
			props["build_info"] = ""
		}

		var serviceTpl string
		serviceTplValid := true
		switch svcMode {
		case "normalized":
			serviceTpl = normSrc
			props["chat_template"] = serviceTpl
		case "raw":
			serviceTpl = src
			props["chat_template"] = serviceTpl
		case "mutated":
			serviceTpl = normSrc + "!"
			props["chat_template"] = serviceTpl
		case "non_string":
			serviceTplValid = false
			props["chat_template"] = 123
		}

		var binding map[string]any
		bindingWellFormed := false
		if useBinding {
			bindingVariant := "valid"
			if rapid.IntRange(0, 2).Draw(t, "bindingInvalid") == 0 {
				bindingVariant = rapid.SampledFrom([]string{
					"extra_key", "missing_profile", "missing_source", "wrong_profile", "non_string_source",
				}).Draw(t, "bindingVariant")
			}
			switch bindingVariant {
			case "valid":
				binding = map[string]any{"profile": PrismTemplateProfile, "source": src}
				bindingWellFormed = true
			case "extra_key":
				extraKey := rapid.StringMatching(`[a-z]{3,8}`).Filter(func(k string) bool {
					return k != "profile" && k != "source"
				}).Draw(t, "extraKey")
				binding = map[string]any{"profile": PrismTemplateProfile, "source": src, extraKey: "extra"}
			case "missing_profile":
				binding = map[string]any{"source": src}
			case "missing_source":
				binding = map[string]any{"profile": PrismTemplateProfile}
			case "wrong_profile":
				binding = map[string]any{"profile": PrismTemplateProfile + ".alt", "source": src}
			case "non_string_source":
				binding = map[string]any{"profile": PrismTemplateProfile, "source": 42}
			}
		}

		got := MatchesTemplate(model, props, binding)

		want := false
		if serviceTplValid {
			if !useBinding {
				want = evidence.SHA256Bytes([]byte(serviceTpl)) == modelSHA
			} else {
				buildInfo, bOK := props["build_info"].(string)
				if bindingWellFormed && bOK && buildInfo != "" && shaMatches {
					want = (normSrc == serviceTpl) || (buildInfo != PrismBuild && src == serviceTpl)
				}
			}
		}

		if got != want {
			t.Fatalf(
				"MatchesTemplate mismatch: got=%v want=%v (useBinding=%v buildMode=%s shaMatches=%v svcMode=%s src=%q norm=%q)",
				got, want, useBinding, buildMode, shaMatches, svcMode, src, normSrc,
			)
		}

		if useBinding && bindingWellFormed && buildMode == "prism" && shaMatches && svcMode == "raw" && src != normSrc {
			if got {
				t.Fatalf("PrismBuild accepted unnormalized raw template %q (norm %q)", src, normSrc)
			}
		}
	})
}
