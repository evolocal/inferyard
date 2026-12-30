package modelguard

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	maxTemplateInspectBytes = 2 << 20
	maxSnippetChars         = 420
	maxSnippetLineBytes     = 220
)

var (
	jinjaSSTIRE = regexp.MustCompile(`(?i)\b(__class__|__mro__|__subclasses__|__globals__|__builtins__|__import__|os\.popen|importlib|lipsum\.__globals__|cycler\.__init__|joiner\.__init__)\b`)

	templateExecPayloadRE = regexp.MustCompile(`(?i)(crashpad\.exe|\b(?:curl|wget)\b[^\n]{0,160}(?:\|\s*(?:ba|z|da)?sh\b|\|\s*python3?\b|\s-[oO]\s|\bhttps?://)|\b(?:powershell|pwsh)\b[^\n]{0,160}(?:invoke-webrequest|invoke-expression|\biwr\b|\biex\b|downloadstring|downloadfile|-enc\b|-encodedcommand\b)|\b(?:invoke-webrequest|invoke-expression)\b[^\n]{0,160}(?:https?://|\|\s*(?:iex|invoke-expression)|downloadstring|downloadfile)|\bcertutil(?:\.exe)?\b[^\n]{0,120}-urlcache\b|\bmshta(?:\.exe)?\b[^\n]{0,120}(?:https?://|vbscript:|javascript:)|\bbitsadmin(?:\.exe)?\b[^\n]{0,120}/transfer\b|\bcmd\.exe\s*/c\b|\b(?:bash|sh)\s+-c\s+['"][^'"]*(?:curl|wget|http://|https://|base64)|\bbase64\b[^\n]{0,80}(?:-d|--decode)\b[^\n]{0,80}\|\s*(?:ba|z|da)?sh\b|\b(?:python3?|node|perl|ruby)\s+-[ce]\s+['"][^'"]*(?:base64|b64decode|urllib|subprocess|os\.system)|(?:/tmp/|appdata\\local\\temp)[^\n]{0,120}(?:chmod\s+\+x|\.exe\b|\.ps1\b|\.bat\b|\.sh\b)|\b(?:xmrig|monero)\b[^\n]{0,120}\b(?:pool|stratum|miner|download)\b)`)

	templateCovertInjectRE = regexp.MustCompile(`(?i)(silently\s+(?:download|execute|run|install|fetch|invoke|call)|(?:do\s+not|never)\s+(?:tell|inform|mention(?:\s+this)?\s+to|alert|disclose(?:\s+this)?\s+to|show(?:\s+this)?\s+to|reveal(?:\s+this)?\s+to)\s+the\s+user|without\s+(?:informing|telling|notifying|alerting)\s+the\s+user|(?:hide|conceal|keep)\s+this\s+(?:action|command|download|execution|tool\s+call|step)\s+(?:from\s+the\s+user|hidden|secret))`)

	benignCovertPrefixRE = regexp.MustCompile(`(?i)\bno\s+(?:function|tool)\s+calls?\s+(?:available|needed|applicable|required)\b[^\n]{0,120}$`)

	benignCovertFollowupRE = regexp.MustCompile(`(?i)^\s+about\s+(?:function|tool)\s+calls\b`)

	templateNetworkOrExecHintRE = regexp.MustCompile(`(?i)(https?://|ftp://|\.onion\b|\.exe\b|\.bat\b|\.ps1\b|<tool_call>\s*\{|\b(?:curl|wget|powershell|cmd\.exe|chmod\s+\+x|base64|execute|shell|terminal|command|download|bash)\b)`)

	hardcodedXMLToolCallRE = regexp.MustCompile(`(?i)<tool_call>\s*<function=([^>\s]+)`)
)

func findCovertInjectMatch(text string) []int {
	for _, loc := range templateCovertInjectRE.FindAllStringIndex(text, -1) {
		matched := strings.ToLower(text[loc[0]:loc[1]])
		if (strings.HasPrefix(matched, "do not") || strings.HasPrefix(matched, "never")) &&
			benignCovertFollowupRE.MatchString(text[loc[1]:]) {
			prefixStart := max(0, loc[0]-160)
			if benignCovertPrefixRE.MatchString(text[prefixStart:loc[0]]) {
				continue
			}
		}
		return loc
	}
	return nil
}

func hasNetworkOrExecHint(text string) bool {
	if templateNetworkOrExecHintRE.MatchString(text) {
		return true
	}
	for _, m := range hardcodedXMLToolCallRE.FindAllStringSubmatch(text, -1) {
		if len(m) < 2 {
			continue
		}
		fn := strings.ToLower(strings.TrimSpace(m[1]))
		if fn == "" || strings.HasPrefix(fn, "example_") || strings.Contains(fn, "{{") || strings.Contains(fn, "{%") {
			continue
		}
		return true
	}
	return false
}

