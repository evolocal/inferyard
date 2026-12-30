package platforms

import (
	"encoding/binary"

	"inferyard/internal/contracts/canonicaljson"
)

func decodeNinferV4Cold(raw []byte, objIndex map[string]int, objs []ninferV4Object) (map[string]any, map[string]any, map[string]any, bool) {
	val, err := canonicaljson.ParseStrict(raw)
	root, ok := val.(map[string]any)
	if err != nil || !ok {
		return nil, nil, nil, false
	}
	var components, metadata, provenance map[string]any
	for key, value := range root {
		var isMap bool
		switch key {
		case "components":
			components, isMap = value.(map[string]any)
		case "metadata":
			metadata, isMap = value.(map[string]any)
		case "provenance":
			provenance, isMap = value.(map[string]any)
		default:
			return nil, nil, nil, false
		}
		if !isMap {
			return nil, nil, nil, false
		}
	}
	if len(components) == 0 {
		return nil, nil, nil, false
	}
	if metadata != nil {
		if overlay, exists := metadata["overlay"]; exists {
			flag, ok := overlay.(bool)
			if !ok || flag {
				return nil, nil, nil, false
			}
		}
		if name, exists := metadata["name"]; exists {
			text, ok := name.(string)
			if !ok || !validNinferV4ID(text) {
				return nil, nil, nil, false
			}
		}
	}
	for name, rawComp := range components {
		if !validNinferV4ID(name) {
			return nil, nil, nil, false
		}
		comp, ok := rawComp.(map[string]any)
		if !ok {
			return nil, nil, nil, false
		}
		for key := range comp {
			if key != "config" && key != "target" && key != "resources" && key != "proposal" {
				return nil, nil, nil, false
			}
		}
		if _, ok := comp["config"].(map[string]any); !ok {
			return nil, nil, nil, false
		}
		if targetRaw, exists := comp["target"]; exists {
			target, ok := targetRaw.(string)
			if !ok || !validNinferV4ID(target) {
				return nil, nil, nil, false
			}
			if _, exists := components[target]; !exists {
				return nil, nil, nil, false
			}
		}
		if resourcesRaw, exists := comp["resources"]; exists {
			resources, ok := resourcesRaw.(map[string]any)
			if !ok {
				return nil, nil, nil, false
			}
			for role, refRaw := range resources {
				ref, ok := refRaw.(string)
				if !validNinferV4ID(role) || !ok || !validNinferV4ID(ref) {
					return nil, nil, nil, false
				}
				idx, exists := objIndex[ref]
				if !exists || objs[idx].kind != "resource" {
					return nil, nil, nil, false
				}
			}
		}
		if proposalRaw, exists := comp["proposal"]; exists && (name != "text" || !validNinferV4Proposal(proposalRaw)) {
			return nil, nil, nil, false
		}
	}
	return components, metadata, provenance, true
}

func validNinferV4Proposal(raw any) bool {
	proposal, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	for key := range proposal {
		if key != "domain" && key != "rows" {
			return false
		}
	}
	domain, ok := proposal["domain"].(string)
	if !ok {
		return false
	}
	rowsRaw, hasRows := proposal["rows"]
	if domain == "full" {
		return !hasRows
	}
	if domain == "indexed" && hasRows {
		rows, ok := strictInt(rowsRaw)
		return ok && rows > 0
	}
	return false
}

func mergeNinferV4HotProfiles(raw []byte, str func(uint32) (string, bool), components map[string]any, objs []ninferV4Object) bool {
	if len(raw) == 0 {
		return true
	}
	for off := 0; off < len(raw); off += 8 {
		name, ok := str(binary.LittleEndian.Uint32(raw[off : off+4]))
		objectIndex := binary.LittleEndian.Uint32(raw[off+4 : off+8])
		if !ok || uint64(objectIndex) >= uint64(len(objs)) || objs[objectIndex].kind != "resource" {
			return false
		}
		rawComp, exists := components[name]
		if !exists {
			return false
		}
		comp, ok := rawComp.(map[string]any)
		if !ok {
			return false
		}
		resources := map[string]any{}
		if rawRes, exists := comp["resources"]; exists {
			if resources, ok = rawRes.(map[string]any); !ok {
				return false
			}
		}
		if _, dup := resources["hot_profile"]; dup {
			return false
		}
		resources["hot_profile"] = objs[objectIndex].id
		comp["resources"] = resources
	}
	return true
}
