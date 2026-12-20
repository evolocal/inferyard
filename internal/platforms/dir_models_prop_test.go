package platforms

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Bug ID: INF-CORE-af30823b-02
// Property: directory_model_context_length_precedence_parity
func TestPropDirectoryModelContextLengthPrecedence(t *testing.T) {
	drawVal := func(rt *rapid.T, label string) (any, int64, bool) {
		kind := rapid.SampledFrom([]string{"absent", "nil", "zero", "neg", "str", "bool", "pos"}).Draw(rt, label)
		switch kind {
		case "absent":
			return nil, 0, false
		case "nil":
			return nil, 0, true
		case "zero":
			return int64(0), 0, true
		case "neg":
			return -rapid.Int64Range(1, 1024).Draw(rt, label+"_neg"), 0, true
		case "str":
			return "8192", 0, true
		case "bool":
			return true, 0, true
		default:
			v := rapid.Int64Range(1, 262144).Draw(rt, label+"_pos")
			return v, v, true
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		cfg := map[string]any{}
		tc := map[string]any{}

		v1, p1, set1 := drawVal(rt, "mpe")
		v2, p2, set2 := drawVal(rt, "tc_mpe")
		v3, p3, set3 := drawVal(rt, "tc_mml")
		v4, p4, set4 := drawVal(rt, "mml")
		if set1 {
			cfg["max_position_embeddings"] = v1
		}
		if set2 {
			tc["max_position_embeddings"] = v2
		}
		if set3 {
			tc["model_max_length"] = v3
		}
		if len(tc) > 0 {
			cfg["text_config"] = tc
		}
		if set4 {
			cfg["model_max_length"] = v4
		}

		var want any
		for _, cand := range []int64{p1, p2, p3, p4} {
			if cand > 0 {
				want = cand
				break
			}
		}

		_, gotCtx := extractConfigSummary(cfg)
		if gotCtx != want {
			rt.Fatalf("extractConfigSummary(%+v) ctx=%v (%T), want %v (%T)", cfg, gotCtx, gotCtx, want, want)
		}
	})
}

// Bug ID: INF-CORE-b0a958a5-01
// Property: directory_chat_template_and_multimodal_asset_classification
func TestPropDirectoryChatTemplateClassification(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		dir := filepath.Join(baseTmp, "tpl_"+strconv.Itoa(seq))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		tokKind := rapid.SampledFrom([]string{"missing", "blank", "nonempty", "custom_valid", "custom_invalid"}).Draw(rt, "tokKind")
		jinjaKind := rapid.SampledFrom([]string{"missing", "whitespace", "nonempty"}).Draw(rt, "jinjaKind")

		tokPath := ""
		hasTokTemplate := false
		hasValidCustom := false
		switch tokKind {
		case "blank":
			tokPath = filepath.Join(dir, "tokenizer_config.json")
			_ = os.WriteFile(tokPath, []byte(`{"chat_template":"   \n\t "}`), 0o644)
		case "nonempty":
			tokPath = filepath.Join(dir, "tokenizer_config.json")
			_ = os.WriteFile(tokPath, []byte(`{"chat_template":"{{ messages }}"}`), 0o644)
			hasTokTemplate = true
		case "custom_valid":
			tokPath = filepath.Join(dir, "tokenizer_config.json")
			_ = os.WriteFile(tokPath, []byte(`{"auto_map":{"AutoTokenizer":"my_tok.MyTok"}}`), 0o644)
			_ = os.WriteFile(filepath.Join(dir, "my_tok.py"), []byte("class MyTok:\n    def apply_chat_template(self, msgs):\n        return ''\n"), 0o644)
			hasValidCustom = true
		case "custom_invalid":
			tokPath = filepath.Join(dir, "tokenizer_config.json")
			_ = os.WriteFile(tokPath, []byte(`{"auto_map":{"AutoTokenizer":"missing_mod.MyTok"}}`), 0o644)
		}

		jinjaPath := ""
		hasJinja := false
		switch jinjaKind {
		case "whitespace":
			jinjaPath = filepath.Join(dir, "chat_template.jinja")
			_ = os.WriteFile(jinjaPath, []byte("  \n\t  "), 0o644)
		case "nonempty":
			jinjaPath = filepath.Join(dir, "chat_template.jinja")
			_ = os.WriteFile(jinjaPath, []byte("{% for m in messages %}{{ m.content }}{% endfor %}"), 0o644)
			hasJinja = true
		}

		got := hasDirectoryChatTemplate(dir, tokPath, jinjaPath)
		want := hasTokTemplate || hasJinja || hasValidCustom
		if got != want {
			rt.Fatalf("hasDirectoryChatTemplate(tok=%s, jinja=%s) = %v, want %v", tokKind, jinjaKind, got, want)
		}
	})
}

