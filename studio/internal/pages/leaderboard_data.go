package pages

import (
	"fmt"
	"strings"
	"unicode"

	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
)

const (
	leaderboardTabOfficial    = 0
	leaderboardTabAggregates  = 1
	leaderboardTabSubmissions = 2
	leaderboardTabPelican     = 3

	leaderboardSortPassRate  = "pass_rate"
	leaderboardSortOSWindows = "os_windows"
	leaderboardSortOSLinux   = "os_linux"
	leaderboardSortOSMacOS   = "os_macos"
	leaderboardSortSpeed     = "speed"
	leaderboardSortMemory    = "memory"
	leaderboardSortLatency   = "latency"
	leaderboardSortDate      = "date"

	leaderboardGroupAuto     = "auto"
	leaderboardGroupModel    = "model"
	leaderboardGroupHardware = "hardware"
	leaderboardGroupEngine   = "engine"
	leaderboardGroupQuant    = "quant"
	leaderboardGroupNone     = "none"

	leaderboardReasonAll = "all"
	leaderboardReasonOn  = "on"
	leaderboardReasonOff = "off"

	leaderboardPageSize = 20
	pelicanPageSize     = 24
)

type leaderboardArtifactMeta struct {
	Title        string
	Quantization string
	Publisher    string
}

type leaderboardRow struct {
	Key              string
	ArtifactID       string
	ModelTitle       string
	Quantization     string
	Publisher        string
	HardwareKey      string
	HardwareLabel    string
	Engine           string
	Backend          string
	Suite            string
	BundleVersion    string
	ReasoningMode    string
	PassRate                *float64
	Passed                  *int
	Total                   *int
	CategoryScores          map[string]catalog.CategoryScore
	MedianCategoryPassRates map[string]float64
	SpeedTPS                *float64
	SpeedMetric      string
	SpeedRange       string
	PeakMemBytes     *int64
	PeakGPUMemBytes  *int64
	LatencyP50Ms     *float64
	ContextSize      *int64
	Date             string
	Submitter        string
	SampleCount      int
	ContributorCount int
}

type leaderboardGroup struct {
	Key   string
	Label string
	Lead  leaderboardRow
	Rest  []leaderboardRow
}

type leaderboardFilters struct {
	Query     string
	Hardware  string
	Reasoning string
	Engine    string
	Quant     string
	Suite     string
	GroupBy   string
	SortKey   string
	SortAsc   bool
}

type leaderboardSummary struct {
	TotalRows    int
	ModelCount   int
	HardwareCnt  int
	BestPassRate *float64
	BestSpeed    *float64
}

type leaderboardFilterOptions struct {
	Hardwares []string
	HWLabels  map[string]string
	Engines   []string
	Quants    []string
	Suites    []string
}

type hardwareIndex struct {
	aliasToCanonical map[string]string
	labels           map[string]string
}

func defaultLeaderboardFilters() leaderboardFilters {
	return leaderboardFilters{
		Reasoning: leaderboardReasonAll,
		GroupBy:   leaderboardGroupAuto,
		SortKey:   leaderboardSortPassRate,
		SortAsc:   false,
	}
}

func (f leaderboardFilters) hasActiveFilters() bool {
	return strings.TrimSpace(f.Query) != "" ||
		f.Hardware != "" ||
		(f.Reasoning != "" && f.Reasoning != leaderboardReasonAll) ||
		f.Engine != "" ||
		f.Quant != "" ||
		f.Suite != ""
}

func buildArtifactMetaIndex(doc *catalog.RawCatalog) map[string]leaderboardArtifactMeta {
	out := map[string]leaderboardArtifactMeta{}
	if doc == nil {
		return out
	}
	for _, m := range doc.Models {
		for _, a := range m.Artifacts {
			if strings.TrimSpace(a.ID) == "" {
				continue
			}
			pub := strings.TrimSpace(m.Publisher)
			if pub == "" {
				pub = strings.TrimSpace(a.Publisher)
			}
			out[a.ID] = leaderboardArtifactMeta{
				Title:        strings.TrimSpace(m.Title),
				Quantization: strings.TrimSpace(a.Quantization),
				Publisher:    pub,
			}
		}
	}
	return out
}

