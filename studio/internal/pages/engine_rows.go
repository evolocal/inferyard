package pages

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func engineTrackKey(family, name, version, distribution, backend string) string {
	key := cmp.Or(strings.ToLower(strings.TrimSpace(family)), strings.ToLower(strings.TrimSpace(name)))
	if core.IsPrismLlamaEngine(name, version, distribution) {
		key += ":prism"
	}
	if b := strings.ToLower(strings.TrimSpace(backend)); b != "" {
		key += ":" + b
	}
	return key
}

var (
	buildVersionPattern    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])b(\d{3,})(?:[^0-9]|$)`)
	engineSemverKeyPattern = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:-([0-9a-zA-Z.-]+))?(?:\.post(\d+))?$`)
	pep440CandidatePattern = regexp.MustCompile(`(?i)^v?(\d+)\.(\d+)(?:\.(\d+))?(?:(a|b|rc)(\d+))$`)
)

type engineVersionKey struct {
	class, post int
	nums        [3]int
	pre         []string
	raw         string
}

func parseSemverTriplet(m []string) ([3]int, bool) {
	var nums [3]int
	for i := 1; i <= 3; i++ {
		if m[i] == "" {
			continue
		}
		n, err := strconv.Atoi(m[i])
		if err != nil {
			return [3]int{}, false
		}
		nums[i-1] = n
	}
	return nums, true
}

func parseEngineVersionKey(version string) engineVersionKey {
	trimmed := strings.TrimSpace(version)
	key := engineVersionKey{raw: trimmed, class: 2}
	if trimmed == "" {
		return key
	}
	if before, _, ok := strings.Cut(trimmed, "+"); ok {
		trimmed = strings.TrimSpace(before)
		key.raw = trimmed
	}
	if m := pep440CandidatePattern.FindStringSubmatch(trimmed); m != nil {
		if nums, ok := parseSemverTriplet(m); ok {
			if n, err := strconv.Atoi(m[5]); err == nil {
				key.class, key.nums, key.pre = 0, nums, []string{strings.ToLower(m[4]), strconv.Itoa(n)}
			}
		}
		return key
	}
	if m := engineSemverKeyPattern.FindStringSubmatch(trimmed); m != nil {
		nums, ok := parseSemverTriplet(m)
		if !ok {
			return key
		}
		if m[5] != "" {
			post, err := strconv.Atoi(m[5])
			if err != nil {
				return key
			}
			key.post = post
		}
		key.class, key.nums = 0, nums
		if m[4] != "" {
			key.pre = strings.Split(strings.ToLower(m[4]), ".")
		}
		return key
	}
	if m := buildVersionPattern.FindStringSubmatch(trimmed); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			key.class, key.nums[0] = 1, n
		}
	}
	return key
}

func compareEngineVersionKeys(a, b engineVersionKey) int {
	if d := cmp.Compare(b.class, a.class); d != 0 {
		return d
	}
	for i := range a.nums {
		if d := cmp.Compare(a.nums[i], b.nums[i]); d != 0 {
			return d
		}
	}
	if (len(a.pre) == 0) != (len(b.pre) == 0) {
		return pick(len(a.pre) == 0, 1, -1)
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		if d := comparePrereleaseSegment(a.pre[i], b.pre[i]); d != 0 {
			return d
		}
	}
	return cmp.Or(cmp.Compare(len(a.pre), len(b.pre)), cmp.Compare(a.post, b.post), cmp.Compare(b.raw, a.raw))
}

func comparePrereleaseSegment(a, b string) int {
	numA, errA := strconv.Atoi(a)
	numB, errB := strconv.Atoi(b)
	switch {
	case errA == nil && errB == nil:
		return cmp.Compare(numA, numB)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	default:
		return cmp.Compare(a, b)
	}
}

func orderedEngineRows(engines []core.EngineAsset) []core.EngineAsset {
	type row struct {
		eng     core.EngineAsset
		family  string
		isPrism bool
		track   string
		key     engineVersionKey
	}
	rows := make([]row, len(engines))
	for i, eng := range engines {
		rows[i] = row{
			eng:     eng,
			family:  core.EngineFamilyKey(eng.Family, eng.Name),
			isPrism: core.IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution),
			track:   engineTrackKey(eng.Family, eng.Name, eng.Version, eng.Distribution, eng.Backend),
			key:     parseEngineVersionKey(eng.Version),
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.family != b.family {
			return a.family < b.family
		}
		if a.isPrism != b.isPrism {
			return !a.isPrism
		}
		if a.track != b.track {
			return a.track < b.track
		}
		if a.eng.IsDefault != b.eng.IsDefault {
			return a.eng.IsDefault
		}
		if d := compareEngineVersionKeys(a.key, b.key); d != 0 {
			return d > 0
		}
		return core.CompareEngineTiebreak(a.eng, b.eng) < 0
	})
	out := make([]core.EngineAsset, len(rows))
	for i, r := range rows {
		out[i] = r.eng
	}
	return out
}

