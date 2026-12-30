package platforms

import (
	"slices"
	"strings"
	"unicode/utf8"
)

func ninferTextResources(dir map[string]any) map[string]any {
	return asMap(asMap(asMap(dir["components"])["text"])["resources"])
}

func ninferJinjaResource(dir map[string]any) (id, key string) {
	res := ninferTextResources(dir)
	if id = strings.TrimSpace(asString(res["chat_template.jinja"])); id != "" {
		return id, "chat_template.jinja"
	}
	keys := make([]string, 0, len(res))
	for key, raw := range res {
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(key)), ".jinja") && strings.TrimSpace(asString(raw)) != "" {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	if len(keys) > 0 {
		return strings.TrimSpace(asString(res[keys[0]])), keys[0]
	}
	return "", ""
}

func ninferFindResourceObjectByID(dir map[string]any, id string) map[string]any {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	for _, rawObj := range asMapSlice(dir["objects"]) {
		obj := asMap(rawObj)
		if obj == nil || asString(obj["kind"]) != "resource" {
			continue
		}
		if strings.TrimSpace(asString(obj["id"])) == id || strings.TrimSpace(asString(obj["name"])) == id {
			return obj
		}
	}
	return nil
}

func ninferSelectChatTemplateObject(dir map[string]any) (map[string]any, bool) {
	if id, _ := ninferJinjaResource(dir); id != "" {
		if obj := ninferFindResourceObjectByID(dir, id); obj != nil {
			return obj, false
		}
	}
	if id := strings.TrimSpace(asString(ninferTextResources(dir)["tokenizer_config.json"])); id != "" {
		if obj := ninferFindResourceObjectByID(dir, id); obj != nil {
			return obj, true
		}
	}
	var tokenizerObj map[string]any
	for _, rawObj := range asMapSlice(dir["objects"]) {
		obj := asMap(rawObj)
		if obj == nil || asString(obj["kind"]) != "resource" {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(firstNonBlankText(asString(obj["id"]), asString(obj["name"]))))
		if strings.HasSuffix(id, "chat_template.jinja") || strings.HasSuffix(id, ".jinja") ||
			strings.HasSuffix(id, ".chat_template") || strings.HasSuffix(id, "/chat_template") || id == "chat_template" {
			return obj, false
		}
		if tokenizerObj == nil && strings.HasSuffix(id, "tokenizer_config.json") {
			tokenizerObj = obj
		}
	}
	return tokenizerObj, tokenizerObj != nil
}

func ninferChatTemplateAvailable(dir map[string]any) bool {
	if strings.TrimSpace(asString(dir["chat_template"])) != "" {
		return true
	}
	obj, _ := ninferSelectChatTemplateObject(dir)
	if obj == nil {
		return false
	}
	b, ok := strictInt(obj["bytes"])
	return ok && b > 0
}

func readNinferChatTemplate(container *ninferContainer) ([]byte, bool) {
	if tpl := asString(container.dir["chat_template"]); strings.TrimSpace(tpl) != "" && utf8.ValidString(tpl) {
		return []byte(tpl), true
	}
	if container.version != 3 && container.version != 4 {
		return nil, false
	}
	obj, tokenizer := ninferSelectChatTemplateObject(container.dir)
	if obj == nil {
		return nil, false
	}
	if enc := asString(obj["encoding"]); enc != "" && enc != "raw_bytes_v1" {
		return nil, false
	}
	offset, okOff := strictInt(obj["offset"])
	size, okSize := strictInt(obj["bytes"])
	if !okOff || !okSize || offset < 0 || size <= 0 || size > maxNinferTemplateBytes {
		return nil, false
	}
	buf, ok := container.readLogical(uint64(offset), uint64(size))
	if !ok {
		return nil, false
	}
	objID := firstNonBlankText(asString(obj["id"]), asString(obj["name"]))
	if tokenizer || strings.HasSuffix(strings.ToLower(objID), "tokenizer_config.json") {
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

func ReadNinferChatTemplate(path string) ([]byte, bool) {
	container, ok := openNinferContainer(path)
	if !ok {
		return nil, false
	}
	defer container.file.Close()
	return readNinferChatTemplate(container)
}

func InspectNinferFile(path, fallbackName string) map[string]any {
	resolved := safeResolveText(path)
	container, ok := openNinferContainer(path)
	if !ok {
		return map[string]any{"path": resolved, "status": "unavailable", "reason": "invalid_or_unreadable_ninfer"}
	}
	defer container.file.Close()
	dir := container.dir
	comps, identity, meta := asMap(dir["components"]), asMap(dir["identity"]), asMap(dir["metadata"])
	_, hasMTP := comps["mtp"]
	textCfg := asMap(comps["text"])["config"]
	arch, ctxLen := extractConfigSummary(textCfg)
	if arch == nil {
		arch = nonEmptyAny(firstNonBlankText(identity["architecture"], identity["model_type"], meta["architecture"]))
	}
	for _, rawObj := range asMapSlice(dir["objects"]) {
		low := strings.ToLower(firstNonBlankText(truthyStringField(rawObj["name"]), truthyStringField(rawObj["id"])))
		hasMTP = hasMTP || strings.HasPrefix(low, "mtp.") || strings.HasPrefix(low, "mtp/") || strings.HasPrefix(low, "component/mtp")
	}
	chatTemplateAvailable := ninferChatTemplateAvailable(dir)
	if container.version == 4 {
		_, chatTemplateAvailable = readNinferChatTemplate(container)
	}
	out := map[string]any{"path": resolved, "name": nonEmptyAny(firstNonBlankText(meta["name"], meta["model_id"], identity["model_id"], fallbackName, pathStem(path))), "version": int(container.version), "size_bytes": container.fileSize, "architecture": arch, "context_length": ctxLen, "has_mtp": hasMTP, "status": "available", "chat_template_available": chatTemplateAvailable}
	applyKVArchFields(out, extractConfigKVArch(textCfg))
	return out
}
