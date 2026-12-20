package catalog

import (
	"cmp"
	"errors"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
)

const (
	defaultPlanSuite        = "zh-core"
	defaultPlanSmokeSuite   = "zh-smoke"
	defaultPlanSmokeMinPass = 0.6
	defaultPlanMaxModels    = 8
)

var (
	defaultPlanExpectedVersion = embedded.ToolVersion()
	curationSlugRE             = regexp.MustCompile(`[^a-z0-9._-]+`)
)

// PendingCatalogItem describes one unmeasured active artifact in ListPending output.
type PendingCatalogItem struct {
	FamilyID      string `json:"family_id"`
	FamilyTitle   string `json:"family_title"`
	ArtifactID    string `json:"artifact_id"`
	Format        string `json:"format"`
	Quantization  string `json:"quantization"`
	Engine        string `json:"engine"`
	DownloadBytes int64  `json:"download_bytes"`
	QualityRank   int    `json:"quality_rank"`
	URL           string `json:"url"`
	MirrorURL     string `json:"mirror_url"`
	SHA256        string `json:"sha256"`
}

// PendingReport mirrors the details payload of `inferyard catalog pending`.
type PendingReport struct {
	Suite   string               `json:"suite"`
	Count   int                  `json:"count"`
	Pending []PendingCatalogItem `json:"pending"`
}

// ListPending loads the catalog and lists active artifacts missing thinking-on evidence for suite.
func ListPending(modelsDir, platform, suite string) (PendingReport, error) {
	cat, evMap, err := loadCatalogSource(modelsDir)
	if err != nil {
		return PendingReport{}, err
	}
	return ListPendingFromCatalog(cat, evMap, platform, suite), nil
}

// ListPendingFromCatalog computes PendingReport from an already-loaded catalog and evidence map.
func ListPendingFromCatalog(cat *RawCatalog, evidence map[string][]RawEvidence, platform, suite string) PendingReport {
	targetSuite := firstNonEmpty(strings.TrimSpace(suite), defaultPlanSuite)
	targetPlatform := strings.TrimSpace(platform)
	items := []PendingCatalogItem{}
	if cat == nil {
		return PendingReport{Suite: targetSuite, Pending: items}
	}
	for _, fam := range cat.Models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		for _, art := range fam.Artifacts {
			if hasSuiteEvidence(evidence[art.ID], targetSuite, RecommendationReasoningMode) {
				continue
			}
			var profile RawProfile
			if len(art.Profiles) > 0 {
				profile = art.Profiles[0]
			}
			if targetPlatform != "" {
				plats := profile.Platforms
				if len(plats) == 0 {
					plats = inferDefaultPlatforms(art.Platform)
				}
				if len(plats) > 0 {
					if _, ok := plats[targetPlatform]; !ok {
						continue
					}
				}
			}
			urlStr, _, mirrorURL, _ := ArtifactURLs(art)
			items = append(items, PendingCatalogItem{
				FamilyID: fam.ID, FamilyTitle: fam.Title, ArtifactID: art.ID,
				Format: art.Format, Quantization: art.Quantization, Engine: firstNonEmpty(profile.Engine, "llama-cpp"),
				DownloadBytes: art.DownloadBytes, QualityRank: profile.QualityRank,
				URL: urlStr, MirrorURL: mirrorURL, SHA256: art.SHA256,
			})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].QualityRank > items[j].QualityRank })
	return PendingReport{Suite: targetSuite, Count: len(items), Pending: items}
}

func hasSuiteEvidence(entries []RawEvidence, suite, mode string) bool {
	for _, ev := range entries {
		if ev.Suite == suite && ev.ReasoningMode == mode && IsValidEvidenceEntry(ev) {
			return true
		}
	}
	return false
}

// MatrixPlanOptions configures PlanPendingMatrix.
type MatrixPlanOptions struct {
	Suite, SmokeSuite, ReasoningMode, RunID, ExpectedVersion string
	SmokeMinPassRate                                         *float64
	DiskBudgetBytes                                          *int64
	MaxModels                                                int
	Now                                                      func() time.Time
}

