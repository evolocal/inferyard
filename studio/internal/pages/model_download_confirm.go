package pages

import (
	"cmp"
	"fmt"
	"math"
	"net/url"
	"path"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type modelDownloadPlanKind int

const (
	modelDownloadProceedDirect modelDownloadPlanKind = iota
	modelDownloadInstallEngine
	modelDownloadRepairMLXVLM
	modelDownloadManualEngine
)

type modelDownloadIntent struct {
	Remote bool
	Node   core.NodeSnapshot

	Title           string
	ModelID         string
	Format          string
	Architecture    string
	QuantFormat     string
	PackFamily      string
	PreferredEngine string
	SourceURL       string
	TokenEnv        string
	IsCustom        bool

	IsPolystrataPack bool
	PolystrataReq    core.PolystrataModelRequest
	RemoteReq        core.NodeDownloadStartRequest
	OnRemoteStarted  func()
}

type modelDownloadPlan struct {
	Kind           modelDownloadPlanKind
	ModelTitle     string
	EngineLabel    string
	Family         core.EngineFamilyCatalog
	Release        core.EngineRelease
	Build          core.EnginePlatformBuild
	RepairEngine   core.EngineAsset
	NeedsMLXVLM    bool
	AllowModelOnly bool
}

type pendingModelDownloadConfirm struct {
	intent modelDownloadIntent
	plan   modelDownloadPlan
}

func localCatalogVariantDownloadIntent(
	fam inferyard.ModelCatalogFamily,
	v inferyard.ModelCatalogVariant,
	entry core.CatalogEntry,
	sourcePref, activeURL string,
) modelDownloadIntent {
	model := core.CatalogVariantModel(fam, v)
	isPoly := isPolystrataCatalogEntry(entry)
	intent := modelDownloadIntent{
		Title:            modelCatalogTitle(entry),
		ModelID:          entry.ID,
		Format:           model.Format,
		Architecture:     model.Architecture,
		QuantFormat:      model.QuantFormat,
		PackFamily:       model.PackFamily,
		PreferredEngine:  core.CatalogVariantEngineFamily(v),
		SourceURL:        activeURL,
		IsPolystrataPack: isPoly,
	}
	if isPoly {
		intent.PolystrataReq = core.PolystrataModelRequest{
			CatalogID: entry.ID, Title: modelCatalogTitle(entry), Family: entry.PolystrataFamily,
			Model: entry.PolystrataModel, Context: int(entry.RecommendedContext), ModelSource: sourcePref, TotalBytes: entry.Bytes,
		}
	}
	return intent
}

func remoteCatalogVariantDownloadIntent(
	node core.NodeSnapshot,
	fam inferyard.ModelCatalogFamily,
	v inferyard.ModelCatalogVariant,
	entry core.CatalogEntry,
	req core.NodeDownloadStartRequest,
) modelDownloadIntent {
	model := core.CatalogVariantModel(fam, v)
	return modelDownloadIntent{
		Remote:          true,
		Node:            node,
		Title:           cmp.Or(req.Title, modelCatalogTitle(entry)),
		ModelID:         entry.ID,
		Format:          model.Format,
		Architecture:    model.Architecture,
		QuantFormat:     model.QuantFormat,
		PackFamily:      model.PackFamily,
		PreferredEngine: core.CatalogVariantEngineFamily(v),
		SourceURL:       req.SourceURL,
		RemoteReq:       req,
	}
}

func catalogEntryQuantFormat(entry core.CatalogEntry, format string) string {
	if format != "directory" {
		return ""
	}
	hay := strings.ToLower(entry.ID + " " + entry.Title + " " + entry.URL + " " + entry.Family)
	if entry.Family == "mlx-lm" || strings.Contains(hay, "mlx") {
		return "mlx"
	}
	return ""
}

func localCatalogEntryDownloadIntent(entry core.CatalogEntry, sourcePref, activeURL string) modelDownloadIntent {
	isPoly := isPolystrataCatalogEntry(entry)
	format := pick(isPoly, "strata_pack", modelCatalogFormat(entry))
	packFamily := pick(isPoly, inferyard.PolystrataFamily, "")
	intent := modelDownloadIntent{
		Title:            modelCatalogTitle(entry),
		ModelID:          entry.ID,
		Format:           format,
		Architecture:     strings.ToLower(strings.TrimSpace(entry.Architecture)),
		QuantFormat:      catalogEntryQuantFormat(entry, format),
		PackFamily:       packFamily,
		PreferredEngine:  cmp.Or(strings.TrimSpace(entry.Family), packFamily),
		SourceURL:        activeURL,
		IsPolystrataPack: isPoly,
	}
	if isPoly {
		intent.PolystrataReq = core.PolystrataModelRequest{
			CatalogID: entry.ID, Title: modelCatalogTitle(entry), Family: entry.PolystrataFamily,
			Model: entry.PolystrataModel, Context: int(entry.RecommendedContext), ModelSource: sourcePref, TotalBytes: entry.Bytes,
		}
	}
	return intent
}

func remoteCatalogEntryDownloadIntent(node core.NodeSnapshot, entry core.CatalogEntry, sourcePref string) modelDownloadIntent {
	req := remoteCatalogModelRequest(entry, sourcePref)
	isPoly := isPolystrataCatalogEntry(entry)
	format := pick(isPoly, "strata_pack", modelCatalogFormat(entry))
	packFamily := pick(isPoly, inferyard.PolystrataFamily, "")
	return modelDownloadIntent{
		Remote:          true,
		Node:            node,
		Title:           cmp.Or(req.Title, modelCatalogTitle(entry)),
		ModelID:         entry.ID,
		Format:          format,
		Architecture:    strings.ToLower(strings.TrimSpace(entry.Architecture)),
		QuantFormat:     catalogEntryQuantFormat(entry, format),
		PackFamily:      packFamily,
		PreferredEngine: cmp.Or(strings.TrimSpace(entry.Family), packFamily),
		SourceURL:       req.SourceURL,
		RemoteReq:       req,
	}
}

func customModelFileFormat(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".gguf"):
		return "gguf"
	case strings.HasSuffix(lower, ".ninfer"):
		return "ninfer"
	default:
		return ""
	}
}

