package platforms

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	maxNinferDirectoryBytes uint64 = 16 * 1024 * 1024
	ninferMagicPrefix              = "NINFER\x00"
)

var hfQuantMethods = map[string]bool{
	"awq":                true,
	"awq_marlin":         true,
	"bitsandbytes":       true,
	"compressed-tensors": true,
	"eetq":               true,
	"exl2":               true,
	"fbgemm_fp8":         true,
	"fp8":                true,
	"gptq":               true,
	"gptq_marlin":        true,
	"hqq":                true,
	"marlin":             true,
	"modelopt":           true,
	"quark":              true,
	"smoothquant":        true,
}

func firstNonBlankText(values ...any) string {
	for _, raw := range values {
		if s, ok := raw.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func decodeJSONObjectBytes(raw []byte) (map[string]any, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	m, ok := val.(map[string]any)
	return m, ok && m != nil
}

func decodeJSONValueFile(path string) (any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return val, true
}

func extractConfigSummary(data any) (any, any) {
	m := asMap(data)
	if m == nil {
		return nil, nil
	}
	var arch any
	if mt, ok := m["model_type"].(string); ok && strings.TrimSpace(mt) != "" {
		arch = strings.TrimSpace(mt)
	} else if arches, ok := m["architectures"].([]any); ok && len(arches) > 0 {
		if a0, ok := arches[0].(string); ok && strings.TrimSpace(a0) != "" {
			arch = strings.TrimSpace(a0)
		}
	}
	candidates := []any{m["max_position_embeddings"]}
	if textCfg := asMap(m["text_config"]); textCfg != nil {
		candidates = append(candidates, textCfg["max_position_embeddings"], textCfg["model_max_length"])
	}
	candidates = append(candidates, m["model_max_length"])
	var ctxLen any
	for _, cand := range candidates {
		if n, ok := strictInt(cand); ok && n > 0 {
			ctxLen = n
			break
		}
	}
	return arch, ctxLen
}

func quantMethodOf(section any) string {
	m := asMap(section)
	if m == nil {
		return ""
	}
	qm, ok := m["quant_method"].(string)
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(qm))
}

func isMLXQuantSection(section any) bool {
	m := asMap(section)
	if m == nil || quantMethodOf(m) != "" {
		return false
	}
	_, okBits := strictInt(m["bits"])
	_, okGroup := strictInt(m["group_size"])
	return okBits && okGroup
}

func classifyDirectoryQuant(data any, hasSafetensors, hasPytorchBin, hasQuantizeConfig bool) string {
	if m := asMap(data); m != nil {
		qc, q := m["quantization_config"], m["quantization"]
		if hfQuantMethods[quantMethodOf(qc)] || hfQuantMethods[quantMethodOf(q)] {
			return "hf_quant"
		}
		if hasQuantizeConfig {
			return "hf_quant"
		}
		if hasSafetensors && (isMLXQuantSection(q) || isMLXQuantSection(qc)) {
			return "mlx"
		}
	} else if hasQuantizeConfig {
		return "hf_quant"
	}
	if hasPytorchBin && !hasSafetensors {
		return "pytorch_bin"
	}
	return ""
}

func readDirectoryConfigDetails(
	configPath string,
	hasSafetensors, hasPytorchBin, hasQuantizeConfig bool,
) (any, any, ggufKVArch, string) {
	var data any
	if configPath != "" {
		if decoded, ok := decodeJSONValueFile(configPath); ok {
			data = decoded
		}
	}
	arch, ctxLen := extractConfigSummary(data)
	kvArch := extractConfigKVArch(data)
	quant := classifyDirectoryQuant(data, hasSafetensors, hasPytorchBin, hasQuantizeConfig)
	return arch, ctxLen, kvArch, quant
}

func hasDirectoryChatTemplate(dir, tokenizerConfigPath, chatTemplatePath string) bool {
	var tokObj map[string]any
	if tokenizerConfigPath != "" {
		if decoded, ok := decodeJSONValueFile(tokenizerConfigPath); ok {
			if m := asMap(decoded); m != nil {
				if ct, ok := m["chat_template"].(string); ok && strings.TrimSpace(ct) != "" {
					return true
				}
				tokObj = m
			}
		}
	}
	if chatTemplatePath != "" {
		if raw, err := os.ReadFile(chatTemplatePath); err == nil && utf8.Valid(raw) {
			if strings.TrimSpace(string(raw)) != "" {
				return true
			}
		}
	}
	if tokObj != nil {
		_, ok := ReadCustomTokenizerChatTemplate(dir, tokObj)
		return ok
	}
	return false
}

func modelAssetFromInfo(info map[string]any, stem, fmtName string) map[string]any {
	var fileTypeVal int64
	hasFileType := false
	if ft, ok := strictInt(info["file_type"]); ok && ft >= 0 {
		fileTypeVal = ft
		hasFileType = true
	}
	var out map[string]any
	if asString(info["status"]) == "available" {
		chatOK, _ := info["chat_template_available"].(bool)
		var reason any = "chat_template_unavailable"
		if chatOK {
			reason = nil
		}
		out = map[string]any{
			"path":           info["path"],
			"name":           info["name"],
			"format":         fmtName,
			"size_bytes":     info["size_bytes"],
			"architecture":   info["architecture"],
			"context_length": info["context_length"],
			"available":      chatOK,
			"reason":         reason,
		}
	} else {
		name := info["name"]
		if name == nil || asString(name) == "" {
			name = stem
		}
		reason := asString(info["reason"])
		if reason == "" {
			reason = "invalid_or_unreadable_" + fmtName
		}
		out = map[string]any{
			"path":           info["path"],
			"name":           name,
			"format":         fmtName,
			"size_bytes":     info["size_bytes"],
			"architecture":   info["architecture"],
			"context_length": info["context_length"],
			"available":      false,
			"reason":         reason,
		}
	}
	if hasFileType {
		out["file_type"] = fileTypeVal
	}
	copyKVArchFields(out, info)
	return out
}

func truthyStringField(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		s := string(x)
		if s == "" || s == "0" {
			return ""
		}
		return s
	default:
		return ""
	}
}

