package provisioning

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// DefaultEngineMirrorBase is the Cloudflare R2 custom domain hosting Tier 2 engine blobs.
	DefaultEngineMirrorBase = "https://updates.evolocal.ai"
	// EngineMirrorBaseEnvVar overrides or disables the Tier 2 engine mirror base URL.
	EngineMirrorBaseEnvVar = "INFERYARD_ENGINE_MIRROR_BASE"
	// EngineMirrorSchemaVersion is the emitted manifest schema version (engine-mirror-manifest.v1).
	EngineMirrorSchemaVersion = 1
	// EngineMirrorTier2 identifies the Tier 2 pinned engine & runtime mirror set.
	EngineMirrorTier2 = "tier2"

	engineMirrorBlobPrefix = "engines/blobs"
)

// EngineMirrorAsset describes one content-addressed Tier 2 blob mirrored on Cloudflare R2.
type EngineMirrorAsset struct {
	ID          string `json:"id"`
	Family      string `json:"family"`
	ReleaseID   string `json:"release_id"`
	Platform    string `json:"platform"`
	Role        string `json:"role"`
	Filename    string `json:"filename"`
	UpstreamURL string `json:"upstream_url"`
	R2Key       string `json:"r2_key"`
	R2URL       string `json:"r2_url"`
	SHA256      string `json:"sha256"`
	Bytes       int64  `json:"bytes"`
}

// EngineMirrorManifest is the JSON contract (engine-mirror-manifest.v1) for Tier 2 mirroring.
type EngineMirrorManifest struct {
	SchemaVersion int                 `json:"schema_version"`
	Tier          string              `json:"tier"`
	MirrorBase    string              `json:"mirror_base"`
	TotalBytes    int64               `json:"total_bytes"`
	Assets        []EngineMirrorAsset `json:"assets"`
	Retired       []string            `json:"retired"`
}

type tier2AssetSeed struct {
	id, family, releaseID, platform, role, filename, upstreamURL, sha256 string
	bytes                                                                int64
}

type engineMirrorIndex struct {
	seeds       []tier2AssetSeed
	byUpstream  map[string]tier2AssetSeed
	wheelsByURL map[string]tier2AssetSeed
}

// tier2MirrorRegistry holds the single-owner Tier 2 engine mirror catalog.
// Package tests may temporarily swap it with t.Cleanup for offline local-server tests.
var tier2MirrorRegistry = buildTier2MirrorIndex(defaultTier2AssetSeeds())

func buildTier2MirrorIndex(seeds []tier2AssetSeed) engineMirrorIndex {
	byUpstream, wheelsByURL := make(map[string]tier2AssetSeed, len(seeds)), make(map[string]tier2AssetSeed, 6)
	normalized := make([]tier2AssetSeed, 0, len(seeds))
	for _, s := range seeds {
		s.sha256 = strings.ToLower(strings.TrimSpace(s.sha256))
		if s.filename == "" {
			s.filename = mirrorAssetFilename(s.upstreamURL)
		}
		normalized = append(normalized, s)
		byUpstream[s.upstreamURL] = s
		if s.role == "wheel" {
			wheelsByURL[s.upstreamURL] = s
		}
	}
	return engineMirrorIndex{seeds: normalized, byUpstream: byUpstream, wheelsByURL: wheelsByURL}
}

func mirrorAssetFilename(rawURL string) string {
	if src, err := ParseEngineSource(rawURL); err == nil && src.Filename != "" {
		return src.Filename
	}
	if u, err := url.Parse(rawURL); err == nil {
		if dec, err := url.PathUnescape(path.Base(u.Path)); err == nil && dec != "" && dec != "." && dec != "/" {
			return dec
		}
		return path.Base(u.Path)
	}
	return path.Base(rawURL)
}

func directLlamaSeed(arch pinnedDirectArchive, releaseID, platform string, size int64) tier2AssetSeed {
	return tier2AssetSeed{id: arch.buildID, family: "llama-cpp", releaseID: releaseID, platform: platform, role: "engine", upstreamURL: arch.url, sha256: arch.sha256, bytes: size}
}

