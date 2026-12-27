package pages

import (
	"encoding/json"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"inferyard/internal/bundles"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type bundleTimingKind int

const (
	bundleTimingStandard bundleTimingKind = iota
	bundleTimingMultiTurn
	bundleTimingVisual
)

type bundleDescriptor struct {
	Questions int
	Kind      bundleTimingKind
	Known     bool
}

type benchmarkETAProfile struct {
	Model         *core.ModelAsset
	MeasuredTPS   float64
	ReasoningMode string
}

type cachedFileBundleDesc struct {
	modUnixNano int64
	size        int64
	desc        bundleDescriptor
}

var (
	builtinBundleDescCache sync.Map
	fileBundleDescCache    sync.Map
	moeActiveParamsRe      = regexp.MustCompile(`(?i)(?:^|[-_.\s])a(\d+(?:\.\d+)?)b(?:$|[-_.\s])`)
	modelBillionsRe        = regexp.MustCompile(`(?i)(?:^|[-_.\s])(\d+(?:\.\d+)?)b(?:$|[-_.\s])`)
)

type rawBundleDoc struct {
	Cases []struct {
		Category string `json:"category"`
	} `json:"cases"`
	ExecutionHints map[string]any `json:"execution_hints"`
	Metadata       struct {
		Tags []string `json:"tags"`
	} `json:"metadata"`
}

func classifyBundleTimingKind(tags []string, profile string, categories []string) bundleTimingKind {
	hasTag := func(target string) bool {
		return slices.ContainsFunc(tags, func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), target) })
	}
	if hasTag("visual") || hasTag("svg") {
		return bundleTimingVisual
	}
	if hasTag("agent") || hasTag("os-ops") || strings.EqualFold(strings.TrimSpace(profile), "os-ops.v1") {
		return bundleTimingMultiTurn
	}
	if len(categories) > 0 {
		allSVG, anyOSOps := true, false
		for _, cat := range categories {
			low := strings.ToLower(strings.TrimSpace(cat))
			if low != "svg" {
				allSVG = false
			}
			if low == "os_windows" || low == "os_linux" || low == "os_macos" {
				anyOSOps = true
			}
		}
		if anyOSOps {
			return bundleTimingMultiTurn
		}
		if allSVG {
			return bundleTimingVisual
		}
	}
	return bundleTimingStandard
}

func parseBundleBytesDescriptor(raw []byte, entryTags []string, entryProfile string) bundleDescriptor {
	var doc rawBundleDoc
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Cases) == 0 {
		return bundleDescriptor{}
	}
	tags := append(slices.Clone(entryTags), doc.Metadata.Tags...)
	profile := entryProfile
	if p, ok := doc.ExecutionHints["profile"].(string); ok && strings.TrimSpace(p) != "" {
		profile = p
	}
	cats := make([]string, 0, len(doc.Cases))
	for _, c := range doc.Cases {
		cats = append(cats, c.Category)
	}
	return bundleDescriptor{
		Questions: len(doc.Cases),
		Kind:      classifyBundleTimingKind(tags, profile, cats),
		Known:     true,
	}
}

func catalogEntryMeta(entry map[string]any) (name string, tags []string, profile string) {
	if entry == nil {
		return "", nil, ""
	}
	name, _ = entry["name"].(string)
	if rawTags, ok := entry["tags"].([]any); ok {
		for _, item := range rawTags {
			if s, ok := item.(string); ok {
				tags = append(tags, s)
			}
		}
	}
	if hints, ok := entry["execution_hints"].(map[string]any); ok {
		profile, _ = hints["profile"].(string)
	}
	return name, tags, profile
}