// Bug ID: INF-CORE-d4faa57c-01
// Property: custom_tokenizer_auto_map_trust_boundary_and_determinism
func TestPropCustomTokenizerAutoMapTrustBoundaryAndDeterminism(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	t.Run("spec_parsing_and_slice_preference", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			mod := rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_]{0,8}`).Draw(rt, "mod")
			cls := rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_]{0,8}`).Draw(rt, "cls")
			validSpec := mod + "." + cls

			gotMod, gotCls, ok := parseLocalAutoMapSpec(validSpec)
			if !ok || gotMod != mod || gotCls != cls {
				rt.Fatalf("parseLocalAutoMapSpec(%q) = (%q,%q,%v), want (%q,%q,true)", validSpec, gotMod, gotCls, ok, mod, cls)
			}

			// Reject cross-repo, multi-dot, traversal, and invalid identifiers.
			badSpec := rapid.SampledFrom([]string{
				"org/repo--" + validSpec,
				mod + "--" + cls,
				mod + "." + cls + ".Extra",
				"../" + validSpec,
				"1bad." + cls,
				mod + ".1bad",
				mod,
				"",
				".OnlyClass",
				mod + ".",
			}).Draw(rt, "badSpec")
			if _, _, okBad := parseLocalAutoMapSpec(badSpec); okBad {
				rt.Fatalf("parseLocalAutoMapSpec(%q) accepted invalid spec", badSpec)
			}

			// parseAutoTokenizerSlice prefers index 1 (fast) over index 0 (slow) on 2-tuples.
			mod2 := rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_]{0,8}`).Draw(rt, "mod2")
			cls2 := rapid.StringMatching(`[A-Za-z_][A-Za-z0-9_]{0,8}`).Draw(rt, "cls2")
			fastSpec := mod2 + "." + cls2
			specs, sOK := parseAutoTokenizerSlice([]any{validSpec, fastSpec})
			if !sOK || len(specs) != 2 || specs[0] != fastSpec || specs[1] != validSpec {
				rt.Fatalf("parseAutoTokenizerSlice([%q, %q]) = (%v, %v), want [%q, %q]",
					validSpec, fastSpec, specs, sOK, fastSpec, validSpec)
			}
		})
	})

	t.Run("local_module_graph_trust_boundary_and_determinism", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			seq++
			caseDir := filepath.Join(baseTmp, "ct_"+strconv.Itoa(seq))
			modelDir := filepath.Join(caseDir, "model")
			outsideDir := filepath.Join(caseDir, "outside")
			if err := os.MkdirAll(modelDir, 0o755); err != nil {
				rt.Fatalf("mkdir model: %v", err)
			}
			if err := os.MkdirAll(outsideDir, 0o755); err != nil {
				rt.Fatalf("mkdir outside: %v", err)
			}

			mode := rapid.SampledFrom([]string{
				"valid_graph",
				"missing_def",
				"missing_import",
				"non_utf8",
				"too_many_modules",
				"symlink_escape_py",
				"symlink_escape_tokcfg",
			}).Draw(rt, "mode")

			tokCfg := map[string]any{
				"auto_map": map[string]any{"AutoTokenizer": "entry_tok.EntryTok"},
			}
			tokCfgBytes, _ := json.Marshal(tokCfg)

			if mode == "symlink_escape_tokcfg" && runtime.GOOS != "windows" {
				extCfg := filepath.Join(outsideDir, "tokenizer_config.json")
				_ = os.WriteFile(extCfg, tokCfgBytes, 0o644)
				_ = os.Symlink(extCfg, filepath.Join(modelDir, "tokenizer_config.json"))
				_ = os.WriteFile(filepath.Join(modelDir, "entry_tok.py"),
					[]byte("class EntryTok:\n    def apply_chat_template(self, m):\n        return ''\n"), 0o644)
				if _, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg); ok {
					rt.Fatalf("accepted symlink-escaping tokenizer_config.json")
				}
				return
			}

			_ = os.WriteFile(filepath.Join(modelDir, "tokenizer_config.json"), tokCfgBytes, 0o644)

			switch mode {
			case "valid_graph":
				depCount := rapid.IntRange(0, 6).Draw(rt, "depCount")
				addCycle := rapid.Bool().Draw(rt, "addCycle")
				var entryBuf strings.Builder
				for i := 0; i < depCount; i++ {
					if i%2 == 0 {
						fmt.Fprintf(&entryBuf, "from .dep_%d import helper_%d\n", i, i)
					} else {
						fmt.Fprintf(&entryBuf, "from . import dep_%d\n", i)
					}
					var depSrc strings.Builder
					if addCycle && i == depCount-1 {
						depSrc.WriteString("from .entry_tok import EntryTok\n")
					}
					fmt.Fprintf(&depSrc, "def helper_%d():\n    return %d\n", i, i)
					_ = os.WriteFile(filepath.Join(modelDir, fmt.Sprintf("dep_%d.py", i)), []byte(depSrc.String()), 0o644)
				}
				entryBuf.WriteString("class EntryTok:\n    def apply_chat_template(self, msgs):\n        return 'ok'\n")
				entryBytes := []byte(entryBuf.String())
				_ = os.WriteFile(filepath.Join(modelDir, "entry_tok.py"), entryBytes, 0o644)

				// localRelativeImports extracts every dep_i.
				gotImps := localRelativeImports(entryBytes)
				if len(gotImps) != depCount {
					rt.Fatalf("localRelativeImports got %v (len %d), want %d deps", gotImps, len(gotImps), depCount)
				}

				// Deterministic across repeated calls and includes every reachable module.
				out1, ok1 := ReadCustomTokenizerChatTemplate(modelDir, tokCfg)
				out2, ok2 := ReadCustomTokenizerChatTemplate(modelDir, tokCfg)
				if !ok1 || !ok2 {
					rt.Fatalf("valid_graph (deps=%d cycle=%v) rejected", depCount, addCycle)
				}
				if !bytes.Equal(out1, out2) {
					rt.Fatalf("freezeCustomTokenizerTemplate non-deterministic")
				}
				for i := 0; i < depCount; i++ {
					marker := fmt.Sprintf("# file: dep_%d.py\n", i)
					if !bytes.Contains(out1, []byte(marker)) {
						rt.Fatalf("frozen output missing reachable import %q", marker)
					}
				}

			case "missing_def":
				_ = os.WriteFile(filepath.Join(modelDir, "entry_tok.py"), []byte("class EntryTok:\n    pass\n"), 0o644)
				if _, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg); ok {
					rt.Fatalf("accepted module lacking def apply_chat_template(")
				}

			case "missing_import":
				_ = os.WriteFile(filepath.Join(modelDir, "entry_tok.py"),
					[]byte("from .nonexistent_helper import x\nclass EntryTok:\n    def apply_chat_template(self, m):\n        return ''\n"), 0o644)
				if _, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg); ok {
					rt.Fatalf("accepted module with missing relative import")
				}

			case "non_utf8":
				_ = os.WriteFile(filepath.Join(modelDir, "entry_tok.py"),
					append([]byte("def apply_chat_template(self, m):\n    pass\n"), 0xff, 0xfe), 0o644)
				if _, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg); ok {
					rt.Fatalf("accepted non-UTF-8 tokenizer module")
				}

			case "too_many_modules":
				// 1 entry + 16 deps = 17 > maxCustomTokenizerModules (16).
				var b strings.Builder
				for i := 0; i < maxCustomTokenizerModules; i++ {
					fmt.Fprintf(&b, "from .m_%d import f\n", i)
					_ = os.WriteFile(filepath.Join(modelDir, fmt.Sprintf("m_%d.py", i)), []byte("f = 1\n"), 0o644)
				}
				b.WriteString("def apply_chat_template(self, m):\n    return ''\n")
				_ = os.WriteFile(filepath.Join(modelDir, "entry_tok.py"), []byte(b.String()), 0o644)
				if _, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg); ok {
					rt.Fatalf("accepted module graph exceeding maxCustomTokenizerModules (%d)", maxCustomTokenizerModules)
				}

			case "symlink_escape_py":
				if runtime.GOOS == "windows" {
					return
				}
				extPy := filepath.Join(outsideDir, "evil.py")
				_ = os.WriteFile(extPy, []byte("def apply_chat_template(self, m):\n    return ''\n"), 0o644)
				_ = os.Symlink(extPy, filepath.Join(modelDir, "entry_tok.py"))
				if _, ok := ReadCustomTokenizerChatTemplate(modelDir, tokCfg); ok {
					rt.Fatalf("accepted symlink-escaping entry_tok.py")
				}
			}
		})
	})
}