// InspectNinferFile inspects one .ninfer v2/v3 container header without loading weight payloads,
// matching platforms/ninfer_metadata.py:inspect_ninfer_file.
func InspectNinferFile(path, fallbackName string) map[string]any {
	resolved := safeResolveText(path)
	fail := func() map[string]any {
		return map[string]any{
			"path":   resolved,
			"status": "unavailable",
			"reason": "invalid_or_unreadable_ninfer",
		}
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return fail()
	}
	f, err := os.Open(path)
	if err != nil {
		return fail()
	}
	defer f.Close()

	var hdrBuf [32]byte
	n, err := io.ReadFull(f, hdrBuf[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return fail()
	}
	header := hdrBuf[:n]
	if len(header) < 16 || string(header[:7]) != ninferMagicPrefix || (header[7] != 2 && header[7] != 3) {
		return fail()
	}
	version := header[7]
	headerSize := int64(16)
	if version == 3 {
		headerSize = 32
	}
	if int64(len(header)) < headerSize {
		return fail()
	}
	length := binary.LittleEndian.Uint64(header[8:16])
	if length == 0 || length > maxNinferDirectoryBytes || st.Size() < headerSize || uint64(st.Size()-headerSize) < length {
		return fail()
	}
	if _, err := f.Seek(headerSize, io.SeekStart); err != nil {
		return fail()
	}
	rawDir := make([]byte, length)
	if _, err := io.ReadFull(f, rawDir); err != nil {
		return fail()
	}
	directory, ok := decodeJSONObjectBytes(rawDir)
	if !ok {
		return fail()
	}

	components := asMap(directory["components"])
	hasMTP := false
	var textCfg any
	if components != nil {
		_, hasMTP = components["mtp"]
		if textComp := asMap(components["text"]); textComp != nil {
			textCfg = textComp["config"]
		}
	}
	arch, ctxLen := extractConfigSummary(textCfg)
	identity := asMap(directory["identity"])
	meta := asMap(directory["metadata"])
	if arch == nil {
		if a := firstNonBlankText(identity["architecture"], identity["model_type"], meta["architecture"]); a != "" {
			arch = a
		}
	}
	var name any
	if nm := firstNonBlankText(meta["name"], meta["model_id"], identity["model_id"], fallbackName, pathStem(path)); nm != "" {
		name = nm
	}
	chatOK := false
	if ct, ok := directory["chat_template"].(string); ok && strings.TrimSpace(ct) != "" {
		chatOK = true
	}
	if objects, ok := directory["objects"].([]any); ok {
		for _, rawObj := range objects {
			obj := asMap(rawObj)
			if obj == nil {
				continue
			}
			key := truthyStringField(obj["name"])
			if key == "" {
				key = truthyStringField(obj["id"])
			}
			lowKey := strings.ToLower(key)
			if strings.HasPrefix(lowKey, "mtp.") || strings.HasPrefix(lowKey, "mtp/") || strings.HasPrefix(lowKey, "component/mtp") {
				hasMTP = true
			}
			if obj["kind"] == "resource" {
				if b, ok := strictInt(obj["bytes"]); ok && b > 0 &&
					(strings.HasSuffix(lowKey, "chat_template.jinja") || strings.HasSuffix(lowKey, "tokenizer_config.json")) {
					chatOK = true
				}
			}
		}
	}
	out := map[string]any{
		"path":                    resolved,
		"name":                    name,
		"version":                 int(version),
		"size_bytes":              st.Size(),
		"architecture":            arch,
		"context_length":          ctxLen,
		"has_mtp":                 hasMTP,
		"status":                  "available",
		"chat_template_available": chatOK,
	}
	applyKVArchFields(out, extractConfigKVArch(textCfg))
	return out
}

// NinferAssetFromInfo converts InspectNinferFile output to an asset-scan.v1 model record.
func NinferAssetFromInfo(info map[string]any, stem string) map[string]any {
	return modelAssetFromInfo(info, stem, "ninfer")
}
