package pages

import (
	"cmp"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func downloadErrorCauseCopy(code string, directMirror bool) (string, bool) {
	if directMirror && code == "connection_error" {
		return l10n.TR("downloads.error.connection_error_direct"), true
	}
	return humanKnown(code)
}

func firstKnownLimitationCopy(e *core.ApiError, blockerCodes map[string]bool, directMirror bool) (string, bool) {
	for _, raw := range e.Limitations {
		v := strings.TrimSpace(raw)
		if v == "" || v == e.Code || blockerCodes[v] {
			continue
		}
		if line, ok := downloadErrorCauseCopy(v, directMirror); ok {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				return trimmed, true
			}
		}
	}
	return "", false
}

func firstKnownFailureCauseCopy(e *core.ApiError, blockerCodes map[string]bool, directMirror bool) (string, bool) {
	cause := strings.TrimSpace(stringDetail(e.Details, "failure_cause"))
	if cause == "" || blockerCodes[cause] {
		return "", false
	}
	if line, ok := downloadErrorCauseCopy(cause, directMirror); ok {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed, true
		}
	}
	return "", false
}

func resolveDownloadErrorHeadline(
	e *core.ApiError, blockers []preflightBlockerItem, blockerCodes map[string]bool, failureStage string, directMirror bool,
) (string, bool) {
	if e == nil {
		return "", false
	}
	if e.Code == "cli_blocked" {
		if len(blockers) > 0 && failureStage == "preflight" {
			return human("polystrata_preflight_blocked"), true
		}
		if line, ok := firstKnownLimitationCopy(e, blockerCodes, directMirror); ok {
			return line, true
		}
		if line, ok := firstKnownFailureCauseCopy(e, blockerCodes, directMirror); ok {
			return line, true
		}
	}
	if directMirror && e.Code == "connection_error" {
		return l10n.TR("downloads.error.connection_error_direct"), true
	}
	return resolveErrorHeadline(e)
}

func buildPreflightBlockerIndex(blockers []preflightBlockerItem) (codes, lines map[string]bool) {
	codes, lines = map[string]bool{}, map[string]bool{}
	for _, b := range blockers {
		if b.code != "" {
			codes[b.code] = true
		}
		if base := strings.TrimSpace(preflightBlockerBaseText(b)); base != "" {
			lines[base] = true
		}
		if full := strings.TrimSpace(formatPreflightBlockerText(b)); full != "" {
			lines[full] = true
		}
	}
	return codes, lines
}

func collectDownloadErrorLines(
	e *core.ApiError, headline string, blockerCodes, blockerLines map[string]bool, directMirror bool,
) []string {
	seen := map[string]bool{}
	var out []string
	add := func(line string) {
		if line != "" && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	add(headline)
	add(contextLimitLine(e))
	for _, raw := range e.Limitations {
		v := strings.TrimSpace(raw)
		if v == "" || v == e.Code || blockerCodes[v] {
			continue
		}
		if line, ok := downloadErrorCauseCopy(v, directMirror); ok && !blockerLines[strings.TrimSpace(line)] {
			add(strings.TrimSpace(line))
		}
	}
	if cause := strings.TrimSpace(stringDetail(e.Details, "failure_cause")); cause != "" && !blockerCodes[cause] {
		line, ok := downloadErrorCauseCopy(cause, directMirror)
		if !ok {
			line = human(cause)
		}
		if trimmed := strings.TrimSpace(line); !blockerLines[trimmed] {
			add(trimmed)
		}
	}
	return out
}

func (s *viewState) renderDownloadPreflightBlockers(
	c *ui.Context, blockers []preflightBlockerItem, shownLines map[string]bool,
) {
	t := tokens(c)
	seenBlockers, renderIdx := map[string]bool{}, 0
	for _, item := range blockers {
		text := strings.TrimSpace(formatPreflightBlockerText(item))
		dedupKey := text + "\x00" + item.fixCommand
		if text == "" || seenBlockers[dedupKey] || (item.fixCommand == "" && shownLines[text]) {
			continue
		}
		seenBlockers[dedupKey], shownLines[text] = true, true
		idx := renderIdx
		renderIdx++
		applyMaterial(c, ui.Column(c.Key(fmt.Sprintf("download-blocker-%d-%s", idx, item.code))).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
			prettyText(c, text).FontSize(t.Type.Caption).TextColor(stateColor(c, stateDanger))
			if item.fixCommand != "" {
				hWrapCenter(c, t.Space.Rel.Atomic, func() {
					ui.Text(c, item.fixCommand).Grow(1).MinWidth(0).Selectable().FontSize(t.Type.Caption)
					outlineButton(c, tr(c, "downloads.error.copy_fix_cmd")).Label(trf(c, "downloads.error.copy_fix_cmd_label", "index", strconv.Itoa(idx))).OnClick(func() {
						s.copyDownloadText(c, tr(c, "downloads.copy_subject.fix_cmd"), item.fixCommand)
					})
				}).FillWidth()
			}
		})
	}
}