// orderEnginesWithinTracks preserves the relative order of distinct engine tracks
// while placing the default version first (then newest version DESC) inside each track.
func orderEnginesWithinTracks(engines []core.EngineAsset) []core.EngineAsset {
	if len(engines) <= 1 {
		return append([]core.EngineAsset(nil), engines...)
	}
	var trackOrder []string
	buckets := map[string][]core.EngineAsset{}
	for _, eng := range engines {
		track := cmp.Or(strings.TrimSpace(eng.TrackKey), core.EngineDefaultTrackKey(eng))
		if _, ok := buckets[track]; !ok {
			trackOrder = append(trackOrder, track)
		}
		buckets[track] = append(buckets[track], eng)
	}
	out := make([]core.EngineAsset, 0, len(engines))
	for _, track := range trackOrder {
		list := buckets[track]
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.IsDefault != b.IsDefault {
				return a.IsDefault
			}
			if d := compareEngineVersionKeys(parseEngineVersionKey(a.Version), parseEngineVersionKey(b.Version)); d != 0 {
				return d > 0
			}
			return core.CompareEngineTiebreak(a, b) < 0
		})
		out = append(out, list...)
	}
	return out
}

func (s *viewState) engineHomepageButton(c *ui.Context, eng core.EngineAsset) {
	if homepage := core.EngineFamilyHomepageURL(eng.Family, eng.Name, eng.Version, eng.Distribution); homepage != "" {
		label := trf(c, "models.engine.action.homepage_label", "name", eng.Name)
		outlineIconButton(c, remixicon.Globe, label).Label(label).OnClick(func() { s.openDownloadURL(c, eng.Name, homepage) })
	}
}

func (s *viewState) applyEngineUpdatesStatus(status core.EngineUpdatesStatus, manual bool) {
	s.engineUpdateStatus = status
	if status.Updates != nil {
		s.engineUpdates = status.Updates
	}
	if status.State != core.EngineUpdateCheckReady || status.UpdatableCount <= 0 {
		return
	}
	sig, labels := engineUpdatesNotificationSummary(status.Updates)
	if sig == "" || sig == s.engineUpdateNotifiedSig {
		return
	}
	s.engineUpdateNotifiedSig = sig
	if manual {
		return
	}
	s.pushNotification(studioNotification{
		Key: "engine-updates:" + sig, Title: l10n.TR("notif.engine_updates.available.title"),
		Body:    l10n.TRf("notif.engine_updates.available.body", "count", status.UpdatableCount, "engines", strings.Join(labels, ", ")),
		Kind:    stateInfo,
		Primary: &notificationAction{Label: l10n.TR("notif.action.view_engines"), OnClick: func() { s.navigateTo("engines", "") }},
	})
}

