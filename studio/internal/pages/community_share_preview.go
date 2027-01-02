package pages

import (
	"cmp"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/analysis"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type sharePreviewUIState struct {
	open    bool
	loaded  bool
	payload *csPay
	errKey  string
}

func (s *viewState) renderReportCommunityShare(_ ui.Element, ref string, run *core.ReportRun) {
	src := pageWindowState([2]any{ref, run}, func() shareSource {
		dir := s.resolveLocalRunDirForReport(ref, *run)
		hash := s.resolveShareDigest(dir, run.Source.RunID)
		src := shareSource{dir: dir, runID: run.Source.RunID, manifest: hash, reportRun: run, service: s.service}
		if hash != "" && community.SharesSVG(run.Facets.BundleLabel) {
			src.svg, src.svgCount = true, community.ShareableSVGCount(run.Facets.BundleLabel, lbMap(run.SVGOutputs, func(x core.ReportSVGOutput) analysis.SVGRequestOutput {
				return analysis.SVGRequestOutput{CaseID: x.CaseID, Status: x.Status, SVG: x.SVG, Bytes: int(x.Bytes)}
			}))
		}
		return src
	})
	if src.manifest == "" {
		s.renderCommunityShareIneligible(cmp.Or(run.Source.RunID, ref), reportShareIneligibleKey(ref, run))
		return
	}
	s.renderCommunityShare(src)
}

func reportShareIneligibleKey(ref string, run *core.ReportRun) string {
	if run == nil {
		return ""
	}
	if _, _, rem := remoteReportReferenceParts(ref); rem {
		return "reports.community.ineligible_remote"
	}
	if run.Diagnostic {
		return "reports.community.ineligible_diagnostic"
	}
	return "reports.community.ineligible_unsealed"
}

func (v *viewState) renderCommunityShareIneligible(key, reasonKey string) {
	if reasonKey == "" {
		return
	}
	t := design.TokensOf()
	cardDivider()
	hCenter(t.Space.Rel.Tight, func() {
		svgGlyph(remixicon.Info, 13, t.Color.FgTertiary)
		secondaryCaption(tr(reasonKey)).Style(s.Grow(1), s.MinWidth(0))
	}).Key("community-share-ineligible-" + key).Style(rptFill)
}