func loadOfficialLeaderboardData() ([]leaderboardRow, map[string]leaderboardArtifactMeta) {
	doc, evMap := core.BundledCatalogData()
	metaIdx := buildArtifactMetaIndex(doc)
	if len(evMap) == 0 {
		return nil, metaIdx
	}
	var rows []leaderboardRow
	for artifactID, list := range evMap {
		meta := metaIdx[artifactID]
		title := meta.Title
		if title == "" {
			title = artifactID
		}
		for idx, item := range list {
			if !catalog.IsValidEvidenceEntry(item) {
				continue
			}
			suite := strings.TrimSpace(item.Suite)
			if suite == "" {
				suite = "zh-core"
			}
			if suite == community.SVGSuite {
				continue
			}
			backend := strings.Join(item.Backends, ", ")
			if strings.TrimSpace(backend) == "" {
				backend = "unknown"
			}
			engine := strings.TrimSpace(item.Engine)
			if engine == "" {
				engine = "unknown"
			}
			reason := leaderboardReasonOff
			if strings.EqualFold(strings.TrimSpace(item.ReasoningMode), "on") {
				reason = leaderboardReasonOn
			}
			speedMetric := "decode_tps"
			if item.SpeedMetric != nil && *item.SpeedMetric == "output_tps" {
				speedMetric = "output_tps"
			}
			passRate := item.PassRate
			if passRate == nil && item.Passed != nil && item.Total != nil && *item.Total > 0 {
				v := float64(*item.Passed) / float64(*item.Total)
				passRate = &v
			}
			hwLabel := strings.TrimSpace(item.HardwareLabel)
			if hwLabel == "" {
				hwLabel = "Unknown Hardware"
			}
			hwKey := community.NormalizeHardwareClass(hwLabel)
			rows = append(rows, leaderboardRow{
				Key:             fmt.Sprintf("official:%s|%d|%s|%s|%s", artifactID, idx, engine, backend, reason),
				ArtifactID:      artifactID,
				ModelTitle:      title,
				Quantization:    meta.Quantization,
				Publisher:       meta.Publisher,
				HardwareKey:     hwKey,
				HardwareLabel:   hwLabel,
				Engine:          engine,
				Backend:         backend,
				Suite:           suite,
				BundleVersion:   strings.TrimSpace(item.BundleVersion),
				ReasoningMode:   reason,
				PassRate:        passRate,
				Passed:          item.Passed,
				Total:           item.Total,
				CategoryScores:  item.CategoryScores,
				SpeedTPS:        item.SpeedTPS,
				SpeedMetric:     speedMetric,
				PeakMemBytes:    item.PeakMemBytes,
				PeakGPUMemBytes: item.PeakGPUMemBytes,
				LatencyP50Ms:    item.LatencyP50Ms,
				ContextSize:     item.ContextSize,
				Date:            strings.TrimSpace(item.MeasuredAt),
			})
		}
	}
	return rows, metaIdx
}

func formatHardwareFallback(hwClass string) string {
	parts := strings.Split(strings.TrimSpace(hwClass), "-")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		upper := strings.ToUpper(p)
		switch upper {
		case "RTX", "GTX", "RX", "CPU", "GPU", "GB", "G":
			out = append(out, upper)
		default:
			if strings.HasSuffix(upper, "GB") || (len(p) == 2 && (p[0] == 'm' || p[0] == 'M') && unicode.IsDigit(rune(p[1]))) {
				out = append(out, upper)
			} else {
				runes := []rune(p)
				runes[0] = unicode.ToUpper(runes[0])
				out = append(out, string(runes))
			}
		}
	}
	if len(out) == 0 {
		return hwClass
	}
	return strings.Join(out, " ")
}

func buildHardwareIndex(official []leaderboardRow, subs []community.PublicSubmission, aggs []community.AggregateEntry) hardwareIndex {
	idx := hardwareIndex{
		aliasToCanonical: map[string]string{},
		labels:           map[string]string{},
	}
	for _, row := range official {
		if row.HardwareKey != "" && idx.labels[row.HardwareKey] == "" {
			idx.labels[row.HardwareKey] = row.HardwareLabel
		}
	}
	for _, sub := range subs {
		src := strings.TrimSpace(sub.HardwareLabel)
		if src == "" {
			src = strings.TrimSpace(sub.HardwareClass)
		}
		if src == "" {
			continue
		}
		canonical := community.NormalizeHardwareClass(src)
		if sub.HardwareClass != "" {
			idx.aliasToCanonical[sub.HardwareClass] = canonical
			idx.aliasToCanonical[community.NormalizeHardwareClass(sub.HardwareClass)] = canonical
		}
		if idx.labels[canonical] == "" {
			if strings.TrimSpace(sub.HardwareLabel) != "" {
				idx.labels[canonical] = strings.TrimSpace(sub.HardwareLabel)
			} else {
				idx.labels[canonical] = formatHardwareFallback(sub.HardwareClass)
			}
		}
	}
	for _, agg := range aggs {
		if strings.TrimSpace(agg.HardwareClass) == "" {
			continue
		}
		canonical := idx.resolve(agg.HardwareClass)
		if idx.labels[canonical] == "" {
			idx.labels[canonical] = formatHardwareFallback(agg.HardwareClass)
		}
	}
	return idx
}

func (h hardwareIndex) resolve(raw string) string {
	if c, ok := h.aliasToCanonical[raw]; ok {
		return c
	}
	norm := community.NormalizeHardwareClass(raw)
	if c, ok := h.aliasToCanonical[norm]; ok {
		return c
	}
	return norm
}

