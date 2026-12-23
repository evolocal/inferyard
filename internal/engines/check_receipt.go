package engines

import (
	"encoding/json"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	// Release is the pinned Prism llama.cpp release tag used for legacy engine verification.
	Release             = "prism-b10743-adfffbe"
	baseURL             = "https://github.com/PrismML-Eng/llama.cpp/releases/download/" + Release + "/"
	versionPatternStr   = `\b10743\b.*\badfffbe(?:41)?\b`
	maxReceiptJSONBytes = 16 * 1024 * 1024
)

var (
	versionPatternRe  = regexp.MustCompile(versionPatternStr)
	prismReleaseRe    = regexp.MustCompile(`\b(prism-b\d+-[0-9a-f]{7,40})\b`)
	upstreamVersionRe = regexp.MustCompile(`\bversion:\s*(\d+)\s*\(([0-9a-f]{7,40})\)`)
	buildCommitRe     = regexp.MustCompile(`\(\s*build\s+(\d+)\s*,\s*commit\s+([0-9a-f]{7,40})\s*\)`)
	buildTagRe        = regexp.MustCompile(`\b(b\d+-[0-9a-f]{7,40})\b`)
	llamaServerVersionRe = regexp.MustCompile(
		`(?:` + versionPatternStr + `|\bprism-b\d+-[0-9a-f]{7,40}\b` +
			`|\bversion:\s*\d+\s*\([0-9a-f]{7,40}\)` +
			`|\(\s*build\s+\d+\s*,\s*commit\s+[0-9a-f]{7,40}\s*\)|\bb\d+-[0-9a-f]{7,40}\b)`,
	)
	splashVersionRe = regexp.MustCompile(`(?i)\bSplash\s+v?([0-9]+(?:\.[0-9]+)+(?:[A-Za-z0-9._+-]*)?)`)
	digestHexRe         = regexp.MustCompile(`^[0-9a-f]{64}$`)
	windowsDeviceNameRe = regexp.MustCompile(`(?i)^(?:CON|PRN|AUX|NUL|COM[1-9\x{00b9}\x{00b2}\x{00b3}]|LPT[1-9\x{00b9}\x{00b2}\x{00b3}])(?:\..*)?$`)

	archiveSpecs = map[string]struct {
		name   string
		bytes  int64
		sha256 string
	}{
		"cpu":     {"llama-" + Release + "-bin-win-cpu-x64.zip", 19441568, "d0b3016c9cc4bc1385de68be034adee570277ba952dd94292ba3888b7f18cc44"},
		"cuda":    {"llama-" + Release + "-bin-win-cuda-12.4-x64.zip", 257322810, "1b849f713bee42fda258de83770cd422e8f48dd631ce370eb0641f6458c69d87"},
		"runtime": {"cudart-llama-bin-win-cuda-12.4-x64.zip", 391443627, "8c79a9b226de4b3cacfd1f83d24f962d0773be79f1e7b75c6af4ded7e32ae1d6"},
	}
	supportedProfiles = map[string]string{
		Release + "-win-cpu-x64":      "cpu",
		Release + "-win-cuda-12.4-x64": "cuda",
	}
	receiptRequiredKeys = []string{
		"kind", "schema_version", "profile", "profile_sha256", "platform", "architecture",
		"mode", "engine_release", "archives", "engine_binary", "runtime_library_manifest",
		"engine_sha256", "libraries", "version", "model_requests_sent", "ready_to_run",
	}
	profileCopyKeys = []string{
		"profile", "platform", "architecture", "mode", "engine_release", "archives",
		"engine_binary", "runtime_library_manifest", "libraries",
	}
)

type profileMember struct {
	role, path, sha256 string
	bytes              int64
}

type validatedProfile struct {
	raw                                                    map[string]any
	mode, engineRelease, engineBinary, runtimeLibraryManifest string
	libraries                                              map[string]string
	librariesAny                                           map[string]any
	members                                                []profileMember
}

