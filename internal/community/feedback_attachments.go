package community

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	FeedbackAttachmentsBucket          = "feedback-attachments"
	MaxFeedbackAttachments             = 3
	MaxFeedbackAttachmentBytes         = 5 * 1024 * 1024
	MaxFeedbackMultipartBytes          = 16 * 1024 * 1024
	MaxFeedbackAttachmentFilenameRunes = 120
	maxFeedbackAttachmentDownloadBytes = MaxFeedbackAttachmentBytes + 1024*1024
)

var (
	ErrTooManyScreenshots     = errors.New("too_many_screenshots")
	ErrScreenshotTooLarge     = errors.New("screenshot_too_large")
	ErrInvalidScreenshot      = errors.New("invalid_screenshot_type")
	ErrScreenshotUploadFailed = errors.New("screenshot_upload_failed")
	ErrFeedbackTicketNotFound = errors.New("feedback_ticket_not_found")
)

// FeedbackAttachment describes one persisted screenshot in feedback_tickets.attachments.
type FeedbackAttachment struct {
	Path        string `json:"path"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Width       *int   `json:"width,omitempty"`
	Height      *int   `json:"height,omitempty"`
}

// FeedbackAttachmentUpload holds a validated local screenshot ready for upload.
type FeedbackAttachmentUpload struct {
	Filename    string
	ContentType string
	Data        []byte
	Width       int
	Height      int
}

var pngMagicBytes = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// DetectFeedbackImageFormat inspects magic bytes and returns canonical MIME type and extension.
func DetectFeedbackImageFormat(data []byte) (contentType, ext string, ok bool) {
	if len(data) >= len(pngMagicBytes) && bytes.Equal(data[:len(pngMagicBytes)], pngMagicBytes) {
		return "image/png", ".png", true
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg", ".jpg", true
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp", ".webp", true
	}
	return "", "", false
}

// ParseFeedbackImageDimensions parses image width and height from PNG, JPEG, or WebP headers.
func ParseFeedbackImageDimensions(data []byte) (width, height int, ok bool) {
	ct, _, valid := DetectFeedbackImageFormat(data)
	if !valid {
		return 0, 0, false
	}
	switch ct {
	case "image/png":
		return parsePNGDimensions(data)
	case "image/jpeg":
		return parseJPEGDimensions(data)
	case "image/webp":
		return parseWebPDimensions(data)
	default:
		return 0, 0, false
	}
}

func parsePNGDimensions(data []byte) (int, int, bool) {
	if len(data) < 24 || string(data[12:16]) != "IHDR" {
		return 0, 0, false
	}
	w := int(binary.BigEndian.Uint32(data[16:20]))
	h := int(binary.BigEndian.Uint32(data[20:24]))
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func parseJPEGDimensions(data []byte) (int, int, bool) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 0, 0, false
	}
	i := 2
	for i < len(data) {
		if data[i] != 0xFF {
			i++
			continue
		}
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			return 0, 0, false
		}
		marker := data[i]
		i++
		if marker == 0xD9 || marker == 0xDA || marker == 0x00 {
			return 0, 0, false
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8) {
			continue
		}
		if i+2 > len(data) {
			return 0, 0, false
		}
		segLen := int(binary.BigEndian.Uint16(data[i : i+2]))
		if segLen < 2 || i+segLen > len(data) {
			return 0, 0, false
		}
		if isJPEGSOFMarker(marker) && segLen >= 7 {
			h := int(binary.BigEndian.Uint16(data[i+3 : i+5]))
			w := int(binary.BigEndian.Uint16(data[i+5 : i+7]))
			if w > 0 && h > 0 {
				return w, h, true
			}
			return 0, 0, false
		}
		i += segLen
	}
	return 0, 0, false
}

func isJPEGSOFMarker(m byte) bool {
	if m < 0xC0 || m > 0xCF {
		return false
	}
	return m != 0xC4 && m != 0xC8 && m != 0xCC
}

func parseWebPDimensions(data []byte) (int, int, bool) {
	if len(data) < 20 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, false
	}
	offset := 12
	for offset+8 <= len(data) {
		fourCC := string(data[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		payloadStart := offset + 8
		if chunkSize < 0 || payloadStart > len(data) {
			return 0, 0, false
		}
		payloadEnd := min(payloadStart+chunkSize, len(data))
		p := data[payloadStart:payloadEnd]
		switch fourCC {
		case "VP8X":
			if len(p) >= 10 {
				w := (int(p[4]) | int(p[5])<<8 | int(p[6])<<16) + 1
				h := (int(p[7]) | int(p[8])<<8 | int(p[9])<<16) + 1
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		case "VP8 ":
			if len(p) >= 10 && (p[0]&1) == 0 && p[3] == 0x9D && p[4] == 0x01 && p[5] == 0x2A {
				w := int(binary.LittleEndian.Uint16(p[6:8]) & 0x3FFF)
				h := int(binary.LittleEndian.Uint16(p[8:10]) & 0x3FFF)
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		case "VP8L":
			if len(p) >= 5 && p[0] == 0x2F {
				bits := binary.LittleEndian.Uint32(p[1:5])
				w := int(bits&0x3FFF) + 1
				h := int((bits>>14)&0x3FFF) + 1
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		}
		advance := chunkSize + (chunkSize & 1)
		if advance <= 0 || payloadStart+advance <= offset {
			break
		}
		offset = payloadStart + advance
	}
	return 0, 0, false
}

// SanitizeFeedbackAttachmentFilename strips paths/unsafe characters, enforces ext, and bounds length.
func SanitizeFeedbackAttachmentFilename(name, ext string, index int) string {
	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt != "" && !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	normalized := strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	base := ""
	if normalized != "" {
		base = path.Base(normalized)
		if base == "." || base == ".." || base == "/" {
			base = ""
		}
	}
	stem := stripKnownImageExt(base, cleanExt)
	stem = sanitizeFilenameStem(stem)
	if stem == "" {
		idx := max(index, 0) + 1
		stem = fmt.Sprintf("screenshot-%d", idx)
	}
	maxStemRunes := max(MaxFeedbackAttachmentFilenameRunes-utf8.RuneCountInString(cleanExt), 1)
	if utf8.RuneCountInString(stem) > maxStemRunes {
		stem = strings.TrimRight(truncateRunes(stem, maxStemRunes), "._- ")
		if stem == "" {
			stem = fmt.Sprintf("screenshot-%d", max(index, 0)+1)
		}
	}
	return stem + cleanExt
}

func stripKnownImageExt(base, ext string) string {
	if base == "" {
		return ""
	}
	lower := strings.ToLower(base)
	for _, suffix := range []string{".png", ".jpg", ".jpeg", ".webp", ext} {
		if suffix != "" && strings.HasSuffix(lower, suffix) {
			return base[:len(base)-len(suffix)]
		}
	}
	return base
}

func sanitizeFilenameStem(raw string) string {
	var b strings.Builder
	prevSep := false
	for _, r := range raw {
		switch {
		case r < 0x20 || r == 0x7F:
			continue
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
			prevSep = false
		case r == '-' || r == '_' || r == '.':
			if !prevSep || r == '.' {
				b.WriteRune(r)
			}
			prevSep = r != '.'
		case unicode.IsSpace(r):
			if !prevSep {
				b.WriteByte('-')
				prevSep = true
			}
		default:
			if !prevSep {
				b.WriteByte('_')
				prevSep = true
			}
		}
	}
	return strings.Trim(b.String(), "._- ")
}

// ValidateFeedbackAttachment validates raw screenshot bytes against size and magic-byte rules.
func ValidateFeedbackAttachment(filename string, data []byte) (FeedbackAttachmentUpload, error) {
	return validateFeedbackAttachmentAt(filename, data, 0)
}

func validateFeedbackAttachmentAt(filename string, data []byte, index int) (FeedbackAttachmentUpload, error) {
	if len(data) == 0 {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: empty screenshot", ErrInvalidScreenshot)
	}
	if len(data) > MaxFeedbackAttachmentBytes {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: %d bytes exceeds %d limit", ErrScreenshotTooLarge, len(data), MaxFeedbackAttachmentBytes)
	}
	ct, ext, ok := DetectFeedbackImageFormat(data)
	if !ok {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: only PNG, JPEG, and WebP images are supported", ErrInvalidScreenshot)
	}
	w, h, _ := ParseFeedbackImageDimensions(data)
	return FeedbackAttachmentUpload{
		Filename:    SanitizeFeedbackAttachmentFilename(filename, ext, index),
		ContentType: ct,
		Data:        bytes.Clone(data),
		Width:       w,
		Height:      h,
	}, nil
}

// ValidateFeedbackAttachments validates count, per-file size, and magic bytes for all attachments.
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

// LoadFeedbackAttachmentFile reads and validates a local image file without loading oversized files into memory.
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
	if err != nil {
		return FeedbackAttachmentUpload{}, err
	}
	if info.IsDir() {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: path is a directory", ErrInvalidScreenshot)
	}
	if info.Size() > MaxFeedbackAttachmentBytes {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: %d bytes exceeds %d limit", ErrScreenshotTooLarge, info.Size(), MaxFeedbackAttachmentBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFeedbackAttachmentBytes+1))
	if err != nil {
		return FeedbackAttachmentUpload{}, err
	}
	if len(data) > MaxFeedbackAttachmentBytes {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: exceeds %d limit", ErrScreenshotTooLarge, MaxFeedbackAttachmentBytes)
	}
	return ValidateFeedbackAttachment(filepath.Base(cleanPath), data)
}

var multipartHeaderQuoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")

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
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="screenshots"; filename="%s"`, multipartHeaderQuoteEscaper.Replace(att.Filename)))
		h.Set("Content-Type", att.ContentType)
		part, err := mw.CreatePart(h)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(att.Data); err != nil {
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

func escapeFeedbackStoragePath(storagePath string) (string, error) {
	if storagePath == "" || strings.HasPrefix(storagePath, "/") || strings.HasSuffix(storagePath, "/") {
		return "", fmt.Errorf("invalid_storage_path")
	}
	if strings.ContainsAny(storagePath, "\\\x00\r\n") {
		return "", fmt.Errorf("invalid_storage_path")
	}
	parts := strings.Split(storagePath, "/")
	escaped := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid_storage_path")
		}
		escaped = append(escaped, url.PathEscape(seg))
	}
	return strings.Join(escaped, "/"), nil
}