func inferCustomModelFormatAndTitleFromURL(rawURL, fallbackTitle string) (string, string) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "directory", cmp.Or(fallbackTitle, strings.TrimSpace(rawURL))
	}
	base := path.Base(strings.TrimRight(parsed.Path, "/"))
	if format := customModelFileFormat(base); format != "" {
		return format, cmp.Or(fallbackTitle, base)
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if strings.Contains(strings.ToLower(parsed.Hostname()), "modelscope") && len(parts) > 0 && strings.EqualFold(parts[0], "models") {
		parts = parts[1:]
	}
	if len(parts) >= 2 && parts[1] != "" {
		return "directory", cmp.Or(fallbackTitle, parts[1])
	}
	return "directory", cmp.Or(fallbackTitle, base)
}

func inferCustomModelFormatAndTitle(rawURL string, resolved *inferyard.ModelResolve) (format, title string) {
	if resolved != nil {
		title = cmp.Or(strings.TrimSpace(resolved.Filename), strings.TrimSpace(resolved.Repository))
		if resolvedFormat := customModelFileFormat(strings.TrimSpace(resolved.Filename)); resolvedFormat != "" {
			return resolvedFormat, title
		}
		if strings.EqualFold(strings.TrimSpace(resolved.Kind), "directory") {
			return "directory", cmp.Or(title, remoteModelURLTitle(rawURL))
		}
	}
	return inferCustomModelFormatAndTitleFromURL(rawURL, title)
}