func renderDownloadErrorSnippets(c *ui.Context, e *core.ApiError, matchedKnown bool, shownLines map[string]bool) {
	showSnippet := func(caption, text string) {
		if text != "" && !shownLines[text] {
			renderDownloadLogSnippet(c, caption, text)
			shownLines[text] = true
		}
	}
	detailText := strings.TrimSpace(stringDetail(e.Details, "detail"))
	if detailText == "" && matchedKnown && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details) {
		detailText = strings.TrimSpace(e.Message)
	}
	showSnippet("", detailText)
	showSnippet(tr(c, "services.exited.log_tail"), strings.TrimSpace(stringDetail(e.Details, "log_tail")))
	showSnippet(tr(c, "downloads.error.output_tail"), cmp.Or(strings.TrimSpace(stringDetail(e.Details, "output_tail")), strings.TrimSpace(stringDetail(e.Details, "output"))))
	if extra := remainingDownloadErrorDetails(e.Details); len(extra) > 0 {
		componentFoldKeyed(c, "dl-error-details-"+e.Code, tr(c, "common.error.details"), func() { kvview(c, "kv-error-details", extra) })
	}
}

func isHFOriginHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co") ||
		h == "hf.co" || strings.HasSuffix(h, ".hf.co")
}

type hfMirrorMode int

const (
	hfMirrorOff hfMirrorMode = iota
	hfMirrorBySetting
	hfMirrorByEnv
)

func effectiveHFMirrorMode(settings core.SettingsResponse) hfMirrorMode {
	if settings.Settings.UseHFMirror || settings.Effective.UseHFMirror ||
		settings.Effective.HFEndpointSource == core.HFEndpointSourceMirrorSetting {
		return hfMirrorBySetting
	}
	if settings.Effective.HFEndpointSource != core.HFEndpointSourceEnv {
		return hfMirrorOff
	}
	u, err := url.Parse(strings.TrimSpace(settings.Effective.EffectiveHFEndpoint))
	if err != nil {
		return hfMirrorOff
	}
	host := strings.ToLower(u.Hostname())
	if host != "" && !isHFOriginHost(host) {
		return hfMirrorByEnv
	}
	return hfMirrorOff
}

func isHFMirrorURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || isHFOriginHost(host) {
		return false
	}
	return host == provisioning.HFMirrorHost || provisioning.PlatformForHost(u.Host) == "huggingface"
}

func isHuggingFaceURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "huggingface.co" || host == "hf.co" || host == provisioning.HFMirrorHost {
		return true
	}
	return provisioning.PlatformForHost(u.Host) == "huggingface"
}

func isHuggingFaceOnlyCatalogEntry(entry core.CatalogEntry) bool {
	return entry.Kind == core.CatalogModel &&
		entry.Format != "strata_pack" &&
		strings.TrimSpace(entry.MirrorURL) == "" &&
		isHuggingFaceURL(entry.URL)
}

func isHuggingFaceOnlyVariant(v inferyard.ModelCatalogVariant) bool {
	return v.Format != "strata_pack" &&
		strings.TrimSpace(v.MirrorURL) == "" &&
		isHuggingFaceURL(v.URL)
}

func lookupCatalogModelEntry(urls ...string) (core.CatalogEntry, bool) {
	for _, raw := range urls {
		if entry, ok := core.CatalogEntryByURL(raw); ok {
			return entry, true
		}
		if isHFMirrorURL(raw) {
			if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
				clone := *u
				clone.Host = "huggingface.co"
				if entry, ok := core.CatalogEntryByURL(clone.String()); ok {
					return entry, true
				}
			}
		}
	}
	return core.CatalogEntry{}, false
}

func modelDownloadSourceState(task core.DownloadTask) (fromHF, hfOnly, hasModelScopeMirror bool) {
	if task.Kind != "model" {
		return false, false, false
	}
	if !isHuggingFaceURL(task.SourceUrl) && !isHuggingFaceURL(task.RequestedSourceUrl) {
		return false, false, false
	}
	entry, ok := lookupCatalogModelEntry(task.SourceUrl, task.RequestedSourceUrl)
	if !ok {
		return true, false, false
	}
	if entry.Format == "strata_pack" || strings.TrimSpace(entry.MirrorURL) != "" {
		return true, false, true
	}
	return true, true, false
}

