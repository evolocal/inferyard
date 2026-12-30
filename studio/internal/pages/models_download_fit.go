package pages

import (
	"bytes"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type modelDownloadMemoryWarning struct {
	Incompatible bool
	EstimatedGB  float64
	CapGB        float64
}

func isNonMemoryFitIncompatibleReason(code string) bool {
	switch strings.ToLower(trim(code)) {
	case "platform_unsupported", "backend_unsupported", "apple_silicon_gen_unsupported", "macos_version_unsupported", "insufficient_disk":
		return true
	default:
		return false
	}
}

func memoryWarningFromCatalogFit(fit inferyard.ModelCatalogFit) modelDownloadMemoryWarning {
	if fit.Level != catalog.FitIncompatible || isNonMemoryFitIncompatibleReason(fit.ReasonCode) {
		return modelDownloadMemoryWarning{}
	}
	var estGB, capGB float64
	if fit.MemUsedBytes > 0 {
		estGB = float64(fit.MemUsedBytes) / float64(catalog.GiB)
	}
	if fit.MemCapBytes > 0 {
		capGB = float64(fit.MemCapBytes) / float64(catalog.GiB)
	}
	return modelDownloadMemoryWarning{Incompatible: true, EstimatedGB: estGB, CapGB: capGB}
}

func (s *viewState) resolveModelDownloadMemoryWarning(intent modelDownloadIntent) modelDownloadMemoryWarning {
	if intent.CatalogFit != nil {
		return memoryWarningFromCatalogFit(*intent.CatalogFit)
	}
	opts := s.modelsCatalogOpts(intent.Remote, intent.Node)
	if len(bytes.TrimSpace(opts.rawDeviceJSON)) == 0 {
		return modelDownloadMemoryWarning{}
	}
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	srcURL := strings.TrimSpace(pick(intent.Remote, cmpOrStr(intent.RemoteReq.SourceURL, intent.SourceURL), intent.SourceURL))
	for _, fam := range snap.Families {
		for _, v := range fam.Variants {
			if (intent.ModelID != "" && v.ID == intent.ModelID) || (srcURL != "" && core.CatalogURLMatches(v.URL, v.MirrorURL, v.Format, srcURL)) {
				return memoryWarningFromCatalogFit(v.Fit)
			}
		}
	}
	return modelDownloadMemoryWarning{}
}

func cmpOrStr(a, b string) string {
	if trim(a) != "" {
		return a
	}
	return b
}

func renderModelDownloadMemoryWarningBanner(w modelDownloadMemoryWarning) {
	if !w.Incompatible {
		return
	}
	t := design.TokensOf()
	sc := design.StateScale(design.StateWarning)
	msg := tr("downloads.confirm.memory_warning_generic")
	if w.EstimatedGB > 0 && w.CapGB > 0 {
		msg = trf("downloads.confirm.memory_warning_cap", "est", formatMemoryGiB(w.EstimatedGB), "cap", formatMemoryGiB(w.CapGB))
	}
	row := ui.Row().Key("model-download-memory-warning").Style(
		fillMin0, sy.Align(sy.Center), sy.Gap(t.Space.Rel.Tight),
		sy.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		sy.Radius(t.Radius.Control),
	)
	hcBorderOr(row, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	row.Children(func() {
		svgGlyph(remixicon.TriangleAlert, 14, semanticAccentColor(sc))
		capTxt(msg, sc.Fg, sy.FontFeatures("tnum"), sy.Pretty(true), growMin0)
	})
}
