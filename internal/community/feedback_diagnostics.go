package community

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"maps"
	"math"
	"mime/multipart"
	"net/textproto"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"inferyard/internal/redaction"
)

var (
	pngMagicBytes               = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	multipartHeaderQuoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")
)

func BuildFeedbackDiagnostics(in FeedbackDiagnosticsInput) *FeedbackDiagnostics {
	s := func(v string, n int) string { return redaction.SanitizeFeedbackText(v, n, true) }
	client := strings.TrimSpace(in.Client)
	if !IsValidFeedbackSource(client) {
		client = FeedbackSourceCLI
	}
	hwLabel, hwClass := s(in.HardwareLabel, MaxFeedbackHardwareLabelRunes), s(in.HardwareClass, MaxFeedbackHardwareClassRunes)
	if hwClass == "" && hwLabel != "" {
		hwClass = NormalizeHardwareClass(hwLabel)
	}
	diag := &FeedbackDiagnostics{
		SchemaVersion: FeedbackDiagnosticsSchemaVersion, Client: client,
		StudioVersion: s(in.StudioVersion, MaxFeedbackAppVersionRunes), CLIVersion: s(in.CLIVersion, MaxFeedbackAppVersionRunes),
		GitCommit: s(in.GitCommit, 64), OS: s(in.OS, 32), Arch: s(in.Arch, 32), OSVersion: s(in.OSVersion, 96),
		HardwareLabel: hwLabel, HardwareClass: hwClass, CPU: s(in.CPU, 160), MemoryGB: max(in.MemoryGB, 0),
		GPUs: sanitizeStringList(in.GPUs, 16, 160, true), ErrorCode: s(in.ErrorCode, MaxFeedbackErrorCodeRunes),
		ErrorHeadline: s(in.ErrorHeadline, 300), Limitations: sanitizeStringList(in.Limitations, 32, MaxFeedbackErrorCodeRunes, true),
		ErrorDetails: sanitizeFeedbackMap(in.ErrorDetails, 0), LogTail: redaction.SanitizeFeedbackText(in.LogTail, MaxFeedbackLogTailRunes, false),
		Context: sanitizeFeedbackMap(in.Context, 0), RecentEvents: sanitizeStringList(in.RecentEvents, 40, 220, false),
	}
	boundDiagnosticsBytes(diag, diag, maxFeedbackDiagnosticsBytes)
	return diag
}

func FitFeedbackPayload(p *FeedbackPayload) {
	if p != nil && p.Diagnostics != nil {
		boundDiagnosticsBytes(p, p.Diagnostics, MaxFeedbackBodyBytes)
	}
}

func ExtractFeedbackHardware(raw map[string]any) FeedbackHardwareSummary {
	if len(raw) == 0 {
		return FeedbackHardwareSummary{}
	}
	if nested, ok := raw["hardware"].(map[string]any); ok && len(nested) > 0 {
		raw = nested
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return FeedbackHardwareSummary{}
	}
	var doc struct {
		OSVersion string          `json:"os_version"`
		CPUModel  string          `json:"cpu_model"`
		MemBytes  json.RawMessage `json:"memory_total_bytes"`
		GPU       struct {
			Devices []struct{ Name string } `json:"devices"`
		} `json:"gpu"`
	}
	if json.Unmarshal(encoded, &doc) != nil {
		return FeedbackHardwareSummary{}
	}
	osVer, cpu, memGB := strings.TrimSpace(doc.OSVersion), strings.TrimSpace(doc.CPUModel), 0
	if b, err := strconv.ParseFloat(strings.TrimSpace(strings.Trim(string(doc.MemBytes), `"`)), 64); err == nil && !math.IsNaN(b) && !math.IsInf(b, 0) && b > 0 {
		memGB = int(math.Round(b / float64(1<<30)))
	}
	var gpus, parts []string
	seen := map[string]bool{}
	for _, dev := range doc.GPU.Devices {
		if name := strings.TrimSpace(dev.Name); name != "" && !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			gpus = append(gpus, name)
		}
	}
	if len(gpus) > 0 {
		parts = append(parts, gpus[0])
	}
	if cpu != "" && (len(parts) == 0 || (!strings.Contains(strings.ToLower(parts[0]), strings.ToLower(cpu)) && !strings.Contains(strings.ToLower(cpu), strings.ToLower(parts[0])))) {
		parts = append(parts, cpu)
	}
	if memGB > 0 {
		parts = append(parts, fmt.Sprintf("%dGB", memGB))
	}
	label, hwClass := truncateRunes(strings.Join(parts, " · "), MaxFeedbackHardwareLabelRunes), ""
	if label != "" {
		hwClass = NormalizeHardwareClass(label)
	}
	return FeedbackHardwareSummary{OSVersion: osVer, CPU: cpu, MemoryGB: memGB, GPUs: gpus, HardwareLabel: label, HardwareClass: hwClass}
}

