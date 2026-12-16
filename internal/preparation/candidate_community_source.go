package preparation

import (
	"encoding/json"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/provisioning"
)

var (
	candSHA256HexRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	candBudgetKeys     = []string{"total_seconds", "read_seconds", "cleanup_seconds", "max_bytes"}
	candCompanionKeys  = []string{"role", "path", "platform", "repository", "revision", "remote_path", "bytes", "sha256"}
	candShardEntryKeys = []string{"path", "sha256", "size"}
)

func candValidateLegacyBudget(raw any) (int64, bool) {
	m, ok := raw.(map[string]any)
	if !ok || !hasExactKeys(m, candBudgetKeys) {
		return 0, false
	}
	for _, key := range []string{"total_seconds", "read_seconds", "cleanup_seconds"} {
		switch v := m[key].(type) {
		case int:
			if v <= 0 {
				return 0, false
			}
		case int64:
			if v <= 0 {
				return 0, false
			}
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				return 0, false
			}
		case json.Number:
			f, err := strconv.ParseFloat(string(v), 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
				return 0, false
			}
		default:
			return 0, false
		}
	}
	maxBytes, ok := strictInt(m["max_bytes"])
	if !ok || maxBytes <= 0 || maxBytes > 20*(1<<30) {
		return 0, false
	}
	return maxBytes, true
}

func candQuoteURLPath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func candPlatformHost(platform string) (string, bool) {
	switch platform {
	case "huggingface":
		return "huggingface.co", true
	case "modelscope":
		return "modelscope.cn", true
	default:
		return "", false
	}
}

func candParsePinnedSource(platform, repo, rev, relPath string) (provisioning.ModelSource, bool) {
	host, ok := candPlatformHost(platform)
	if !ok {
		return provisioning.ModelSource{}, false
	}
	srcURL := "https://" + host + "/" + repo + "/blob/" + rev + "/" + candQuoteURLPath(relPath)
	source, err := provisioning.ParseSource(srcURL)
	if err != nil || source.Revision != rev {
		return provisioning.ModelSource{}, false
	}
	return source, true
}

func candSourceBasename(remotePath string) string {
	if idx := strings.LastIndexByte(remotePath, '/'); idx >= 0 {
		return remotePath[idx+1:]
	}
	return remotePath
}

func candValidateCompanions(raw any, modelDir, primaryBase string) ([]map[string]any, int64, bool) {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return nil, 0, false
	}
	seen := map[string]bool{strings.ToLower(primaryBase): true}
	entries := make([]map[string]any, 0, len(list))
	var sum int64
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok || !hasExactKeys(m, candCompanionKeys) || strVal(m["role"]) != "ple" {
			return nil, 0, false
		}
		rel := strVal(m["path"])
		if !config.IsSafeCompanionFilename(rel) || !strings.HasSuffix(strings.ToLower(rel), ".gguf") || seen[strings.ToLower(rel)] {
			return nil, 0, false
		}
		seen[strings.ToLower(rel)] = true
		if _, ok := candParsePinnedSource(strVal(m["platform"]), strVal(m["repository"]), strVal(m["revision"]), strVal(m["remote_path"])); !ok {
			return nil, 0, false
		}
		compBytes, okBytes := strictInt(m["bytes"])
		compSHA := strVal(m["sha256"])
		if !okBytes || compBytes <= 0 || !candSHA256HexRe.MatchString(compSHA) {
			return nil, 0, false
		}
		info, err := os.Stat(filepath.Join(modelDir, rel))
		if err != nil || !info.Mode().IsRegular() || info.Size() != compBytes {
			return nil, 0, false
		}
		sum += compBytes
		entries = append(entries, map[string]any{"path": rel, "sha256": compSHA, "size": compBytes})
	}
	return entries, sum, true
}

func candVerifyManifestEntries(entries []map[string]any, wantSHA string) bool {
	if !candSHA256HexRe.MatchString(wantSHA) {
		return false
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i]["path"].(string) < entries[j]["path"].(string) })
	digest, err := canonicaljson.Digest(entries, true)
	return err == nil && digest == wantSHA
}

func candValidateGGUFBundle(rec map[string]any, model config.FileIdentity, primaryBase string, recBytes int64, recSHA string) bool {
	if filepath.Base(model.Path) != primaryBase {
		return false
	}
	primarySHA := strVal(rec["primary_sha256"])
	if !candSHA256HexRe.MatchString(primarySHA) || (model.SHA256 != "" && primarySHA != model.SHA256) {
		return false
	}
	compEntries, compSum, ok := candValidateCompanions(rec["companions"], filepath.Dir(model.Path), primaryBase)
	if !ok || recBytes != model.Size+compSum {
		return false
	}
	entries := append(compEntries, map[string]any{"path": primaryBase, "sha256": primarySHA, "size": model.Size})
	return candVerifyManifestEntries(entries, recSHA)
}

