package provisioning

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/internal/modelguard"
)

const (
	ModelInspectDefinition = "model-inspect.v1"
	DefaultEvalSuite       = "zh-core"
)

var (
	inspectAvailableSuites = []string{"zh-core", "zh-smoke", "zh-os-ops", "zh-vision", "zh-svg-pelican", "agent-interaction"}
	inspectSlugRE          = regexp.MustCompile(`[^a-z0-9_]+`)
	inspectFitRanks        = map[string]int{"optimal": 4, "fits": 3, "tight": 2, "unknown": 1}
)

type (
	ModelInspectOptions struct {
		URL, Kind, TokenEnv, ProxyOrigin, HFEndpoint, DiskPath string
		Hardware                                               *catalog.HardwareProfile
		Suites                                                 []string
		Timeout                                                time.Duration
		Client                                                 *HTTPClient
	}
	ModelInspectVariant struct {
		ID                string `json:"id"`
		Label             string `json:"label"`
		Kind              string `json:"kind"`
		Filename          string `json:"filename"`
		Path              string `json:"path"`
		PinnedURL         string `json:"pinned_url"`
		DownloadURL       string `json:"download_url"`
		Bytes             int64  `json:"bytes"`
		ShardCount        int    `json:"shard_count,omitempty"`
		FileCount         int    `json:"file_count,omitempty"`
		Quantization      string `json:"quantization,omitempty"`
		EstimatedMemBytes     int64  `json:"estimated_mem_bytes,omitempty"`
		EstimatedWeightsBytes int64  `json:"estimated_weights_bytes,omitempty"`
		EstimatedKVBytes      int64  `json:"estimated_kv_bytes,omitempty"`
		AssumedContextSize    int    `json:"assumed_context_size,omitempty"`
		MinDiskBytes          int64  `json:"min_disk_bytes,omitempty"`
		Fit               string `json:"fit"`
		FitReason         string `json:"fit_reason,omitempty"`
		DiskOK            bool   `json:"disk_ok"`
		Recommended       bool   `json:"recommended"`
		EngineFamily      string `json:"engine_family"`
		RequiresMLXVLM    bool   `json:"requires_mlx_vlm,omitempty"`
	}
	ModelInspectEngine struct {
		Family       string `json:"family"`
		Version      string `json:"version,omitempty"`
		Platform     string `json:"platform,omitempty"`
		InstallMode  string `json:"install_mode,omitempty"`
		ManualOnly   bool   `json:"manual_only,omitempty"`
		ManualReason string `json:"manual_reason,omitempty"`
		ReleaseURL   string `json:"release_url,omitempty"`
	}
	ModelInspectSuites struct {
		Default   string   `json:"default"`
		Selected  []string `json:"selected"`
		Available []string `json:"available"`
	}
	ModelInspectResult struct {
		Definition         string                `json:"definition"`
		Platform           string                `json:"platform"`
		Repository         string                `json:"repository"`
		Revision           string                `json:"revision"`
		Kind               string                `json:"kind"`
		SourceURL          string                `json:"source_url"`
		PinnedURL          string                `json:"pinned_url"`
		DownloadURL        string                `json:"download_url"`
		Filename           string                `json:"filename"`
		Bytes              *int64                `json:"bytes"`
		AlreadyPinned      bool                  `json:"already_pinned"`
		NeedsVariantSelect bool                  `json:"needs_variant_select"`
		Variants           []ModelInspectVariant `json:"variants"`
		RecommendedVariant string                `json:"recommended_variant,omitempty"`
		Security           modelguard.Report     `json:"security"`
		Engine             ModelInspectEngine    `json:"engine"`
		Suites             ModelInspectSuites    `json:"suites"`
		HumanSummary       string                `json:"human_summary"`
		NextCommand        string                `json:"next_command,omitempty"`
		ModelRequestsSent  int                   `json:"model_requests_sent"`
	}
)