func sanitizeStringList(items []string, maxItems, maxRunes int, dedup bool) []string {
	if len(items) == 0 || maxItems <= 0 {
		return nil
	}
	if !dedup && len(items) > maxItems {
		items = items[len(items)-maxItems:]
	}
	seen, out := map[string]bool{}, []string(nil)
	for _, raw := range items {
		if clean := redaction.SanitizeFeedbackText(raw, maxRunes, true); clean != "" && (!dedup || !seen[clean]) {
			seen[clean] = true
			out = append(out, clean)
			if dedup && len(out) >= maxItems {
				break
			}
		}
	}
	return out
}

func sanitizeFeedbackMap(in map[string]any, depth int) map[string]any {
	if len(in) == 0 || depth > maxFeedbackDetailDepth {
		return nil
	}
	out := make(map[string]any, min(len(in), maxFeedbackDetailKeys))
	for _, k := range slices.Sorted(maps.Keys(in)) {
		if k == "ui_error_scope" || len(out) >= maxFeedbackDetailKeys {
			continue
		}
		if ck := redaction.SanitizeFeedbackText(k, 120, true); ck != "" {
			if val, ok := sanitizeFeedbackValue(in[k], depth+1); ok {
				out[ck] = val
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeFeedbackValue(v any, depth int) (any, bool) {
	if v == nil || depth > maxFeedbackDetailDepth {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		return redaction.SanitizeFeedbackText(x, maxFeedbackDetailString, !strings.Contains(x, "\n")), true
	case bool, int, int32, int64, uint, uint32, uint64, json.Number:
		return x, true
	case float32:
		return x, !math.IsNaN(float64(x)) && !math.IsInf(float64(x), 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case map[string]any:
		m := sanitizeFeedbackMap(x, depth)
		return m, len(m) > 0
	case map[string]string:
		conv := make(map[string]any, len(x))
		for k, val := range x {
			conv[k] = val
		}
		m := sanitizeFeedbackMap(conv, depth)
		return m, len(m) > 0
	case []string:
		out := make([]string, 0, min(len(x), maxFeedbackDetailItems))
		for _, item := range x[:min(len(x), maxFeedbackDetailItems)] {
			out = append(out, redaction.SanitizeFeedbackText(item, maxFeedbackDetailString, !strings.Contains(item, "\n")))
		}
		return out, len(out) > 0
	case []any:
		out := make([]any, 0, min(len(x), maxFeedbackDetailItems))
		for _, item := range x[:min(len(x), maxFeedbackDetailItems)] {
			if clean, ok := sanitizeFeedbackValue(item, depth+1); ok {
				out = append(out, clean)
			}
		}
		return out, len(out) > 0
	default:
		return redaction.SanitizeFeedbackText(fmt.Sprint(v), maxFeedbackDetailString, true), true
	}
}

func boundDiagnosticsBytes(root any, diag *FeedbackDiagnostics, maxBytes int) {
	if diag == nil || maxBytes <= 0 {
		return
	}
	sizeOf := func() int { b, _ := json.Marshal(root); return len(b) }
	for sz := sizeOf(); diag.LogTail != "" && sz > maxBytes; sz = sizeOf() {
		runes := []rune(diag.LogTail)
		diag.LogTail = string(runes[min(max(sz-maxBytes, len(runes)/4), len(runes)):])
	}
	for len(diag.RecentEvents) > 0 && sizeOf() > maxBytes {
		diag.RecentEvents = diag.RecentEvents[min(max(1, len(diag.RecentEvents)/4), len(diag.RecentEvents)):]
	}
	for len(diag.ErrorDetails) > 0 && sizeOf() > maxBytes {
		bestKey, bestSize := "", -1
		for k, v := range diag.ErrorDetails {
			b, _ := json.Marshal(v)
			if sz := len(k) + len(b); sz > bestSize || (sz == bestSize && k < bestKey) {
				bestKey, bestSize = k, sz
			}
		}
		delete(diag.ErrorDetails, bestKey)
	}
	if len(diag.ErrorDetails) == 0 {
		diag.ErrorDetails = nil
	}
	for _, clear := range []func(){
		func() { diag.LogTail = "" }, func() { diag.RecentEvents = nil }, func() { diag.ErrorDetails = nil },
		func() { diag.Context = nil }, func() { diag.Limitations = nil }, func() { diag.GPUs = nil }, func() { diag.ErrorHeadline = "" },
	} {
		if sizeOf() <= maxBytes {
			return
		}
		clear()
	}
}

func DetectFeedbackImageFormat(data []byte) (string, string, bool) {
	ct, ext, _, _, ok := detectFeedbackImageInfo(data)
	return ct, ext, ok
}

func detectFeedbackImageInfo(data []byte) (string, string, int, int, bool) {
	if len(data) >= 24 && bytes.Equal(data[:len(pngMagicBytes)], pngMagicBytes) {
		if cfg, err := png.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return "image/png", ".png", cfg.Width, cfg.Height, true
		}
	} else if len(data) >= 4 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return "image/jpeg", ".jpg", cfg.Width, cfg.Height, true
		}
	} else if len(data) >= 20 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		switch string(data[12:16]) {
		case "VP8 ":
			if len(data) >= 30 && (data[20]&0x01) == 0 && data[23] == 0x9D && data[24] == 0x01 && data[25] == 0x2A {
				if w, h := int(binary.LittleEndian.Uint16(data[26:28])&0x3FFF), int(binary.LittleEndian.Uint16(data[28:30])&0x3FFF); w > 0 && h > 0 {
					return "image/webp", ".webp", w, h, true
				}
			}
		case "VP8L":
			if len(data) >= 25 && data[20] == 0x2F {
				bits := binary.LittleEndian.Uint32(data[21:25])
				return "image/webp", ".webp", int(bits&0x3FFF) + 1, int((bits>>14)&0x3FFF) + 1, true
			}
		case "VP8X":
			if len(data) >= 30 {
				w := int(uint32(data[24])|uint32(data[25])<<8|uint32(data[26])<<16) + 1
				h := int(uint32(data[27])|uint32(data[28])<<8|uint32(data[29])<<16) + 1
				return "image/webp", ".webp", w, h, true
			}
		}
	}
	return "", "", 0, 0, false
}

func SanitizeFeedbackAttachmentFilename(name, ext string, index int) string {
	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt != "" && !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "." || base == ".." || base == "/" {
		base = ""
	}
	for _, s := range []string{".png", ".jpg", ".jpeg", ".webp", cleanExt} {
		if s != "" && len(base) >= len(s) && strings.EqualFold(base[len(base)-len(s):], s) {
			base = base[:len(base)-len(s)]
			break
		}
	}
	var b strings.Builder
	prevSep := false
	for _, r := range base {
		if r < 0x20 || r == 0x7F {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '.' {
			b.WriteRune(r)
			prevSep = false
		} else if !prevSep {
			b.WriteByte(map[bool]byte{true: '-', false: '_'}[unicode.IsSpace(r) || r == '-'])
			prevSep = true
		}
	}
	fb := fmt.Sprintf("screenshot-%d", max(index, 0)+1)
	stem := cmp.Or(strings.Trim(b.String(), "._- "), fb)
	if maxStem := max(MaxFeedbackAttachmentFilenameRunes-utf8.RuneCountInString(cleanExt), 1); utf8.RuneCountInString(stem) > maxStem {
		stem = cmp.Or(strings.TrimRight(truncateRunes(stem, maxStem), "._- "), fb)
	}
	return stem + cleanExt
}

func ValidateFeedbackAttachment(filename string, data []byte) (FeedbackAttachmentUpload, error) {
	return validateFeedbackAttachmentAt(filename, data, 0)
}

func validateFeedbackAttachmentAt(filename string, data []byte, index int) (FeedbackAttachmentUpload, error) {
	switch {
	case len(data) == 0:
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: empty screenshot", ErrInvalidScreenshot)
	case len(data) > MaxFeedbackAttachmentBytes:
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: %d bytes exceeds %d limit", ErrScreenshotTooLarge, len(data), MaxFeedbackAttachmentBytes)
	}
	ct, ext, w, h, ok := detectFeedbackImageInfo(data)
	if !ok {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: only PNG, JPEG, and WebP images are supported", ErrInvalidScreenshot)
	}
	return FeedbackAttachmentUpload{SanitizeFeedbackAttachmentFilename(filename, ext, index), ct, bytes.Clone(data), w, h}, nil
}

func ValidateFeedbackAttachments(attachments []FeedbackAttachmentUpload) ([]FeedbackAttachmentUpload, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	if len(attachments) > MaxFeedbackAttachments {
		return nil, fmt.Errorf("%w: %d exceeds %d limit", ErrTooManyScreenshots, len(attachments), MaxFeedbackAttachments)
	}
	out := make([]FeedbackAttachmentUpload, 0, len(attachments))
	for i, att := range attachments {
		clean, err := validateFeedbackAttachmentAt(att.Filename, att.Data, i)
		if err != nil {
			return nil, err
		}
		out = append(out, clean)
	}
	return out, nil
}

func LoadFeedbackAttachmentFile(filePath string) (FeedbackAttachmentUpload, error) {
	cleanPath := strings.TrimSpace(filePath)
	if cleanPath == "" {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: empty screenshot path", ErrInvalidScreenshot)
	}
	f, err := os.Open(cleanPath)
	if err != nil {
		return FeedbackAttachmentUpload{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	switch {
	case err != nil:
		return FeedbackAttachmentUpload{}, err
	case info.IsDir():
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: path is a directory", ErrInvalidScreenshot)
	case info.Size() > MaxFeedbackAttachmentBytes:
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: %d bytes exceeds %d limit", ErrScreenshotTooLarge, info.Size(), MaxFeedbackAttachmentBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFeedbackAttachmentBytes+1))
	if err != nil {
		return FeedbackAttachmentUpload{}, err
	}
	return ValidateFeedbackAttachment(filepath.Base(cleanPath), data)
}

func buildFeedbackMultipartBody(payload FeedbackPayload, attachments []FeedbackAttachmentUpload) ([]byte, string, error) {
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidFeedbackPayload, err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("payload", string(payloadRaw)); err != nil {
		return nil, "", err
	}
	for _, att := range attachments {
		h := textproto.MIMEHeader{
			"Content-Disposition": {fmt.Sprintf(`form-data; name="screenshots"; filename="%s"`, multipartHeaderQuoteEscaper.Replace(att.Filename))},
			"Content-Type":        {att.ContentType},
		}
		if part, err := mw.CreatePart(h); err != nil {
			return nil, "", err
		} else if _, err := part.Write(att.Data); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	if buf.Len() > MaxFeedbackMultipartBytes {
		return nil, "", fmt.Errorf("%w: multipart payload %d bytes exceeds %d limit", ErrPayloadTooLarge, buf.Len(), MaxFeedbackMultipartBytes)
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}