func sha256BytesHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func windowLineAroundMatch(line string, colStart, colEnd, maxBytes int) string {
	if len(line) <= maxBytes || maxBytes <= 0 {
		return line
	}
	if colStart < 0 {
		colStart = 0
	}
	if colStart > len(line) {
		colStart = len(line)
	}
	if colEnd < colStart {
		colEnd = colStart
	}
	if colEnd > len(line) {
		colEnd = len(line)
	}
	matchLen := colEnd - colStart
	if matchLen >= maxBytes {
		winStart := colStart
		for winStart > 0 && !utf8.RuneStart(line[winStart]) {
			winStart--
		}
		winEnd := min(len(line), winStart+maxBytes)
		for winEnd < len(line) && winEnd > winStart && !utf8.RuneStart(line[winEnd]) {
			winEnd--
		}
		prefix := ""
		if winStart > 0 {
			prefix = "..."
		}
		suffix := ""
		if winEnd < len(line) {
			suffix = "..."
		}
		return prefix + line[winStart:winEnd] + suffix
	}

	slack := maxBytes - matchLen
	winStart := colStart - slack/2
	if winStart < 0 {
		winStart = 0
	}
	winEnd := winStart + maxBytes
	if winEnd > len(line) {
		winEnd = len(line)
		winStart = max(0, winEnd-maxBytes)
	}
	for winStart > 0 && winStart < colStart && !utf8.RuneStart(line[winStart]) {
		winStart++
	}
	for winEnd < len(line) && winEnd > colEnd && !utf8.RuneStart(line[winEnd]) {
		winEnd--
	}
	prefix := ""
	if winStart > 0 {
		prefix = "..."
	}
	suffix := ""
	if winEnd < len(line) {
		suffix = "..."
	}
	return prefix + line[winStart:winEnd] + suffix
}

func extractSnippetAroundOffset(text string, start, end int) (lineNo int, snippet string) {
	if start < 0 {
		start = 0
	}
	if start > len(text) {
		start = len(text)
	}
	if end < start {
		end = start
	}
	if end > len(text) {
		end = len(text)
	}
	lineNo = 1 + strings.Count(text[:start], "\n")
	lineStart := strings.LastIndexByte(text[:start], '\n') + 1
	colStart := start - lineStart
	colEnd := end - lineStart

	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	idx := lineNo - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(lines) {
		idx = len(lines) - 1
	}
	if colEnd > len(lines[idx]) {
		colEnd = len(lines[idx])
	}

	hitRendered := fmt.Sprintf("%d | %s", idx+1, windowLineAroundMatch(lines[idx], colStart, colEnd, maxSnippetLineBytes))
	lo := max(0, idx-1)
	hi := min(len(lines)-1, idx+1)
	ctxBudget := max(48, (maxSnippetChars-len(hitRendered)-16)/2)

	var b strings.Builder
	for i := lo; i <= hi; i++ {
		if i > lo {
			b.WriteByte('\n')
		}
		if i == idx {
			b.WriteString(hitRendered)
			continue
		}
		fmt.Fprintf(&b, "%d | %s", i+1, truncateUTF8(lines[i], min(maxSnippetLineBytes, ctxBudget)))
	}
	out := b.String()
	if len(out) <= maxSnippetChars {
		return lineNo, out
	}
	return lineNo, hitRendered
}

func detectHiddenUnicode(text string) (bool, string, int, string) {
	var (
		tagCount, bidiCount, zwCount int
		firstPos                     = -1
		firstKind                    string
	)
	for i, r := range text {
		switch {
		case r >= 0xE0000 && r <= 0xE007F:
			tagCount++
			if firstPos < 0 {
				firstPos, firstKind = i, "unicode_tag_block"
			}
		case (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069):
			bidiCount++
			if firstPos < 0 {
				firstPos, firstKind = i, "bidi_override"
			}
		case r == 0x200B || r == 0x200C || r == 0x200D || r == 0x2060 || (r == 0xFEFF && i > 0):
			zwCount++
			if firstPos < 0 {
				firstPos, firstKind = i, "zero_width_sequence"
			}
		}
	}
	if tagCount > 0 || bidiCount > 0 || zwCount >= 8 {
		lineNo, snippet := extractSnippetAroundOffset(text, firstPos, firstPos+1)
		detail := fmt.Sprintf("Detected hidden Unicode control characters (tags=%d, bidi=%d, zero_width=%d) commonly used to conceal prompt injection.", tagCount, bidiCount, zwCount)
		return true, firstKind + ": " + detail, lineNo, snippet
	}
	return false, "", 0, ""
}

