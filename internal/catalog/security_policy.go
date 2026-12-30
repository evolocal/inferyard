package catalog

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
	"inferyard/internal/logging"
	"inferyard/internal/modelguard"
	"log/slog"
)

type AddSecurityAdvisoryOptions struct {
	ModelsDir      string
	ID             string
	Status         string
	Severity       modelguard.Verdict
	Scope          string
	Platform       string
	Repo           string
	Publisher      string
	Revision       string
	SHA256         []string
	TemplateSHA256 []string
	Vector         string
	Summary        string
	EvidenceURLs   []string
	AddedAt        string
	RevokedReason  string
	Now            func() time.Time
}

func parseBundleWithSecurity(raw []byte) (*RawCatalog, map[string][]RawEvidence, *modelguard.Policy, error) {
	bad := func(format string, args ...any) (*RawCatalog, map[string][]RawEvidence, *modelguard.Policy, error) {
		return nil, nil, nil, fmt.Errorf("invalid catalog bundle: "+format, args...)
	}
	root, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		if errors.Is(err, errNotJSONObject) {
			return bad("expected JSON object")
		}
		return nil, nil, nil, fmt.Errorf("parse catalog bundle: %w", err)
	}
	rawCat := asMap(root["catalog"])
	if rawCat == nil {
		return bad("missing catalog envelope")
	}
	rawEvDocs := map[string]map[string]any{}
	if root["evidence"] != nil {
		evMap := asMap(root["evidence"])
		if evMap == nil {
			return bad("evidence must be a JSON object")
		}
		for artID, rawEntries := range evMap {
			if rawEntries == nil {
				continue
			}
			entries, ok := rawEntries.([]any)
			if !ok {
				return bad("evidence[%s] must be an array", artID)
			}
			rawEvDocs[artID] = map[string]any{"schema_version": json.Number("1"), "definition": "model-evidence.v1", "artifact_id": artID, "entries": entries}
		}
	}
	if errs := ValidateCatalogRaw(rawCat, rawEvDocs); len(errs) > 0 {
		return bad("%s", strings.Join(errs[:min(len(errs), 5)], "; "))
	}
	var env bundleEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, nil, fmt.Errorf("decode catalog bundle: %w", err)
	}
	if err := applyBundleSecurityPolicy(env.Security); err != nil {
		return bad("%v", err)
	}
	if env.Evidence == nil {
		env.Evidence = map[string][]RawEvidence{}
	}
	return &env.Catalog, env.Evidence, env.Security, nil
}

func applyBundleSecurityPolicy(sec *modelguard.Policy) error {
	if sec == nil {
		return nil
	}
	if errs := modelguard.ValidatePolicy(*sec); len(errs) > 0 {
		return fmt.Errorf("security policy: %s", strings.Join(errs[:min(len(errs), 5)], "; "))
	}
	modelguard.SetRuntimePolicy(*sec)
	return nil
}

func loadModelsDirSecurityPolicy(modelsDir string) (*modelguard.Policy, error) {
	secPath := filepath.Join(modelsDir, "security-policy.json")
	if !isRegularFile(secPath) {
		return nil, nil
	}
	raw, err := os.ReadFile(secPath)
	if err != nil {
		return nil, fmt.Errorf("read security-policy.json: %w", err)
	}
	pol, err := modelguard.ParsePolicy(raw)
	if err != nil {
		return nil, err
	}
	return &pol, nil
}

func encodeCatalogBundleJSON(modelsDir string, catDoc map[string]any, evFiles []rawEvidenceFile) ([]byte, int, error) {
	evMap := make(map[string][]map[string]any, len(evFiles))
	for _, ef := range evFiles {
		if artID := asString(ef.Doc["artifact_id"]); artID != "" {
			if _, ok := ef.Doc["entries"].([]any); ok {
				evMap[artID] = mapSlice(ef.Doc["entries"])
			}
		}
	}
	secPolicy, err := loadModelsDirSecurityPolicy(modelsDir)
	if err != nil {
		return nil, 0, fmt.Errorf("load catalog security policy: %w", err)
	}
	raw, err := marshalIndentedJSON(struct {
		Catalog  map[string]any              `json:"catalog"`
		Evidence map[string][]map[string]any `json:"evidence"`
		Security *modelguard.Policy          `json:"security,omitempty"`
	}{Catalog: catDoc, Evidence: evMap, Security: secPolicy})
	if err != nil {
		return nil, 0, fmt.Errorf("encode catalog bundle: %w", err)
	}
	return raw, len(evMap), nil
}

