package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var (
	versionPartRE    = regexp.MustCompile(`\d+`)
	errNotJSONObject = errors.New("expected JSON object")
)

// ExtractHardwareProfile parses a raw hardware JSON, device snapshot, or CLI envelope
// into the normalized HardwareProfile.
func ExtractHardwareProfile(snapshotJSON []byte) HardwareProfile {
	doc, err := decodeJSONObjectUseNumber(bytes.TrimSpace(snapshotJSON))
	if err != nil {
		return HardwareProfile{Platform: "Unknown", Backend: "cpu"}
	}
	return ExtractHardwareProfileFromMap(doc)
}

// ExtractHardwareProfileFromMap normalizes a decoded hardware/device snapshot map.
func ExtractHardwareProfileFromMap(doc map[string]any) HardwareProfile {
	hw := unwrapHardwareDoc(doc)
	system := asString(hw["platform"])
	mem, storage := asMap(hw["memory"]), asMap(hw["storage"])
	ramTotal := firstPosValidBytes(hw["memory_total_bytes"], mem["total_bytes"])
	ramAvail := firstValidBytesPtr(hw["memory_available_bytes"], mem["available_bytes"])
	diskFree := firstNonnegInt(
		hw["models_disk_free_bytes"], hw["disk_free_bytes"],
		storage["models_disk_free_bytes"], storage["disk_free_bytes"],
	)
	devices := mapSlice(asMap(hw["gpu"])["devices"])
	backend, vramBytes, gpuLabel, ok := detectAppleMetal(hw, devices, system, ramTotal)
	var freeVRAM *int64
	if !ok {
		backend, vramBytes, gpuLabel, freeVRAM = detectDiscreteGPU(devices)
	}
	return HardwareProfile{
		cpuLabel:           asString(hw["cpu_model"]),
		Platform:           firstNonEmpty(system, "Unknown"),
		Backend:            backend,
		RAMTotalBytes:      ramTotal,
		RAMAvailableBytes:  ramAvail,
		VRAMBytes:          vramBytes,
		VRAMAvailableBytes: freeVRAM,
		DiskFreeBytes:      diskFree,
		GPULabel:           gpuLabel,
	}
}

func unwrapHardwareDoc(doc map[string]any) map[string]any {
	if hw := asMap(doc["hardware"]); len(hw) > 0 {
		return hw
	}
	if hw := asMap(asMap(doc["details"])["hardware"]); len(hw) > 0 {
		return hw
	}
	return doc
}

