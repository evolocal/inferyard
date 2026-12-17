package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

var (
	pinnedRevRE = regexp.MustCompile(`^[a-f0-9]{40}$`)

	trustedSourceHosts = map[string]bool{
		"huggingface.co": true,
		"modelscope.cn":  true,
	}

	supportedScorerVersions = map[string]bool{
		"phase2.v3": true,
		"phase2.v2": true,
		"phase2.v1": true,
	}
)

// VerifyReport mirrors the details payload of `inferyard catalog verify`.
type VerifyReport struct {
	ModelsDir     string   `json:"models_dir"`
	FamilyCount   int      `json:"family_count"`
	EvidenceCount int      `json:"evidence_count"`
	Errors        []string `json:"errors"`
}

func decodeRawJSONObject(raw []byte, label string) (map[string]any, error) {
	val, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", label, err)
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, fmt.Errorf("parse %s: expected JSON object", label)
	}
	return obj, nil
}

type rawEvidenceFile struct {
	FileName string
	Key      string
	Doc      map[string]any
}

func canonicalizeDir(dir string) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != "" {
		return resolved
	}
	return abs
}

// VerifyModelsDir validates modelsDir/catalog.json and modelsDir/evidence/*.json
// matching `cli/src/inferyard/application/catalog_cmd.py:_handle_verify`.
func VerifyModelsDir(modelsDir string) (VerifyReport, error) {
	dir := strings.TrimSpace(modelsDir)
	if dir == "" {
		dir = FindRepoModelsDir()
	}
	if dir == "" {
		return VerifyReport{}, fmt.Errorf("model catalog directory not found")
	}
	dir = canonicalizeDir(dir)
	catPath := filepath.Join(dir, "catalog.json")
	catBytes, err := os.ReadFile(catPath)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("read model catalog %s: %w", catPath, err)
	}
	rawCat, err := decodeRawJSONObject(catBytes, catPath)
	if err != nil {
		return VerifyReport{}, err
	}
	evFiles, err := loadRawEvidenceDir(filepath.Join(dir, "evidence"))
	if err != nil {
		return VerifyReport{}, err
	}
	errs := validateCatalogWithEvidenceFiles(rawCat, evFiles)
	familyCount := 0
	if models, ok := rawCat["models"].([]any); ok {
		familyCount = len(models)
	}
	return VerifyReport{
		ModelsDir:     dir,
		FamilyCount:   familyCount,
		EvidenceCount: len(evFiles),
		Errors:        errs,
	}, nil
}

func loadRawEvidenceDir(evidenceDir string) ([]rawEvidenceFile, error) {
	var out []rawEvidenceFile
	entries, err := os.ReadDir(evidenceDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, fmt.Errorf("read evidence dir %s: %w", evidenceDir, err)
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(evidenceDir, ent.Name())
		raw, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			return nil, fmt.Errorf("read evidence file %s: %w", ent.Name(), readErr)
		}
		doc, parseErr := decodeRawJSONObject(raw, fullPath)
		if parseErr != nil {
			return nil, parseErr
		}
		key := asString(doc["artifact_id"])
		if key == "" {
			key = strings.TrimSuffix(ent.Name(), ".json")
		}
		out = append(out, rawEvidenceFile{FileName: ent.Name(), Key: key, Doc: doc})
	}
	return out, nil
}

func validateCatalogWithEvidenceFiles(rawCatalog map[string]any, evFiles []rawEvidenceFile) []string {
	errs := ValidateCatalogRaw(rawCatalog, nil)
	if len(evFiles) == 0 {
		return errs
	}
	stripped := stripDerivedFields(rawCatalog)
	seenArtifacts, _ := validateRawFamilies(stripped)
	evSchema, schErr := compiledEvidenceSchema()
	if schErr != nil {
		return append(errs, fmt.Sprintf("evidence schema compiler error: %v", schErr))
	}
	majors, majErr := loadSuiteMajors()
	if majErr != nil {
		return append(errs, fmt.Sprintf("benchmark suite loader error: %v", majErr))
	}
	seenByKey := map[string]string{}
	for _, ef := range evFiles {
		if prev, dup := seenByKey[ef.Key]; dup {
			errs = append(errs, fmt.Sprintf("evidence[%s]: duplicate artifact_id across %s and %s", ef.Key, prev, ef.FileName))
		} else {
			seenByKey[ef.Key] = ef.FileName
		}
		errs = append(errs, validateSingleEvidenceDoc(ef.Key, ef.Doc, seenArtifacts, evSchema, majors)...)
	}
	if errs == nil {
		return []string{}
	}
	return errs
}