func buildSharePreviewItems(src *shareSource, p *csPay) []factGridItem {
	if p != nil {
		hw := resolveHardwareLabel(p.HardwareLabel, p.HardwareClass)
		eng := joinNonEmptyParts(p.Engine, p.Backend)
		suite := joinNonEmptyParts(p.Suite, pick(p.BundleVersion != "", "@"+p.BundleVersion, ""))
		var metricParts []string
		if p.PassRate != nil {
			if p.Passed != nil && p.Total != nil && *p.Total > 0 {
				metricParts = append(metricParts, rptFmt("%.1f%% (%d/%d)", *p.PassRate*100, *p.Passed, *p.Total))
			} else {
				metricParts = append(metricParts, rptFmt("%.1f%%", *p.PassRate*100))
			}
		}
		if p.SpeedTPS != nil {
			metricParts = append(metricParts, rptFmt("%.1f tok/s", *p.SpeedTPS))
		}
		if p.PeakGPUMemBytes != nil && *p.PeakGPUMemBytes > 0 {
			metricParts = append(metricParts, rptFmt("%.1f GiB", float64(*p.PeakGPUMemBytes)/float64(1<<30)))
		} else if p.PeakMemBytes != nil && *p.PeakMemBytes > 0 {
			metricParts = append(metricParts, rptFmt("%.1f GiB", float64(*p.PeakMemBytes)/float64(1<<30)))
		}
		cfg := community.SanitizeLaunchConfig(p.LaunchConfig)
		cfgText := strings.Join(launchConfigSummaryChips(cfg, p.ContextSize), " · ")
		if cfgText == "" {
			cfgText = tr("reports.community.preview_launch_default")
		}
		return []factGridItem{
			{Label: tr("reports.community.preview_hardware"), Value: cmp.Or(hw, "—")},
			{Label: tr("reports.community.preview_engine"), Value: cmp.Or(eng, "—"), Monospace: true},
			{Label: tr("reports.community.preview_suite"), Value: cmp.Or(suite, "—"), Monospace: true},
			{Label: tr("reports.community.preview_metrics"), Value: cmp.Or(strings.Join(metricParts, " · "), "—"), Monospace: true},
			{Label: tr("reports.community.preview_launch_config"), Value: cfgText, Monospace: true, FullWidth: true},
		}
	}
	if src != nil && src.reportRun != nil {
		run := *src.reportRun
		hw := cmp.Or(emptyText(run.Profile.Machine.CPU), "—")
		eng := joinNonEmptyParts(reportRunEngine(run), core.ComputeBackendLabel(run.Profile.Engine.Backend))
		suite := cmp.Or(rptTrim(run.Facets.BundleLabel), "—")
		metrics := reportRunCompactMetricFor(run, true)
		cfgText := tr("reports.community.preview_launch_default")
		if src.launchConfig != nil {
			if chips := launchConfigSummaryChips(community.SanitizeLaunchConfig(src.launchConfig), run.ContextSize); len(chips) > 0 {
				cfgText = strings.Join(chips, " · ")
			}
		}
		return []factGridItem{
			{Label: tr("reports.community.preview_hardware"), Value: hw},
			{Label: tr("reports.community.preview_engine"), Value: cmp.Or(eng, "—"), Monospace: true},
			{Label: tr("reports.community.preview_suite"), Value: suite, Monospace: true},
			{Label: tr("reports.community.preview_metrics"), Value: cmp.Or(metrics, "—"), Monospace: true},
			{Label: tr("reports.community.preview_launch_config"), Value: cfgText, Monospace: true, FullWidth: true},
		}
	}
	return nil
}

func (v *viewState) renderCommunityShareRedactionAndPreview(src *shareSource, key shareKey, share *shareState) {
	t := design.TokensOf()
	g, in, c := t.Space.Rel, t.Space.Inset, t.Color
	pvKey := "share-preview-" + key.manifest + "-" + key.userID
	pv := pageWindowState(pvKey, func() sharePreviewUIState { return sharePreviewUIState{} })

	hWrapCenter(g.Tight, func() {
		svgGlyph(remixicon.Info, 13, c.FgTertiary)
		secondaryCaption(tr("reports.community.redaction_summary")).Style(s.Grow(1), s.MinWidth(180))
		toggleLbl := tr(pick(pv.open, "reports.community.preview_hide", "reports.community.preview_toggle"))
		sizedIconLabelButton(design.ButtonGhost, design.SizeSM, buttonIconTrailing, pick(pv.open, remixicon.ChevronUp, remixicon.ChevronDown), toggleLbl).
			Key("community-share-preview-toggle-" + key.manifest).
			Expanded(pv.open).
			OnClick(v.withNotify(func() {
				pv.open = !pv.open
				if pv.open && !pv.loaded && src != nil {
					pv.loaded = true
					if p, err := src.project(share.visibility, share.note); err == nil {
						pv.payload = &p
						pv.errKey = ""
					} else {
						pv.errKey = classifyProjectShareError(err)
					}
				}
			}))
	}).Style(rptFill)

	collapseReveal("community-share-preview-body-"+key.manifest, pv.open, g.Atomic, func() {
		sunkenColumn(in.NestedY, in.NestedX, g.Tight, func() {
			if pv.errKey != "" && pv.payload == nil && (src == nil || src.reportRun == nil) {
				compactNotice(rptSW, tr(pv.errKey))
				return
			}
			items := buildSharePreviewItems(src, pv.payload)
			if len(items) > 0 {
				factGrid(items, factGridOptions{MaxCols: 2, MinColWidth: 160})
			}
		}).Key("community-share-preview-well-" + key.manifest)
	})
}