type MatrixPlanSmoke struct {
	Suite       string  `json:"suite"`
	MinPassRate float64 `json:"min_pass_rate"`
}
type MatrixPlanEngine struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Family string `json:"family"`
}
type MatrixPlanModel struct {
	Name string `json:"name"`
	Path string `json:"path"`
}
type MatrixPlanGroup struct {
	ID           string             `json:"id"`
	Engines      []MatrixPlanEngine `json:"engines"`
	Models       []MatrixPlanModel  `json:"models"`
	ContextSizes []int64            `json:"context_sizes"`
}
type MatrixPlan struct {
	SchemaVersion   int               `json:"schema_version"`
	RunID           string            `json:"run_id"`
	Node            string            `json:"node"`
	ExpectedVersion string            `json:"expected_version"`
	Suite           string            `json:"suite"`
	ReasoningMode   string            `json:"reasoning_mode"`
	Smoke           MatrixPlanSmoke   `json:"smoke"`
	Groups          []MatrixPlanGroup `json:"groups"`
}
type AcquireItem struct {
	ArtifactID    string `json:"artifact_id"`
	Format        string `json:"format"`
	DownloadBytes int64  `json:"download_bytes"`
	URL           string `json:"url"`
	MirrorURL     string `json:"mirror_url"`
	SHA256        string `json:"sha256"`
}
type SkippedArtifact struct {
	ArtifactID string `json:"artifact_id"`
	Reason     string `json:"reason"`
}
type MatrixPlanBundle struct {
	MatrixPlan           MatrixPlan        `json:"matrix_plan"`
	AcquireList          []AcquireItem     `json:"acquire_list"`
	PlannedDownloadBytes int64             `json:"planned_download_bytes"`
	Skipped              []SkippedArtifact `json:"skipped"`
	Hardware             HardwareProfile   `json:"hardware"`
	WrittenPlanPath      string            `json:"written_plan_path,omitempty"`
}

// PlanMatrixCommandOptions configures PlanPendingMatrixCommand.
type PlanMatrixCommandOptions struct {
	ModelsDir, HardwareJSON, AssetsJSON, Node, Suite, ReasoningMode, ExpectedVersion, OutPath string
	Now                                                                                       func() time.Time
}

// PlanPendingMatrix builds a deterministic matrix_plan v3 bundle and acquire list.
func PlanPendingMatrix(cat *RawCatalog, evMap map[string][]RawEvidence, hardware map[string]any, nodeName string, assetsScan map[string]any, opts MatrixPlanOptions) MatrixPlanBundle {
	return PlanPendingMatrixFromProfile(cat, evMap, ExtractHardwareProfileFromMap(hardware), nodeName, assetsScan, opts)
}

