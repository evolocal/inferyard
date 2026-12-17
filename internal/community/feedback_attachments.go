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
	ErrTooManyScreenshots         = errors.New("too_many_screenshots")
	ErrScreenshotTooLarge         = errors.New("screenshot_too_large")
	ErrInvalidScreenshot          = errors.New("invalid_screenshot_type")
	ErrScreenshotUploadFailed     = errors.New("screenshot_upload_failed")
	ErrScreenshotUploadIncomplete = errors.New("screenshot_upload_incomplete")
	ErrFeedbackTicketNotFound     = errors.New("feedback_ticket_not_found")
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

// DetectFeedbackImageFormat inspects image headers and returns canonical MIME type and extension.
func DetectFeedbackImageFormat(data []byte) (contentType, ext string, ok bool) {
	ct, ext, _, _, valid := detectFeedbackImageInfo(data)
	return ct, ext, valid
}

// ParseFeedbackImageDimensions parses image width and height from PNG, JPEG, or WebP headers.
func ParseFeedbackImageDimensions(data []byte) (width, height int, ok bool) {
	_, _, w, h, valid := detectFeedbackImageInfo(data)
	if !valid || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func detectFeedbackImageInfo(data []byte) (contentType, ext string, width, height int, ok bool) {
	if w, h, valid := detectPNG(data); valid {
		return "image/png", ".png", w, h, true
	}
	if w, h, valid := detectJPEG(data); valid {
		return "image/jpeg", ".jpg", w, h, true
	}
	if w, h, valid := detectWebP(data); valid {
		return "image/webp", ".webp", w, h, true
	}
	return "", "", 0, 0, false
}

func detectPNG(data []byte) (int, int, bool) {
	if len(data) < 24 || !bytes.Equal(data[:len(pngMagicBytes)], pngMagicBytes) {
		return 0, 0, false
	}
	if binary.BigEndian.Uint32(data[8:12]) != 13 || string(data[12:16]) != "IHDR" {
		return 0, 0, false
	}
	w := binary.BigEndian.Uint32(data[16:20])
	h := binary.BigEndian.Uint32(data[20:24])
	if w == 0 || h == 0 || w > 0x7fffffff || h > 0x7fffffff {
		return 0, 0, false
	}
	return int(w), int(h), true
}

func detectJPEG(data []byte) (int, int, bool) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return 0, 0, false
	}
	offset := 2
	sawValidMarker := false
	for offset < len(data) {
		if data[offset] != 0xFF {
			return 0, 0, false
		}
		for offset < len(data) && data[offset] == 0xFF {
			offset++
		}
		if offset >= len(data) {
			return 0, 0, false
		}
		marker := data[offset]
		offset++
		if marker == 0x00 || marker == 0xD8 {
			return 0, 0, false
		}
		if marker == 0xD9 || marker == 0xDA {
			if sawValidMarker {
				return 0, 0, true
			}
			return 0, 0, false
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			sawValidMarker = true
			continue
		}
		if offset+2 > len(data) {
			return 0, 0, false
		}
		segLen := int(binary.BigEndian.Uint16(data[offset : offset+2]))
		if segLen < 2 || offset+segLen > len(data) {
			return 0, 0, false
		}
		sawValidMarker = true
		if isJPEGSOFMarker(marker) {
			if segLen < 7 {
				return 0, 0, false
			}
			h := int(binary.BigEndian.Uint16(data[offset+3 : offset+5]))
			w := int(binary.BigEndian.Uint16(data[offset+5 : offset+7]))
			if w == 0 || h == 0 {
				return 0, 0, false
			}
			return w, h, true
		}
		offset += segLen
	}
	return 0, 0, false
}

func isJPEGSOFMarker(m byte) bool {
	if m < 0xC0 || m > 0xCF {
		return false
	}
	return m != 0xC4 && m != 0xC8 && m != 0xCC
}

func detectWebP(data []byte) (int, int, bool) {
	if len(data) < 20 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, false
	}
	switch string(data[12:16]) {
	case "VP8 ":
		if len(data) < 30 || (data[20]&0x01) != 0 || data[23] != 0x9D || data[24] != 0x01 || data[25] != 0x2A {
			return 0, 0, false
		}
		w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3FFF)
		h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3FFF)
		if w == 0 || h == 0 {
			return 0, 0, false
		}
		return w, h, true
	case "VP8L":
		if len(data) < 25 || data[20] != 0x2F {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		w := int(bits&0x3FFF) + 1
		h := int((bits>>14)&0x3FFF) + 1
		return w, h, true
	case "VP8X":
		if len(data) < 30 {
			return 0, 0, false
		}
		w := int(uint32(data[24])|uint32(data[25])<<8|uint32(data[26])<<16) + 1
		h := int(uint32(data[27])|uint32(data[28])<<8|uint32(data[29])<<16) + 1
		if w == 0 || h == 0 {
			return 0, 0, false
		}
		return w, h, true
	default:
		return 0, 0, false
	}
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
	ct, ext, w, h, ok := detectFeedbackImageInfo(data)
	if !ok {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: only PNG, JPEG, and WebP images are supported", ErrInvalidScreenshot)
	}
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