func (h hardwareIndex) label(key string) string {
	if lbl, ok := h.labels[key]; ok && lbl != "" {
		return lbl
	}
	return formatHardwareFallback(key)
}

func aggregateToLeaderboardRow(agg community.AggregateEntry, metaIdx map[string]leaderboardArtifactMeta, hw hardwareIndex) leaderboardRow {
	meta := metaIdx[agg.ArtifactID]
	title := meta.Title
	if title == "" {
		title = agg.ArtifactID
	}
	hwKey := hw.resolve(agg.HardwareClass)
	speedRange := ""
	if agg.SampleCount > 1 && agg.P25TPS != nil && agg.P75TPS != nil {
		speedRange = fmt.Sprintf("%.0f-%.0f", *agg.P25TPS, *agg.P75TPS)
	}
	reason := leaderboardReasonOff
	if strings.EqualFold(agg.ReasoningMode, "on") {
		reason = leaderboardReasonOn
	}
	return leaderboardRow{
		Key:              fmt.Sprintf("agg|%s|%s|%s|%s|%s|%s|%s", agg.ArtifactID, agg.HardwareClass, agg.Engine, agg.Backend, agg.Suite, agg.BundleVersion, reason),
		ArtifactID:       agg.ArtifactID,
		ModelTitle:       title,
		Quantization:     meta.Quantization,
		Publisher:        meta.Publisher,
		HardwareKey:      hwKey,
		HardwareLabel:    hw.label(hwKey),
		Engine:           agg.Engine,
		Backend:          agg.Backend,
		Suite:            agg.Suite,
		BundleVersion:    agg.BundleVersion,
		ReasoningMode:    reason,
		PassRate:                agg.MedianPassRate,
		MedianCategoryPassRates: agg.MedianCategoryPassRates,
		SpeedTPS:                agg.MedianTPS,
		SpeedMetric:      agg.SpeedMetric,
		SpeedRange:       speedRange,
		PeakMemBytes:     agg.MedianPeakMemBytes,
		PeakGPUMemBytes:  agg.MedianPeakGPUMemBytes,
		LatencyP50Ms:     agg.MedianLatencyP50Ms,
		Date:             agg.UpdatedAt,
		SampleCount:      agg.SampleCount,
		ContributorCount: agg.ContributorCount,
	}
}

func submissionToLeaderboardRow(sub community.PublicSubmission, metaIdx map[string]leaderboardArtifactMeta, hw hardwareIndex) leaderboardRow {
	meta := metaIdx[sub.ArtifactID]
	title := meta.Title
	if title == "" {
		title = strings.TrimSpace(sub.ModelTitle)
	}
	if title == "" {
		title = sub.ArtifactID
	}
	quant := meta.Quantization
	if quant == "" {
		quant = strings.TrimSpace(sub.ModelQuantization)
	}
	pub := meta.Publisher
	if pub == "" {
		pub = strings.TrimSpace(sub.ModelPublisher)
	}
	hwSrc := strings.TrimSpace(sub.HardwareLabel)
	if hwSrc == "" {
		hwSrc = sub.HardwareClass
	}
	hwKey := hw.resolve(hwSrc)
	hwLabel := strings.TrimSpace(sub.HardwareLabel)
	if hwLabel == "" {
		hwLabel = hw.label(hwKey)
	}
	reason := leaderboardReasonOff
	if strings.EqualFold(sub.ReasoningMode, "on") {
		reason = leaderboardReasonOn
	}
	date := strings.TrimSpace(sub.VerifiedAt)
	if date == "" {
		date = strings.TrimSpace(sub.CreatedAt)
	}
	return leaderboardRow{
		Key:             fmt.Sprintf("sub:%d", sub.ID),
		ArtifactID:      sub.ArtifactID,
		ModelTitle:      title,
		Quantization:    quant,
		Publisher:       pub,
		HardwareKey:     hwKey,
		HardwareLabel:   hwLabel,
		Engine:          sub.Engine,
		Backend:         sub.Backend,
		Suite:           sub.Suite,
		BundleVersion:   sub.BundleVersion,
		ReasoningMode:   reason,
		PassRate:        sub.PassRate,
		Passed:          sub.Passed,
		Total:           sub.Total,
		CategoryScores:  sub.CategoryScores,
		SpeedTPS:        sub.SpeedTPS,
		SpeedMetric:     sub.SpeedMetric,
		PeakMemBytes:    sub.PeakMemBytes,
		PeakGPUMemBytes: sub.PeakGPUMemBytes,
		LatencyP50Ms:    sub.LatencyP50Ms,
		ContextSize:     sub.ContextSize,
		Date:            date,
		Submitter:       strings.TrimSpace(sub.SubmitterLogin),
	}
}