// PlanPendingMatrixFromProfile builds a matrix_plan v3 bundle using a pre-extracted HardwareProfile.
func PlanPendingMatrixFromProfile(cat *RawCatalog, evMap map[string][]RawEvidence, hw HardwareProfile, nodeName string, assetsScan map[string]any, opts MatrixPlanOptions) MatrixPlanBundle {
	maxModels := opts.MaxModels
	if maxModels <= 0 {
		maxModels = defaultPlanMaxModels
	}
	var budget *int64
	if opts.DiskBudgetBytes != nil {
		b := max(int64(0), *opts.DiskBudgetBytes)
		budget = &b
	} else if hw.DiskFreeBytes != nil {
		b := max(int64(0), *hw.DiskFreeBytes-10*GiB)
		budget = &b
	}
	runID := opts.RunID
	if runID == "" {
		now := opts.Now
		if now == nil {
			now = time.Now
		}
		runID = "catalog-pending-" + now().UTC().Format("20060102-1504")
	}
	smokeMin := defaultPlanSmokeMinPass
	if opts.SmokeMinPassRate != nil {
		smokeMin = *opts.SmokeMinPassRate
	}
	plan := MatrixPlan{
		SchemaVersion: 3, RunID: runID, Node: nodeName,
		ExpectedVersion: cmp.Or(opts.ExpectedVersion, defaultPlanExpectedVersion),
		Suite:           cmp.Or(opts.Suite, defaultPlanSuite),
		ReasoningMode:   cmp.Or(opts.ReasoningMode, RecommendationReasoningMode),
		Smoke:           MatrixPlanSmoke{Suite: cmp.Or(opts.SmokeSuite, defaultPlanSmokeSuite), MinPassRate: smokeMin},
		Groups:          []MatrixPlanGroup{},
	}
	acquireList, skipped := []AcquireItem{}, []SkippedArtifact{}
	var plannedBytes int64
	if cat != nil {
		for _, fam := range cat.Models {
			if fam.Status != "" && fam.Status != "active" {
				continue
			}
			for _, art := range fam.Artifacts {
				if len(plan.Groups) >= maxModels {
					break
				}
				if hasSuiteEvidence(evMap[art.ID], plan.Suite, plan.ReasoningMode) {
					continue
				}
				var profile RawProfile
				if len(art.Profiles) > 0 {
					profile = art.Profiles[0]
				}
				engineFamily := firstNonEmpty(profile.Engine, "llama-cpp")
				if engineFamily == "strata-poly" {
					engineFamily = "polystrata"
				}
				if fit := EvaluateArtifactFit(art, profile, hw); fit.Level == FitIncompatible {
					skipped = append(skipped, SkippedArtifact{ArtifactID: art.ID, Reason: fit.ReasonCode})
					continue
				}
				localPath := matchScannedModel(art, assetsScan)
				if localPath == "" {
					if budget != nil && plannedBytes+art.DownloadBytes > *budget {
						skipped = append(skipped, SkippedArtifact{ArtifactID: art.ID, Reason: "disk_budget_exceeded"})
						continue
					}
					plannedBytes += art.DownloadBytes
					urlStr, _, mirrorURL, _ := ArtifactURLs(art)
					acquireList = append(acquireList, AcquireItem{
						ArtifactID: art.ID, Format: art.Format, DownloadBytes: art.DownloadBytes,
						URL: urlStr, MirrorURL: mirrorURL, SHA256: art.SHA256,
					})
					localPath = "<acquire:" + art.ID + ">"
				}
				gid := curationSlugRE.ReplaceAllString(strings.ToLower(art.ID), "-")
				if len(gid) > 64 {
					gid = gid[:64]
				}
				ctxSize := profile.EffectiveRecommendedContext()
				if ctxSize <= 0 {
					ctxSize = defaultRecommendedContext
				}
				plan.Groups = append(plan.Groups, MatrixPlanGroup{
					ID:           gid,
					Engines:      []MatrixPlanEngine{matchScannedEngine(engineFamily, assetsScan)},
					Models:       []MatrixPlanModel{{Name: art.ID, Path: localPath}},
					ContextSizes: []int64{ctxSize},
				})
			}
		}
	}
	return MatrixPlanBundle{
		MatrixPlan: plan, AcquireList: acquireList, PlannedDownloadBytes: plannedBytes, Skipped: skipped, Hardware: hw,
	}
}

func baseNameCrossOS(raw string) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
	if norm == "" {
		return ""
	}
	return strings.ToLower(path.Base(norm))
}

func matchScannedModel(art RawArtifact, assetsScan map[string]any) string {
	if assetsScan == nil {
		return ""
	}
	sha := strings.ToLower(art.SHA256)
	urlStr, _, mirrorURL, _ := ArtifactURLs(art)
	wantedNames := map[string]bool{}
	for _, s := range []*RawSource{art.Sources.HF, art.Sources.ModelScope} {
		if s != nil {
			if b := baseNameCrossOS(s.Path); b != "" {
				wantedNames[b] = true
			}
		}
	}
	if art.Sources.Polystrata != nil && art.Sources.Polystrata.GGUFSources != nil {
		if b := baseNameCrossOS(art.Sources.Polystrata.GGUFSources.Filename); b != "" {
			wantedNames[b] = true
		}
	}
	for _, model := range mapSlice(assetsScan["models"]) {
		if avail, ok := model["available"].(bool); ok && !avail {
			continue
		}
		rawPath := asString(model["path"])
		if rawPath == "" {
			continue
		}
		if sha != "" && strings.ToLower(asString(model["sha256"])) == sha {
			return rawPath
		}
		if srcURL := asString(model["source_url"]); srcURL != "" && (srcURL == urlStr || srcURL == mirrorURL) {
			return rawPath
		}
		if art.DownloadBytes > 0 && (wantedNames[baseNameCrossOS(rawPath)] || wantedNames[baseNameCrossOS(asString(model["name"]))]) {
			if sz := optInt64(model["size_bytes"]); sz != nil && *sz == art.DownloadBytes {
				return rawPath
			}
		}
	}
	return ""
}

