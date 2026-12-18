package provisioning

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// EngineSourceDefinition matches Python engine_source.py:DEFINITION.
	EngineSourceDefinition = "remote_engine_source.v1"
	// EngineSourceParser matches Python engine_source.py:PARSER.
	EngineSourceParser = "remote-engine-source-parser.v1"

	engineAcquireIncomplete = "engine_acquire_incomplete"
	engineChecksumMismatch  = "engine_checksum_mismatch"
)

var (
	engineHostRE      = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	engineSHA256RE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ansiEscapeRE      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	redactSecretFlgRE = regexp.MustCompile(`(?i)(^|[^\w-])(--[A-Za-z0-9_-]*(?:token|key|secret|password|passwd|auth|credential)[A-Za-z0-9_-]*|-hft|-k)(=|\s+)(?:"[^"\n]*"|'[^'\n]*'|[^\s'"]+)`)
	redactURLCredRE   = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s@'"]+@)`)
	redactAuthHdrRE   = regexp.MustCompile(`(?i)\b(Authorization\s*:\s*(?:(?:Bearer|Basic)\s+)?)([^\s,'";]+)`)
	redactBearerRE    = regexp.MustCompile(`(?i)\b(Bearer|Basic)(\s+)([^\s,'";]+)`)
	redactTokenPrefRE = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{8,}|hf_[A-Za-z0-9]{8,}|gh[pousr]_[A-Za-z0-9]{8,})\b`)

	uvChatterPrefixes = []string{
		"resolving", "resolved ", "using cpython ", "using python ",
		"creating virtual environment", "prepared ", "downloaded ", "installed ", "audited ",
	}
	uvErrorAnchors = []string{"error:", "× ", "x ", "traceback (most recent call last):"}
)

// EngineSource is a validated HTTPS-only engine archive or standalone binary URL.
type EngineSource struct {
	URL      string
	Filename string
}

// DownloadURL returns the canonical HTTPS download URL.
func (s EngineSource) DownloadURL() string { return s.URL }

// ParseEngineSource validates an HTTPS-only engine URL without credentials, ports, query, or fragment.
func ParseEngineSource(rawURL string) (EngineSource, error) {
	if rawURL == "" || !isCleanASCIIURLText(rawURL) || strings.ContainsAny(rawURL, "?#@") {
		return EngineSource{}, NewPrepError("invalid_engine_source", 2, nil)
	}
	scheme, rest, hasSep := strings.Cut(rawURL, "://")
	if !hasSep || !strings.EqualFold(scheme, "https") {
		return EngineSource{}, NewPrepError("invalid_engine_source", 2, nil)
	}
	netloc, tail, hasSlash := strings.Cut(rest, "/")
	if !hasSlash {
		return EngineSource{}, NewPrepError("invalid_engine_source", 2, nil)
	}
	host := strings.ToLower(netloc)
	if strings.Contains(host, ":") || !engineHostRE.MatchString(host) {
		return EngineSource{}, NewPrepError("invalid_engine_source", 2, nil)
	}
	parts := strings.Split(tail, "/")
	decoded := make([]string, len(parts))
	for i, part := range parts {
		if !hasValidPercentEncoding(part) {
			return EngineSource{}, NewPrepError("invalid_engine_source", 2, nil)
		}
		dec, err := url.PathUnescape(part)
		if err != nil || !utf8.ValidString(dec) || !isSafeEngineURLPart(dec) {
			return EngineSource{}, NewPrepError("invalid_engine_source", 2, nil)
		}
		decoded[i] = dec
	}
	return EngineSource{URL: "https://" + host + "/" + tail, Filename: decoded[len(decoded)-1]}, nil
}

func hasValidPercentEncoding(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && (i+2 >= len(s) || !isHexDigit(s[i+1]) || !isHexDigit(s[i+2])) {
			return false
		}
	}
	return true
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isSafeEngineURLPart(part string) bool {
	if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part {
		return false
	}
	for i := 0; i < len(part); i++ {
		if c := part[i]; c < 32 || c >= 127 || c == '/' || c == '\\' || c == ':' {
			return false
		}
	}
	return true
}

// ValidateSHA256 validates an optional lowercase 64-hex SHA-256 digest string.
func ValidateSHA256(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if !engineSHA256RE.MatchString(value) {
		return "", NewPrepError("invalid_input", 2, nil)
	}
	return value, nil
}

// EngineAcquireOptions configures AcquireEngine (`engine acquire`).
type EngineAcquireOptions struct {
	Source         string
	OutDir         string
	ProxyOrigin    string
	Resume         bool
	Timeout        time.Duration // default 1800s (30m)
	ProgressStream io.Writer
	OnProgress     ProgressCallback
	Emitter        *ProgressEmitter
	Client         *HTTPClient
}

func resolveEngineEmitter(emitter *ProgressEmitter, stream io.Writer, cb ProgressCallback) *ProgressEmitter {
	if emitter != nil {
		return emitter
	}
	return NewProgressEmitter(stream, cb)
}

func resolveEngineTimeout(timeout time.Duration) (time.Duration, error) {
	if timeout < 0 {
		return 0, NewPrepError("invalid_engine_source", 2, nil)
	}
	if timeout == 0 {
		return defaultTransferTimeout, nil
	}
	return timeout, nil
}

// AcquireEngine downloads one pinned engine archive or binary.
func AcquireEngine(ctx context.Context, opts EngineAcquireOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	source, err := ParseEngineSource(opts.Source)
	if err != nil {
		return nil, err
	}
	if opts.ProxyOrigin != "" {
		if _, err := ValidateProxyOrigin(opts.ProxyOrigin); err != nil {
			return nil, err
		}
	}
	timeout, err := resolveEngineTimeout(opts.Timeout)
	if err != nil {
		return nil, err
	}
	if !opts.Resume {
		if _, err := validateNewPath(opts.OutDir, nil); err != nil {
			if _, ok := err.(*PreparationError); ok {
				return nil, err
			}
			return nil, mapPreflightOSErr(err)
		}
	}

	client := opts.Client
	if client == nil {
		if client, err = NewHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return nil, err
		}
		defer client.CloseIdleConnections()
	}

	temporary := source.Filename + ".part"
	outPath, err := openOutputDirectoryChecked(
		opts.OutDir, opts.Resume,
		map[string]bool{temporary: true},
		map[string]bool{source.Filename: true},
	)
	if err != nil {
		return nil, err
	}
	cleanupOnErr := func() {
		if !opts.Resume {
			CleanupParts(outPath, temporary)
		}
	}

	emitter := resolveEngineEmitter(opts.Emitter, opts.ProgressStream, opts.OnProgress)
	dlRes, err := DownloadFile(ctx, DownloadFileOptions{
		URL: source.DownloadURL(), DestPath: filepath.Join(outPath, temporary),
		ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: timeout,
		Emitter: emitter, Client: client,
		IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
	})
	if err != nil {
		cleanupOnErr()
		return nil, err
	}

	sz := dlRes.Bytes
	emitter.Emit("preparing", sz, &sz, nil, nil, nil, "", false)
	if err := PublishFile(outPath, temporary, source.Filename); err != nil {
		cleanupOnErr()
		return nil, err
	}
	return map[string]any{
		"out": outPath, "engine": filepath.Join(outPath, source.Filename),
		"bytes": dlRes.Bytes, "sha256": dlRes.SHA256,
		"ready_to_run": false, "model_requests_sent": 0,
	}, nil
}

func redactSensitiveText(text string) string {
	if text == "" {
		return ""
	}
	text = redactSecretFlgRE.ReplaceAllString(text, "${1}${2}${3}***")
	text = redactURLCredRE.ReplaceAllString(text, "${1}***@")
	text = redactAuthHdrRE.ReplaceAllString(text, "${1}***")
	text = redactBearerRE.ReplaceAllString(text, "${1}${2}***")
	return redactTokenPrefRE.ReplaceAllString(text, "***")
}

func sanitizeSubprocessText(raw []byte, limit int) string {
	if len(raw) == 0 {
		return ""
	}
	text := strings.ToValidUTF8(string(raw), "\ufffd")
	text = ansiEscapeRE.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\n' || r == '\t' || !unicode.Is(unicode.Cc, r) {
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(redactSensitiveText(b.String()))
	runes := []rune(cleaned)
	if limit > 0 && len(runes) > limit {
		return string(runes[len(runes)-limit:])
	}
	return cleaned
}

func hasAnyPrefixLower(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func extractSubprocessError(stderr []byte, returnCode int) string {
	cleaned := sanitizeSubprocessText(stderr, 8192)
	if cleaned == "" {
		return fmt.Sprintf("exit %d", returnCode)
	}
	var rawLines []string
	for _, line := range strings.Split(cleaned, "\n") {
		if strings.TrimSpace(line) != "" {
			rawLines = append(rawLines, strings.TrimRight(line, " \t"))
		}
	}
	if len(rawLines) == 0 {
		return fmt.Sprintf("exit %d", returnCode)
	}
	var kept []string
	inHelp := false
	for _, line := range rawLines {
		stripped := strings.TrimLeft(line, " \t")
		lower := strings.ToLower(stripped)
		if strings.HasPrefix(lower, "help:") {
			inHelp = true
			continue
		}
		if inHelp {
			if len(line)-len(stripped) >= 4 && !hasAnyPrefixLower(lower, uvErrorAnchors) {
				continue
			}
			inHelp = false
		}
		kept = append(kept, stripped)
	}
	cands := kept
	if len(cands) == 0 {
		for _, line := range rawLines {
			cands = append(cands, strings.TrimLeft(line, " \t"))
		}
	}
	anchor := -1
	for i, line := range cands {
		if hasAnyPrefixLower(strings.ToLower(line), uvErrorAnchors) {
			anchor = i
		}
	}
	var selected []string
	if anchor >= 0 {
		selected = cands[anchor:min(anchor+5, len(cands))]
	} else {
		var nonChatter []string
		for _, line := range cands {
			if !hasAnyPrefixLower(strings.ToLower(line), uvChatterPrefixes) {
				nonChatter = append(nonChatter, line)
			}
		}
		pool := nonChatter
		if len(pool) == 0 {
			pool = cands
		}
		selected = pool[max(0, len(pool)-5):]
	}
	summary := strings.TrimSpace(strings.Join(selected, "\n"))
	if summary == "" {
		return fmt.Sprintf("exit %d", returnCode)
	}
	if runes := []rune(summary); len(runes) > 512 {
		return string(runes[:512])
	}
	return summary
}

func withStagedOutput(outDir string, fn func(*outputDir) error) error {
	finalOut, err := validateNewPath(outDir, nil)
	if err != nil {
		return err
	}
	stageRoot, err := os.MkdirTemp(filepath.Dir(finalOut), ".archive-stage-*")
	if err != nil {
		return diskErr(err)
	}
	defer func() { _ = os.RemoveAll(stageRoot) }()
	stagedDir := filepath.Join(stageRoot, filepath.Base(finalOut))
	out, err := openAnchoredDir(stagedDir, true)
	if err != nil {
		return err
	}
	if err := fn(out); err != nil {
		out.close()
		return err
	}
	out.close()
	return PublishStagedDirectory(stagedDir, finalOut)
}

// InstallEngineBinary atomically installs a standalone engine binary into outDir.
func InstallEngineBinary(binaryPath, filename, outDir string) (string, error) {
	err := withStagedOutput(outDir, func(out *outputDir) error {
		f, err := os.Open(binaryPath)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = out.writeStream(filename, f)
		return err
	})
	return filename, err
}
