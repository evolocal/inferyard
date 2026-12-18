package preparation

import (
	"encoding/json"
	"io/fs"
	"math/big"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"

	"inferyard/internal/contracts/canonicaljson"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

const (
	receiptBaseURL        = "https://github.com/PrismML-Eng/llama.cpp/releases/download/" + engines.Release + "/"
	receiptVersionPattern = `\b10743\b.*\badfffbe(?:41)?\b`
)

var (
	receiptDigestHexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	receiptArchiveSpec = map[string]struct {
		name   string
		bytes  int64
		sha256 string
	}{
		"cpu":     {"llama-" + engines.Release + "-bin-win-cpu-x64.zip", 19441568, "d0b3016c9cc4bc1385de68be034adee570277ba952dd94292ba3888b7f18cc44"},
		"cuda":    {"llama-" + engines.Release + "-bin-win-cuda-12.4-x64.zip", 257322810, "1b849f713bee42fda258de83770cd422e8f48dd631ce370eb0641f6458c69d87"},
		"runtime": {"cudart-llama-bin-win-cuda-12.4-x64.zip", 391443627, "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6"},
	}
	receiptProfiles = map[string]string{
		engines.Release + "-win-cpu-x64":      "cpu",
		engines.Release + "-win-cuda-12.4-x64": "cuda",
	}
)

type receiptMember struct {
	role   string
	path   string
	bytes  int64
	sha256 string
}

type validatedReceiptProfile struct {
	raw          map[string]any
	mode         string
	engineBinary string
	libraries    map[string]string
	librariesAny map[string]any
	members      []receiptMember
}

func foldString(s string) string {
	return cases.Fold().String(s)
}

func exactIntVal(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		bi, ok := new(big.Int).SetString(s, 10)
		if !ok || !bi.IsInt64() {
			return 0, false
		}
		return bi.Int64(), true
	default:
		return 0, false
	}
}