func isModelNetworkFailure(e *core.ApiError) bool {
	if e == nil {
		return false
	}
	cause := strings.TrimSpace(stringDetail(e.Details, "failure_cause"))
	if cause == "network_timeout" || cause == "connection_error" {
		return true
	}
	if e.Code == "network_timeout" || e.Code == "connection_error" {
		return true
	}
	for _, raw := range e.Limitations {
		v := strings.TrimSpace(raw)
		if v == "network_timeout" || v == "connection_error" {
			return true
		}
	}
	combined := strings.ToLower(e.Message + " " + stringDetail(e.Details, "detail"))
	return strings.Contains(combined, "network_timeout") || strings.Contains(combined, "connection_error")
}

func modelDownloadSourceHint(task core.DownloadTask, proxyConfigured bool, mirrorMode hfMirrorMode) string {
	if task.Kind != "model" || task.State != "failed" || task.Error == nil {
		return ""
	}
	fromHF, hfOnly, hasMirror := modelDownloadSourceState(task)
	if !fromHF || !isModelNetworkFailure(task.Error) {
		return ""
	}
	switch mirrorMode {
	case hfMirrorBySetting:
		if hfOnly {
			return l10n.TR("downloads.model.hf_only_mirror_active_hint")
		}
		if hasMirror {
			return l10n.TR("downloads.model.hf_mirror_active_ms_hint")
		}
		return l10n.TR("downloads.model.hf_mirror_active_hint")
	case hfMirrorByEnv:
		if hfOnly {
			return l10n.TR("downloads.model.hf_only_mirror_env_hint")
		}
		if hasMirror {
			return l10n.TR("downloads.model.hf_mirror_env_ms_hint")
		}
		return l10n.TR("downloads.model.hf_mirror_env_hint")
	}
	if hfOnly {
		return l10n.TR(pick(proxyConfigured, "downloads.model.hf_only_proxy_hint.configured", "downloads.model.hf_only_proxy_hint.unconfigured"))
	}
	if hasMirror {
		return l10n.TR("downloads.model.hf_mirror_hint")
	}
	return l10n.TR(pick(proxyConfigured, "downloads.model.hf_proxy_hint.configured", "downloads.model.hf_proxy_hint.unconfigured"))
}

func remoteModelDownloadHFOnlyHint(dl core.RemoteDownloadTask, directMirror bool) string {
	if dl.Kind != "model" || dl.State != "failed" || dl.Error == nil || !isModelNetworkFailure(dl.Error) {
		return ""
	}
	if dl.Source != core.DownloadSourceHuggingFace && !isHuggingFaceURL(dl.SourceURL) {
		return ""
	}
	entry, ok := lookupCatalogModelEntry(dl.SourceURL)
	if !ok || !isHuggingFaceOnlyCatalogEntry(entry) {
		return ""
	}
	if directMirror {
		return l10n.TR("downloads.model.hf_only_remote_mirror_hint")
	}
	return l10n.TR("downloads.model.hf_only_remote_hint")
}

func renderHuggingFaceOnlyBadge(c *ui.Context) {
	el := smBadge(c, tr(c, "models.catalog.hf_only_badge"), stateWarning, badgeOutline)
	studioTooltip(c, el, tr(c, "models.catalog.hf_only_tooltip"))
}

func (s *viewState) modelDownloadSourceGuidance(c *ui.Context, task core.DownloadTask) {
	proxyConfigured := strings.TrimSpace(emptyText(s.settings.Settings.DownloadProxy)) != ""
	mirrorMode := effectiveHFMirrorMode(s.settings)
	hint := modelDownloadSourceHint(task, proxyConfigured, mirrorMode)
	collapseReveal(c, "model-source-guidance-reveal-"+task.TaskId, hint != "", 0, func() {
		t := tokens(c)
		actionText := tr(c, "downloads.polystrata.proxy_hint.action")
		actionLabel := trf(c, "downloads.polystrata.proxy_hint.action_label", "taskId", task.TaskId)
		if mirrorMode != hfMirrorOff {
			actionText = tr(c, "downloads.model.hf_mirror_active.action")
			actionLabel = trf(c, "downloads.model.hf_mirror_active.action_label", "taskId", task.TaskId)
		}
		applyMaterial(c, ui.Column(c.Key("model-source-guidance-"+task.TaskId)).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY), materialInset).Children(func() {
			secondaryCaption(c, hint)
			outlineButton(c, actionText).
				Label(actionLabel).
				OnClick(s.openGeneralSettings)
		})
	})
}