func localCustomModelDownloadIntent(src, tokenEnv string, resolved *inferyard.ModelResolve) modelDownloadIntent {
	trimmed := strings.TrimSpace(src)
	if entry, ok := core.CatalogEntryByURL(trimmed); ok && entry.Kind == core.CatalogModel {
		intent := localCatalogEntryDownloadIntent(entry, "", trimmed)
		intent.TokenEnv, intent.IsCustom = tokenEnv, true
		return intent
	}
	format, title := inferCustomModelFormatAndTitle(trimmed, resolved)
	quantFormat := ""
	if format == "directory" && strings.Contains(strings.ToLower(trimmed+" "+title), "mlx") {
		quantFormat = "mlx"
	}
	return modelDownloadIntent{
		Title:       title,
		Format:      format,
		QuantFormat: quantFormat,
		SourceURL:   trimmed,
		TokenEnv:    tokenEnv,
		IsCustom:    true,
	}
}

func remoteCustomModelDownloadIntent(node core.NodeSnapshot, req core.NodeDownloadStartRequest, onStarted func()) modelDownloadIntent {
	if entry, ok := core.CatalogEntryByURL(req.SourceURL); ok && entry.Kind == core.CatalogModel {
		intent := remoteCatalogEntryDownloadIntent(node, entry, req.Source)
		intent.RemoteReq, intent.IsCustom, intent.OnRemoteStarted = req, true, onStarted
		return intent
	}
	inferredFormat, inferredTitle := inferCustomModelFormatAndTitleFromURL(req.SourceURL, strings.TrimSpace(req.Title))
	format := cmp.Or(strings.TrimSpace(req.Format), inferredFormat, "directory")
	title := cmp.Or(strings.TrimSpace(req.Title), inferredTitle, remoteModelURLTitle(req.SourceURL))
	quantFormat := ""
	if format == "directory" && strings.Contains(strings.ToLower(req.SourceURL+" "+title), "mlx") {
		quantFormat = "mlx"
	}
	return modelDownloadIntent{
		Remote:          true,
		Node:            node,
		Title:           title,
		Format:          format,
		QuantFormat:     quantFormat,
		SourceURL:       req.SourceURL,
		IsCustom:        true,
		RemoteReq:       req,
		OnRemoteStarted: onStarted,
	}
}

func remoteStarterModelDownloadIntent(node core.NodeSnapshot, opt starterOption, req core.NodeDownloadStartRequest) modelDownloadIntent {
	if entry, ok := core.CatalogEntryByID(opt.ModelID); ok && entry.Kind == core.CatalogModel {
		intent := remoteCatalogEntryDownloadIntent(node, entry, req.Source)
		intent.Title = cmp.Or(starterOptionTitle(opt), intent.Title)
		intent.PreferredEngine = cmp.Or(strings.TrimSpace(opt.Engine), intent.PreferredEngine)
		intent.RemoteReq = req
		return intent
	}
	isPoly := opt.Engine == inferyard.PolystrataFamily || opt.Engine == inferyard.StrataFamily || opt.ModelFormat == "strata_pack"
	format := pick(isPoly, "strata_pack", cmp.Or(strings.TrimSpace(req.Format), strings.TrimSpace(opt.ModelFormat), "gguf"))
	packFamily := pick(isPoly, cmp.Or(strings.TrimSpace(opt.Engine), inferyard.PolystrataFamily), "")
	quantFormat := ""
	if format == "directory" && (opt.Engine == "mlx-lm" || strings.Contains(strings.ToLower(opt.ModelID+" "+opt.ModelTitle+" "+req.SourceURL), "mlx")) {
		quantFormat = "mlx"
	}
	return modelDownloadIntent{
		Remote:          true,
		Node:            node,
		Title:           cmp.Or(req.Title, starterOptionTitle(opt)),
		ModelID:         opt.ModelID,
		Format:          format,
		QuantFormat:     quantFormat,
		PackFamily:      packFamily,
		PreferredEngine: strings.TrimSpace(opt.Engine),
		SourceURL:       req.SourceURL,
		RemoteReq:       req,
	}
}

