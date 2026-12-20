package pages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/design"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

const catalogFingerprintStatInterval = 500 * time.Millisecond

type modelCatalogUIState struct {
	snapshots            map[string]inferyard.ModelCatalogSnapshot
	snapshotHashes       map[string]string
	loadingHashes        map[string]string
	cachedFingerprint    string
	fingerprintCheckedAt time.Time
	remoteRefreshStarted bool
	curationFilter       string // "all", "verified", "pending"
	intentFilter         string // "all", "balanced", "coding", "fast", "quality", "long_context"
	engineFilter         string // "all" or an engine family
	engineName           string // optional installation selected from an expanded engine group
	onlyCompatible       bool
	batchPlanOpen        bool
	drawerOpen           bool
	drawerNodeKey        string
	drawerFamilyID       string
	drawerVariantID      string
}

func (s *viewState) ensureModelCatalogUI() *modelCatalogUIState {
	st := &s.modelCatalog
	if st.snapshots == nil {
		st.snapshots = map[string]inferyard.ModelCatalogSnapshot{}
	}
	if st.snapshotHashes == nil {
		st.snapshotHashes = map[string]string{}
	}
	if st.loadingHashes == nil {
		st.loadingHashes = map[string]string{}
	}
	if st.curationFilter == "" {
		st.curationFilter = "all"
	}
	if st.intentFilter == "" {
		st.intentFilter = "all"
	}
	if st.engineFilter == "" {
		st.engineFilter = "all"
	}
	return st
}

func normalizeHardwareSnapshotForHash(trimmed []byte) []byte {
	if len(trimmed) == 0 {
		return nil
	}
	var doc map[string]any
	if json.Unmarshal(trimmed, &doc) != nil || doc == nil {
		return trimmed
	}
	delete(doc, "memory_available_bytes")
	delete(doc, "host_memory_captured_at")
	if hw, ok := doc["hardware"].(map[string]any); ok && hw != nil {
		delete(hw, "memory_available_bytes")
		delete(hw, "host_memory_captured_at")
	}
	normalized, err := json.Marshal(doc)
	if err != nil {
		return trimmed
	}
	return normalized
}

func hardwareSnapshotHash(trimmed []byte, cacheFingerprint string) string {
	hwKey := "empty"
	if len(trimmed) > 0 {
		sum := sha256.Sum256(normalizeHardwareSnapshotForHash(trimmed))
		hwKey = hex.EncodeToString(sum[:8])
	}
	if cacheFingerprint == "" {
		return hwKey
	}
	return hwKey + "|cache:" + cacheFingerprint
}

// Filter each fresh snapshot before caching it. Remote asset scans support
// PolyStrata GGUF files, but managed pack configurations are local to Studio.
func catalogForTarget(nodeKey string, snap inferyard.ModelCatalogSnapshot) inferyard.ModelCatalogSnapshot {
	if nodeKey == "" || nodeKey == "local" {
		return snap
	}
	packs := map[string]bool{}
	families := snap.Families[:0]
	for _, fam := range snap.Families {
		fam.Variants = slices.DeleteFunc(fam.Variants, func(v inferyard.ModelCatalogVariant) bool {
			if v.Format != "strata_pack" {
				return false
			}
			packs[v.ID] = true
			return true
		})
		if len(fam.Variants) > 0 {
			fam.BestVariant = fam.Variants[0]
			families = append(families, fam)
		}
	}
	snap.Families = catalog.RankModels(families, "all")
	snap.Spotlight = catalog.BuildSpotlight(snap.Families)
	snap.PendingForHardware = slices.DeleteFunc(snap.PendingForHardware, func(item inferyard.ModelCatalogPendingItem) bool {
		return packs[item.ArtifactID]
	})
	return snap
}

func (s *viewState) requestAsyncModelCatalog(st *modelCatalogUIState, nodeKey, hwHash string, trimmed []byte) {
	if s.service == nil || s.ready.CLI.Status != "ok" || (s.win == nil && s.updateWindow == nil) || st.loadingHashes[nodeKey] == hwHash {
		return
	}
	st.loadingHashes[nodeKey] = hwHash
	hwArg := append(json.RawMessage(nil), trimmed...)
	svc := s.service
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		snap, err := svc.ModelCatalogForHardware(ctx, hwArg)
		s.updateViewIfActive(func() {
			cur := s.ensureModelCatalogUI()
			if cur.loadingHashes[nodeKey] != hwHash {
				return
			}
			delete(cur.loadingHashes, nodeKey)
			if err == nil && len(snap.Families) > 0 {
				cur.snapshots[nodeKey] = catalogForTarget(nodeKey, snap)
				cur.snapshotHashes[nodeKey] = hwHash
				s.bumpCatalogSnapshotVersion()
			}
		})
	}()
}

