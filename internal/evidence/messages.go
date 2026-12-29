package evidence

import "strings"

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