func engineUpdatesNotificationSummary(updates map[string]core.EngineUpdateInfo) (string, []string) {
	type groupItem struct{ key, label, latest string }
	groups, covered := map[string]groupItem{}, map[string]bool{}
	for _, info := range updates {
		gKey := cmp.Or(info.Family, info.Engine)
		if info.Distribution != "" {
			gKey += ":" + info.Distribution
		}
		if !info.HasUpdate {
			if strings.TrimSpace(info.InstalledVersion) != "" && strings.TrimSpace(info.LatestVersion) != "" {
				covered[gKey] = true
			}
			continue
		}
		label := engineFamilyTitle(info.Family, info.Engine)
		if info.LatestVersion != "" {
			label = fmt.Sprintf("%s %s", label, info.LatestVersion)
		}
		groups[gKey] = groupItem{key: gKey, label: label, latest: info.LatestVersion}
	}
	var keys, sigParts, labels []string
	for k := range groups {
		if !covered[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		item := groups[k]
		sigParts, labels = append(sigParts, item.key+"="+item.latest), append(labels, item.label)
	}
	return strings.Join(sigParts, "|"), labels
}

func (s *viewState) engineUpdateChecking() bool {
	return s.engineUpdateStatus.State == core.EngineUpdateCheckChecking || s.actionBusy("check-engine-updates")
}

func (s *viewState) engineUpdateTaskActive(eng core.EngineAsset, upd core.EngineUpdateInfo) bool {
	for _, task := range s.downloads {
		if task.State != "downloading" {
			continue
		}
		if (task.Kind == "engine_update" && task.OutName == eng.Name) ||
			(task.Kind == "engine" && upd.DownloadURL != "" && task.SourceUrl == upd.DownloadURL) ||
			(task.Kind == "polystrata" && upd.Family == "polystrata") {
			return true
		}
	}
	return false
}

func (s *viewState) checkEngineUpdatesAction() {
	checkFn := s.engineUpdateCheckFn
	if checkFn == nil {
		if s.service == nil {
			return
		}
		checkFn = s.service.CheckEngineUpdates
	}
	s.workAs("check-engine-updates", func() (string, *core.ApiError) {
		ctx := s.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		status, err := checkFn(ctx)
		if err != nil {
			return "", err
		}
		s.updateView(func() { s.applyEngineUpdatesStatus(status, true) })
		if status.UpdatableCount > 0 {
			return l10n.TRf("models.engine.toast.check_found", "count", status.UpdatableCount), nil
		}
		return l10n.TR("models.engine.toast.check_up_to_date"), nil
	})
}

func (s *viewState) startOneClickEngineUpdate(eng core.EngineAsset, upd core.EngineUpdateInfo) {
	runFn := s.engineUpdateRunFn
	if runFn == nil {
		if s.service == nil {
			return
		}
		runFn = s.service.UpdateEngine
	}
	toastKey := pick(upd.IsComponentRepairOnly(), "models.engine.toast.repair_started", "models.engine.toast.update_started")
	s.workDownload(func() (string, *core.ApiError) {
		if _, err := runFn(eng.Name); err != nil {
			return "", err
		}
		return l10n.TRf(toastKey, "name", eng.Name), nil
	})
}

func (s *viewState) renderEngineUpdateCheckButton(c *ui.Context) {
	checking := s.activeEngineUpdateChecking()
	refreshIconButton(c, tr(c, "models.engine.action.check_updates"), checking).
		Disabled(s.busy || checking || !s.activeNodeOnline()).OnClick(s.checkActiveEngineUpdates)
}

func (s *viewState) openEngineWebUI(c *ui.Context, rawURL string) {
	u, ok := validLoopbackURL(rawURL)
	if !ok {
		return
	}
	c.OpenURLThen(u, func(err error) {
		if err != nil {
			s.enqueueErrorToast(l10n.TR("engine.toast.webui_open_failed"))
			return
		}
		s.enqueueStatusToast(l10n.TR("engine.toast.webui_opened"))
	})
}

func (s *viewState) copyEngineEndpoint(c *ui.Context, rawURL string) {
	if u, ok := validLoopbackURL(rawURL); ok {
		s.copyToClipboardKeys(c, u, "engine.toast.endpoint_copied", "engine.toast.endpoint_copy_failed")
	}
}

func (s *viewState) openEngineCardLog(logPath string) {
	s.openEngineLogFile(logPath)
}

func (s *viewState) managedEngineCandidate() string {
	return cmp.Or(s.task.start.candidate, s.candidate)
}

func (s *viewState) canStartManagedEngine() bool {
	state := s.engineState.State
	return (state == "" || state == "stopped" || state == "failed") &&
		!s.busy && !s.newTaskPending && !s.queueActivity().active() && s.managedEngineCandidate() != ""
}

func (s *viewState) startManagedEngine() {
	if !s.canStartManagedEngine() {
		return
	}
	candidate := s.managedEngineCandidate()
	const toastID = "start-managed-engine"
	s.engineStartToastID = toastID
	s.enqueueProgressToast(toastID, l10n.TR("engine.toast.starting"))
	s.guideWorkAs("start-engine", func() (string, *core.ApiError) {
		state, e := s.service.StartEngine(candidate)
		if e != nil {
			s.engineStartToastID = ""
			s.failProgressToast(toastID, l10n.TR("engine.toast.start_failed"))
			return "", e
		}
		if state.State == "running" {
			s.engineStartToastID = ""
			s.resolveProgressToast(toastID, l10n.TR("common.engine_ready"), "", nil)
		}
		return "", nil
	})
}

func (s *viewState) stopOrphanButton(c *ui.Context) {
	disabled := s.busy || s.running() != nil
	if s.destructiveDialog(c, destructiveOption{
		kind: destructiveStopOrphan, label: tr(c, "engine.orphan.stop"), confirmLabel: tr(c, "engine.orphan.stop_confirm"),
		prompt: tr(c, "engine.orphan.stop_prompt"), disabled: disabled,
	}) {
		s.work(func() (string, *core.ApiError) {
			state, e := s.service.StopOrphanEngine()
			return l10n.TR(pick(state.State == "stopped", "engine.orphan.stopped_cleared", "engine.orphan.stop_requested")), e
		})
	}
	collapseReveal(c, "engine-orphan-discard", orphanRecordRecoverable(s.engineState), tokens(c).Density.Tight, func() {
		if s.destructiveDialog(c, destructiveOption{
			kind: destructiveDiscardOrphan, label: tr(c, "engine.orphan.discard"), confirmLabel: tr(c, "engine.orphan.discard_confirm"),
			prompt: tr(c, "engine.orphan.discard_prompt"), disabled: disabled,
		}) {
			s.work(func() (string, *core.ApiError) {
				_, e := s.service.DiscardOrphanRecord()
				return l10n.TR("engine.orphan.discarded"), e
			})
		}
	})
}

func orphanRecordRecoverable(state core.EngineState) bool {
	if state.State != "orphaned" || state.Error == nil {
		return false
	}
	switch state.Error.Code {
	case "engine_owner_invalid", "service_identity_unreadable", "engine_owner_remove_failed":
		return true
	}
	return false
}
