package reporting

import "strings"

func modelTitle(model map[string]any) *string {
	display := asString(model["display_name"])
	if !genericModelTitles[strings.ToLower(display)] {
		return nonEmptyStrPtr(display)
	}
	s := strings.TrimRight(asString(model["local_path"]), `/\`)
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	if len(s) >= 2 && s[1] == ':' {
		s = s[2:]
	}
	if dot := strings.LastIndexByte(s, '.'); s != "." && s != ".." && dot > 0 {
		s = s[:dot]
	}
	if packing := asString(model["packing"]); packing != "" {
		s = strings.TrimSuffix(s, "-"+packing)
	}
	return nonEmptyStrPtr(strings.ReplaceAll(s, "-", " "))
}
