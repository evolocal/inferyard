package catalog

import (
	"cmp"
	"errors"
	"os"
	"regexp"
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

var defaultPlanExpectedVersion = embedded.ToolVersion()

var curationSlugRE = regexp.MustCompile(`[^a-z0-9._-]+`)

// MatrixPlanOptions configures PlanPendingMatrix, matching catalog/curation.py:MatrixPlanOptions.
type MatrixPlanOptions struct {
	Suite            string
	SmokeSuite       string
	SmokeMinPassRate *float64
	ReasoningMode    string
	RunID            string
	ExpectedVersion  string
	DiskBudgetBytes  *int64
	MaxModels        int
	Now              func() time.Time
}

// MatrixPlanSmoke mirrors the smoke section of matrix_plan v3.
type MatrixPlanSmoke struct {
	Suite       string  `json:"suite"`
	MinPassRate float64 `json:"min_pass_rate"`
}

// MatrixPlanEngine mirrors one engine reference inside a matrix_plan group.
type MatrixPlanEngine struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Family string `json:"family"`
}

// MatrixPlanModel mirrors one model reference inside a matrix_plan group.
type MatrixPlanModel struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// MatrixPlanGroup mirrors one group entry in matrix_plan v3.
type MatrixPlanGroup struct {
	ID           string             `json:"id"`
	Engines      []MatrixPlanEngine `json:"engines"`
	Models       []MatrixPlanModel  `json:"models"`
	ContextSizes []int64            `json:"context_sizes"`
}

// MatrixPlan mirrors the matrix_plan v3 schema document.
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

// AcquireItem describes one uncached model artifact queued for download.
type AcquireItem struct {
	ArtifactID    string `json:"artifact_id"`
	Format        string `json:"format"`
	DownloadBytes int64  `json:"download_bytes"`
	URL           string `json:"url"`
	MirrorURL     string `json:"mirror_url"`
	SHA256        string `json:"sha256"`
}

// SkippedArtifact describes one pending artifact excluded from the generated matrix plan.
type SkippedArtifact struct {
	ArtifactID string `json:"artifact_id"`
	Reason     string `json:"reason"`
}

// MatrixPlanBundle mirrors the return payload of catalog/curation.py:plan_pending_matrix.
type MatrixPlanBundle struct {
	MatrixPlan           MatrixPlan        `json:"matrix_plan"`
	AcquireList          []AcquireItem     `json:"acquire_list"`
	PlannedDownloadBytes int64             `json:"planned_download_bytes"`
	Skipped              []SkippedArtifact `json:"skipped"`
	Hardware             HardwareProfile   `json:"hardware"`
	WrittenPlanPath      string            `json:"written_plan_path,omitempty"`
}

// PlanMatrixCommandOptions configures the CLI-level PlanPendingMatrixCommand helper.
type PlanMatrixCommandOptions struct {
	ModelsDir       string
	HardwareJSON    string
	AssetsJSON      string
	Node            string
	Suite           string
	ReasoningMode   string
	ExpectedVersion string
	OutPath         string
	Now             func() time.Time
}

// PlanPendingMatrix builds a deterministic matrix_plan v3 bundle and acquire list
// for compatible L1 pending artifacts, matching catalog/curation.py:plan_pending_matrix.
func PlanPendingMatrix(
	cat *RawCatalog,
	evMap map[string][]RawEvidence,
	hardware map[string]any,
	nodeName string,
	assetsScan map[string]any,
	opts MatrixPlanOptions,
) MatrixPlanBundle {
	hw := ExtractHardwareProfileFromMap(hardware)
	return PlanPendingMatrixFromProfile(cat, evMap, hw, nodeName, assetsScan, opts)
}

func (opts MatrixPlanOptions) newPlan(node string) MatrixPlan {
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
	return MatrixPlan{
		SchemaVersion: 3, RunID: runID, Node: node,
		ExpectedVersion: cmp.Or(opts.ExpectedVersion, defaultPlanExpectedVersion),
		Suite:           cmp.Or(opts.Suite, defaultPlanSuite),
		ReasoningMode:   cmp.Or(opts.ReasoningMode, RecommendationReasoningMode),
		Smoke:           MatrixPlanSmoke{Suite: cmp.Or(opts.SmokeSuite, defaultPlanSmokeSuite), MinPassRate: smokeMin},
		Groups:          []MatrixPlanGroup{},
	}
}

