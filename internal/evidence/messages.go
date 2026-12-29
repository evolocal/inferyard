package evidence

import (
	"encoding/base64"
	"fmt"
	"maps"
	"strings"
)

func isValidMessageContent(v any) bool {
	if isStr(v) {
		return true
	}
	parts, ok := asSlice(v)
	if !ok || len(parts) == 0 {
		return false
	}
	for _, raw := range parts {
		part, ok := asMap(raw)
		if !ok || len(part) != 2 {
			return false
		}
		switch strAt(part, "type") {
		case "text":
			if !isStr(part["text"]) {
				return false
			}
		case "image_url":
			img, ok := asMap(part["image_url"])
			if !ok {
				return false
			}
			url := strings.TrimSpace(strAt(img, "url"))
			if url == "" {
				return false
			}
			if len(img) == 1 {
				continue
			}
			if len(img) == 2 && isStr(img["detail"]) {
				continue
			}
			return false
		default:
			return false
		}
	}
	return true
}

func sanitizeImageDataURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "data:image/") {
		return raw
	}
	idx := strings.Index(trimmed, ";base64,")
	if idx < 0 {
		return raw
	}
	prefix, b64 := trimmed[:idx], trimmed[idx+len(";base64,"):]
	if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
		return fmt.Sprintf("%s;sha256=%s;bytes=%d", prefix, SHA256Bytes(decoded), len(decoded))
	}
	return fmt.Sprintf("%s;sha256=%s;bytes=%d", prefix, SHA256Bytes([]byte(b64)), len(b64))
}

func sanitizeMessagesForEvidence(messages any) (any, bool) {
	sl, ok := asSlice(messages)
	if !ok {
		return messages, false
	}
	var out []any
	changed := false
	for i, item := range sl {
		m, ok := asMap(item)
		if !ok {
			if changed {
				out[i] = item
			}
			continue
		}
		parts, ok := asSlice(m["content"])
		if !ok {
			if changed {
				out[i] = item
			}
			continue
		}
		var newParts []any
		partsChanged := false
		for j, rawPart := range parts {
			part, ok := asMap(rawPart)
			if !ok || strAt(part, "type") != "image_url" {
				if partsChanged {
					newParts[j] = rawPart
				}
				continue
			}
			img, ok := asMap(part["image_url"])
			if !ok {
				if partsChanged {
					newParts[j] = rawPart
				}
				continue
			}
			rawURL := strAt(img, "url")
			sanitized := sanitizeImageDataURI(rawURL)
			if sanitized == rawURL {
				if partsChanged {
					newParts[j] = rawPart
				}
				continue
			}
			if !partsChanged {
				newParts = make([]any, len(parts))
				copy(newParts[:j], parts[:j])
				partsChanged = true
			}
			clonedImg := maps.Clone(img)
			clonedImg["url"] = sanitized
			clonedPart := maps.Clone(part)
			clonedPart["image_url"] = clonedImg
			newParts[j] = clonedPart
		}
		if !partsChanged {
			if changed {
				out[i] = item
			}
			continue
		}
		if !changed {
			out = make([]any, len(sl))
			copy(out[:i], sl[:i])
			changed = true
		}
		clonedMsg := maps.Clone(m)
		clonedMsg["content"] = newParts
		out[i] = clonedMsg
	}
	if !changed {
		return messages, false
	}
	return out, true
}

func SanitizeMessagesForEvidence(messages any) any {
	out, _ := sanitizeMessagesForEvidence(messages)
	return out
}

func sanitizeRequestBodyForEvidence(body map[string]any) map[string]any {
	if body == nil {
		return nil
	}
	msgs, changed := sanitizeMessagesForEvidence(body["messages"])
	if !changed {
		return body
	}
	cloned := maps.Clone(body)
	cloned["messages"] = msgs
	return cloned
}
