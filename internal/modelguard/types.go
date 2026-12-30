package modelguard

import "encoding/json"

type Verdict string

const (
	VerdictPass  Verdict = "pass"
	VerdictWarn  Verdict = "warn"
	VerdictBlock Verdict = "block"

	PolicyDefinition    = "model-security-policy.v1"
	PolicySchemaVersion = 1
	ErrorCodeBlocked    = "model_security_blocked"
)

type Advisory struct {
	ID             string   `json:"id"`
	Status         string   `json:"status"`
	Severity       Verdict  `json:"severity"`
	Scope          string   `json:"scope"`
	Platform       string   `json:"platform,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Publisher      string   `json:"publisher,omitempty"`
	Revision       string   `json:"revision,omitempty"`
	SHA256         []string `json:"sha256,omitempty"`
	TemplateSHA256 []string `json:"template_sha256,omitempty"`
	Vector         string   `json:"vector,omitempty"`
	Summary        string   `json:"summary"`
	EvidenceURLs   []string `json:"evidence_urls,omitempty"`
	AddedAt        string   `json:"added_at"`
	RevokedReason  string   `json:"revoked_reason,omitempty"`
}

type TrustedTemplate struct {
	SHA256 string `json:"sha256"`
	Origin string `json:"origin,omitempty"`
	Bytes  int    `json:"bytes,omitempty"`
}

type Policy struct {
	SchemaVersion        int                          `json:"schema_version"`
	Definition           string                       `json:"definition"`
	Advisories           []Advisory                   `json:"advisories"`
	TrustedChatTemplates map[string][]TrustedTemplate `json:"trusted_chat_templates,omitempty"`
}

type SourceIdentity struct {
	Platform       string
	Repo           string
	Publisher      string
	Revision       string
	SourceURL      string
	ModelName      string
	FileSHA256s    []string
	TemplateSHA256 string
}

type Finding struct {
	Code         string         `json:"code"`
	Severity     Verdict        `json:"severity"`
	Subject      string         `json:"subject"`
	Title        string         `json:"title"`
	Message      string         `json:"message"`
	Snippet      string         `json:"snippet,omitempty"`
	Line         int            `json:"line,omitempty"`
	AdvisoryID   string         `json:"advisory_id,omitempty"`
	EvidenceURLs []string       `json:"evidence_urls,omitempty"`
	Details      map[string]any `json:"details,omitempty"`
}

type Report struct {
	Verdict         Verdict   `json:"verdict"`
	Target          string    `json:"target,omitempty"`
	ModelName       string    `json:"model_name,omitempty"`
	Format          string    `json:"format,omitempty"`
	FamilyHint      string    `json:"family_hint,omitempty"`
	TemplateSHA256  string    `json:"template_sha256,omitempty"`
	TemplateTrusted bool      `json:"template_trusted,omitempty"`
	CanOverride     bool      `json:"can_override"`
	Findings        []Finding `json:"findings,omitempty"`
}

type LocalInspectRequest struct {
	ModelPath          string
	ModelName          string
	Format             string
	FamilyHint         string
	SourceURL          string
	SourceRepo         string
	SourceRevision     string
	SourcePlatform     string
	SourceSHA256       string
	TemplateBytes      []byte
	TemplateSubject    string
	TemplatePreloaded  bool
	OllamaManifestPath string
}

type StagedFileRequest struct {
	PartPath       string
	TargetRelPath  string
	ModelName      string
	FamilyHint     string
	SourcePlatform string
	SourceRepo     string
	SourceRevision string
	SourceURL      string
	FileSHA256     string
	HasSafetensors bool
}

type NamedTemplate struct {
	Subject string
	Data    []byte
}

func (r Report) Blocked() bool { return r.Verdict == VerdictBlock }
func (r Report) Warned() bool  { return r.Verdict == VerdictWarn }

func (r Report) HasAdvisoryBlock() bool {
	for _, f := range r.Findings {
		if f.Severity == VerdictBlock && f.AdvisoryID != "" {
			return true
		}
	}
	return false
}

func (r Report) PrimaryFinding() (Finding, bool) {
	for _, f := range r.Findings {
		if f.Severity == VerdictBlock && f.AdvisoryID != "" {
			return f, true
		}
	}
	for _, f := range r.Findings {
		if f.Severity == VerdictBlock {
			return f, true
		}
	}
	if len(r.Findings) > 0 {
		return r.Findings[0], true
	}
	return Finding{}, false
}

func (r Report) ToMap() map[string]any {
	raw, err := json.Marshal(r)
	if err != nil {
		return map[string]any{"verdict": string(r.Verdict)}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{"verdict": string(r.Verdict)}
	}
	return out
}

func ReportFromMap(m map[string]any) (Report, bool) {
	if len(m) == 0 {
		return Report{}, false
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return Report{}, false
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil || r.Verdict == "" {
		return Report{}, false
	}
	return r, true
}
