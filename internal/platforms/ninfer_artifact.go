package platforms

import (
	"encoding/binary"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const maxNinferTemplateBytes int64 = 4 << 20

func openNinferContainer(path string) (byte, map[string]any, int64, int64, *os.File, bool) {
	st, ok := isRegFile(path)
	if !ok {
		return 0, nil, 0, 0, nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, 0, 0, nil, false
	}
	fail := func() (byte, map[string]any, int64, int64, *os.File, bool) {
		_ = f.Close()
		return 0, nil, 0, 0, nil, false
	}
	var hdr [32]byte
	n, err := io.ReadFull(f, hdr[:])
	h := hdr[:n]
	if (err != nil && err != io.EOF && err != io.ErrUnexpectedEOF) || len(h) < 16 ||
		string(h[:7]) != ninferMagicPrefix || (h[7] != 2 && h[7] != 3) {
		return fail()
	}
	version := h[7]
	headerSize := int64(16)
	if version == 3 {
		headerSize = 32
	}
	if int64(len(h)) < headerSize {
		return fail()
	}
	length := binary.LittleEndian.Uint64(h[8:16])
	if length == 0 || length > maxNinferDirectoryBytes || st.Size() < headerSize || uint64(st.Size()-headerSize) < length {
		return fail()
	}
	rawDir := make([]byte, length)
	if _, err := f.Seek(headerSize, io.SeekStart); err != nil {
		return fail()
	}
	if _, err := io.ReadFull(f, rawDir); err != nil {
		return fail()
	}
	dir, ok := decodeJSONObjectBytes(rawDir)
	if !ok {
		return fail()
	}
	payloadStart := headerSize + int64(length)
	if version == 3 {
		payloadStart = (payloadStart + 4095) / 4096 * 4096
	}
	return version, dir, payloadStart, st.Size(), f, true
}

func ninferChatTemplateResourceID(dir map[string]any) string {
	text := asMap(asMap(dir["components"])["text"])
	res := asMap(text["resources"])
	for _, key := range []string{"chat_template.jinja", "tokenizer_config.json"} {
		if id := strings.TrimSpace(asString(res[key])); id != "" {
			return id
		}
	}
	return ""
}

func ninferChatTemplateResourceKey(dir map[string]any, resourceID string) string {
	if resourceID == "" {
		return ""
	}
	text := asMap(asMap(dir["components"])["text"])
	res := asMap(text["resources"])
	for _, key := range []string{"chat_template.jinja", "tokenizer_config.json"} {
		if strings.TrimSpace(asString(res[key])) == resourceID {
			return key
		}
	}
	return ""
}

func ninferFindChatTemplateObject(dir map[string]any, resourceID string) map[string]any {
	for _, rawObj := range asMapSlice(dir["objects"]) {
		obj := asMap(rawObj)
		if obj == nil || asString(obj["kind"]) != "resource" {
			continue
		}
		id := strings.TrimSpace(firstNonBlankText(asString(obj["id"]), asString(obj["name"])))
		low := strings.ToLower(id)
		if (resourceID != "" && id == resourceID) || strings.HasSuffix(low, "chat_template.jinja") ||
			strings.HasSuffix(low, "tokenizer_config.json") || strings.HasSuffix(low, ".chat_template") ||
			strings.HasSuffix(low, "/chat_template") || low == "chat_template" {
			return obj
		}
	}
	return nil
}

func ninferChatTemplateAvailable(dir map[string]any) bool {
	if strings.TrimSpace(asString(dir["chat_template"])) != "" {
		return true
	}
	resourceID := ninferChatTemplateResourceID(dir)
	if resourceID != "" {
		if obj := ninferFindChatTemplateObject(dir, resourceID); obj != nil {
			if b, ok := strictInt(obj["bytes"]); ok && b > 0 {
				return true
			}
		}
	}
	for _, rawObj := range asMapSlice(dir["objects"]) {
		obj := asMap(rawObj)
		if obj == nil || asString(obj["kind"]) != "resource" {
			continue
		}
		low := strings.ToLower(firstNonBlankText(asString(obj["id"]), asString(obj["name"])))
		if b, ok := strictInt(obj["bytes"]); ok && b > 0 &&
			(strings.HasSuffix(low, "chat_template.jinja") || strings.HasSuffix(low, "tokenizer_config.json")) {
			return true
		}
	}
	return false
}

// ReadNinferChatTemplate extracts the embedded chat template from a .ninfer v2/v3 container.
func ReadNinferChatTemplate(path string) ([]byte, bool) {
	version, dir, payloadStart, fileSize, f, ok := openNinferContainer(path)
	if !ok {
		return nil, false
	}
	defer f.Close()
	if tpl := asString(dir["chat_template"]); strings.TrimSpace(tpl) != "" && utf8.ValidString(tpl) {
		return []byte(tpl), true
	}
	if version != 3 {
		return nil, false
	}
	resourceID := ninferChatTemplateResourceID(dir)
	obj := ninferFindChatTemplateObject(dir, resourceID)
	if obj == nil {
		return nil, false
	}
	if enc := asString(obj["encoding"]); enc != "" && enc != "raw_bytes_v1" {
		return nil, false
	}
	offset, okOff := strictInt(obj["offset"])
	size, okSize := strictInt(obj["bytes"])
	if !okOff || !okSize || offset < 0 || size <= 0 || size > maxNinferTemplateBytes || offset > fileSize-payloadStart-size {
		return nil, false
	}
	buf := make([]byte, size)
	if _, err := f.ReadAt(buf, payloadStart+offset); err != nil {
		return nil, false
	}
	objID := firstNonBlankText(asString(obj["id"]), asString(obj["name"]))
	if strings.HasSuffix(strings.ToLower(objID), "tokenizer_config.json") || ninferChatTemplateResourceKey(dir, resourceID) == "tokenizer_config.json" {
		cfg, okCfg := decodeJSONObjectBytes(buf)
		if !okCfg {
			return nil, false
		}
		tpl := asString(cfg["chat_template"])
		if strings.TrimSpace(tpl) == "" || !utf8.ValidString(tpl) {
			return nil, false
		}
		buf = []byte(tpl)
	}
	if !utf8.Valid(buf) || strings.TrimSpace(string(buf)) == "" {
		return nil, false
	}
	return buf, true
}
