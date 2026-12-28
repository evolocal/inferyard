package provisioning

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
)

const (
	inspectTextFileMaxBytes = 512 * 1024
	inspectTextFileMaxCount = 16
)

var (
	inspectQuantTokenRE = regexp.MustCompile(`(?i)(?:^|[-_.\s/])((?:UD-)?I?Q\d+(?:_[A-Z0-9]+)*|MXFP4(?:-Q\d+)?|PT?Q\d+(?:_\d+)?|\d+-?bit|BF16|F16)(?:$|[-_.\s/])`)
	inspectQuantOrder   = map[string]int{"Q4_K_M": 0, "MXFP4": 1, "Q6_K": 2, "Q5_K_M": 3, "Q8_0": 4, "Q4_K_S": 5, "Q4_0": 6, "IQ4_XS": 7}
)

type inspectCandidate struct {
	variant   ModelInspectVariant
	hasVision bool
}
type inspectDiscoveryInput struct {
	Parsed       ResolvableModelSource
	Revision     string
	HFEndpoint   string
	Entries      []modelguard.RemoteFileEntry
	ConfigVision map[string]bool
	ProbeHead    func(context.Context, string) (*int64, error)
}

func validInspectRepoPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(p, "/"), func(s string) bool { return s == "" || s == "." || s == ".." || strings.Contains(s, ":") })
}
func remoteEntriesFromTree(payload any, platform string) ([]modelguard.RemoteFileEntry, bool) {
	raw, ok := extractRawTreeItems(payload, platform)
	if !ok {
		return nil, false
	}
	pathKey, seen := pick(platform == "huggingface", "path", "Path"), map[string]bool{}
	out := make([]modelguard.RemoteFileEntry, 0, len(raw))
	for _, item := range raw {
		repoPath, _ := item[pathKey].(string)
		if repoPath == "" || seen[repoPath] || !validInspectRepoPath(repoPath) {
			continue
		}
		seen[repoPath] = true
		entry := modelguard.RemoteFileEntry{RelPath: repoPath}
		if sz := extractTreeItemSize(item, platform); sz != nil {
			entry.Size = *sz
		}
		rawSHA := strVal(item, "Sha256")
		if platform == "huggingface" {
			lfs, _ := item["lfs"].(map[string]any)
			rawSHA = strVal(lfs, "oid")
		}
		sha := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(rawSHA), "sha256:"))
		entry.SHA256 = pick(sha256RE.MatchString(sha), sha, "")
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b modelguard.RemoteFileEntry) int { return strings.Compare(a.RelPath, b.RelPath) })
	return out, true
}
func joinRepoPath(a, b string) string {
	a, b = strings.Trim(a, "/"), strings.Trim(b, "/")
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "/" + b
}
func scopeRelative(repoPath, scope string) (string, bool) {
	p, s := strings.Trim(strings.ReplaceAll(repoPath, "\\", "/"), "/"), strings.Trim(scope, "/")
	if s == "" {
		return p, p != ""
	}
	if p == s {
		return "", true
	}
	rel, ok := strings.CutPrefix(p, s+"/")
	return rel, ok
}
func filterInspectAuditFiles(entries []modelguard.RemoteFileEntry, parsed ResolvableModelSource) []modelguard.RemoteFileEntry {
	if len(entries) == 0 {
		return nil
	}
	if parsed.Kind == "directory" {
		scope := strings.Trim(parsed.Path, "/")
		if scope == "" {
			return entries
		}
		out := make([]modelguard.RemoteFileEntry, 0, len(entries))
		for _, e := range entries {
			if _, ok := scopeRelative(e.RelPath, scope); ok {
				out = append(out, e)
			}
		}
		return out
	}
	target := strings.Trim(parsed.Path, "/")
	dir := strings.TrimSuffix(strings.TrimSuffix(target, path.Base(target)), "/")
	prefix, _, total, sharded := platforms.ParseGGUFShardFilename(path.Base(target))
	out := make([]modelguard.RemoteFileEntry, 0, max(1, total))
	for _, e := range entries {
		if e.RelPath == target {
			out = append(out, e)
			continue
		}
		if !sharded {
			continue
		}
		eDir := path.Dir(e.RelPath)
		if eDir == "." {
			eDir = ""
		}
		if p, _, tot, ok := platforms.ParseGGUFShardFilename(path.Base(e.RelPath)); ok && eDir == dir && tot == total && strings.EqualFold(p, prefix) {
			out = append(out, e)
		}
	}
	return out
}
func inspectTextFileTargets(entries []modelguard.RemoteFileEntry, scope string) []modelguard.RemoteFileEntry {
	rankOf := func(rel string) int {
		base := strings.ToLower(path.Base(rel))
		for i, name := range []string{"config.json", "tokenizer_config.json", "chat_template.jinja", "processor_config.json"} {
			if base == name {
				return i
			}
		}
		return pick(strings.HasSuffix(base, ".py"), 4, -1)
	}
	picked := []modelguard.RemoteFileEntry{}
	for _, e := range entries {
		if _, ok := scopeRelative(e.RelPath, scope); ok && e.Size <= inspectTextFileMaxBytes && rankOf(e.RelPath) >= 0 {
			picked = append(picked, e)
		}
	}
	slices.SortStableFunc(picked, func(a, b modelguard.RemoteFileEntry) int {
		if ra, rb := rankOf(a.RelPath), rankOf(b.RelPath); ra != rb {
			return cmp.Compare(ra, rb)
		}
		return strings.Compare(a.RelPath, b.RelPath)
	})
	if len(picked) > inspectTextFileMaxCount {
		picked = picked[:inspectTextFileMaxCount]
	}
	return picked
}
func inspectConfigHasVision(raw []byte) bool {
	var doc map[string]any
	return json.Unmarshal(raw, &doc) == nil && (doc["vision_config"] != nil || doc["image_token_index"] != nil)
}
func isRemoteAuxiliaryGGUF(rel string) bool {
	clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(rel, "\\", "/")), "./")
	if config.IsAuxiliaryGGUF(clean, nil, nil) {
		return true
	}
	parts := strings.Split(strings.ToLower(clean), "/")
	return slices.ContainsFunc(parts[:max(0, len(parts)-1)], func(p string) bool { return p == "mtp" })
}
func extractGGUFQuantization(name string) string {
	for _, cand := range []string{path.Base(name), path.Base(path.Dir(name))} {
		if cand != "" && cand != "." && cand != "/" {
			if m := inspectQuantTokenRE.FindStringSubmatch(cand); len(m) > 1 {
				return strings.ToUpper(m[1])
			}
		}
	}
	return ""
}
func inspectQuantRank(q string) int {
	up := strings.ToUpper(strings.TrimSpace(q))
	if r, ok := inspectQuantOrder[up]; ok {
		return r
	}
	return pick(strings.HasPrefix(up, "MXFP4"), 1, 8)
}
func discoverInspectCandidates(ctx context.Context, in inspectDiscoveryInput) ([]inspectCandidate, error) {
	if engine.ModelFormat(in.Parsed.Kind) == engine.ModelFormatGGUF || engine.ModelFormat(in.Parsed.Kind) == engine.ModelFormatNInfer {
		return discoverSingleFileCandidate(ctx, in)
	}
	return discoverRepoCandidates(in)
}
func discoverSingleFileCandidate(ctx context.Context, in inspectDiscoveryInput) ([]inspectCandidate, error) {
	rel := strings.Trim(in.Parsed.Path, "/")
	if rel == "" {
		return nil, prepErr("invalid_model_source")
	}
	kind := in.Parsed.Kind
	if kind == "gguf" && isRemoteAuxiliaryGGUF(rel) {
		return nil, prepErr("auxiliary_gguf_not_standalone")
	}
	dir := strings.TrimSuffix(strings.TrimSuffix(rel, path.Base(rel)), "/")
	prefix, _, total, sharded := platforms.ParseGGUFShardFilename(path.Base(rel))
	primary := rel
	if sharded {
		primary = joinRepoPath(dir, fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, 1, total))
		if isRemoteAuxiliaryGGUF(primary) {
			return nil, prepErr("auxiliary_gguf_not_standalone")
		}
	}
	var size int64
	var err error
	if sharded {
		size, err = aggregateShardBytes(ctx, in, dir, prefix, total)
	} else {
		size, err = singleInspectFileSize(ctx, in, rel)
	}
	if err != nil {
		return nil, err
	}
	return []inspectCandidate{{variant: buildFileInspectVariant(in, kind, primary, size, pick(sharded, total, 0))}}, nil
}
func singleInspectFileSize(ctx context.Context, in inspectDiscoveryInput, rel string) (int64, error) {
	for _, e := range in.Entries {
		if e.RelPath == rel && e.Size > 0 {
			return e.Size, nil
		}
	}
	if in.ProbeHead == nil {
		return 0, nil
	}
	size, err := in.ProbeHead(ctx, rel)
	if err != nil || size == nil {
		return 0, err
	}
	return *size, nil
}
func aggregateShardBytes(ctx context.Context, in inspectDiscoveryInput, dir, prefix string, total int) (int64, error) {
	var sum int64
	var unsized []string
	for _, e := range in.Entries {
		eDir := path.Dir(e.RelPath)
		if eDir == "." {
			eDir = ""
		}
		p, _, tot, ok := platforms.ParseGGUFShardFilename(path.Base(e.RelPath))
		if !ok || eDir != dir || tot != total || !strings.EqualFold(p, prefix) {
			continue
		}
		if e.Size > 0 {
			sum += e.Size
		} else {
			unsized = append(unsized, e.RelPath)
		}
	}
	if sum == 0 && len(unsized) == 0 {
		for i := 1; i <= total; i++ {
			unsized = append(unsized, joinRepoPath(dir, fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, i, total)))
		}
	}
	for _, rel := range unsized {
		if in.ProbeHead == nil {
			continue
		}
		sz, err := in.ProbeHead(ctx, rel)
		if err != nil {
			return 0, err
		}
		if sz != nil {
			sum += *sz
		}
	}
	return sum, nil
}
func buildFileInspectVariant(in inspectDiscoveryInput, kind, rel string, size int64, shardCount int) ModelInspectVariant {
	v := ModelInspectVariant{Kind: kind, Filename: path.Base(rel), Path: rel, Bytes: size, ShardCount: shardCount,
		PinnedURL:   fmt.Sprintf("https://%s/%s/blob/%s/%s", in.Parsed.Host(), in.Parsed.Repository, in.Revision, quoteURLPath(rel)),
		DownloadURL: buildFileDownloadURLWithEndpoint(in.Parsed.Platform, in.Parsed.Repository, in.Revision, rel, in.HFEndpoint)}
	if kind == "gguf" {
		v.Quantization = extractGGUFQuantization(rel)
	}
	return v
}
func buildDirectoryInspectVariant(in inspectDiscoveryInput, dirRel string, size int64, fileCount int) ModelInspectVariant {
	pinned := fmt.Sprintf("https://%s/%s/tree/%s", in.Parsed.Host(), in.Parsed.Repository, in.Revision)
	if dirRel != "" {
		pinned += "/" + quoteURLPath(dirRel)
	}
	return ModelInspectVariant{Kind: "directory", Filename: sourceFilename(cmp.Or(dirRel, in.Parsed.Repository)), Path: dirRel,
		PinnedURL: pinned, DownloadURL: pinned, Bytes: size, FileCount: fileCount}
}
func discoverRepoCandidates(in inspectDiscoveryInput) ([]inspectCandidate, error) {
	scope := strings.Trim(in.Parsed.Path, "/")
	out := append(append(directoryModelCandidates(in, scope), ggufRepoCandidates(in, scope)...), ninferRepoCandidates(in, scope)...)
	if len(out) == 0 {
		return nil, &PreparationError{Reason: "incomplete_model_directory", Code: 2, Details: FailureDetails("listing", "incomplete_model_directory")}
	}
	return out, nil
}
func directoryModelCandidates(in inspectDiscoveryInput, scope string) []inspectCandidate {
	type dirState struct{ config, tokenizer, weights bool }
	states := map[string]*dirState{}
	for _, e := range in.Entries {
		rel, ok := scopeRelative(e.RelPath, scope)
		if !ok {
			continue
		}
		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		st := states[dir]
		if st == nil {
			st = &dirState{}
			states[dir] = st
		}
		base := strings.ToLower(path.Base(rel))
		st.config = st.config || base == "config.json"
		st.tokenizer = st.tokenizer || base == "tokenizer.json" || base == "tokenizer.model" || base == "tokenizer_config.json"
		st.weights = st.weights || strings.HasSuffix(base, ".safetensors") || (strings.HasSuffix(base, ".bin") && (strings.HasPrefix(base, "model") || strings.HasPrefix(base, "pytorch_model") || strings.HasPrefix(base, "weights")))
	}
	var dirs []string
	for d, st := range states {
		if st.config && st.tokenizer && st.weights {
			dirs = append(dirs, d)
		}
	}
	slices.Sort(dirs)
	out := make([]inspectCandidate, 0, len(dirs))
	for _, d := range dirs {
		dirPfx, total, count := pick(d == "", "", d+"/"), int64(0), 0
		for _, e := range in.Entries {
			rel, ok := scopeRelative(e.RelPath, scope)
			if !ok || (dirPfx != "" && !strings.HasPrefix(rel, dirPfx)) {
				continue
			}
			if relInDir := strings.TrimPrefix(rel, dirPfx); relInDir != "" && isModelAssetPath(relInDir) {
				count++
				if e.Size > 0 {
					total += e.Size
				}
			}
		}
		if count == 0 {
			continue
		}
		fullDir := joinRepoPath(scope, d)
		out = append(out, inspectCandidate{variant: buildDirectoryInspectVariant(in, fullDir, total, count), hasVision: in.ConfigVision[joinRepoPath(fullDir, "config.json")]})
	}
	return out
}
func ggufRepoCandidates(in inspectDiscoveryInput, scope string) []inspectCandidate {
	type shardGroup struct {
		primary string
		total   int
		size    int64
	}
	groups, out := map[string]*shardGroup{}, []inspectCandidate{}
	for _, e := range in.Entries {
		rel, ok := scopeRelative(e.RelPath, scope)
		if !ok {
			continue
		}
		full := joinRepoPath(scope, rel)
		if !strings.HasSuffix(strings.ToLower(full), ".gguf") || isRemoteAuxiliaryGGUF(full) {
			continue
		}
		if prefix, _, total, sharded := platforms.ParseGGUFShardFilename(path.Base(full)); sharded {
			if isRemoteAuxiliaryGGUF(prefix + ".gguf") {
				continue
			}
			dir := strings.TrimSuffix(full, "/"+path.Base(full))
			if dir == full {
				dir = ""
			}
			key := dir + "\x00" + strings.ToLower(prefix) + "\x00" + strconv.Itoa(total)
			g := groups[key]
			if g == nil {
				g = &shardGroup{primary: joinRepoPath(dir, fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, 1, total)), total: total}
				groups[key] = g
			}
			if e.Size > 0 {
				g.size += e.Size
			}
			continue
		}
		out = append(out, inspectCandidate{variant: buildFileInspectVariant(in, "gguf", full, e.Size, 0)})
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		g := groups[k]
		out = append(out, inspectCandidate{variant: buildFileInspectVariant(in, "gguf", g.primary, g.size, g.total)})
	}
	return out
}
func ninferRepoCandidates(in inspectDiscoveryInput, scope string) []inspectCandidate {
	out := []inspectCandidate{}
	for _, e := range in.Entries {
		rel, ok := scopeRelative(e.RelPath, scope)
		if !ok {
			continue
		}
		full := joinRepoPath(scope, rel)
		if strings.HasSuffix(strings.ToLower(full), ".ninfer") {
			out = append(out, inspectCandidate{variant: buildFileInspectVariant(in, "ninfer", full, e.Size, 0)})
		}
	}
	return out
}