func matchScannedEngine(engineFamily string, assetsScan map[string]any) MatrixPlanEngine {
	for _, eng := range mapSlice(assetsScan["engines"]) {
		if asString(eng["family"]) == engineFamily {
			if p := asString(eng["path"]); p != "" {
				return MatrixPlanEngine{Name: firstNonEmpty(asString(eng["name"]), engineFamily), Path: p, Family: engineFamily}
			}
		}
	}
	return MatrixPlanEngine{Name: engineFamily, Path: "<install:" + engineFamily + ">", Family: engineFamily}
}

// WriteMatrixPlan atomically writes a matrix_plan JSON document with 2-space indentation.
func WriteMatrixPlan(outPath string, plan MatrixPlan) error {
	raw, err := marshalIndentedJSON(plan)
	if err != nil {
		return err
	}
	return writeFileAtomic(outPath, raw)
}

// PlanPendingMatrixCommand implements the CLI semantics of `inferyard catalog plan-matrix`.
func PlanPendingMatrixCommand(opts PlanMatrixCommandOptions) (MatrixPlanBundle, string, error) {
	cat, evMap, err := loadCatalogSource(opts.ModelsDir)
	if err != nil {
		return MatrixPlanBundle{}, "", err
	}
	var hw HardwareProfile
	var rawPlat string
	if opts.HardwareJSON != "" {
		rawHW, err := os.ReadFile(opts.HardwareJSON)
		if err != nil {
			return MatrixPlanBundle{}, "", err
		}
		hwDoc, err := decodeJSONObjectUseNumber(rawHW)
		if err != nil {
			if errors.Is(err, errNotJSONObject) {
				return MatrixPlanBundle{}, "", &evidence.ContractError{Field: "hardware_json", Reason: "expected a JSON object"}
			}
			return MatrixPlanBundle{}, "", err
		}
		rawPlat = asString(unwrapHardwareDoc(hwDoc)["platform"])
		hw = ExtractHardwareProfileFromMap(hwDoc)
	} else {
		cwd, _ := os.Getwd()
		hw = DetectLocalHardware(cwd)
		rawPlat = hw.Platform
	}
	var assetsScan map[string]any
	if opts.AssetsJSON != "" {
		rawAssets, err := os.ReadFile(opts.AssetsJSON)
		if err != nil {
			return MatrixPlanBundle{}, "", err
		}
		doc, err := decodeJSONObjectUseNumber(rawAssets)
		if err != nil {
			return MatrixPlanBundle{}, "", err
		}
		if det := asMap(doc["details"]); len(det) > 0 {
			assetsScan = det
		} else {
			assetsScan = doc
		}
	}
	bundle := PlanPendingMatrixFromProfile(cat, evMap, hw, firstNonEmpty(opts.Node, rawPlat, "local"), assetsScan, MatrixPlanOptions{
		Suite: opts.Suite, ReasoningMode: opts.ReasoningMode, ExpectedVersion: opts.ExpectedVersion, Now: opts.Now,
	})
	if len(bundle.MatrixPlan.Groups) == 0 {
		return bundle, "empty", nil
	}
	if opts.OutPath != "" {
		if err := WriteMatrixPlan(opts.OutPath, bundle.MatrixPlan); err != nil {
			return MatrixPlanBundle{}, "", err
		}
		bundle.WrittenPlanPath = opts.OutPath
	}
	return bundle, "planned", nil
}