func strataSeed(platform string) tier2AssetSeed {
	spec := StrataTerminalArchives[platform]
	return tier2AssetSeed{id: "engine-strata-" + strings.ReplaceAll(platform, "/", "-"), family: "strata", releaseID: StrataPinnedReleaseID, platform: platform, role: "engine", filename: spec.Filename, upstreamURL: StrataPinnedFeed + "/" + spec.Filename, sha256: spec.SHA256, bytes: spec.Bytes}
}

func polyPrebuiltSeed(platform string, size int64) tier2AssetSeed {
	pb := polystrataPinnedPrebuiltByPlatform[platform]
	return tier2AssetSeed{id: pb.buildID, family: "polystrata", releaseID: PolystrataPinnedReleaseID, platform: platform, role: "engine", upstreamURL: pb.url, sha256: pb.sha256, bytes: size}
}

func defaultTier2AssetSeeds() []tier2AssetSeed {
	winCPU, winCUDA, winRT := pinnedWinArchives["cpu"], pinnedWinArchives["cuda"], pinnedWinArchives["runtime"]
	return []tier2AssetSeed{
		// llama-cpp PrismML (7)
		directLlamaSeed(prismLlamaDirect["darwin/arm64:cpu"], PrismLlamaMacLinuxReleaseID, "darwin/arm64", 13217281),
		directLlamaSeed(prismLlamaDirect["darwin/amd64:cpu"], PrismLlamaMacLinuxReleaseID, "darwin/amd64", 12636129),
		directLlamaSeed(prismLlamaDirect["linux/amd64:cpu"], PrismLlamaMacLinuxReleaseID, "linux/amd64", 19834002),
		directLlamaSeed(prismLlamaDirect["linux/amd64:cuda"], PrismLlamaMacLinuxReleaseID, "linux/amd64", PrismLinuxCUDA128Bytes),
		{id: "engine-linux-arm64", family: "llama-cpp", releaseID: PrismLlamaMacLinuxReleaseID, platform: "linux/arm64", role: "engine", upstreamURL: PrismLlamaMacLinuxDownloadDir + "llama-prism-b12232-f702476-bin-ubuntu-arm64.tar.gz", sha256: "fd96b0a238c8efe51abfe1f27d025d83db80583761efa860c2ac3faab5f0b3de", bytes: 15091998},
		directLlamaSeed(prismLlamaDirect["windows/amd64:cpu"], PrismLlamaWinReleaseID, "windows/amd64", winCPU.bytes),
		directLlamaSeed(prismLlamaDirect["windows/amd64:cuda"], PrismLlamaWinReleaseID, "windows/amd64", winCUDA.bytes),
		// llama-cpp Upstream b12973 (6)
		directLlamaSeed(upstreamLlamaB12973Direct["darwin/arm64:cpu"], UpstreamLlamaB12973ReleaseID, "darwin/arm64", 17065928),
		{id: "engine-upstream-b12973-macos-x64", family: "llama-cpp", releaseID: UpstreamLlamaB12973ReleaseID, platform: "darwin/amd64", role: "engine", upstreamURL: UpstreamLlamaB12973DownloadDir + "llama-b12973-bin-macos-x64.tar.gz", sha256: "2a80b40f2e5aab0fea20d3bd06e9ab3cae88188d15dcc2d5957609b08b2365b3", bytes: 12778121},
		directLlamaSeed(upstreamLlamaB12973Direct["linux/amd64:cpu"], UpstreamLlamaB12973ReleaseID, "linux/amd64", 23770836),
		directLlamaSeed(upstreamLlamaB12973Direct["linux/amd64:cuda"], UpstreamLlamaB12973ReleaseID, "linux/amd64", UpstreamB12973LinuxCUDA128Bytes),
		{id: "engine-upstream-b12973-linux-arm64", family: "llama-cpp", releaseID: UpstreamLlamaB12973ReleaseID, platform: "linux/arm64", role: "engine", upstreamURL: UpstreamLlamaB12973DownloadDir + "llama-b12973-bin-ubuntu-arm64.tar.gz", sha256: "465f5a667489d0f5505cafe40157e19b85d41cc1850cf3cac4d8e5189933d265", bytes: 19311484},
		{id: "engine-upstream-b12973-win-x64", family: "llama-cpp", releaseID: UpstreamLlamaB12973ReleaseID, platform: "windows/amd64", role: "engine", upstreamURL: UpstreamLlamaB12973DownloadDir + "llama-b12973-bin-win-cpu-x64.zip", sha256: "617e10f8d9ad0029660fa2507c330e2141f98fb29c8712af6f4e4af7a2b3785f", bytes: 25598826},
		// CUDA runtimes (3)
		{id: "runtime-windows-cuda-cudart", family: "llama-cpp", releaseID: PrismLlamaWinReleaseID, platform: "windows/amd64", role: "runtime", filename: winRT.name, upstreamURL: pinnedWinBaseURL + winRT.name, sha256: winRT.sha256, bytes: winRT.bytes},
		{id: "runtime-linux-cuda-cudart", family: "llama-cpp", releaseID: "cuda-runtime-12.8.90", platform: "linux/amd64", role: "runtime", upstreamURL: LinuxCUDA128CudartURL, sha256: LinuxCUDA128CudartSHA256, bytes: LinuxCUDA128CudartBytes},
		{id: "runtime-linux-cuda-cublas", family: "llama-cpp", releaseID: "cuda-cublas-12.8.5.5", platform: "linux/amd64", role: "runtime", upstreamURL: LinuxCUDA128CublasURL, sha256: LinuxCUDA128CublasSHA256, bytes: LinuxCUDA128CublasBytes},
		// Managed-venv wheels (6)
		{id: "engine-mlx-lm", family: "mlx-lm", releaseID: "mlx-lm-" + MLXLMVersion, platform: "darwin/arm64", role: "wheel", filename: MLXLMWheelFilename, upstreamURL: MLXLMWheelURL, sha256: MLXLMWheelSHA256, bytes: MLXLMWheelBytes},
		{id: "runtime-mlx", family: "mlx-lm", releaseID: "mlx-" + MLXRuntimeVersion, platform: "darwin/arm64", role: "wheel", filename: MLXRuntimeWheelFilename, upstreamURL: MLXRuntimeWheelURL, sha256: MLXRuntimeWheelSHA256, bytes: MLXRuntimeWheelBytes},
		{id: "runtime-mlx-vlm", family: "mlx-lm", releaseID: "mlx-vlm-" + MLXVLMVersion, platform: "darwin/arm64", role: "wheel", filename: MLXVLMWheelFilename, upstreamURL: MLXVLMWheelURL, sha256: MLXVLMWheelSHA256, bytes: MLXVLMWheelBytes},
		{id: "engine-vllm", family: "vllm", releaseID: "vllm-" + VLLMVersion, platform: "darwin/arm64", role: "wheel", upstreamURL: VLLMDarwinWheelURL, sha256: VLLMDarwinWheelSHA256, bytes: VLLMDarwinWheelBytes},
		{id: "engine-vllm-metal", family: "vllm", releaseID: "vllm-" + VLLMVersion, platform: "darwin/arm64", role: "wheel", upstreamURL: VLLMMetalWheelURL, sha256: VLLMMetalWheelSHA256, bytes: VLLMMetalWheelBytes},
		{id: "engine-omlx", family: "omlx", releaseID: "omlx-" + OMLXVersion, platform: "darwin/arm64", role: "wheel", upstreamURL: OMLXWheelURL, sha256: OMLXWheelSHA256, bytes: OMLXWheelBytes},
		// Strata terminals (3)
		strataSeed("darwin/arm64"), strataSeed("linux/amd64"), strataSeed("windows/amd64"),
		// PolyStrata source + prebuilts (4)
		{id: "engine-polystrata", family: "polystrata", releaseID: PolystrataPinnedReleaseID, platform: "any", role: "source", upstreamURL: DefaultPolystrataSourceURL, sha256: DefaultPolystrataSourceSHA256, bytes: DefaultPolystrataSourceBytes},
		polyPrebuiltSeed("darwin/arm64", 1221526),
		polyPrebuiltSeed("linux/amd64", 81212258),
		polyPrebuiltSeed("windows/amd64", 81166456),
	}
}