func (s *viewState) requestModelDownload(intent modelDownloadIntent) {
	if s.busy {
		return
	}
	if intent.Remote {
		if node, ok := s.findNode(intent.Node.Record.NodeID); ok {
			intent.Node = node
		}
		if !intent.Node.Online || strings.TrimSpace(intent.RemoteReq.SourceURL) == "" {
			return
		}
	} else if !intent.IsPolystrataPack {
		trimmed := strings.TrimSpace(intent.SourceURL)
		if trimmed == "" || !core.IsSupportedModelURL(trimmed) || (intent.TokenEnv != "" && !environmentName.MatchString(intent.TokenEnv)) {
			return
		}
		intent.SourceURL = trimmed
	}
	plan := s.resolveModelDownloadPlan(intent)
	if plan.Kind == modelDownloadProceedDirect {
		s.executeModelDownloadPlan(intent, plan, false)
		return
	}
	s.pendingModelDownload = &pendingModelDownloadConfirm{intent: intent, plan: plan}
}

func (s *viewState) modelDownloadConfirmTexts(c *ui.Context, pending *pendingModelDownloadConfirm) (title, body, primaryLabel string) {
	plan, intent := pending.plan, pending.intent
	machine := ""
	if intent.Remote {
		machine = s.nodeName(c, intent.Node)
	}
	switch plan.Kind {
	case modelDownloadRepairMLXVLM:
		title = tr(c, "downloads.confirm.title.repair_mlx_vlm")
		primaryLabel = tr(c, "downloads.confirm.action.repair_and_download")
		if intent.Remote {
			body = trf(c, "downloads.confirm.body.repair_mlx_vlm_remote",
				"machine", machine, "engineName", plan.RepairEngine.Name,
				"model", plan.ModelTitle, "version", engines.MinMLXVLMVersion)
		} else {
			body = trf(c, "downloads.confirm.body.repair_mlx_vlm",
				"engineName", plan.RepairEngine.Name, "model", plan.ModelTitle, "version", engines.MinMLXVLMVersion)
		}
	case modelDownloadManualEngine:
		title = tr(c, "downloads.confirm.title.manual_engine")
		primaryLabel = tr(c, "downloads.confirm.action.download_anyway")
		if intent.Remote {
			body = trf(c, "downloads.confirm.body.manual_engine_remote",
				"machine", machine, "model", plan.ModelTitle, "engine", plan.EngineLabel)
		} else {
			body = trf(c, "downloads.confirm.body.manual_engine",
				"model", plan.ModelTitle, "engine", plan.EngineLabel)
		}
	default:
		title = tr(c, "downloads.confirm.title.install_engine")
		primaryLabel = tr(c, "downloads.confirm.action.install_and_download")
		switch {
		case !plan.AllowModelOnly:
			body = trf(c, "downloads.confirm.body.install_polystrata_required",
				"model", plan.ModelTitle, "engine", plan.EngineLabel)
		case intent.Remote:
			body = trf(c, "downloads.confirm.body.install_engine_remote",
				"machine", machine, "model", plan.ModelTitle, "engine", plan.EngineLabel)
		default:
			body = trf(c, "downloads.confirm.body.install_engine",
				"model", plan.ModelTitle, "engine", plan.EngineLabel)
		}
	}
	return title, body, primaryLabel
}

func (s *viewState) modelDownloadConfirmDialog(c *ui.Context) {
	pending := s.pendingModelDownload
	open := pending != nil
	title := tr(c, "downloads.confirm.title.install_engine")
	var body, primaryLabel string
	if open {
		title, body, primaryLabel = s.modelDownloadConfirmTexts(c, pending)
	}
	alertDialogScaffold(c, &open, alertDialogSpec{
		Key:         "model-download-engine-confirm-dialog",
		Title:       title,
		WidthSpaces: 140,
		Body: func() {
			t := tokens(c)
			prettyText(c, body).TextColor(t.Color.FgSecondary)
			applyMaterial(c, ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
				keyValueRow(c, tr(c, "downloads.confirm.field.model"), pending.plan.ModelTitle, false)
				if pending.plan.Kind == modelDownloadRepairMLXVLM {
					keyValueRow(c, tr(c, "downloads.confirm.field.component"), "mlx-vlm "+engines.MinMLXVLMVersion, true)
				} else if pending.plan.EngineLabel != "" {
					keyValueRow(c, tr(c, "downloads.confirm.field.engine"), pending.plan.EngineLabel, false)
				}
			})
		},
		Actions: func() {
			if button(c, tr(c, "common.cancel")).Clicked() {
				s.pendingModelDownload = nil
				open = false
			}
			if pending.plan.Kind != modelDownloadManualEngine && pending.plan.AllowModelOnly {
				if outlineButton(c, tr(c, "downloads.confirm.action.model_only")).Disabled(s.busy).Clicked() {
					chosen := *pending
					s.pendingModelDownload = nil
					open = false
					s.executeModelDownloadPlan(chosen.intent, chosen.plan, false)
				}
			}
			if primaryButton(c, primaryLabel).Disabled(s.busy).Clicked() {
				chosen := *pending
				s.pendingModelDownload = nil
				open = false
				includeEngine := chosen.plan.Kind == modelDownloadInstallEngine || chosen.plan.Kind == modelDownloadRepairMLXVLM
				s.executeModelDownloadPlan(chosen.intent, chosen.plan, includeEngine)
			}
		},
	})
	if !open && s.pendingModelDownload != nil {
		s.pendingModelDownload = nil
	}
}