// ValidateCatalogRaw validates a raw catalog object and optional evidence documents
// matching `cli/src/inferyard/catalog/loader.py:validate_catalog`.
func ValidateCatalogRaw(rawCatalog map[string]any, rawEvidence map[string]map[string]any) []string {
	errs := []string{}
	if rawCatalog == nil {
		return append(errs, "catalog schema error at <root>: expected JSON object")
	}
	normCat, err := normalizeJSONValue(rawCatalog)
	if err != nil {
		return append(errs, fmt.Sprintf("catalog schema error at <root>: %v", err))
	}
	stripped := stripDerivedFields(asMap(normCat))
	if sch, schErr := compiledCatalogSchema(); schErr != nil {
		errs = append(errs, fmt.Sprintf("catalog schema compiler error: %v", schErr))
	} else {
		errs = append(errs, collectSchemaErrors(sch, stripped, "catalog")...)
	}
	seenArtifacts, famErrs := validateRawFamilies(stripped)
	errs = append(errs, famErrs...)
	if rawEvidence != nil {
		errs = append(errs, validateRawEvidenceMap(rawEvidence, seenArtifacts)...)
	}
	return errs
}

func normalizeJSONValue(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}

func stripDerivedFields(doc map[string]any) map[string]any {
	out := make(map[string]any, len(doc))
	for k, v := range doc {
		if strings.HasPrefix(k, "_") {
			continue
		}
		out[k] = v
	}
	rawModels, ok := out["models"].([]any)
	if !ok {
		return out
	}
	models := make([]any, len(rawModels))
	for i, item := range rawModels {
		fam, ok := item.(map[string]any)
		if !ok {
			models[i] = item
			continue
		}
		famCopy := copyMapExcept(fam, "curation_tier")
		if rawArts, ok := famCopy["artifacts"].([]any); ok {
			arts := make([]any, len(rawArts))
			for j, aItem := range rawArts {
				art, ok := aItem.(map[string]any)
				if !ok {
					arts[j] = aItem
					continue
				}
				arts[j] = copyMapExcept(art, "evidence", "curation_tier")
			}
			famCopy["artifacts"] = arts
		}
		models[i] = famCopy
	}
	out["models"] = models
	return out
}

func copyMapExcept(in map[string]any, drop ...string) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		skip := false
		for _, d := range drop {
			if k == d {
				skip = true
				break
			}
		}
		if !skip {
			out[k] = v
		}
	}
	return out
}

func collectSchemaErrors(sch *jsonschema.Schema, doc any, prefix string) []string {
	err := sch.Validate(doc)
	if err == nil {
		return nil
	}
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []string{fmt.Sprintf("%s schema error at <root>: %v", prefix, err)}
	}
	basic := ve.BasicOutput()
	var out []string
	for _, unit := range basic.Errors {
		if unit.Error == nil || unit.KeywordLocation == "" {
			continue
		}
		loc := pointerToDotPath(unit.InstanceLocation)
		out = append(out, fmt.Sprintf("%s schema error at %s: %s", prefix, loc, unit.Error.String()))
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("%s schema error at <root>: %s", prefix, ve.Error()))
	}
	sort.Strings(out)
	return out
}

func pointerToDotPath(ptr string) string {
	trimmed := strings.TrimPrefix(ptr, "/")
	if trimmed == "" {
		return "<root>"
	}
	parts := strings.Split(trimmed, "/")
	for i, p := range parts {
		p = strings.ReplaceAll(p, "~1", "/")
		p = strings.ReplaceAll(p, "~0", "~")
		parts[i] = p
	}
	return strings.Join(parts, ".")
}

func validateRawFamilies(stripped map[string]any) (map[string]bool, []string) {
	var errs []string
	seenFamilies := map[string]bool{}
	seenArtifacts := map[string]bool{}
	for _, fam := range mapSlice(stripped["models"]) {
		fid := asString(fam["id"])
		if seenFamilies[fid] {
			errs = append(errs, fmt.Sprintf("duplicate family id: %s", fid))
		}
		seenFamilies[fid] = true
		for _, art := range mapSlice(fam["artifacts"]) {
			errs = append(errs, validateRawArtifact(art, seenArtifacts)...)
		}
	}
	return seenArtifacts, errs
}