func verifyCatalogSecurityPolicy(modelsDir string, rawCat map[string]any) []string {
	secPath := filepath.Join(modelsDir, "security-policy.json")
	if !isRegularFile(secPath) {
		return nil
	}
	raw, err := os.ReadFile(secPath)
	if err != nil {
		return []string{fmt.Sprintf("security-policy.json: %v", err)}
	}
	pol, err := modelguard.ParsePolicy(raw)
	if err != nil {
		return []string{fmt.Sprintf("security-policy.json: %v", err)}
	}
	errs := modelguard.ValidatePolicy(pol)
	if sch, sErr := schemas.Compile("security_policy"); sErr == nil {
		if doc, dErr := decodeJSONUseNumber(raw); dErr == nil {
			errs = append(errs, collectSchemaErrors(sch, doc, "security_policy")...)
		}
	}
	errs = append(errs, validateCatalogAgainstSecurityPolicy(rawCat, pol)...)
	return errs
}

func validateCatalogAgainstSecurityPolicy(rawCat map[string]any, pol modelguard.Policy) []string {
	var errs []string
	for _, fam := range mapSlice(rawCat["models"]) {
		famPub := asString(fam["publisher"])
		for _, art := range mapSlice(fam["artifacts"]) {
			aid := asString(art["id"])
			pub := cmp.Or(asString(art["publisher"]), famPub)
			errs = append(errs, checkCatalogSourcesAgainstPolicy(aid, pub, asString(art["sha256"]), asMap(art["sources"]), pol)...)
			for _, comp := range mapSlice(art["companion_files"]) {
				cid := aid + ".companion(" + cmp.Or(asString(comp["filename"]), asString(comp["role"])) + ")"
				errs = append(errs, checkCatalogSourcesAgainstPolicy(cid, pub, asString(comp["sha256"]), asMap(comp["sources"]), pol)...)
			}
		}
	}
	return errs
}

func checkCatalogSourcesAgainstPolicy(label, publisher, sha string, srcs map[string]any, pol modelguard.Policy) []string {
	var errs []string
	checkedSource := false
	for _, entry := range [][2]string{{"hf", "huggingface"}, {"modelscope", "modelscope"}} {
		src := asMap(srcs[entry[0]])
		if src == nil {
			continue
		}
		checkedSource = true
		findings := modelguard.MatchAdvisory(modelguard.SourceIdentity{
			Platform:    entry[1],
			Repo:        asString(src["repo"]),
			Publisher:   publisher,
			Revision:    asString(src["revision"]),
			FileSHA256s: []string{sha},
		}, pol)
		for _, f := range findings {
			if f.Severity == modelguard.VerdictBlock {
				errs = append(errs, fmt.Sprintf("%s.%s: blocked by security advisory %s (%s)", label, entry[0], f.AdvisoryID, f.Message))
			}
		}
	}
	if ps := asMap(srcs["polystrata"]); ps != nil {
		if gguf := asMap(ps["gguf_sources"]); gguf != nil {
			mainSHAs := cleanNonEmptyStrings([]string{sha, asString(gguf["sha256"])})
			draftSHAs := cleanNonEmptyStrings([]string{asString(gguf["draft_sha256"])})
			for _, psSrc := range []struct {
				field, platform, repo string
				shas                  []string
			}{
				{"polystrata.gguf_sources.huggingface_repo", "huggingface", asString(gguf["huggingface_repo"]), mainSHAs},
				{"polystrata.gguf_sources.modelscope_repo", "modelscope", asString(gguf["modelscope_repo"]), mainSHAs},
				{"polystrata.gguf_sources.draft_huggingface_repo", "huggingface", asString(gguf["draft_huggingface_repo"]), draftSHAs},
				{"polystrata.gguf_sources.draft_modelscope_repo", "modelscope", asString(gguf["draft_modelscope_repo"]), draftSHAs},
			} {
				if strings.TrimSpace(psSrc.repo) == "" && len(psSrc.shas) == 0 {
					continue
				}
				checkedSource = true
				findings := modelguard.MatchAdvisory(modelguard.SourceIdentity{
					Platform:    psSrc.platform,
					Repo:        psSrc.repo,
					Publisher:   publisher,
					FileSHA256s: psSrc.shas,
				}, pol)
				for _, f := range findings {
					if f.Severity == modelguard.VerdictBlock {
						errs = append(errs, fmt.Sprintf("%s.%s: blocked by security advisory %s (%s)", label, psSrc.field, f.AdvisoryID, f.Message))
					}
				}
			}
		}
	}
	if !checkedSource && (sha != "" || publisher != "") {
		findings := modelguard.MatchAdvisory(modelguard.SourceIdentity{
			Publisher:   publisher,
			FileSHA256s: []string{sha},
		}, pol)
		for _, f := range findings {
			if f.Severity == modelguard.VerdictBlock {
				errs = append(errs, fmt.Sprintf("%s: blocked by security advisory %s (%s)", label, f.AdvisoryID, f.Message))
			}
		}
	}
	return errs
}