func (s *viewState) tryCacheBundledModelCatalog(st *modelCatalogUIState, nodeKey, hwHash string, trimmed []byte) (inferyard.ModelCatalogSnapshot, bool) {
	if len(trimmed) == 0 {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	snap, ok := core.EvaluateBundledModelCatalog(trimmed)
	if !ok || len(snap.Families) == 0 {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	snap = catalogForTarget(nodeKey, snap)
	st.snapshots[nodeKey] = snap
	st.snapshotHashes[nodeKey] = hwHash
	delete(st.loadingHashes, nodeKey)
	s.bumpCatalogSnapshotVersion()
	return snap, true
}

func (s *viewState) maybeStartBackgroundCatalogRefresh(st *modelCatalogUIState) {
	if st.remoteRefreshStarted {
		return
	}
	envURL := strings.TrimSpace(os.Getenv("INFERYARD_CATALOG_URL"))
	if envURL == "off" || envURL == "disabled" {
		st.remoteRefreshStarted = true
		return
	}
	// In headless unit tests without an explicit test endpoint, avoid reaching out to the public CDN.
	if s.win == nil && envURL == "" {
		return
	}
	st.remoteRefreshStarted = true
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		res := core.RefreshModelCatalogRemote(ctx)
		if res.Status != "updated" {
			return
		}
		s.updateViewIfActive(func() {
			cur := s.ensureModelCatalogUI()
			clear(cur.snapshots)
			clear(cur.snapshotHashes)
			cur.fingerprintCheckedAt = time.Time{}
			s.bumpCatalogSnapshotVersion()
		})
	}()
}

func (st *modelCatalogUIState) catalogCacheFingerprint() string {
	now := time.Now()
	if !st.fingerprintCheckedAt.IsZero() && now.Sub(st.fingerprintCheckedAt) < catalogFingerprintStatInterval {
		return st.cachedFingerprint
	}
	st.cachedFingerprint = core.CatalogCacheFingerprint()
	st.fingerprintCheckedAt = now
	return st.cachedFingerprint
}

func (s *viewState) modelCatalogSnapshotFor(nodeKey string, rawDeviceJSON json.RawMessage) inferyard.ModelCatalogSnapshot {
	st := s.ensureModelCatalogUI()
	s.maybeStartBackgroundCatalogRefresh(st)
	trimmed := bytes.TrimSpace(rawDeviceJSON)
	isRemoteNode := nodeKey != "" && nodeKey != "local"
	cacheFP := st.catalogCacheFingerprint()

	if snap, ok := st.snapshots[nodeKey]; ok && len(snap.Families) > 0 {
		if st.snapshotHashes[nodeKey] == "" && s.service == nil {
			return snap
		}
		if fastSnap, hit := s.cachedCatalogSnapshotLookup(nodeKey, trimmed, cacheFP); hit {
			return fastSnap
		}
	}
	hwHash := hardwareSnapshotHash(trimmed, cacheFP)

	if snap, ok := st.snapshots[nodeKey]; ok && len(snap.Families) > 0 {
		if st.snapshotHashes[nodeKey] == hwHash || (st.snapshotHashes[nodeKey] == "" && s.service == nil) {
			s.storeCatalogSnapshotFast(nodeKey, trimmed, cacheFP, snap)
			return snap
		}
	}
	// Never probe local host hardware to evaluate a remote node whose snapshot is missing.
	if isRemoteNode && len(trimmed) == 0 {
		return inferyard.ModelCatalogSnapshot{}
	}
	if snap, ok := s.tryCacheBundledModelCatalog(st, nodeKey, hwHash, trimmed); ok {
		s.storeCatalogSnapshotFast(nodeKey, trimmed, cacheFP, snap)
		return snap
	}
	s.requestAsyncModelCatalog(st, nodeKey, hwHash, trimmed)
	if len(trimmed) == 0 {
		return inferyard.ModelCatalogSnapshot{}
	}
	return catalogForTarget(nodeKey, core.BuildFallbackModelCatalogSnapshotFromDevice(trimmed))
}

func catalogFitStateKind(level catalog.FitTier) design.StateKind {
	switch level {
	case "optimal":
		return design.StateSuccess
	case "fits":
		return design.StateInfo
	case "tight":
		return design.StateWarning
	case "hybrid":
		return design.StateActive
	default:
		return design.StateNeutral
	}
}

func catalogFitLabel(level catalog.FitTier) string {
	switch level {
	case "optimal", "fits", "tight", "hybrid", "incompatible":
		return tr("models.catalog.fit." + string(level))
	default:
		return tr("models.catalog.fit.incompatible")
	}
}

func catalogFitReasonText(fit inferyard.ModelCatalogFit) string {
	switch fit.ReasonCode {
	case "launch_memory":
		return tr("services.params.memory.over_budget")
	case "optimal_headroom", "fits_recommended_context", "tight_memory", "hybrid_offload", "cpu_runs", "smaller_tier_available":
		return tr("models.catalog.reason." + fit.ReasonCode)
	case "platform_unsupported", "backend_unsupported":
		return trf("models.catalog.reason."+fit.ReasonCode, "val", fit.ReasonText)
	case "insufficient_vram", "insufficient_ram", "insufficient_disk":
		val := ""
		if fit.ReasonBytes != nil && *fit.ReasonBytes > 0 {
			val = catalogHumanSize(*fit.ReasonBytes)
		}
		return trf("models.catalog.reason."+fit.ReasonCode, "val", val)
	default:
		return catalogFitLabel(fit.Level)
	}
}

func catalogFitBadgeMinWidth() float32 {
	c := ui.Current()
	t := design.TokensOf()
	return dotBadgeMinWidth(c.Theme().Rem(.86), 2*t.Space.Rel.Tight+2,
		catalogFitLabel("optimal"),
		catalogFitLabel("fits"),
		catalogFitLabel("tight"),
		catalogFitLabel("hybrid"),
		catalogFitLabel("incompatible"),
	)
}

func renderCatalogCurationBadge(tier string) {
	if tier == "verified" {
		inlineBadge(tr("models.catalog.curation_badge.verified"), design.StateNeutral, badgeOptions{Size: design.SizeSM, Style: badgeOutline})
		return
	}
	inlineBadge(tr("models.catalog.curation_badge.pending"), design.StateWarning, badgeOptions{Size: design.SizeSM, Style: badgeOutline})
}

func renderCatalogMemoryBar(fit inferyard.ModelCatalogFit) {
	slotH := max(float32(16), shellLabelLineHeight())
	if fit.MemUsedBytes <= 0 || fit.MemCapBytes <= 0 {
		ui.Box().Style(style.Width(style.Fill), style.MinHeight(slotH))
		return
	}
	t := design.TokensOf()
	barColor := design.TokensOf().State.ForKind(catalogFitStateKind(fit.Level))
	fill := float32(fit.MemRatio)
	if fill < 0.06 {
		fill = 0.06
	}
	if fill > 1 {
		fill = 1
	}
	rest := 1 - fill
	usedGiB := float64(fit.MemUsedBytes) / float64(1<<30)
	capGiB := float64(fit.MemCapBytes) / float64(1<<30)
	memText := trf("models.catalog.mem_bar",
		"used", fmt.Sprintf("%.1f", usedGiB),
		"cap", fmt.Sprintf("%.1f", capGiB),
	)
	row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(slotH), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
	row.Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(32), style.Height(5), style.Radius(t.Radius.Full), style.Background(t.Color.BorderSubtle)).Children(func() {
			ui.Box().Style(style.Grow(fill), style.Height(style.Fill), style.Radius(t.Radius.Full), style.Background(barColor))
			if rest > 0.005 {
				ui.Box().Style(style.Grow(rest), style.Height(style.Fill))
			}
		})
		mutedNum(memText).Style(style.FontSize(currentTheme().Rem(.86)), style.NoShrink(true), style.SingleLine(true))
	})
	design.Tooltip(row, memText)
}