func resolveBundleDescriptor(spec string) bundleDescriptor {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return bundleDescriptor{}
	}
	entry := bundles.CatalogEntry(trimmed)
	if entry == nil {
		if canon := inferyard.CanonicalBundleName(trimmed); canon != "" && canon != trimmed {
			entry = bundles.CatalogEntry(canon)
		}
	}
	if entry != nil {
		name, tags, profile := catalogEntryMeta(entry)
		if name != "" {
			if cached, ok := builtinBundleDescCache.Load(name); ok {
				return cached.(bundleDescriptor)
			}
			if raw, err := bundles.BundleBytes(name); err == nil {
				desc := parseBundleBytesDescriptor(raw, tags, profile)
				if desc.Known {
					builtinBundleDescCache.Store(name, desc)
					return desc
				}
			}
		}
	}
	if ext, ok := bundles.LookupExternalSuite(trimmed); ok && len(ext.Cases) > 0 {
		cats := make([]string, 0, len(ext.Cases))
		for _, c := range ext.Cases {
			if cat, ok := c["category"].(string); ok {
				cats = append(cats, cat)
			}
		}
		return bundleDescriptor{
			Questions: len(ext.Cases),
			Kind:      classifyBundleTimingKind(ext.Tags, "", cats),
			Known:     true,
		}
	}
	if info, err := os.Stat(trimmed); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= 32<<20 {
		modNS, sz := info.ModTime().UnixNano(), info.Size()
		if cached, ok := fileBundleDescCache.Load(trimmed); ok {
			if entry := cached.(cachedFileBundleDesc); entry.modUnixNano == modNS && entry.size == sz {
				return entry.desc
			}
		}
		if raw, err := os.ReadFile(trimmed); err == nil {
			desc := parseBundleBytesDescriptor(raw, nil, "")
			if desc.Known {
				fileBundleDescCache.Store(trimmed, cachedFileBundleDesc{modUnixNano: modNS, size: sz, desc: desc})
				return desc
			}
		}
	}
	return bundleDescriptor{}
}

func benchmarkSpeedMultiplier(profile benchmarkETAProfile) float64 {
	if profile.MeasuredTPS > 0 && !math.IsNaN(profile.MeasuredTPS) && !math.IsInf(profile.MeasuredTPS, 0) {
		return max(0.35, min(3.5, 40.0/profile.MeasuredTPS))
	}
	m := profile.Model
	if m == nil {
		return 1.0
	}
	if match := moeActiveParamsRe.FindStringSubmatch(m.Name); len(match) == 2 {
		if activeB, err := strconv.ParseFloat(match[1], 64); err == nil && activeB > 0 {
			switch {
			case activeB <= 2.0:
				return 0.6
			case activeB <= 6.0:
				return 1.0
			case activeB <= 16.0:
				return 1.35
			default:
				return 1.8
			}
		}
	}
	if m.SizeBytes != nil && *m.SizeBytes > 0 {
		gib := float64(*m.SizeBytes) / float64(1<<30)
		switch {
		case gib < 3.0:
			return 0.5
		case gib <= 24.0:
			return 1.0
		case gib <= 50.0:
			return 1.6
		default:
			return 2.4
		}
	}
	if match := modelBillionsRe.FindStringSubmatch(m.Name); len(match) == 2 {
		if totalB, err := strconv.ParseFloat(match[1], 64); err == nil && totalB > 0 {
			switch {
			case totalB <= 4.0:
				return 0.5
			case totalB <= 35.0:
				return 1.0
			case totalB <= 80.0:
				return 1.6
			default:
				return 2.4
			}
		}
	}
	return 1.0
}

func benchmarkReasoningMultiplier(kind bundleTimingKind, mode string) float64 {
	if core.NormalizeReasoningMode(mode) != core.ReasoningModeOff {
		return 1.0
	}
	switch kind {
	case bundleTimingVisual:
		return 0.35
	case bundleTimingMultiTurn:
		return 0.7
	default:
		return 0.65
	}
}

func bundleBaselineSecondsPerCase(kind bundleTimingKind) (lowSec, highSec float64) {
	switch kind {
	case bundleTimingVisual:
		return 45.0, 90.0
	case bundleTimingMultiTurn:
		return 10.0, 20.0
	default:
		return 3.0, 6.0
	}
}

func benchmarkMinutesFor(lowSec, highSec float64) (minM, maxM int) {
	minM = max(1, int(math.Round(lowSec/60.0)))
	maxM = max(minM+1, int(math.Round(highSec/60.0)))
	return minM, maxM
}