func exactJSONValue(got, want any) bool {
	if gi, okG := exactIntVal(got); okG {
		wi, okW := exactIntVal(want)
		return okW && gi == wi
	}
	if _, okW := exactIntVal(want); okW {
		return false
	}
	switch w := want.(type) {
	case nil:
		return got == nil
	case bool:
		g, ok := got.(bool)
		return ok && g == w
	case string:
		g, ok := got.(string)
		return ok && g == w
	case float64:
		g, ok := got.(float64)
		return ok && g == w
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return false
		}
		for i := range w {
			if !exactJSONValue(g[i], w[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok || len(g) != len(w) {
			return false
		}
		for k, wv := range w {
			gv, exists := g[k]
			if !exists || !exactJSONValue(gv, wv) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func hasExactKeys(m map[string]any, keys []string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func buildProfileHeader(name string) (map[string]any, error) {
	mode, ok := receiptProfiles[name]
	if !ok {
		return nil, provisioning.NewPrepError("unsupported_runtime_profile", 2, nil)
	}
	pairs := [][2]string{{mode, "engine"}}
	if mode == "cuda" {
		pairs = append(pairs, [2]string{"runtime", "runtime"})
	}
	archives := make([]any, 0, len(pairs))
	for _, pair := range pairs {
		spec := receiptArchiveSpec[pair[0]]
		archives = append(archives, map[string]any{
			"role": pair[1], "name": spec.name, "source_url": receiptBaseURL + spec.name,
			"bytes": spec.bytes, "sha256": spec.sha256,
		})
	}
	return map[string]any{
		"kind": "community_runtime_profile.v1", "schema_version": int64(SchemaVersion),
		"profile": name, "platform": "Windows", "architecture": "x64", "mode": mode,
		"engine_release": engines.Release, "archives": archives,
		"version_pattern": receiptVersionPattern, "version_timeout_seconds": int64(10),
	}, nil
}

func computeOutputFiles(members []receiptMember) (string, string, map[string]string, map[string]receiptMember, error) {
	var servers []receiptMember
	for _, m := range members {
		if m.role == "engine" && path.Base(m.path) == "llama-server.exe" {
			servers = append(servers, m)
		}
	}
	if len(servers) != 1 {
		return "", "", nil, nil, provisioning.NewPrepError("runtime_asset_mismatch", 2, nil)
	}
	server := "engine/" + servers[0].path
	parent := path.Dir(server)
	result := map[string]receiptMember{}
	folded := map[string]string{}
	for _, m := range members {
		targets := []string{m.role + "/" + m.path}
		if m.role == "runtime" && strings.EqualFold(path.Ext(m.path), ".dll") {
			targets = append(targets, path.Join(parent, path.Base(m.path)))
		}
		for _, target := range targets {
			key := foldString(target)
			if old, exists := folded[key]; exists && old != target {
				return "", "", nil, nil, provisioning.NewPrepError("runtime_library_collision", 2, nil)
			}
			folded[key] = target
			if prev, exists := result[target]; exists && (prev.sha256 != m.sha256 || prev.bytes != m.bytes) {
				return "", "", nil, nil, provisioning.NewPrepError("runtime_library_collision", 2, nil)
			}
			result[target] = m
		}
	}
	paths := make([]string, 0, len(result))
	for p := range result {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	libraries := map[string]string{}
	for _, p := range paths {
		if path.Dir(p) == parent && (p == server || strings.HasSuffix(strings.ToLower(p), ".dll")) {
			libraries[path.Base(p)] = result[p].sha256
		}
	}
	return server, path.Join(parent, "engine-sha256.json"), libraries, result, nil
}

func loadEmbeddedReceiptProfile(name string) (*validatedReceiptProfile, string, error) {
	header, err := buildProfileHeader(name)
	if err != nil {
		return nil, "", err
	}
	raw, err := fs.ReadFile(embeddeddata.FS(), "community/profile/"+name+".json")
	if err != nil || !utf8.Valid(raw) {
		return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	obj, ok := parsed.(map[string]any)
	if !ok || obj == nil {
		return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	expectedKeys := make([]string, 0, len(header)+4)
	for k := range header {
		expectedKeys = append(expectedKeys, k)
	}
	expectedKeys = append(expectedKeys, "members", "engine_binary", "runtime_library_manifest", "libraries")
	if !hasExactKeys(obj, expectedKeys) {
		return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	for k, v := range header {
		if !exactJSONValue(obj[k], v) {
			return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
		}
	}
	members, err := parseProfileMembers(obj["members"], header["archives"].([]any))
	if err != nil {
		return nil, "", err
	}
	server, manifest, libraries, _, err := computeOutputFiles(members)
	if err != nil {
		return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	libsAny := make(map[string]any, len(libraries))
	for k, v := range libraries {
		libsAny[k] = v
	}
	if obj["engine_binary"] != server || obj["runtime_library_manifest"] != manifest || !exactJSONValue(obj["libraries"], libsAny) {
		return nil, "", provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	return &validatedReceiptProfile{
		raw: obj, mode: header["mode"].(string), engineBinary: server,
		libraries: libraries, librariesAny: libsAny, members: members,
	}, evidence.SHA256Bytes(raw), nil
}

func parseProfileMembers(rawMembers any, rawArchives []any) ([]receiptMember, error) {
	membersAny, ok := rawMembers.([]any)
	if !ok || len(membersAny) == 0 {
		return nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	allowedRoles := map[string]bool{}
	for _, a := range rawArchives {
		allowedRoles[a.(map[string]any)["role"].(string)] = true
	}
	type memberKey struct{ role, fold string }
	seen := map[memberKey]bool{}
	seenRoles := map[string]bool{}
	members := make([]receiptMember, 0, len(membersAny))
	for _, item := range membersAny {
		m, ok := item.(map[string]any)
		if !ok || !hasExactKeys(m, []string{"role", "path", "bytes", "sha256"}) {
			return nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
		}
		role, okR := m["role"].(string)
		mPath, okP := m["path"].(string)
		sha, okS := m["sha256"].(string)
		sz, okB := exactIntVal(m["bytes"])
		if !okR || !okP || !okS || !okB || !allowedRoles[role] || sz < 0 || !receiptDigestHexRe.MatchString(sha) {
			return nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
		}
		if _, err := provisioning.SafeArchiveMember(mPath, false); err != nil {
			return nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
		}
		mk := memberKey{role: role, fold: foldString(mPath)}
		if seen[mk] {
			return nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
		}
		seen[mk] = true
		seenRoles[role] = true
		members = append(members, receiptMember{role: role, path: mPath, bytes: sz, sha256: sha})
	}
	if len(seenRoles) != len(allowedRoles) {
		return nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	return members, nil
}