func InspectModelSource(ctx context.Context, opts ModelInspectOptions) (ModelInspectResult, error) {
	parsed, pErr := parseResolvableSourceWithEndpoint(strings.TrimRight(RewriteModelScopeLegacyURL(strings.TrimSpace(opts.URL)), "/"), cmp.Or(opts.Kind, "auto"), opts.HFEndpoint)
	fromHF, alreadyPinned := pErr == nil && parsed.Platform == "huggingface", pErr == nil && revisionRE.MatchString(strings.ToLower(parsed.Ref))
	res, retryURL, err := inspectModelSourceOnce(ctx, opts)
	if err == nil {
		return res, nil
	}
	if _, ok := shouldFallbackToOfficial(ctx, ModelAcquireOptions{HFEndpoint: opts.HFEndpoint}, strings.TrimSpace(opts.URL), fromHF, err); !ok {
		return ModelInspectResult{}, inspectAuthHint(err)
	}
	fb := opts
	fb.HFEndpoint, fb.URL = officialHFEndpoint, cmp.Or(retryURL, opts.URL)
	if res, _, err = inspectModelSourceOnce(ctx, fb); err != nil {
		return ModelInspectResult{}, inspectAuthHint(err)
	}
	res.AlreadyPinned = alreadyPinned
	return res, nil
}
func inspectAuthHint(err error) error {
	prep, ok := errors.AsType[*PreparationError](err)
	if !ok || strVal(prep.Details, "failure_cause") != "auth_required" {
		return err
	}
	details := map[string]any{}
	maps.Copy(details, prep.Details)
	details["message"] = "upstream returned 401/403; export the provider token and pass --token-env <ENV>"
	prep.Details = details
	return err
}
func isInspectAuthErr(err error) bool {
	prep, ok := errors.AsType[*PreparationError](err)
	return ok && strVal(prep.Details, "failure_cause") == "auth_required"
}
func inspectModelSourceOnce(ctx context.Context, opts ModelInspectOptions) (ModelInspectResult, string, error) {
	parsed, err := parseResolvableSourceWithEndpoint(strings.TrimRight(RewriteModelScopeLegacyURL(strings.TrimSpace(opts.URL)), "/"), cmp.Or(opts.Kind, "auto"), opts.HFEndpoint)
	if err != nil {
		return ModelInspectResult{}, "", err
	}
	fromHF, alreadyPinned := parsed.Platform == "huggingface", revisionRE.MatchString(strings.ToLower(parsed.Ref))
	sourceURL := inspectSourceURL(parsed, "")
	knownRev := pick(alreadyPinned, strings.ToLower(parsed.Ref), "")
	base := ModelInspectResult{Definition: ModelInspectDefinition, Platform: parsed.Platform, Repository: parsed.Repository, Kind: pick(parsed.Kind == "directory", "repo", parsed.Kind), SourceURL: sourceURL, AlreadyPinned: alreadyPinned, Variants: []ModelInspectVariant{}, Suites: normalizeInspectSuites(opts.Suites)}
	base.Security = modelguard.AuditRemoteModel(modelguard.RemoteAuditInput{Platform: parsed.Platform, Repo: parsed.Repository, Revision: knownRev, SourceURL: sourceURL, Kind: base.Kind}, modelguard.ActivePolicy())
	if base.Security.Blocked() && !base.Security.CanOverride {
		fillInspectFallback(&base, parsed, knownRev, opts.HFEndpoint)
		base.HumanSummary = inspectHumanSummary(base, parsed.Ref)
		return base, "", nil
	}
	timeout := tryGet(&err, func() (time.Duration, error) {
		return resolveTimeoutProxy(opts.ProxyOrigin, opts.Timeout, defaultResolveTimeout, "invalid_model_source")
	})
	token := tryGet(&err, func() (string, error) { return readTokenEnv(opts.TokenEnv, modelResolveFailed) })
	client, closeClient := tryGet2(&err, func() (*HTTPClient, func(), error) {
		return acquireHTTPClient(opts.Client, opts.ProxyOrigin, opts.HFEndpoint, fromHF, timeout)
	})
	if err != nil {
		return ModelInspectResult{}, "", err
	}
	defer closeClient()
	token = tokenForPlatform(parsed.Platform, token, opts.HFEndpoint)
	apiHdrs, authOrigin := authHeaders("Accept", "application/json", token), authOriginForHost(parsed.Host(), token, opts.HFEndpoint)
	revision := knownRev
	if !alreadyPinned {
		if revision, err = resolveRemoteRevision(ctx, client, parsed, apiHdrs, authOrigin, opts.HFEndpoint); err != nil {
			return ModelInspectResult{}, "", err
		}
	}
	retryURL := inspectSourceURL(parsed, revision)
	entries, treeOK, treeErr := fetchInspectTree(ctx, client, parsed, revision, apiHdrs, authOrigin, opts.HFEndpoint)
	if treeErr != nil {
		if parsed.Kind == "directory" || isInspectAuthErr(treeErr) {
			return ModelInspectResult{}, retryURL, treeErr
		}
		entries, treeOK = nil, false
	}
	texts, visions := map[string][]byte{}, map[string]bool{}
	if parsed.Kind == "directory" && treeOK {
		if texts, visions, err = fetchInspectTextFiles(ctx, client, parsed, revision, token, authOrigin, opts.HFEndpoint, inspectTextFileTargets(entries, pick(parsed.Kind == "directory", strings.Trim(parsed.Path, "/"), ""))); err != nil {
			return ModelInspectResult{}, retryURL, err
		}
	}
	base.Revision = revision
	auditFiles := filterInspectAuditFiles(entries, parsed)
	base.Security = modelguard.AuditRemoteModel(modelguard.RemoteAuditInput{Platform: parsed.Platform, Repo: parsed.Repository, Revision: revision, SourceURL: sourceURL, Kind: base.Kind, Files: auditFiles, TextFiles: texts}, modelguard.ActivePolicy())
	hw := catalog.HardwareProfile{}
	if opts.Hardware != nil {
		hw = *opts.Hardware
	} else {
		hw = catalog.DetectLocalHardware(opts.DiskPath)
	}
	cands, vErr := discoverInspectCandidates(ctx, inspectDiscoveryInput{Parsed: parsed, Revision: revision, HFEndpoint: opts.HFEndpoint, Entries: entries, ConfigVision: visions,
		ProbeHead: func(pctx context.Context, rel string) (*int64, error) {
			resp, err := doAPIRequest(pctx, client, http.MethodHead, buildFileDownloadURLWithEndpoint(parsed.Platform, parsed.Repository, revision, rel, opts.HFEndpoint), authHeaders("Accept-Encoding", "identity", token), authOrigin, modelResolveFailed, "probe")
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			if resp.StatusCode >= 400 && resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotImplemented {
				return nil, dlErr(modelResolveFailed, "probe", classifyHTTPStatus(resp.StatusCode))
			}
			return parseContentLength(resp.Header), nil
		}})
	if vErr != nil {
		if !base.Security.Blocked() {
			return ModelInspectResult{}, retryURL, vErr
		}
		fillInspectFallback(&base, parsed, revision, opts.HFEndpoint)
		base.HumanSummary, base.NextCommand = inspectHumanSummary(base, parsed.Ref), inspectNextCommand(base, opts)
		return base, retryURL, nil
	}
	variants, engine := buildRankedInspectVariants(cands, hw)
	base.Variants = variants
	if len(variants) > 1 {
		base.Kind, base.NeedsVariantSelect = "repo", true
	} else if len(variants) == 1 {
		base.Kind = variants[0].Kind
	}
	if len(variants) > 0 {
		rv := variants[0]
		base.RecommendedVariant, base.PinnedURL, base.DownloadURL, base.Filename = rv.ID, rv.PinnedURL, rv.DownloadURL, rv.Filename
		base.Bytes = pick(rv.Bytes > 0, &rv.Bytes, nil)
		base.Engine = inspectEngineFromResolution(engine)
	} else {
		fillInspectFallback(&base, parsed, revision, opts.HFEndpoint)
	}
	base.HumanSummary, base.NextCommand = inspectHumanSummary(base, parsed.Ref), inspectNextCommand(base, opts)
	return base, retryURL, nil
}
func inspectSourceURL(parsed ResolvableModelSource, revision string) string {
	ref, sub := cmp.Or(strings.ToLower(revision), quoteURLSegment(parsed.Ref)), strings.Trim(parsed.Path, "/")
	if parsed.Kind == "directory" {
		if revision == "" && sub == "" {
			return fmt.Sprintf("https://%s/%s", parsed.Host(), parsed.Repository)
		}
		return fmt.Sprintf("https://%s/%s/tree/%s%s", parsed.Host(), parsed.Repository, ref, pick(sub != "", "/"+quoteURLPath(sub), ""))
	}
	return fmt.Sprintf("https://%s/%s/blob/%s/%s", parsed.Host(), parsed.Repository, ref, quoteURLPath(parsed.Path))
}
func fillInspectFallback(r *ModelInspectResult, parsed ResolvableModelSource, revision, hfEndpoint string) {
	rev := strings.ToLower(revision)
	if revisionRE.MatchString(rev) {
		r.Revision, r.PinnedURL = rev, inspectSourceURL(parsed, rev)
		if parsed.Kind == "directory" {
			r.DownloadURL, r.Filename = r.PinnedURL, sourceFilename(cmp.Or(strings.Trim(parsed.Path, "/"), parsed.Repository))
		} else if parsed.Path != "" {
			r.DownloadURL, r.Filename = buildFileDownloadURLWithEndpoint(parsed.Platform, parsed.Repository, rev, parsed.Path, hfEndpoint), path.Base(parsed.Path)
		}
	}
	if r.Filename == "" {
		r.Filename = pick(parsed.Path != "", path.Base(parsed.Path), sourceFilename(parsed.Repository))
	}
}
func fetchInspectTree(ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, revision string, apiHdrs http.Header, authOrigin *URLOrigin, hfEndpoint string) ([]modelguard.RemoteFileEntry, bool, error) {
	subpath := pick(parsed.Kind == "directory", strings.Trim(parsed.Path, "/"), "")
	payload, _, err := fetchAPIJSON(ctx, client, buildTreeAPIURLWithEndpoint(parsed.Platform, parsed.Repository, revision, subpath, hfEndpoint), apiHdrs, authOrigin, modelResolveFailed, "listing", false)
	if err != nil {
		return nil, false, err
	}
	entries, ok := remoteEntriesFromTree(payload, parsed.Platform)
	if !ok {
		return nil, false, dlErr(modelResolveFailed, "listing", "upstream_http_error")
	}
	if subpath != "" && !slices.ContainsFunc(entries, func(e modelguard.RemoteFileEntry) bool {
		return e.RelPath == subpath || strings.HasPrefix(e.RelPath, subpath+"/")
	}) {
		for i := range entries {
			entries[i].RelPath = joinRepoPath(subpath, entries[i].RelPath)
		}
	}
	return entries, true, nil
}
func fetchInspectTextFiles(ctx context.Context, client *HTTPClient, parsed ResolvableModelSource, revision, token string, authOrigin *URLOrigin, hfEndpoint string, targets []modelguard.RemoteFileEntry) (map[string][]byte, map[string]bool, error) {
	texts, visions, hdrs := map[string][]byte{}, map[string]bool{}, authHeaders("Accept", "*/*", token)
	for _, target := range targets {
		resp, err := doAPIRequest(ctx, client, http.MethodGet, buildFileDownloadURLWithEndpoint(parsed.Platform, parsed.Repository, revision, target.RelPath, hfEndpoint), hdrs, authOrigin, modelResolveFailed, "preflight")
		if err != nil {
			return nil, nil, err
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, inspectTextFileMaxBytes+1))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, nil, dlErr(modelResolveFailed, "preflight", classifyHTTPStatus(resp.StatusCode))
		}
		if resp.StatusCode != http.StatusOK || readErr != nil || len(raw) > inspectTextFileMaxBytes {
			continue
		}
		texts[target.RelPath] = raw
		if strings.EqualFold(path.Base(target.RelPath), "config.json") {
			visions[target.RelPath] = inspectConfigHasVision(raw)
		}
	}
	return texts, visions, nil
}
func normalizeInspectSuites(in []string) ModelInspectSuites {
	selected := []string{}
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(selected, s) {
			selected = append(selected, s)
		}
	}
	if len(selected) == 0 {
		selected = []string{DefaultEvalSuite}
	}
	return ModelInspectSuites{Default: DefaultEvalSuite, Selected: selected, Available: slices.Clone(inspectAvailableSuites)}
}
func buildRankedInspectVariants(cands []inspectCandidate, hw catalog.HardwareProfile) ([]ModelInspectVariant, AutoEngineResolution) {
	for i := range cands {
		applyInspectFit(&cands[i].variant, hw)
	}
	slices.SortStableFunc(cands, func(a, b inspectCandidate) int { return compareInspectCandidates(a.variant, b.variant, hw) })
	variants, recommended := make([]ModelInspectVariant, len(cands)), AutoEngineResolution{}
	goos, goarch := inspectEngineGOOS(hw), inspectEngineGOARCH(hw)
	for i := range cands {
		v := cands[i].variant
		eng := ResolveAutoInstallEngine(AutoEngineResolveRequest{Source: v.PinnedURL, Format: v.Kind, Name: v.Filename, GOOS: goos, GOARCH: goarch, GPUName: hw.GPULabel, HasMetal: strings.EqualFold(strings.TrimSpace(hw.Backend), "metal"), HasCUDA: strings.EqualFold(strings.TrimSpace(hw.Backend), "cuda")})
		v.EngineFamily = eng.Family
		caps, _ := engine.CapabilitiesOf(eng.Family)
		v.RequiresMLXVLM = eng.RequiresMLXVLM || (caps.SupportsFormalMode && v.Kind == "directory" && cands[i].hasVision)
		if i == 0 {
			v.Recommended, recommended = true, eng
		}
		assignInspectIdentity(variants, &v, i)
		variants[i] = v
	}
	return variants, recommended
}
func assignInspectIdentity(existing []ModelInspectVariant, v *ModelInspectVariant, idx int) {
	base := pick(v.Kind == "directory", v.Filename, cmp.Or(v.Quantization, trimInspectModelExt(v.Filename), v.Filename, v.Kind))
	id := cmp.Or(strings.Trim(inspectSlugRE.ReplaceAllString(strings.ToLower(base), "-"), "-"), v.Kind)
	candidate := id
	for n := 2; slices.ContainsFunc(existing[:idx], func(o ModelInspectVariant) bool { return o.ID == candidate }); n++ {
		candidate = fmt.Sprintf("%s-%d", id, n)
	}
	v.ID, v.Label = candidate, cmp.Or(v.Quantization, v.Filename, candidate)
}
func trimInspectModelExt(s string) string {
	if low := strings.ToLower(s); strings.HasSuffix(low, ".gguf") || strings.HasSuffix(low, ".ninfer") {
		return s[:strings.LastIndexByte(s, '.')]
	}
	return s
}
func applyInspectFit(v *ModelInspectVariant, hw catalog.HardwareProfile) {
	if v.Bytes > 0 {
		const assumedCtx = int64(8192)
		wBytes, kvBytes, estBytes := catalog.EstimateWeightsAndKVBytes(v.Bytes, assumedCtx, 1.0, catalog.ModelKVArch{})
		v.EstimatedWeightsBytes, v.EstimatedKVBytes, v.EstimatedMemBytes = wBytes, kvBytes, estBytes
		v.AssumedContextSize, v.MinDiskBytes = int(assumedCtx), catalog.DefaultMinDiskBytes(v.Bytes)
	}
	v.DiskOK = hw.DiskFreeBytes == nil || *hw.DiskFreeBytes >= v.MinDiskBytes
	backend := strings.ToLower(strings.TrimSpace(hw.Backend))
	capBytes := pick(backend == "metal" || backend == "cuda" || backend == "hip" || backend == "rocm", hw.VRAMBytes, int64(float64(hw.RAMTotalBytes)*catalog.HostMemoryFraction))
	v.Fit, v.FitReason = "unknown", pick(capBytes <= 0 && v.Bytes > 0, "unknown_hardware", "unknown_size")
	if v.Bytes <= 0 || v.EstimatedMemBytes <= 0 || capBytes <= 0 {
		return
	}
	ratio := float64(v.EstimatedMemBytes) / float64(capBytes)
	v.Fit = pick(ratio <= 0.65, "optimal", pick(ratio <= 0.90, "fits", pick(ratio <= 1.05, "tight", "wont_fit")))
	v.FitReason = map[string]string{"optimal": "optimal_headroom", "fits": "fits_memory", "tight": "tight_memory", "wont_fit": "insufficient_memory"}[v.Fit]
	if (backend == "cuda" || backend == "hip" || backend == "rocm") && (engine.ModelFormat(v.Kind) == engine.ModelFormatGGUF || engine.ModelFormat(v.Kind) == engine.ModelFormatNInfer) && v.EstimatedMemBytes > capBytes && hw.RAMTotalBytes > 0 && v.EstimatedMemBytes <= int64(float64(hw.RAMTotalBytes)*0.75) {
		v.Fit, v.FitReason = "tight", "partial_offload_ram"
	}
}
func inspectEngineGOOS(hw catalog.HardwareProfile) string {
	return cmp.Or(map[string]string{"darwin": "darwin", "macos": "darwin", "linux": "linux", "windows": "windows"}[strings.ToLower(strings.TrimSpace(hw.Platform))], runtime.GOOS)
}
func inspectEngineGOARCH(hw catalog.HardwareProfile) string {
	goos := inspectEngineGOOS(hw)
	if goos == runtime.GOOS {
		return runtime.GOARCH
	}
	return pick(goos == "darwin", "arm64", "amd64")
}
func inspectKindRank(kind string, hw catalog.HardwareProfile) int {
	order := map[bool][]string{true: {"directory", "gguf", "ninfer"}, false: {"gguf", "ninfer", "directory"}}[inspectEngineGOOS(hw) == "darwin" && strings.EqualFold(strings.TrimSpace(hw.Backend), "metal")]
	return max(0, slices.Index(order, kind))
}
func compareInspectCandidates(a, b ModelInspectVariant, hw catalog.HardwareProfile) int {
	for _, c := range []int{pick(a.DiskOK, -1, 1) * pick(a.DiskOK != b.DiskOK, 1, 0), cmp.Compare(inspectFitRanks[b.Fit], inspectFitRanks[a.Fit]), inspectKindRank(a.Kind, hw) - inspectKindRank(b.Kind, hw), inspectQuantRank(a.Quantization) - inspectQuantRank(b.Quantization), pick(a.Bytes > 0 && b.Bytes > 0, cmp.Compare(a.Bytes, b.Bytes), 0), strings.Compare(a.Path, b.Path), strings.Compare(a.Filename, b.Filename)} {
		if c != 0 {
			return c
		}
	}
	return 0
}
func inspectEngineFromResolution(res AutoEngineResolution) ModelInspectEngine {
	return ModelInspectEngine{Family: res.Family, Version: res.Build.Version, Platform: res.Build.Platform, InstallMode: string(res.Build.InstallMode), ManualOnly: res.Build.ManualOnly, ManualReason: res.Build.ManualReason, ReleaseURL: res.Build.ReleaseURL}
}
func recommendedInspectVariant(r ModelInspectResult) *ModelInspectVariant {
	if i := slices.IndexFunc(r.Variants, func(v ModelInspectVariant) bool { return r.RecommendedVariant != "" && v.ID == r.RecommendedVariant }); i >= 0 {
		return &r.Variants[i]
	}
	if i := slices.IndexFunc(r.Variants, func(v ModelInspectVariant) bool { return v.Recommended }); i >= 0 {
		return &r.Variants[i]
	}
	return nil
}
func formatInspectBytes(n int64) string {
	units, value := []string{"B", "KiB", "MiB", "GiB"}, float64(n)
	i := 0
	for value >= 1024 && i < len(units)-1 {
		value, i = value/1024, i+1
	}
	return pick(i == 0, fmt.Sprintf("%d B", n), fmt.Sprintf("%.1f %s", value, units[i]))
}
func inspectHumanSummary(r ModelInspectResult, fallbackRef string) string {
	rev := cmp.Or(r.Revision, fallbackRef)
	rev = rev[:min(len(rev), 7)]
	security := pick(r.Security.Blocked(), "安全：block（阻断，"+pick(r.Security.CanOverride, "可用 --allow-unsafe-model 覆盖", "不可覆盖")+"）",
		pick(r.Security.Warned(), fmt.Sprintf("安全：warn（警告 %d 项）", len(r.Security.Findings)), pick(r.Security.Verdict == modelguard.VerdictPass, "安全：pass（通过）", "安全："+cmp.Or(string(r.Security.Verdict), "unknown"))))
	recommended := "推荐：无可用变体"
	if v := recommendedInspectVariant(r); v != nil {
		size := pick(v.Bytes > 0, fmt.Sprintf("%s (%d B)", formatInspectBytes(v.Bytes), v.Bytes), "未知")
		recommended = fmt.Sprintf("推荐：%s（%s，fit=%s%s%s）", v.Filename, size, v.Fit, pick(v.Quantization != "", "，"+v.Quantization, ""), pick(len(r.Variants) > 1, fmt.Sprintf("；共 %d 个可选量化", len(r.Variants)), ""))
	}
	engine := cmp.Or(r.Engine.Family, "未确定") + pick(r.Engine.Version != "", " "+r.Engine.Version, "") + pick(r.Engine.ManualOnly && r.Engine.ManualReason != "", "（需手动安装："+r.Engine.ManualReason+"）", "")
	return strings.Join([]string{fmt.Sprintf("来源：%s@%s", r.Repository, rev), security, recommended, "引擎：" + engine, "题集：" + strings.Join(r.Suites.Selected, ", ")}, "\n")
}
func inspectNextCommand(r ModelInspectResult, opts ModelInspectOptions) string {
	pinned := strings.TrimSpace(r.PinnedURL)
	if pinned == "" || (r.Security.Blocked() && !r.Security.CanOverride) {
		return ""
	}
	cmd := fmt.Sprintf("inferyard eval '%s' --suite %s --yes", strings.ReplaceAll(pinned, "'", `'\''`), strings.Join(r.Suites.Selected, " --suite "))
	cmd += pick(strings.TrimSpace(opts.TokenEnv) != "", " --token-env "+strings.TrimSpace(opts.TokenEnv), "")
	cmd += pick(r.Security.Blocked() && r.Security.CanOverride, " --allow-unsafe-model", "")
	return cmd
}
func SelectInspectVariant(res ModelInspectResult, selector string) (ModelInspectVariant, error) {
	if len(res.Variants) == 0 {
		return ModelInspectVariant{}, errors.New("no model variants available")
	}
	sel := strings.TrimSpace(selector)
	if sel == "" || strings.EqualFold(sel, "auto") {
		if v := recommendedInspectVariant(res); v != nil {
			return *v, nil
		}
		return res.Variants[0], nil
	}
	for _, v := range res.Variants {
		if strings.EqualFold(v.ID, sel) || (v.Quantization != "" && strings.EqualFold(v.Quantization, sel)) || strings.EqualFold(v.Filename, sel) || strings.EqualFold(v.Path, sel) || strings.EqualFold(trimInspectModelExt(v.Filename), trimInspectModelExt(sel)) || strings.EqualFold(trimInspectModelExt(v.Path), trimInspectModelExt(sel)) {
			return v, nil
		}
	}
	ids := make([]string, len(res.Variants))
	for i, v := range res.Variants {
		ids[i] = v.ID
	}
	return ModelInspectVariant{}, fmt.Errorf("variant %q not found (available: %s)", selector, strings.Join(ids, ", "))
}
func (r ModelInspectResult) ToModelResolve() ModelResolve {
	kind, variantPath := pick(r.Kind == "repo", "", r.Kind), ""
	if v := recommendedInspectVariant(r); v != nil {
		kind, variantPath = v.Kind, v.Path
	} else if len(r.Variants) > 0 {
		kind, variantPath = r.Variants[0].Kind, r.Variants[0].Path
	}
	return ModelResolve{Definition: ModelResolveDefinition, Kind: kind, Platform: r.Platform, Repository: r.Repository, Revision: r.Revision, Path: variantPath, PinnedURL: r.PinnedURL, DownloadURL: r.DownloadURL, Filename: r.Filename, Bytes: r.Bytes, AlreadyPinned: r.AlreadyPinned, ModelRequestsSent: r.ModelRequestsSent}
}