func (s *viewState) activeEngineInstallTasks() []core.RemoteDownloadTask {
	var out []core.RemoteDownloadTask
	for _, task := range s.activeDownloads() {
		if !terminal(task.State) && (isEngineDownloadKind(task.Kind) || task.Kind == "engine_install") {
			out = append(out, task)
		}
	}
	return out
}

func activeEngineInstallPercent(tasks []core.RemoteDownloadTask) int {
	var totalBytes, doneBytes int64
	hasBytes := false
	for _, task := range tasks {
		if task.TotalBytes > 0 {
			hasBytes = true
			totalBytes += task.TotalBytes
			doneBytes += min(task.DownloadedBytes, task.TotalBytes)
		}
	}
	if hasBytes && totalBytes > 0 {
		return int(math.Round(max(0.0, min(100.0, float64(doneBytes)*100/float64(totalBytes)))))
	}
	var sumPct float64
	pctCount := 0
	for _, task := range tasks {
		if task.Percent != nil {
			sumPct += max(0.0, min(100.0, *task.Percent))
			pctCount++
		}
	}
	if pctCount > 0 {
		return int(math.Round(sumPct / float64(pctCount)))
	}
	return -1
}

func (s *viewState) renderActiveEngineInstallsBanner(c *ui.Context) {
	tasks := s.activeEngineInstallTasks()
	nodeID := s.activeNodeID()
	collapseReveal(c, "models-active-engine-banner-"+nodeID, len(tasks) > 0, 0, func() {
		t, scale := tokens(c), stateScale(c, stateActive)
		names := make([]string, 0, len(tasks))
		for _, task := range tasks {
			names = append(names, cmp.Or(strings.TrimSpace(task.Title), tr(c, "common.engine")))
		}
		joined := strings.Join(names, l10n.TR("common.list_separator"))
		pct := activeEngineInstallPercent(tasks)
		var msg string
		switch {
		case len(tasks) == 1 && pct >= 0:
			msg = trf(c, "downloads.banner.installing_engine_pct", "names", joined, "percent", fmt.Sprintf("%d", pct))
		case len(tasks) == 1:
			msg = trf(c, "downloads.banner.installing_engine", "names", joined)
		case pct >= 0:
			msg = trf(c, "downloads.banner.installing_engines_pct", "count", len(tasks), "names", joined, "percent", fmt.Sprintf("%d", pct))
		default:
			msg = trf(c, "downloads.banner.installing_engines", "count", len(tasks), "names", joined)
		}
		applyNeutralNoticeStrip(c, ui.Row(c.Key("models-active-engine-strip-"+nodeID)).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), scale, false).Children(func() {
			dotLoader(c, dots.PatternSpinner, 13, semanticAccentColor(c, scale), "").Shrink(0)
			ui.Text(c, msg).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Grow(1).MinWidth(180)
			outlineButton(c, tr(c, "downloads.banner.view_engines")).OnClick(func() { s.selectPage("engines") })
		})
	})
}