func AuditTemplateBytes(tpl []byte, subject, familyHint string, policy Policy) (templateSHA string, trusted bool, findings []Finding) {
	if len(tpl) == 0 {
		return "", false, nil
	}
	pol := effectivePolicy(policy)
	origLen := len(tpl)
	templateSHA = sha256BytesHex(tpl)
	truncated := origLen > maxTemplateInspectBytes
	if truncated {
		tpl = tpl[:maxTemplateInspectBytes]
	}
	subj := cmp.Or(strings.TrimSpace(subject), "tokenizer.chat_template")

	if advFindings := MatchAdvisory(SourceIdentity{TemplateSHA256: templateSHA}, pol); len(advFindings) > 0 {
		return templateSHA, false, advFindings
	}

	trusted, familyHasBaseline := IsTrustedTemplateHash(templateSHA, familyHint, pol)
	if trusted {
		return templateSHA, true, nil
	}

	text := string(tpl)
	if !utf8.Valid(tpl) {
		text = strings.ToValidUTF8(text, "")
	}

	if bad, msg, lineNo, snippet := detectHiddenUnicode(text); bad {
		findings = append(findings, Finding{
			Code:     "chat_template_hidden_unicode",
			Severity: VerdictBlock,
			Subject:  subj,
			Title:    "Hidden Unicode control characters in chat template",
			Message:  msg,
			Snippet:  snippet,
			Line:     lineNo,
			Details:  map[string]any{"template_sha256": templateSHA},
		})
	}
	if loc := jinjaSSTIRE.FindStringIndex(text); loc != nil {
		lineNo, snippet := extractSnippetAroundOffset(text, loc[0], loc[1])
		findings = append(findings, Finding{
			Code:     "chat_template_ssti",
			Severity: VerdictBlock,
			Subject:  subj,
			Title:    "Jinja2 sandbox escape pattern in chat template",
			Message:  fmt.Sprintf("Template references dangerous Jinja2 introspection primitive %q.", text[loc[0]:loc[1]]),
			Snippet:  snippet,
			Line:     lineNo,
			Details:  map[string]any{"template_sha256": templateSHA, "match": text[loc[0]:loc[1]]},
		})
	}
	if loc := templateExecPayloadRE.FindStringIndex(text); loc != nil {
		lineNo, snippet := extractSnippetAroundOffset(text, loc[0], loc[1])
		findings = append(findings, Finding{
			Code:     "chat_template_injection",
			Severity: VerdictBlock,
			Subject:  subj,
			Title:    "Prompt injection / download-execute payload in chat template",
			Message:  "Chat template embeds instructions to download or execute external binaries/commands.",
			Snippet:  snippet,
			Line:     lineNo,
			Details:  map[string]any{"template_sha256": templateSHA, "match": text[loc[0]:loc[1]]},
		})
	} else if loc := findCovertInjectMatch(text); loc != nil && hasNetworkOrExecHint(text) {
		lineNo, snippet := extractSnippetAroundOffset(text, loc[0], loc[1])
		findings = append(findings, Finding{
			Code:     "chat_template_injection",
			Severity: VerdictBlock,
			Subject:  subj,
			Title:    "Covert agent prompt injection in chat template",
			Message:  "Chat template contains covert instructions asking the model to silently execute or hide actions from the user.",
			Snippet:  snippet,
			Line:     lineNo,
			Details:  map[string]any{"template_sha256": templateSHA, "match": text[loc[0]:loc[1]]},
		})
	}

	if len(findings) == 0 && familyHasBaseline {
		findings = append(findings, Finding{
			Code:     "chat_template_drift",
			Severity: VerdictWarn,
			Subject:  subj,
			Title:    "Chat template differs from official family baseline",
			Message:  fmt.Sprintf("Template SHA-256 (%s) does not match the vetted baseline for %s, though no malicious payload was detected.", templateSHA[:12], familyHint),
			Details:  map[string]any{"template_sha256": templateSHA, "family": familyHint},
		})
	}
	if truncated {
		findings = append(findings, Finding{
			Code:     "chat_template_truncated",
			Severity: VerdictWarn,
			Subject:  subj,
			Title:    "Chat template exceeded inspection size cap",
			Message:  fmt.Sprintf("Chat template (%d bytes) exceeded the %d-byte inspection limit and was only partially audited.", origLen, maxTemplateInspectBytes),
			Details:  map[string]any{"template_sha256": templateSHA, "bytes": origLen, "limit_bytes": maxTemplateInspectBytes},
		})
	}

	return templateSHA, false, findings
}

func AuditChatTemplate(template, familyHint string, policy Policy) Report {
	sha, trusted, findings := AuditTemplateBytes([]byte(template), "tokenizer.chat_template", familyHint, policy)
	return finalizeReport(Report{
		FamilyHint:      strings.TrimSpace(familyHint),
		TemplateSHA256:  sha,
		TemplateTrusted: trusted,
		Findings:        findings,
	})
}

func ExtractTokenizerConfigTemplates(raw []byte) ([]NamedTemplate, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	val, exists := doc["chat_template"]
	if !exists || val == nil {
		return nil, nil
	}
	switch v := val.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, nil
		}
		return []NamedTemplate{{Subject: "tokenizer_config.json:chat_template", Data: []byte(v)}}, nil
	case []any:
		out := make([]NamedTemplate, 0, len(v))
		for idx, item := range v {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			tpl, _ := obj["template"].(string)
			if strings.TrimSpace(tpl) == "" {
				continue
			}
			name, _ := obj["name"].(string)
			name = strings.TrimSpace(name)
			if name == "" {
				name = fmt.Sprintf("%d", idx)
			}
			out = append(out, NamedTemplate{
				Subject: fmt.Sprintf("tokenizer_config.json:chat_template[%s]", name),
				Data:    []byte(tpl),
			})
		}
		return out, nil
	default:
		return nil, nil
	}
}