func safeMember(name string, directory bool) (string, error) {
	original := name
	if directory {
		name = strings.TrimSuffix(name, "/")
	}
	bad := &preparationError{reason: "unsafe_archive_entry", code: 2}
	if name == "" || strings.HasPrefix(name, "/") ||
		(len(name) >= 2 && ((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z')) && name[1] == ':') {
		return "", bad
	}
	for _, r := range original {
		if r < 32 || strings.ContainsRune("\\:\x00<>\"|?*", r) {
			return "", bad
		}
	}
	for _, p := range strings.Split(name, "/") {
		if p == "" || p == "." || p == ".." || strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") || windowsDeviceNameRe.MatchString(p) {
			return "", bad
		}
	}
	return name, nil
}

func outputFiles(members []profileMember) (string, string, map[string]string, map[string]profileMember, error) {
	var servers []profileMember
	for _, m := range members {
		if m.role == "engine" && path.Base(m.path) == "llama-server.exe" {
			servers = append(servers, m)
		}
	}
	if len(servers) != 1 {
		return "", "", nil, nil, &preparationError{reason: "runtime_asset_mismatch", code: 2}
	}
	server := "engine/" + servers[0].path
	parent := path.Dir(server)
	result := map[string]profileMember{}
	folded := map[string]string{}
	for _, m := range members {
		targets := []string{m.role + "/" + m.path}
		if m.role == "runtime" && strings.EqualFold(path.Ext(m.path), ".dll") {
			targets = append(targets, path.Join(parent, path.Base(m.path)))
		}
		for _, target := range targets {
			key := caseFold(target)
			if old, exists := folded[key]; exists && old != target {
				return "", "", nil, nil, &preparationError{reason: "runtime_library_collision", code: 2}
			}
			folded[key] = target
			if prev, exists := result[target]; exists && (prev.sha256 != m.sha256 || prev.bytes != m.bytes) {
				return "", "", nil, nil, &preparationError{reason: "runtime_library_collision", code: 2}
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

func loadProfile(name string, env legacyEnv) (*validatedProfile, string, error) {
	mode, ok := supportedProfiles[name]
	if !ok {
		return nil, "", &preparationError{reason: "unsupported_runtime_profile", code: 2}
	}
	pairs := [][2]string{{mode, "engine"}}
	if mode == "cuda" {
		pairs = append(pairs, [2]string{"runtime", "runtime"})
	}
	archives := make([]any, 0, len(pairs))
	allowedRoles := map[string]bool{}
	for _, pair := range pairs {
		spec := archiveSpecs[pair[0]]
		allowedRoles[pair[1]] = true
		archives = append(archives, map[string]any{
			"role": pair[1], "name": spec.name, "source_url": baseURL + spec.name,
			"bytes": spec.bytes, "sha256": spec.sha256,
		})
	}
	header := map[string]any{
		"kind": "community_runtime_profile.v1", "schema_version": int64(evidence.SchemaVersion),
		"profile": name, "platform": "Windows", "architecture": "x64", "mode": mode,
		"engine_release": Release, "archives": archives,
		"version_pattern": versionPatternStr, "version_timeout_seconds": int64(10),
	}
	resErr := &preparationError{reason: "package_resource_invalid", code: 4}
	raw, err := env.profileBytesFn(name)
	if err != nil || !utf8.Valid(raw) {
		return nil, "", resErr
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, "", resErr
	}
	obj, ok := parsed.(map[string]any)
	if !ok || obj == nil {
		return nil, "", resErr
	}
	expectedKeys := make([]string, 0, len(header)+4)
	for k := range header {
		expectedKeys = append(expectedKeys, k)
	}
	expectedKeys = append(expectedKeys, "members", "engine_binary", "runtime_library_manifest", "libraries")
	if !hasExactKeySet(obj, expectedKeys) {
		return nil, "", resErr
	}
	for k, v := range header {
		if !exactValue(obj[k], v) {
			return nil, "", resErr
		}
	}
	membersAny, ok := obj["members"].([]any)
	if !ok || len(membersAny) == 0 {
		return nil, "", resErr
	}
	type memberKey struct{ role, pathFold string }
	seen, seenRoles := map[memberKey]bool{}, map[string]bool{}
	members := make([]profileMember, 0, len(membersAny))
	for _, item := range membersAny {
		m, ok := item.(map[string]any)
		if !ok || !hasExactKeySet(m, []string{"role", "path", "bytes", "sha256"}) {
			return nil, "", resErr
		}
		role, okR := m["role"].(string)
		mPath, okP := m["path"].(string)
		sha, okS := m["sha256"].(string)
		size, okB := exactInt(m["bytes"])
		if !okR || !okP || !okS || !okB || !allowedRoles[role] || size < 0 || !digestHexRe.MatchString(sha) {
			return nil, "", resErr
		}
		if _, err := safeMember(mPath, false); err != nil {
			return nil, "", resErr
		}
		mk := memberKey{role: role, pathFold: caseFold(mPath)}
		if seen[mk] {
			return nil, "", resErr
		}
		seen[mk], seenRoles[role] = true, true
		members = append(members, profileMember{role: role, path: mPath, bytes: size, sha256: sha})
	}
	if len(seenRoles) != len(allowedRoles) {
		return nil, "", resErr
	}
	server, manifest, libraries, _, err := outputFiles(members)
	if err != nil {
		return nil, "", resErr
	}
	libsAny := make(map[string]any, len(libraries))
	for k, v := range libraries {
		libsAny[k] = v
	}
	if obj["engine_binary"] != server || obj["runtime_library_manifest"] != manifest || !exactValue(obj["libraries"], libsAny) {
		return nil, "", resErr
	}
	return &validatedProfile{
		raw: obj, mode: mode, engineRelease: Release,
		engineBinary: server, runtimeLibraryManifest: manifest,
		libraries: libraries, librariesAny: libsAny, members: members,
	}, sha256Hex(raw), nil
}

func readJSONWithLimit(filePath string, limit int64, reason string) (any, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit || !utf8.Valid(raw) {
		return nil, &preparationError{reason: reason, code: 2}
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &preparationError{reason: reason, code: 2}
	}
	return val, nil
}

func verifyReceipt(receiptPath string, env legacyEnv) (*validatedProfile, string, error) {
	invalidErr := &preparationError{reason: "runtime_receipt_invalid", code: 2}
	absPath, err := evidence.AbsolutePreserveLinks(receiptPath)
	if err != nil {
		return nil, "", err
	}
	linked, err := fileio.LstatLinked(absPath)
	if err != nil {
		return nil, "", err
	}
	if linked || !fileio.IsRegularFile(absPath) {
		return nil, "", invalidErr
	}
	parsed, err := readJSONWithLimit(absPath, maxReceiptJSONBytes, "runtime_receipt_invalid")
	if err != nil {
		return nil, "", err
	}
	receipt, ok := parsed.(map[string]any)
	if !ok || !hasExactKeySet(receipt, receiptRequiredKeys) {
		return nil, "", invalidErr
	}
	profileName, ok := receipt["profile"].(string)
	if !ok {
		return nil, "", invalidErr
	}
	profile, digest, err := loadProfile(profileName, env)
	if err != nil {
		return nil, "", err
	}
	expected := map[string]any{
		"kind": "community_runtime_receipt.v1", "schema_version": int64(evidence.SchemaVersion),
		"profile_sha256": digest, "model_requests_sent": int64(0),
		"ready_to_run": false, "engine_sha256": profile.libraries["llama-server.exe"],
	}
	for _, k := range profileCopyKeys {
		expected[k] = profile.raw[k]
	}
	for k, want := range expected {
		if !exactValue(receipt[k], want) {
			return nil, "", &preparationError{reason: "runtime_profile_mismatch", code: 2}
		}
	}
	verMap, ok := receipt["version"].(map[string]any)
	if !ok || !hasExactKeySet(verMap, []string{"argv", "returncode", "stdout", "stderr"}) {
		return nil, "", invalidErr
	}
	rc, okRC := exactInt(verMap["returncode"])
	_, okOut := verMap["stdout"].(string)
	_, okErr := verMap["stderr"].(string)
	if !exactValue(verMap["argv"], []any{"--version"}) || !okRC || rc != 0 || !okOut || !okErr {
		return nil, "", invalidErr
	}
	root, _ := splitParentBaseRaw(absPath)
	if linkedParent, lErr := fileio.LstatLinked(root); lErr != nil || !linkedParent {
		if resolved, rErr := evidence.ResolvePathStrict(root); rErr == nil {
			root = resolved
		}
	}
	if err := verifyFiles(root, profile); err != nil {
		return nil, "", err
	}
	manifestPath, err := insideFile(root, profile.runtimeLibraryManifest)
	if err != nil {
		return nil, "", err
	}
	manifestDoc, err := readJSONWithLimit(manifestPath, maxReceiptJSONBytes, "runtime_receipt_invalid")
	if err != nil {
		return nil, "", err
	}
	if !exactValue(manifestDoc, profile.librariesAny) {
		return nil, "", &preparationError{reason: "runtime_asset_mismatch", code: 2}
	}
	return profile, filepath.Join(root, filepath.FromSlash(profile.engineBinary)), nil
}

func insideFile(root, relative string) (string, error) {
	if _, err := safeMember(relative, false); err != nil {
		return "", err
	}
	mismatch := &preparationError{reason: "runtime_asset_mismatch", code: 2}
	absRoot, err := evidence.AbsolutePreserveLinks(root)
	if err != nil {
		return "", err
	}
	if rootLinked, err := fileio.LstatLinked(absRoot); err != nil || rootLinked || !fileio.IsDir(absRoot) {
		return "", mismatch
	}
	current := absRoot
	for _, part := range strings.Split(relative, "/") {
		current = filepath.Join(current, part)
		if partLinked, err := fileio.LstatLinked(current); err != nil || partLinked {
			return "", mismatch
		}
	}
	info, err := os.Stat(current)
	if err != nil || !info.Mode().IsRegular() {
		return "", mismatch
	}
	resCur, err1 := evidence.ResolvePathStrict(current)
	resRoot, err2 := evidence.ResolvePathStrict(absRoot)
	if err1 != nil || err2 != nil || !fileio.IsWithinRoot(resCur, resRoot) {
		return "", mismatch
	}
	return current, nil
}

func verifyFiles(root string, profile *validatedProfile) error {
	_, manifest, _, expected, err := outputFiles(profile.members)
	if err != nil {
		return err
	}
	mismatch := &preparationError{reason: "runtime_asset_mismatch", code: 2}
	actual := map[string]bool{}
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		if linked, lErr := fileio.LstatLinked(p); lErr != nil || linked {
			return mismatch
		}
		if !d.IsDir() {
			rel, rErr := filepath.Rel(root, p)
			if rErr != nil {
				return rErr
			}
			actual[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	if !actual[manifest] {
		return mismatch
	}
	for rel, member := range expected {
		if !actual[rel] {
			return mismatch
		}
		filePath, err := insideFile(root, rel)
		if err != nil {
			return err
		}
		if info, err := os.Stat(filePath); err != nil || info.Size() != member.bytes {
			return mismatch
		}
	}
	return nil
}

func hasExactKeySet(m map[string]any, keys []string) bool {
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

func exactInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		if strings.ContainsAny(string(n), ".eE") {
			return 0, false
		}
		bi, ok := new(big.Int).SetString(string(n), 10)
		return bi.Int64(), ok && bi.IsInt64()
	default:
		return 0, false
	}
}

func exactValue(got, want any) bool {
	if gi, okG := exactInt(got); okG {
		wi, okW := exactInt(want)
		return okW && gi == wi
	}
	if _, okW := exactInt(want); okW {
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
			if !exactValue(g[i], w[i]) {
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
			if !exists || !exactValue(gv, wv) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