func parseVersion(raw any, limit int) []int {
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return nil
	}
	matches := versionPartRE.FindAllString(strings.TrimSpace(s), limit)
	if len(matches) == 0 {
		return nil
	}
	out := make([]int, 0, len(matches))
	for _, part := range matches {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func compareVersionTuple(a, b []int) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func isEligibleNVIDIA(dev map[string]any) bool {
	capVer := parseVersion(dev["compute_capability"], 3)
	return capVer == nil || (len(capVer) >= 2 && compareVersionTuple(capVer[:2], []int{MinNVIDIAComputeMajor, MinNVIDIAComputeMinor}) >= 0)
}

func detectAppleMetal(hw map[string]any, devices []map[string]any, system string, ramTotal int64) (string, int64, string, bool) {
	if system != "Darwin" {
		return "", 0, "", false
	}
	name, found := "", false
	if asBool(hw["apple_silicon"]) {
		for _, dev := range devices {
			if asBool(dev["metal_supported"]) {
				name, found = asString(dev["name"]), true
				break
			}
		}
	}
	if !found {
		for _, dev := range devices {
			if strings.ToLower(asString(dev["vendor"])) == "apple" || asBool(dev["metal_supported"]) {
				name, found = asString(dev["name"]), true
				break
			}
		}
	}
	osVer := parseVersion(hw["os_version"], 3)
	if !found || (osVer != nil && compareVersionTuple(osVer, []int{MinMacOSMetalMajor, MinMacOSMetalMinor}) < 0) {
		return "", 0, "", false
	}
	return "metal", int64(float64(ramTotal) * 0.75), firstNonEmpty(name, "Apple Silicon"), true
}

func detectDiscreteGPU(devices []map[string]any) (string, int64, string, *int64) {
	var free *int64
	backend, vramBytes, gpuLabel := "cpu", int64(0), ""
	for _, dev := range devices {
		vram, ok := validBytes(dev["memory_total_bytes"])
		if !ok || vram <= 0 || vram <= vramBytes {
			continue
		}
		vendor := strings.ToLower(asString(dev["vendor"]))
		if vendor == "nvidia" && isEligibleNVIDIA(dev) {
			backend, vramBytes, gpuLabel = "cuda", vram, firstNonEmpty(asString(dev["name"]), "NVIDIA GPU")
			free = firstNonnegInt(dev["memory_free_bytes"])
		} else if vendor == "amd" && backend != "cuda" {
			backend, vramBytes, gpuLabel = "hip", vram, firstNonEmpty(asString(dev["name"]), "AMD GPU")
			free = firstNonnegInt(dev["memory_free_bytes"])
		}
	}
	return backend, vramBytes, gpuLabel, free
}

// Shared JSON / map / numeric coercion helpers across catalog files.

func firstNonEmpty(values ...string) string {
	for _, s := range values {
		if s != "" {
			return s
		}
	}
	return ""
}

func decodeJSONUseNumber(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("extra data after JSON value")
		}
		return nil, err
	}
	return val, nil
}

func decodeJSONObjectUseNumber(raw []byte) (map[string]any, error) {
	val, err := decodeJSONUseNumber(raw)
	if err != nil {
		return nil, err
	}
	doc, ok := val.(map[string]any)
	if !ok || doc == nil {
		return nil, errNotJSONObject
	}
	return doc, nil
}

func readJSONObjectFile(filePath string) map[string]any {
	if !isRegularFile(filePath) {
		return nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}
	doc, _ := decodeJSONObjectUseNumber(raw)
	return doc
}

func marshalIndentedJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func validBytes(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.ParseInt(string(x), 10, 64)
		return n, err == nil && n >= 0
	case int64:
		return x, x >= 0
	case int:
		return int64(x), x >= 0
	case float64:
		if x >= 0 && !math.IsInf(x, 0) && !math.IsNaN(x) && math.Trunc(x) == x {
			return int64(x), true
		}
	}
	return 0, false
}

func firstPosValidBytes(values ...any) int64 {
	for _, v := range values {
		if n, ok := validBytes(v); ok && n > 0 {
			return n
		}
	}
	return 0
}

func firstValidBytesPtr(values ...any) *int64 {
	for _, v := range values {
		if n, ok := validBytes(v); ok {
			return &n
		}
	}
	return nil
}

func optFloat64(v any) (float64, bool) {
	var f float64
	switch x := v.(type) {
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case float64:
		f = x
	case json.Number:
		parsed, err := strconv.ParseFloat(string(x), 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func optInt64(v any) *int64 {
	switch x := v.(type) {
	case int:
		n := int64(x)
		return &n
	case int64:
		n := x
		return &n
	case json.Number:
		if n, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			return &n
		}
	}
	if f, ok := optFloat64(v); ok {
		n := int64(f)
		return &n
	}
	return nil
}

func firstNonnegInt(values ...any) *int64 {
	for _, v := range values {
		if n := optInt64(v); n != nil && *n >= 0 {
			return n
		}
	}
	return nil
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asString(v any) string      { s, _ := v.(string); return s }
func asBool(v any) bool          { b, _ := v.(bool); return b }

func mapSlice(v any) []map[string]any {
	if rows, ok := v.([]map[string]any); ok {
		return rows
	}
	raw, _ := v.([]any)
	if len(raw) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