func candValidateGGUFSharded(rec map[string]any, model config.FileIdentity, primaryBase string, recBytes int64, recSHA string) bool {
	if filepath.Base(model.Path) != primaryBase {
		return false
	}
	rawShards, ok := rec["shards"].([]any)
	if !ok || len(rawShards) < 2 {
		return false
	}
	modelDir := filepath.Dir(model.Path)
	seen := map[string]bool{}
	entries := make([]map[string]any, 0, len(rawShards))
	var sum int64
	primarySHA := ""
	for _, item := range rawShards {
		m, ok := item.(map[string]any)
		if !ok || !hasExactKeys(m, candShardEntryKeys) {
			return false
		}
		rel := strVal(m["path"])
		sz, okSz := strictInt(m["size"])
		sha := strVal(m["sha256"])
		if !config.IsSafeCompanionFilename(rel) || seen[strings.ToLower(rel)] || !okSz || sz <= 0 || !candSHA256HexRe.MatchString(sha) {
			return false
		}
		seen[strings.ToLower(rel)] = true
		info, err := os.Stat(filepath.Join(modelDir, rel))
		if err != nil || !info.Mode().IsRegular() || info.Size() != sz {
			return false
		}
		if rel == primaryBase {
			if sz != model.Size {
				return false
			}
			primarySHA = sha
		}
		sum += sz
		entries = append(entries, map[string]any{"path": rel, "sha256": sha, "size": sz})
	}
	if primarySHA == "" || sum != recBytes || (model.SHA256 != "" && primarySHA != model.SHA256) {
		return false
	}
	if declPrimary, hasPrimary := rec["primary_sha256"]; hasPrimary && strVal(declPrimary) != primarySHA {
		return false
	}
	if rawComp, hasComp := rec["companions"]; hasComp {
		if _, _, ok := candValidateCompanions(rawComp, modelDir, primaryBase); !ok {
			return false
		}
	}
	return candVerifyManifestEntries(entries, recSHA)
}

func candExpectedV3Keys(rec map[string]any, base []string) (string, []string, bool) {
	kind := strVal(rec["kind"])
	switch kind {
	case "":
		return "", base, true
	case "gguf_bundle":
		return kind, append(base, "kind", "primary_sha256", "companions"), true
	case "gguf_sharded":
		keys := append(base, "kind", "shards")
		if _, ok := rec["companions"]; ok {
			keys = append(keys, "companions")
		}
		if _, ok := rec["primary_sha256"]; ok {
			keys = append(keys, "primary_sha256")
		}
		return kind, keys, true
	default:
		return "", nil, false
	}
}

func candSourceDeclaration(recordPath string, model config.FileIdentity, repo, revision string) (string, string, error) {
	if recordPath == "" {
		if repo == "" {
			repo = "local"
		}
		return repo, revision, nil
	}
	fail := func() (string, string, error) {
		return "", "", provisioning.NewPrepError("model_source_metadata_mismatch", 2, nil)
	}
	parsed, err := readStrictJSON(recordPath, "model_source_metadata_mismatch")
	if err != nil {
		return fail()
	}
	rec, ok := parsed.(map[string]any)
	if !ok || rec == nil {
		return fail()
	}
	expected := []string{
		"definition", "parser", "platform", "repository", "revision",
		"path", "bytes", "sha256", "retrieved_at",
	}
	def := strVal(rec["definition"])
	v3Kind := ""
	switch def {
	case provisioning.ModelSourceDefinitionV1:
		expected = append(expected, "metadata_sha256")
	case provisioning.ModelSourceDefinitionV2:
		expected = append(expected, "metadata_sha256", "acquisition_budget")
		maxBytes, okB := candValidateLegacyBudget(rec["acquisition_budget"])
		sz, okSz := strictInt(rec["bytes"])
		if !okB || !okSz || sz > maxBytes {
			return fail()
		}
	case provisioning.ModelSourceDefinitionV3:
		var okKind bool
		v3Kind, expected, okKind = candExpectedV3Keys(rec, expected)
		if !okKind {
			return fail()
		}
	default:
		return fail()
	}
	if !hasExactKeys(rec, expected) || strVal(rec["parser"]) != provisioning.ModelSourceParser {
		return fail()
	}
	source, ok := candParsePinnedSource(strVal(rec["platform"]), strVal(rec["repository"]), strVal(rec["revision"]), strVal(rec["path"]))
	if !ok {
		return fail()
	}
	if def != provisioning.ModelSourceDefinitionV3 && !candSHA256HexRe.MatchString(strVal(rec["metadata_sha256"])) {
		return fail()
	}
	recBytes, okBytes := strictInt(rec["bytes"])
	recSHA := strVal(rec["sha256"])
	if !okBytes || !model.Unchanged() {
		return fail()
	}
	switch v3Kind {
	case "gguf_bundle":
		if !candValidateGGUFBundle(rec, model, candSourceBasename(source.Path), recBytes, recSHA) {
			return fail()
		}
	case "gguf_sharded":
		if !candValidateGGUFSharded(rec, model, candSourceBasename(source.Path), recBytes, recSHA) {
			return fail()
		}
	default:
		if recBytes != model.Size || !candSHA256HexRe.MatchString(recSHA) || (model.SHA256 != "" && recSHA != model.SHA256) {
			return fail()
		}
	}
	if _, err := time.Parse("2006-01-02T15:04:05Z", strVal(rec["retrieved_at"])); err != nil {
		return fail()
	}
	if (repo != "" && repo != source.Repository) || (revision != "" && revision != source.Revision) {
		return fail()
	}
	return source.Repository, source.Revision, nil
}
