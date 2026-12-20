package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/config"
)

var (
	pinnedRevRE             = regexp.MustCompile(`^[a-f0-9]{40}$`)
	trustedSourceHosts      = map[string]bool{"huggingface.co": true, "modelscope.cn": true}
	supportedScorerVersions = map[string]bool{"phase2.v3": true, "phase2.v2": true, "phase2.v1": true}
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
	FileName, Key string
	Doc           map[string]any
}

// VerifyModelsDir validates modelsDir/catalog.json and modelsDir/evidence/*.json.
func VerifyModelsDir(modelsDir string) (VerifyReport, error) {
	dir := firstNonEmpty(strings.TrimSpace(modelsDir), FindRepoModelsDir())
	if dir == "" {
		return VerifyReport{}, fmt.Errorf("model catalog directory not found")
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != "" {
		dir = resolved
	}
	catPath := filepath.Join(dir, "catalog.json")
	catBytes, err := os.ReadFile(catPath)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("read model catalog %s: %w", catPath, err)
	}
	rawCat, err := decodeRawJSONObject(catBytes, catPath)
	if err != nil {
		return VerifyReport{}, err
	}
	evDir := filepath.Join(dir, "evidence")
	var evFiles []rawEvidenceFile
	if entries, err := os.ReadDir(evDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			fullPath := filepath.Join(evDir, ent.Name())
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				return VerifyReport{}, fmt.Errorf("read evidence file %s: %w", ent.Name(), err)
			}
			doc, err := decodeRawJSONObject(raw, fullPath)
			if err != nil {
				return VerifyReport{}, err
			}
			evFiles = append(evFiles, rawEvidenceFile{
				FileName: ent.Name(),
				Key:      firstNonEmpty(asString(doc["artifact_id"]), strings.TrimSuffix(ent.Name(), ".json")),
				Doc:      doc,
			})
		}
	} else if !os.IsNotExist(err) {
		return VerifyReport{}, fmt.Errorf("read evidence dir %s: %w", evDir, err)
	}

	errs, seenArtifacts := validateCatalogCore(rawCat)
	if len(evFiles) > 0 {
		evSchema, schErr := compiledEvidenceSchema()
		majors, _ := loadSuiteMajors()
		if schErr != nil {
			errs = append(errs, fmt.Sprintf("evidence schema compiler error: %v", schErr))
		} else {
			seenByKey := map[string]string{}
			for _, ef := range evFiles {
				if prev, dup := seenByKey[ef.Key]; dup {
					errs = append(errs, fmt.Sprintf("evidence[%s]: duplicate artifact_id across %s and %s", ef.Key, prev, ef.FileName))
				} else {
					seenByKey[ef.Key] = ef.FileName
				}
				errs = append(errs, validateSingleEvidenceDoc(ef.Key, ef.Doc, seenArtifacts, evSchema, majors)...)
			}
		}
	}
	models, _ := rawCat["models"].([]any)
	return VerifyReport{ModelsDir: dir, FamilyCount: len(models), EvidenceCount: len(evFiles), Errors: errs}, nil
}

// ValidateCatalogRaw validates a raw catalog object and optional evidence documents.
func ValidateCatalogRaw(rawCatalog map[string]any, rawEvidence map[string]map[string]any) []string {
	errs, seenArtifacts := validateCatalogCore(rawCatalog)
	if rawEvidence == nil {
		return errs
	}
	evSchema, schErr := compiledEvidenceSchema()
	if schErr != nil {
		return append(errs, fmt.Sprintf("evidence schema compiler error: %v", schErr))
	}
	majors, _ := loadSuiteMajors()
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

func validateCatalogCore(rawCatalog map[string]any) ([]string, map[string]bool) {
	errs := []string{}
	if rawCatalog == nil {
		return append(errs, "catalog schema error at <root>: expected JSON object"), nil
	}
	normCat, err := normalizeJSONValue(rawCatalog)
	if err != nil {
		return append(errs, fmt.Sprintf("catalog schema error at <root>: %v", err)), nil
	}
	stripped := stripDerivedFields(asMap(normCat))
	if sch, schErr := compiledCatalogSchema(); schErr != nil {
		errs = append(errs, fmt.Sprintf("catalog schema compiler error: %v", schErr))
	} else {
		errs = append(errs, collectSchemaErrors(sch, stripped, "catalog")...)
	}
	seenFamilies, seenArtifacts := map[string]bool{}, map[string]bool{}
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
	return errs, seenArtifacts
}

func normalizeJSONValue(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}

func copyMapExcept(in map[string]any, drop ...string) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if !slices.Contains(drop, k) {
			out[k] = v
		}
	}
	return out
}

