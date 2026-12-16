package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// IsPrismGGUFFileType reports whether fileType is a PrismML-specific GGUF type (141 or 143).
func IsPrismGGUFFileType(fileType any) bool {
	if !isStrictInt(fileType) {
		return false
	}
	iv, ok := asInt64(fileType)
	return ok && (iv == 141 || iv == 143)
}

func sourceJSONHasMTPPath(ggufPath string) bool {
	sourcePath := filepath.Join(filepath.Dir(ggufPath), "source.json")
	info, err := os.Lstat(sourcePath)
	if err != nil || info.Size() > ggufMaxSourceBytes {
		return false
	}
	raw, err := os.ReadFile(sourcePath)
	if err != nil {
		return false
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return false
	}
	rawPath, ok := data["path"].(string)
	if !ok {
		return false
	}
	var parts []string
	for _, seg := range strings.Split(strings.ReplaceAll(rawPath, `\`, "/"), "/") {
		if seg != "" {
			parts = append(parts, strings.ToLower(seg))
		}
	}
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts[:len(parts)-1] {
		if p == "mtp" {
			return true
		}
	}
	return strings.HasPrefix(parts[len(parts)-1], "mtp-")
}

// IsAuxiliaryGGUF reports whether ggufPath is an MTP draft/sidecar weight rather than a standalone model.
func IsAuxiliaryGGUF(ggufPath string, metadata map[string]any, tensorCount *int64) bool {
	if strings.HasPrefix(strings.ToLower(filepath.Base(ggufPath)), "mtp-") || sourceJSONHasMTPPath(ggufPath) {
		return true
	}
	if metadata == nil {
		return false
	}
	arch, _ := metadata["general.architecture"].(string)
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(arch)), "-mtp") {
		return true
	}
	if sc, ok := asInt64(metadata["split.count"]); ok && isStrictInt(metadata["split.count"]) && sc > 1 {
		return false
	}
	if arch == "" || tensorCount == nil {
		return false
	}
	bcVal, exists := metadata[arch+".block_count"]
	bc, ok := asInt64(bcVal)
	return exists && ok && isStrictInt(bcVal) && bc >= 4 && *tensorCount > 0 && *tensorCount < bc
}

// IsSecondarySplitGGUFMetadata reports whether GGUF metadata indicates a non-primary split shard
// (0-indexed split.no > 0 with split.count > 1).
func IsSecondarySplitGGUFMetadata(metadata map[string]any) bool {
	if metadata == nil {
		return false
	}
	sc, okCount := asInt64(metadata["split.count"])
	if !okCount || !isStrictInt(metadata["split.count"]) || sc <= 1 {
		return false
	}
	sn, okNo := asInt64(metadata["split.no"])
	return okNo && isStrictInt(metadata["split.no"]) && sn > 0
}