// ValidateEngineMirrorBase validates and normalizes an engine mirror base URL.
// It accepts https:// origins and loopback http:// (127.0.0.1, localhost, [::1]) for local tests.
func ValidateEngineMirrorBase(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !isCleanASCIIURLText(trimmed) || strings.ContainsAny(trimmed, "?#@") {
		return "", false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User != nil || parsed.Host == "" || strings.HasSuffix(parsed.Host, ":") {
		return "", false
	}
	scheme, host := strings.ToLower(parsed.Scheme), strings.ToLower(parsed.Hostname())
	isLoopback := host == "127.0.0.1" || host == "localhost" || host == "::1"
	if host == "" || (scheme != "https" && !(scheme == "http" && isLoopback)) {
		return "", false
	}
	if portStr := parsed.Port(); portStr != "" {
		if p, pErr := strconv.Atoi(portStr); !isAllDigits(portStr) || pErr != nil || p < 1 || p > 65535 {
			return "", false
		}
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", false
	}
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if cleanPath != "" {
		for _, seg := range strings.Split(strings.TrimPrefix(cleanPath, "/"), "/") {
			if seg == "" || seg == "." || seg == ".." {
				return "", false
			}
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if portStr := parsed.Port(); portStr != "" {
		host += ":" + portStr
	}
	return scheme + "://" + host + cleanPath, true
}

func resolveActiveEngineMirrorBase() (string, bool) {
	raw := strings.TrimSpace(os.Getenv(EngineMirrorBaseEnvVar))
	if raw == "" {
		return DefaultEngineMirrorBase, true
	}
	if low := strings.ToLower(raw); low == "off" || low == "disabled" || low == "none" {
		return "", false
	}
	return ValidateEngineMirrorBase(raw)
}

func normalizeManifestBase(mirrorBase string) string {
	if trimmed := strings.TrimSpace(mirrorBase); trimmed == "" {
		return DefaultEngineMirrorBase
	} else if normalized, ok := ValidateEngineMirrorBase(trimmed); ok {
		return normalized
	} else {
		return strings.TrimRight(trimmed, "/")
	}
}

// Tier2MirrorAssets returns all pinned Tier 2 engine and runtime assets for mirrorBase.
func Tier2MirrorAssets(mirrorBase string) []EngineMirrorAsset {
	base := normalizeManifestBase(mirrorBase)
	out := make([]EngineMirrorAsset, 0, len(tier2MirrorRegistry.seeds))
	for _, s := range tier2MirrorRegistry.seeds {
		r2Key := engineMirrorBlobPrefix + "/" + s.sha256 + "/" + s.filename
		out = append(out, EngineMirrorAsset{
			ID: s.id, Family: s.family, ReleaseID: s.releaseID, Platform: s.platform,
			Role: s.role, Filename: s.filename, UpstreamURL: s.upstreamURL,
			R2Key: r2Key, R2URL: base + "/" + r2Key, SHA256: s.sha256, Bytes: s.bytes,
		})
	}
	return out
}

// BuildTier2MirrorManifest constructs the engine-mirror-manifest.v1 payload for mirrorBase.
func BuildTier2MirrorManifest(mirrorBase string) EngineMirrorManifest {
	base := normalizeManifestBase(mirrorBase)
	assets := Tier2MirrorAssets(base)
	var total int64
	for _, a := range assets {
		total += a.Bytes
	}
	return EngineMirrorManifest{
		SchemaVersion: EngineMirrorSchemaVersion, Tier: EngineMirrorTier2,
		MirrorBase: base, TotalBytes: total, Assets: assets, Retired: []string{},
	}
}

func lookupSeedInMap(m map[string]tier2AssetSeed, rawURL string) (tier2AssetSeed, bool) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return tier2AssetSeed{}, false
	}
	if seed, ok := m[trimmed]; ok {
		return seed, true
	}
	if parsed, err := ParseEngineSource(trimmed); err == nil {
		seed, ok := m[parsed.URL]
		return seed, ok
	}
	return tier2AssetSeed{}, false
}

// ResolveEngineMirrorURL resolves a pinned Tier 2 (upstreamURL, expectedSHA256) pair
// to its content-addressed R2 mirror URL using INFERYARD_ENGINE_MIRROR_BASE (or default).
func ResolveEngineMirrorURL(upstreamURL, expectedSHA256 string) (string, bool) {
	sha := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if !engineSHA256RE.MatchString(sha) {
		return "", false
	}
	base, enabled := resolveActiveEngineMirrorBase()
	if !enabled {
		return "", false
	}
	seed, ok := lookupSeedInMap(tier2MirrorRegistry.byUpstream, upstreamURL)
	if !ok || seed.sha256 != sha {
		return "", false
	}
	mirrorURL := base + "/" + engineMirrorBlobPrefix + "/" + seed.sha256 + "/" + seed.filename
	if mirrorURL == strings.TrimSpace(upstreamURL) {
		return "", false
	}
	return mirrorURL, true
}

// LookupTier2WheelSHA256 returns the pinned lowercase SHA-256 and byte length
// for a Tier 2 managed-venv wheel URL.
func LookupTier2WheelSHA256(wheelURL string) (string, int64, bool) {
	seed, ok := lookupSeedInMap(tier2MirrorRegistry.wheelsByURL, wheelURL)
	if !ok {
		return "", 0, false
	}
	return seed.sha256, seed.bytes, true
}

// HasPinnedTier2Wheel reports whether specs contains at least one pinned Tier 2 wheel URL.
func HasPinnedTier2Wheel(specs []string) bool {
	for _, spec := range specs {
		if _, ok := lookupSeedInMap(tier2MirrorRegistry.wheelsByURL, spec); ok {
			return true
		}
	}
	return false
}

func stagePinnedWheelsImpl(ctx context.Context, wheelURLs []string, stageDir string, opts StagePinnedWheelsOptions) ([]string, error) {
	if len(wheelURLs) == 0 {
		return nil, nil
	}
	out := append([]string(nil), wheelURLs...)
	if !HasPinnedTier2Wheel(out) {
		return out, nil
	}
	if strings.TrimSpace(stageDir) == "" || opts.Timeout < 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return nil, diskErr(err)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultUVInstallTimeout
	}
	client := opts.Client
	if client == nil {
		var err error
		if client, err = NewHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return nil, err
		}
		defer client.CloseIdleConnections()
	}
	stagedByURL := make(map[string]string, len(out))
	for i, raw := range out {
		seed, ok := lookupSeedInMap(tier2MirrorRegistry.wheelsByURL, raw)
		if !ok {
			continue
		}
		if prev, exists := stagedByURL[seed.upstreamURL]; exists {
			out[i] = prev
			continue
		}
		destPath, size := filepath.Join(stageDir, seed.filename), seed.bytes
		if _, err := DownloadFile(ctx, DownloadFileOptions{
			URL: seed.upstreamURL, DestPath: destPath, ExpectedSHA256: seed.sha256,
			ExpectedSize: &size, ProxyOrigin: opts.ProxyOrigin, Timeout: timeout,
			Stage: "downloading_wheels", VerifyStage: "downloading_wheels", Detail: seed.filename,
			Emitter: opts.Emitter, Client: client,
			IncompleteReason: engineAcquireIncomplete, ChecksumMismatchReason: engineChecksumMismatch,
		}); err != nil {
			return nil, err
		}
		stagedByURL[seed.upstreamURL] = destPath
		out[i] = destPath
	}
	return out, nil
}

func shouldFallbackFromEngineMirror(ctx context.Context, err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
		return false
	}
	prep, ok := errors.AsType[*PreparationError](err)
	if !ok || prep == nil || prep.Reason == "io_error" || prep.Reason == "invalid_input" ||
		prep.Reason == "invalid_proxy_origin" || prep.Reason == "output_exists" {
		return false
	}
	stage, _ := prep.Details["failure_stage"].(string)
	cause, _ := prep.Details["failure_cause"].(string)
	if stage == "disk_write" || cause == "io_error" || cause == "disk_full" || cause == "permission_denied" {
		return false
	}
	return stage == "download_open" || stage == "download_body" || stage == "verify"
}

// IsWheelStageNetworkError reports whether a StagePinnedWheels error is a pure network/transport
// error (never cancellation, disk I/O, or checksum mismatch).
func IsWheelStageNetworkError(ctx context.Context, err error) bool {
	if !shouldFallbackFromEngineMirror(ctx, err) {
		return false
	}
	prep, ok := errors.AsType[*PreparationError](err)
	if !ok || prep == nil {
		return false
	}
	stage, _ := prep.Details["failure_stage"].(string)
	return stage == "download_open" || stage == "download_body"
}