func stripDerivedFields(doc map[string]any) map[string]any {
	out := make(map[string]any, len(doc))
	for k, v := range doc {
		if !strings.HasPrefix(k, "_") {
			out[k] = v
		}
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
				if art, ok := aItem.(map[string]any); ok {
					arts[j] = copyMapExcept(art, "evidence", "curation_tier")
				} else {
					arts[j] = aItem
				}
			}
			famCopy["artifacts"] = arts
		}
		models[i] = famCopy
	}
	out["models"] = models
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
	var out []string
	for _, unit := range ve.BasicOutput().Errors {
		if unit.Error == nil || unit.KeywordLocation == "" {
			continue
		}
		loc := "<root>"
		if trimmed := strings.TrimPrefix(unit.InstanceLocation, "/"); trimmed != "" {
			parts := strings.Split(trimmed, "/")
			for i, p := range parts {
				parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
			}
			loc = strings.Join(parts, ".")
		}
		out = append(out, fmt.Sprintf("%s schema error at %s: %s", prefix, loc, unit.Error.String()))
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("%s schema error at <root>: %s", prefix, ve.Error()))
	}
	sort.Strings(out)
	return out
}

func isTrustedSourceURL(rawURL string) bool {
	if rawURL == "" {
		return true
	}
	u, err := url.Parse(rawURL)
	return err == nil && u.Scheme == "https" && u.User == nil && trustedSourceHosts[u.Host] && strings.HasPrefix(rawURL, "https://"+u.Host+"/")
}

func validatePinnedSources(prefix string, sources map[string]any, requirePath bool) ([]string, bool) {
	var errs []string
	hasSource := false
	for _, key := range []string{"hf", "modelscope"} {
		src, ok := sources[key].(map[string]any)
		if !ok {
			continue
		}
		hasSource = true
		if !pinnedRevRE.MatchString(asString(src["revision"])) {
			errs = append(errs, fmt.Sprintf("%s.%s: revision must be 40-char lowercase hex", prefix, key))
		}
		if repo := asString(src["repo"]); strings.Contains(repo, "://") && !isTrustedSourceURL(repo) {
			errs = append(errs, fmt.Sprintf("%s.%s: untrusted host in %s", prefix, key, repo))
		}
		if requirePath && strings.TrimSpace(asString(src["path"])) == "" {
			errs = append(errs, fmt.Sprintf("%s.%s: path is required for companion file", prefix, key))
		}
	}
	return errs, hasSource
}

func firstSourceBasename(sources map[string]any) string {
	for _, key := range []string{"hf", "modelscope"} {
		if p := strings.TrimSpace(asString(asMap(sources[key])["path"])); p != "" {
			return path.Base(p)
		}
	}
	return ""
}