// PlanPendingMatrixFromProfile builds a matrix_plan v3 bundle using a pre-extracted HardwareProfile.
func PlanPendingMatrixFromProfile(
	cat *RawCatalog,
	evMap map[string][]RawEvidence,
	hw HardwareProfile,
	nodeName string,
	assetsScan map[string]any,
	opts MatrixPlanOptions,
) MatrixPlanBundle {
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

	state := matrixPlanState{
		budget:      budget,
		plan:        opts.newPlan(nodeName),
		acquireList: []AcquireItem{},
		skipped:     []SkippedArtifact{},
	}
	if cat != nil {
		for _, fam := range cat.Models {
			if fam.Status != "" && fam.Status != "active" {
				continue
			}
			for _, art := range fam.Artifacts {
				if len(state.plan.Groups) >= maxModels {
					break
				}
				planSingleArtifact(art, evMap[art.ID], hw, assetsScan, &state)
			}
			if len(state.plan.Groups) >= maxModels {
				break
			}
		}
	}
	return MatrixPlanBundle{
		MatrixPlan:           state.plan,
		AcquireList:          state.acquireList,
		PlannedDownloadBytes: state.plannedDownloadBytes,
		Skipped:              state.skipped,
		Hardware:             hw,
	}
}

// WriteMatrixPlan atomically writes a matrix_plan JSON document with 2-space indentation.
func WriteMatrixPlan(outPath string, plan MatrixPlan) error {
	raw, err := marshalIndentedJSON(plan)
	if err != nil {
		return err
	}
	return writeFileAtomic(outPath, raw)
}

// PlanPendingMatrixCommand implements the CLI handler semantics of `inferyard catalog plan-matrix`.
// It returns (bundle, status, err) where status is "planned" when groups is non-empty or "empty".
func PlanPendingMatrixCommand(opts PlanMatrixCommandOptions) (MatrixPlanBundle, string, error) {
	var (
		cat   *RawCatalog
		evMap map[string][]RawEvidence
		err   error
	)
	if opts.ModelsDir != "" {
		cat, evMap, err = LoadFromDir(opts.ModelsDir)
	} else {
		cat, evMap, _, err = LoadBestCatalog()
	}
	if err != nil {
		return MatrixPlanBundle{}, "", err
	}
	var (
		hw      HardwareProfile
		rawPlat string
	)
	if opts.HardwareJSON != "" {
		rawHW, rErr := os.ReadFile(opts.HardwareJSON)
		if rErr != nil {
			return MatrixPlanBundle{}, "", rErr
		}
		hwDoc, pErr := decodeJSONObjectUseNumber(rawHW)
		if pErr != nil {
			if errors.Is(pErr, errNotJSONObject) {
				return MatrixPlanBundle{}, "", &evidence.ContractError{
					Field:  "hardware_json",
					Reason: "expected a JSON object",
				}
			}
			return MatrixPlanBundle{}, "", pErr
		}
		unwrapped := unwrapHardwareDoc(hwDoc)
		rawPlat = asString(unwrapped["platform"])
		hw = ExtractHardwareProfileFromMap(hwDoc)
	} else {
		cwd, _ := os.Getwd()
		hw = DetectLocalHardware(cwd)
		rawPlat = hw.Platform
	}

	var assetsScan map[string]any
	if opts.AssetsJSON != "" {
		rawAssets, rErr := os.ReadFile(opts.AssetsJSON)
		if rErr != nil {
			return MatrixPlanBundle{}, "", rErr
		}
		doc, pErr := decodeJSONObjectUseNumber(rawAssets)
		if pErr != nil {
			return MatrixPlanBundle{}, "", pErr
		}
		if det := asMap(doc["details"]); len(det) > 0 {
			assetsScan = det
		} else {
			assetsScan = doc
		}
	}

	nodeName := opts.Node
	if nodeName == "" {
		if rawPlat != "" {
			nodeName = rawPlat
		} else {
			nodeName = "local"
		}
	}
	bundle := PlanPendingMatrixFromProfile(cat, evMap, hw, nodeName, assetsScan, MatrixPlanOptions{
		Suite:           opts.Suite,
		ReasoningMode:   opts.ReasoningMode,
		ExpectedVersion: opts.ExpectedVersion,
		Now:             opts.Now,
	})
	hasGroups := len(bundle.MatrixPlan.Groups) > 0
	if opts.OutPath != "" && hasGroups {
		if err := WriteMatrixPlan(opts.OutPath, bundle.MatrixPlan); err != nil {
			return MatrixPlanBundle{}, "", err
		}
		bundle.WrittenPlanPath = opts.OutPath
	}
	status := "empty"
	if hasGroups {
		status = "planned"
	}
	return bundle, status, nil
}