func isTrustedSourceURL(rawURL string) bool {
	if rawURL == "" {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	return trustedSourceHosts[u.Host] && strings.HasPrefix(rawURL, "https://"+u.Host+"/")
}

func rawArtifactURLs(art map[string]any) (urlStr, mirrorURL string) {
	sources := asMap(art["sources"])
	seg := "/blob/"
	if asString(art["format"]) == "directory" {
		seg = "/tree/"
	}
	build := func(src map[string]any, host string) string {
		if len(src) == 0 {
			return ""
		}
		repo, rev := asString(src["repo"]), asString(src["revision"])
		if repo == "" || rev == "" {
			return ""
		}
		suffix := ""
		if p := asString(src["path"]); p != "" {
			suffix = "/" + p
		}
		return "https://" + host + "/" + repo + seg + rev + suffix
	}
	return build(asMap(sources["hf"]), "huggingface.co"),
		build(asMap(sources["modelscope"]), "modelscope.cn")
}

func validateRawArtifact(art map[string]any, seenArtifacts map[string]bool) []string {
	var errs []string
	aid := asString(art["id"])
	if seenArtifacts[aid] {
		errs = append(errs, fmt.Sprintf("duplicate artifact id: %s", aid))
	}
	seenArtifacts[aid] = true

	sources := asMap(art["sources"])
	for _, key := range []string{"hf", "modelscope"} {
		src, ok := sources[key].(map[string]any)
		if !ok {
			continue
		}
		rev := asString(src["revision"])
		if !pinnedRevRE.MatchString(rev) {
			errs = append(errs, fmt.Sprintf("%s.%s: revision must be 40-char lowercase hex", aid, key))
		}
		repo := asString(src["repo"])
		if strings.Contains(repo, "://") && !isTrustedSourceURL(repo) {
			errs = append(errs, fmt.Sprintf("%s.%s: untrusted host in %s", aid, key, repo))
		}
	}

	derivedURL, derivedMirror := rawArtifactURLs(art)
	for _, pair := range [][2]string{
		{"url", derivedURL},
		{"mirror_url", derivedMirror},
		{"url", asString(art["url"])},
		{"mirror_url", asString(art["mirror_url"])},
	} {
		if pair[1] != "" && !isTrustedSourceURL(pair[1]) {
			errs = append(errs, fmt.Sprintf("%s.%s: untrusted host in %s", aid, pair[0], pair[1]))
		}
	}
	errs = append(errs, validateRawCompanionFiles(aid, art)...)
	return errs
}

func validateRawEvidenceMap(rawEvidence map[string]map[string]any, seenArtifacts map[string]bool) []string {
	var errs []string
	evSchema, schErr := compiledEvidenceSchema()
	if schErr != nil {
		return append(errs, fmt.Sprintf("evidence schema compiler error: %v", schErr))
	}
	majors, majErr := loadSuiteMajors()
	if majErr != nil {
		return append(errs, fmt.Sprintf("benchmark suite loader error: %v", majErr))
	}
	keys := make([]string, 0, len(rawEvidence))
	for k := range rawEvidence {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		errs = append(errs, validateSingleEvidenceDoc(key, rawEvidence[key], seenArtifacts, evSchema, majors)...)
	}
	return errs
}

func validateSingleEvidenceDoc(key string, doc map[string]any, seenArtifacts map[string]bool, evSchema *jsonschema.Schema, majors map[string]string) []string {
	var errs []string
	artID := asString(doc["artifact_id"])
	if artID == "" {
		artID = key
	}
	if !seenArtifacts[artID] {
		errs = append(errs, fmt.Sprintf("evidence references unknown artifact_id: %s", artID))
	}
	normDoc, err := normalizeJSONValue(doc)
	if err != nil {
		return append(errs, fmt.Sprintf("evidence[%s] schema error at <root>: %v", artID, err))
	}
	errs = append(errs, collectSchemaErrors(evSchema, normDoc, fmt.Sprintf("evidence[%s]", artID))...)
	errs = append(errs, validateRawEvidenceEntries(artID, asMap(normDoc), majors)...)
	return errs
}

func validateRawEvidenceEntries(artID string, doc map[string]any, majors map[string]string) []string {
	var errs []string
	rawEntries, ok := doc["entries"].([]any)
	if !ok {
		return nil
	}
	for i, item := range rawEntries {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if _, hasLegacy := entry["inferyard_version"]; hasLegacy {
			errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.inferyard_version: legacy inferyard_version field not allowed", artID, i))
		}
		if suite, ok := entry["suite"].(string); ok {
			wantMajor, supported := majors[suite]
			if !supported {
				errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.suite: unsupported suite %q", artID, i, suite))
			} else if bver, ok := entry["bundle_version"].(string); ok {
				major, _, _ := strings.Cut(bver, ".")
				if major != wantMajor {
					errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.bundle_version: incompatible version %q", artID, i, bver))
				}
			}
		}
		if sver, ok := entry["scorer_version"].(string); ok && !supportedScorerVersions[sver] {
			errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.scorer_version: unsupported scorer %q", artID, i, sver))
		}
		errs = append(errs, validateRawCategoryScores(artID, i, entry["category_scores"])...)
	}
	return errs
}

func validateRawCategoryScores(artID string, entryIdx int, raw any) []string {
	cats, ok := raw.(map[string]any)
	if !ok || len(cats) == 0 {
		return nil
	}
	keys := make([]string, 0, len(cats))
	for k := range cats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var errs []string
	for _, k := range keys {
		obj, ok := cats[k].(map[string]any)
		if !ok {
			continue
		}
		p, tot := optInt64(obj["passed"]), optInt64(obj["total"])
		if p != nil && tot != nil && *p > *tot {
			errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.category_scores.%s: passed (%d) exceeds total (%d)", artID, entryIdx, k, *p, *tot))
		}
	}
	return errs
}