func validateRawArtifact(art map[string]any, seenArtifacts map[string]bool) []string {
	var errs []string
	aid := asString(art["id"])
	if seenArtifacts[aid] {
		errs = append(errs, fmt.Sprintf("duplicate artifact id: %s", aid))
	}
	seenArtifacts[aid] = true

	sources := asMap(art["sources"])
	srcErrs, _ := validatePinnedSources(aid, sources, false)
	errs = append(errs, srcErrs...)

	seg := "/blob/"
	if asString(art["format"]) == "directory" {
		seg = "/tree/"
	}
	buildURL := func(src map[string]any, host string) string {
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
	for _, pair := range [][2]string{
		{"url", buildURL(asMap(sources["hf"]), "huggingface.co")},
		{"mirror_url", buildURL(asMap(sources["modelscope"]), "modelscope.cn")},
		{"url", asString(art["url"])}, {"mirror_url", asString(art["mirror_url"])},
	} {
		if pair[1] != "" && !isTrustedSourceURL(pair[1]) {
			errs = append(errs, fmt.Sprintf("%s.%s: untrusted host in %s", aid, pair[0], pair[1]))
		}
	}

	primaryName := strings.ToLower(firstSourceBasename(sources))
	seenComp := map[string]bool{}
	for idx, comp := range mapSlice(art["companion_files"]) {
		prefix := fmt.Sprintf("%s.companion_files[%d]", aid, idx)
		cSrcs := asMap(comp["sources"])
		cErrs, hasSrc := validatePinnedSources(prefix, cSrcs, true)
		errs = append(errs, cErrs...)
		if !hasSrc {
			errs = append(errs, fmt.Sprintf("%s.sources: at least one of hf or modelscope is required", prefix))
		}
		fname := firstNonEmpty(strings.TrimSpace(asString(comp["filename"])), firstSourceBasename(cSrcs))
		if !config.IsSafeCompanionFilename(fname) {
			errs = append(errs, fmt.Sprintf("%s.filename: invalid companion filename %q", prefix, fname))
			continue
		}
		lower := strings.ToLower(fname)
		if primaryName != "" && lower == primaryName {
			errs = append(errs, fmt.Sprintf("%s.filename: %q collides with primary artifact filename", prefix, fname))
		}
		if seenComp[lower] {
			errs = append(errs, fmt.Sprintf("%s.filename: duplicate companion filename %q", prefix, fname))
		}
		seenComp[lower] = true
	}
	return errs
}

func validateSingleEvidenceDoc(key string, doc map[string]any, seenArtifacts map[string]bool, evSchema *jsonschema.Schema, majors map[string]string) []string {
	var errs []string
	artID := firstNonEmpty(asString(doc["artifact_id"]), key)
	if !seenArtifacts[artID] {
		errs = append(errs, fmt.Sprintf("evidence references unknown artifact_id: %s", artID))
	}
	normDoc, err := normalizeJSONValue(doc)
	if err != nil {
		return append(errs, fmt.Sprintf("evidence[%s] schema error at <root>: %v", artID, err))
	}
	errs = append(errs, collectSchemaErrors(evSchema, normDoc, fmt.Sprintf("evidence[%s]", artID))...)
	for i, entry := range mapSlice(asMap(normDoc)["entries"]) {
		if _, hasLegacy := entry["inferyard_version"]; hasLegacy {
			errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.inferyard_version: legacy inferyard_version field not allowed", artID, i))
		}
		if suite, ok := entry["suite"].(string); ok {
			if wantMajor, supported := majors[suite]; !supported {
				errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.suite: unsupported suite %q", artID, i, suite))
			} else if bver, ok := entry["bundle_version"].(string); ok {
				if major, _, _ := strings.Cut(bver, "."); major != wantMajor {
					errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.bundle_version: incompatible version %q", artID, i, bver))
				}
			}
		}
		if sver, ok := entry["scorer_version"].(string); ok && !supportedScorerVersions[sver] {
			errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.scorer_version: unsupported scorer %q", artID, i, sver))
		}
		if cats := asMap(entry["category_scores"]); len(cats) > 0 {
			keys := make([]string, 0, len(cats))
			for k := range cats {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				obj := asMap(cats[k])
				if p, tot := optInt64(obj["passed"]), optInt64(obj["total"]); p != nil && tot != nil && *p > *tot {
					errs = append(errs, fmt.Sprintf("evidence[%s].entries.%d.category_scores.%s: passed (%d) exceeds total (%d)", artID, i, k, *p, *tot))
				}
			}
		}
	}
	return errs
}
