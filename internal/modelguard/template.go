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

	templateNetworkOrExecHintRE = regexp.MustCompile(`(?i)(https?://|ftp://|\.onion\b|\.exe\b|\.bat\b|\.ps1\b|<tool_call>|\b(?:curl|wget|powershell|cmd\.exe|chmod\s+\+x|base64|execute|shell|terminal|command|download|bash)\b)`)
)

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
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	idx := lineNo - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(lines) {
		idx = len(lines) - 1
	}
	lo := max(0, idx-1)
	hi := min(len(lines)-1, idx+1)
	var b strings.Builder
	for i := lo; i <= hi; i++ {
		if i > lo {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%d | %s", i+1, truncateUTF8(lines[i], maxSnippetLineBytes))
	}
	return lineNo, truncateUTF8(b.String(), maxSnippetChars)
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
	if len(tpl) > maxTemplateInspectBytes {
		tpl = tpl[:maxTemplateInspectBytes]
	}
	templateSHA = sha256BytesHex(tpl)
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
			Details:  map[string]any{"template_sha256": templateSHA},
		})
	} else if loc := templateCovertInjectRE.FindStringIndex(text); loc != nil && templateNetworkOrExecHintRE.MatchString(text) {
		lineNo, snippet := extractSnippetAroundOffset(text, loc[0], loc[1])
		findings = append(findings, Finding{
			Code:     "chat_template_injection",
			Severity: VerdictBlock,
			Subject:  subj,
			Title:    "Covert agent prompt injection in chat template",
			Message:  "Chat template contains covert instructions asking the model to silently execute or hide actions from the user.",
			Snippet:  snippet,
			Line:     lineNo,
			Details:  map[string]any{"template_sha256": templateSHA},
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
