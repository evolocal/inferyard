package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// StartupLogTruncatedSep separates head and tail slices in truncated startup logs.
const StartupLogTruncatedSep = "\n...\n"

// NormalizeBoolToggle normalizes boolean toggle strings to on/off/auto.
func NormalizeBoolToggle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "enabled", "yes":
		return "on"
	case "0", "false", "off", "disabled", "no":
		return "off"
	case "auto":
		return "auto"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// LoopbackEndpoint rewrites wildcard bind hosts (0.0.0.0, ::) to 127.0.0.1 for
// local HTTP health and control requests while preserving scheme, port, and path.
func LoopbackEndpoint(endpoint string) string {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	if host := u.Hostname(); host != "0.0.0.0" && host != "::" {
		return trimmed
	}
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort("127.0.0.1", port)
	} else {
		u.Host = "127.0.0.1"
	}
	return u.String()
}

func postJSONBestEffort(ctx context.Context, endpoint, path, body string, timeout time.Duration) error {
	base := strings.TrimRight(LoopbackEndpoint(endpoint), "/")
	if base == "" {
		return fmt.Errorf("engine: empty endpoint")
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if body == "" {
		body = "{}"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	target := base + "/" + strings.TrimLeft(path, "/")
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: timeout,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("engine: POST %s returned HTTP %d", target, resp.StatusCode)
	}
	return nil
}

func extractFlagTable(
	args []string,
	table map[string][]string,
	bareBoolFlags map[string]bool,
	pureBoolFlags map[string]bool,
	out map[string]string,
) {
	flagToKey := make(map[string]string, len(table)*2)
	for key, flags := range table {
		for _, fl := range flags {
			flagToKey[fl] = key
		}
	}
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		flag, inline, hasEq := strings.Cut(raw, "=")
		key, ok := flagToKey[flag]
		if !ok {
			continue
		}
		if hasEq {
			if inline != "" {
				out[key] = inline
			}
			continue
		}
		if pureBoolFlags[flag] {
			out[key] = "on"
			continue
		}
		if i+1 < len(args) && (!strings.HasPrefix(args[i+1], "-") || isNumericFlagVal(args[i+1])) {
			i++
			out[key] = strings.TrimSpace(args[i])
			continue
		}
		if bareBoolFlags[flag] {
			out[key] = "on"
		}
	}
}

func isNumericFlagVal(s string) bool {
	return len(s) >= 2 && s[0] == '-' && s[1] >= '0' && s[1] <= '9'
}

func pathBasename(raw string) string {
	return filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"))
}

func parsePositiveIntString(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || n <= 0 {
		return "", false
	}
	return strconv.FormatInt(n, 10), true
}

func normalizeSpecTypeList(raw string) string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.ToLower(strings.TrimSpace(p)); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

const maxByteSizeFloat = float64(1 << 63)

func parseByteSize(raw string) (float64, bool) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if s == "" {
		return 0, false
	}
	units := []struct {
		suffix string
		mult   float64
	}{
		{"TIB", 1024 * 1024 * 1024 * 1024},
		{"GIB", 1024 * 1024 * 1024},
		{"MIB", 1024 * 1024},
		{"KIB", 1024},
		{"TB", 1024 * 1024 * 1024 * 1024},
		{"GB", 1024 * 1024 * 1024},
		{"MB", 1024 * 1024},
		{"KB", 1024},
		{"B", 1},
	}
	mult := 1.0
	numStr := s
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			numStr = strings.TrimSpace(s[:len(s)-len(u.suffix)])
			mult = u.mult
			break
		}
	}
	v, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	bytes := v * mult
	if math.IsNaN(bytes) || math.IsInf(bytes, 0) || bytes >= maxByteSizeFloat {
		return 0, false
	}
	return bytes, true
}

func parseGigabytes(raw string) (float64, bool) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if s == "" {
		return 0, false
	}
	for _, suf := range []string{"GIB", "GB", "G"} {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSpace(s[:len(s)-len(suf)])
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func formatGiBFromBytes(b int64) string {
	gb := float64(b) / (1024 * 1024 * 1024)
	rounded := math.Round(gb*100) / 100
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}

func asInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x < float64(math.MinInt64) || x >= maxByteSizeFloat || math.Trunc(x) != x {
			return 0, false
		}
		return int64(x), true
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
		return 0, false
	default:
		return 0, false
	}
}

func asPosInt(v any) (int64, bool) {
	n, ok := asInt64(v)
	return n, ok && n > 0
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok && m != nil
}

func asSlice(v any) ([]any, bool) {
	s, ok := v.([]any)
	return s, ok
}

func decodeEndpointJSON(endpoint any) map[string]any {
	rec, ok := asMap(endpoint)
	if !ok || rec["available"] != true {
		return nil
	}
	if bodyMap, ok := asMap(rec["body"]); ok {
		return bodyMap
	}
	raw, ok := rec["body"].(string)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return nil
	}
	return parsed
}

func readBoundedJSONObject(filePath string, maxBytes int64) map[string]any {
	if strings.TrimSpace(filePath) == "" || maxBytes <= 0 {
		return nil
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxBytes {
		return nil
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return nil
	}
	return parsed
}

func lastSubmatch(re *regexp.Regexp, text string) string {
	matches := re.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return ""
	}
	last := matches[len(matches)-1]
	if len(last) < 2 {
		return ""
	}
	return strings.TrimSpace(last[1])
}