func AddSecurityAdvisory(opts AddSecurityAdvisoryOptions) (string, modelguard.Advisory, error) {
	dir, err := resolveModelsDir(opts.ModelsDir)
	if err != nil {
		return "", modelguard.Advisory{}, err
	}
	secPath := filepath.Join(dir, "security-policy.json")
	pol := modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion,
		Definition:    modelguard.PolicyDefinition,
		Advisories:    []modelguard.Advisory{},
	}
	if isRegularFile(secPath) {
		loaded, lErr := modelguard.LoadPolicyFile(secPath)
		if lErr != nil {
			return "", modelguard.Advisory{}, lErr
		}
		pol = loaded
	}

	repo := strings.Trim(strings.TrimSpace(opts.Repo), "/")
	pub := strings.TrimSpace(opts.Publisher)
	rev := strings.ToLower(strings.TrimSpace(opts.Revision))
	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope == "" {
		switch {
		case repo != "" && rev != "":
			scope = "revision"
		case repo != "":
			scope = "repo"
		case pub != "":
			scope = "publisher"
		case len(opts.SHA256) > 0:
			scope = "sha256"
		case len(opts.TemplateSHA256) > 0:
			scope = "template_sha256"
		}
	}
	sev := opts.Severity
	if sev == "" {
		sev = modelguard.VerdictBlock
	}
	adv := modelguard.Advisory{
		ID:             strings.TrimSpace(opts.ID),
		Status:         cmp.Or(strings.ToLower(strings.TrimSpace(opts.Status)), "active"),
		Severity:       sev,
		Scope:          scope,
		Platform:       strings.ToLower(strings.TrimSpace(opts.Platform)),
		Repo:           repo,
		Publisher:      pub,
		Revision:       rev,
		SHA256:         cleanNonEmptyStrings(opts.SHA256),
		TemplateSHA256: cleanNonEmptyStrings(opts.TemplateSHA256),
		Vector:         strings.TrimSpace(opts.Vector),
		Summary:        strings.TrimSpace(opts.Summary),
		EvidenceURLs:   cleanNonEmptyStrings(opts.EvidenceURLs),
		AddedAt:        cmp.Or(strings.TrimSpace(opts.AddedAt), nowUTC(opts.Now).Format("2006-01-02")),
		RevokedReason:  strings.TrimSpace(opts.RevokedReason),
	}
	if adv.Platform == "" && (adv.Scope == "repo" || adv.Scope == "revision") {
		adv.Platform = "huggingface"
	}

	replaced := false
	for i := range pol.Advisories {
		if pol.Advisories[i].ID == adv.ID {
			pol.Advisories[i] = adv
			replaced = true
			break
		}
	}
	if !replaced {
		pol.Advisories = append(pol.Advisories, adv)
	}
	slices.SortFunc(pol.Advisories, func(a, b modelguard.Advisory) int {
		return cmp.Compare(a.ID, b.ID)
	})

	if errs := modelguard.ValidatePolicy(pol); len(errs) > 0 {
		return "", modelguard.Advisory{}, &evidence.ContractError{Field: "security_policy", Reason: strings.Join(errs, "; ")}
	}
	raw, err := marshalIndentedJSON(pol)
	if err != nil {
		return "", modelguard.Advisory{}, fmt.Errorf("encode security-policy.json: %w", err)
	}
	if _, err := modelguard.ParsePolicy(raw); err != nil {
		return "", modelguard.Advisory{}, err
	}
	if sch, sErr := schemas.Compile("security_policy"); sErr == nil {
		if doc, dErr := decodeJSONUseNumber(raw); dErr == nil {
			if schErrs := collectSchemaErrors(sch, doc, "security_policy"); len(schErrs) > 0 {
				return "", modelguard.Advisory{}, &evidence.ContractError{Field: "security_policy", Reason: strings.Join(schErrs, "; ")}
			}
		}
	}
	if err := writeFileAtomic(secPath, raw); err != nil {
		return "", modelguard.Advisory{}, fmt.Errorf("write %s: %w", secPath, err)
	}
	return secPath, adv, nil
}

func cleanNonEmptyStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func readAndCheckImportReport(reportPath string) (map[string]any, error) {
	reportDoc, err := readJSONObject(reportPath)
	if err != nil {
		return nil, fmt.Errorf("parse report %s: %w", reportPath, err)
	}
	if err := rejectImportSecurityOverride(reportDoc, filepath.Dir(reportPath)); err != nil {
		return nil, err
	}
	return reportDoc, nil
}

func rejectImportSecurityOverride(reportDoc map[string]any, baseDir string) error {
	if docHasSecurityOverride(reportDoc) {
		return &evidence.ContractError{Field: "security_override", Reason: "security_override_not_allowed"}
	}
	for _, trial := range mapSlice(reportDoc["trials"]) {
		if docHasSecurityOverride(trial) || runPathHasSecurityOverride(trial["run_path"], baseDir) {
			return &evidence.ContractError{Field: "security_override", Reason: "security_override_not_allowed"}
		}
	}
	for _, run := range mapSlice(reportDoc["runs"]) {
		src := asMap(run["source"])
		if docHasSecurityOverride(run) || runPathHasSecurityOverride(src["path"], baseDir) {
			return &evidence.ContractError{Field: "security_override", Reason: "security_override_not_allowed"}
		}
	}
	for _, candName := range []string{"preparation.json", "candidate.json"} {
		if doc := readJSONObjectFile(filepath.Join(baseDir, candName)); docHasSecurityOverride(doc) {
			return &evidence.ContractError{Field: "security_override", Reason: "security_override_not_allowed"}
		}
	}
	return nil
}

func docHasSecurityOverride(doc map[string]any) bool {
	if len(doc) == 0 {
		return false
	}
	if b, ok := doc["security_override"].(bool); ok && b {
		return true
	}
	if m := asMap(doc["model"]); m != nil {
		if b, ok := m["security_override"].(bool); ok && b {
			return true
		}
	}
	if cfg := asMap(doc["config"]); cfg != nil && docHasSecurityOverride(cfg) {
		return true
	}
	return false
}

func runPathHasSecurityOverride(runPathRaw any, baseDir string) bool {
	inputsDoc := readRunInputsMeta(runPathRaw, baseDir)
	if docHasSecurityOverride(inputsDoc) {
		return true
	}
	runPath := resolveCompanionPath(runPathRaw, baseDir)
	if runPath == "" {
		return false
	}
	info, err := os.Stat(runPath)
	if err != nil {
		return false
	}
	dir := runPath
	if !info.IsDir() {
		dir = filepath.Dir(runPath)
	}
	for _, name := range []string{"manifest.json", "preparation.json", "candidate.json", "inputs.json"} {
		p := filepath.Join(dir, name)
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			if !errors.Is(rErr, os.ErrNotExist) {
				logging.Component("catalog").Warn("read_run_override_probe_failed", slog.String("path", p), slog.String("error", rErr.Error()))
			}
			continue
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil && docHasSecurityOverride(obj) {
			return true
		}
	}
	return false
}