func benchmarkBundleSecondsFor(bundle string, profile benchmarkETAProfile) (questions int, lowSec, highSec float64, known bool) {
	desc := resolveBundleDescriptor(bundle)
	if !desc.Known || desc.Questions <= 0 {
		return 0, 0, 0, false
	}
	baseLow, baseHigh := bundleBaselineSecondsPerCase(desc.Kind)
	mult := benchmarkSpeedMultiplier(profile) * benchmarkReasoningMultiplier(desc.Kind, profile.ReasoningMode)
	q := float64(desc.Questions)
	return desc.Questions, q * baseLow * mult, q * baseHigh * mult, true
}

func benchmarkBundleMetaFor(bundle string, profile benchmarkETAProfile) (questions, minMin, maxMin int, known bool) {
	q, lowSec, highSec, known := benchmarkBundleSecondsFor(bundle, profile)
	if !known {
		return 0, 0, 0, false
	}
	minMin, maxMin = benchmarkMinutesFor(lowSec, highSec)
	return q, minMin, maxMin, true
}

func benchmarkBundleMetaTextFor(bundle string, profile benchmarkETAProfile) string {
	q, lowSec, highSec, known := benchmarkBundleSecondsFor(bundle, profile)
	if !known {
		return tr("dashboard.bundle.meta_external")
	}
	if highSec < 60 {
		key := pick(q == 1, "dashboard.bundle.meta_single_under_min", "dashboard.bundle.meta_count_under_min")
		return trf(key, "questions", q)
	}
	minM, maxM := benchmarkMinutesFor(lowSec, highSec)
	key := pick(q == 1, "dashboard.bundle.meta_single_eta", "dashboard.bundle.meta_count_eta")
	return trf(key, "questions", q, "min", minM, "max", maxM)
}

func benchmarkSelectionCostSummaryFor(selected []string, profile benchmarkETAProfile) string {
	if len(selected) == 0 {
		return tr("dashboard.cost.none_selected")
	}
	totalQ, totalMin, totalMax, knownCount, unknownCount := 0, 0, 0, 0, 0
	totalHigh := 0.0
	for _, b := range selected {
		q, lowSec, highSec, known := benchmarkBundleSecondsFor(b, profile)
		if !known {
			unknownCount++
			continue
		}
		knownCount++
		totalQ += q
		totalHigh += highSec
		minM, maxM := benchmarkMinutesFor(lowSec, highSec)
		totalMin += minM
		totalMax += maxM
	}
	if knownCount == 0 {
		return trf("dashboard.cost.selected_summary_external", "suites", len(selected))
	}
	if unknownCount > 0 {
		return trf("dashboard.cost.selected_summary_mixed", "suites", len(selected), "questions", totalQ, "min", totalMin)
	}
	if totalHigh < 60 {
		key := pick(len(selected) == 1, "dashboard.cost.selected_summary_one_under_min", "dashboard.cost.selected_summary_under_min")
		return trf(key, "suites", len(selected), "questions", totalQ)
	}
	if len(selected) == 1 {
		return trf("dashboard.cost.selected_summary_one", "questions", totalQ, "min", totalMin, "max", totalMax)
	}
	return trf("dashboard.cost.selected_summary", "suites", len(selected), "questions", totalQ, "min", totalMin, "max", totalMax)
}

func (s *viewState) measuredModelTPSForBenchmark(m *core.ModelAsset) float64 {
	if s == nil || m == nil || strings.TrimSpace(m.Name) == "" {
		return 0
	}
	target := strings.ToLower(strings.TrimSpace(m.Name))
	for _, rep := range s.reports {
		if rep.Unreadable {
			continue
		}
		for _, run := range rep.RunSummaries {
			if !strings.EqualFold(strings.TrimSpace(run.Model), target) {
				continue
			}
			if run.DecodeTPS != nil && *run.DecodeTPS > 0 {
				return *run.DecodeTPS
			}
			if run.OutputTPS != nil && *run.OutputTPS > 0 {
				return *run.OutputTPS
			}
		}
	}
	return 0
}

func (s *viewState) benchmarkETAProfile() benchmarkETAProfile {
	if s == nil {
		return benchmarkETAProfile{}
	}
	m := s.selectedModel()
	if m == nil && s.model != "" {
		if found, ok := s.findModelAsset(s.model); ok {
			m = &found
		}
	}
	return benchmarkETAProfile{Model: m, MeasuredTPS: s.measuredModelTPSForBenchmark(m), ReasoningMode: s.effectiveReasoningMode()}
}
