package pages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const unkKey = "common.unknown"

var (
	fillMin0 = style.Of(style.Width(style.Fill), style.MinWidth(0))
	centerXY = style.Of(style.Align(style.Center), style.Justify(style.Center))
)

func (s *viewState) withNotify(fn func()) func()         { return func() { fn(); s.notify() } }
func (s *viewState) flagClick(dst *bool, v bool) func()  { return func() { *dst = v; s.notify() } }
func lockDo(mu *sync.Mutex, fn func())                   { mu.Lock(); defer mu.Unlock(); fn() }
func styleIf(cond bool, a ...style.Attr) style.Attr      { return pick(cond, style.Of(a...), style.Of()) }
func border1(c style.Color) style.Attr                   { return style.Of(style.BorderWidth(1), style.BorderColor(c)) }
func tipTrunc(e ui.Element, s string, z float32, b bool) { design.TooltipIfTruncated(e, s, s, z, b) }
func emitIf(ok bool, fn func()) {
	if ok {
		fn()
	}
}
func retainSlice[T any](in []T, ok func(T) bool) (out []T) {
	for _, v := range in {
		if ok(v) {
			out = append(out, v)
		}
	}
	return out
}
func hoverSelStyle(active bool) style.Attr {
	t := design.TokensOf()
	return pick(active, style.Background(t.Color.AccentSelection), style.Of(style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed))))
}
func svgGlyph(icon func() *ui.SVG, sz float32, fg style.Color) ui.Element {
	return design.Icon(icon).Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
}
func capTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return txtOf(s, design.TokensOf().Type.Caption, fg, a...)
}
func bodyTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return txtOf(s, design.TokensOf().Type.Body, fg, a...)
}
func shellTxt(s string, fg style.Color, a ...style.Attr) ui.Element {
	return txtOf(s, design.TokensOf().Type.ShellLabel, fg, a...)
}
func txtOf(s string, sz float32, fg style.Color, a ...style.Attr) ui.Element {
	return ui.Text(s).Style(append([]style.Attr{style.FontSize(sz), style.TextColor(fg)}, a...)...)
}
func siblingSlot(k string, fn func()) {
	ui.Box().Key(k).Style(style.NoShrink(true), siblingPositionTransition()).Children(fn)
}
func insetClipBox(fn func()) {
	design.ApplyMaterial(ui.Box().Style(fillMin0, style.Overflow(style.Clip)), design.MaterialInset).Children(fn)
}
func centeredSlot(w, h float32, fn func()) ui.Element {
	return ui.Box().Style(style.Width(w), style.Height(h), style.NoShrink(true), centerXY).Children(fn)
}
func gridCols(cols int, gap float32, a ...style.Attr) ui.Element {
	return ui.Box().Style(append([]style.Attr{style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(gap)}, a...)...)
}
func sunkenBar(gap float32, fn func()) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(gap), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(fn)
}
func watchDraftSig[T comparable](s *viewState, cur T, onChange func(T)) *ui.Signal[T] {
	sig := ui.NewSignal(cur)
	watchChanges(sig.Get, func(next, _ T) { onChange(next); s.notify() })
	return sig
}

// --- Device Hardware ---

type deviceObject map[string]any

func (v deviceObject) object(k string) deviceObject { m, _ := v[k].(map[string]any); return m }
func (v deviceObject) list(k string) []any          { s, _ := v[k].([]any); return s }
func (v deviceObject) flag(k string) bool           { b, _ := v[k].(bool); return b }
func (v deviceObject) value(k string) string        { return v.valueWithMissing(k, l10n.TR(unkKey)) }
func (v deviceObject) valueFor(k string) string     { return v.valueWithMissing(k, tr(unkKey)) }
func (v deviceObject) label(k string) string        { return deviceLabel(v.value(k)) }
func deviceItem(v any) deviceObject                 { m, _ := v.(map[string]any); return m }
func deviceBytes(v any) string                      { return deviceBytesWithMissing(v, l10n.TR(unkKey)) }
func deviceBytesFor(v any) string                   { return deviceBytesWithMissing(v, tr(unkKey)) }
func (v deviceObject) valueWithMissing(k, miss string) string {
	return pick(v[k] != nil, fmt.Sprint(v[k]), miss)
}
func deviceBytesWithMissing(value any, missing string) string {
	if n, ok := value.(json.Number); ok {
		if v, err := n.Int64(); err == nil {
			for i, u := range [4]string{"TiB", "GiB", "MiB", "KiB"} {
				if div := int64(1) << (40 - 10*i); v >= div {
					return fmt.Sprintf("%.2f %s", float64(v)/float64(div), u)
				}
			}
			return fmt.Sprintf("%d B", v)
		}
	}
	return missing
}
func deviceMeasurementFor(v deviceObject, key string, capacity bool) string {
	missing := tr(unkKey)
	val := pick(capacity, deviceBytesWithMissing(v[key], missing), v.valueWithMissing(key, missing))
	if val == missing && v.object("missing")[key] != nil {
		reason := strings.TrimSpace(v.object("missing").valueWithMissing(key, ""))
		return pick(reason == "shared_host_memory", deviceLabelFor(reason), val+" — "+deviceLabelFor(reason))
	}
	return val
}
func (s *viewState) refreshDevice() {
	s.workAsWithRefresh("refresh-device", refreshNone, func() (string, *core.ApiError) {
		apiErr := s.service.RefreshDevice()
		if apiErr == nil && s.service != nil {
			dev := s.service.Device()
			s.updateViewIfActive(func() { s.device = dev; s.syncLocalNodeDeviceSnapshot() })
		}
		return l10n.TR("device.action.refreshed"), apiErr
	})
}
func (s *viewState) deviceCollectionBlocked() bool { return s.busy || s.device.Refreshing }

type devSnapEntry struct {
	s deviceObject
	e error
}

var (
	devSnapMu    sync.Mutex
	devSnapCache = map[string]devSnapEntry{}
	devSnapOrder []string
)

func parseDeviceSnapshot(raw json.RawMessage) (deviceObject, error) {
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	key, cacheable := string(raw), len(raw) <= 512<<10
	if cacheable {
		devSnapMu.Lock()
		e, ok := devSnapCache[key]
		devSnapMu.Unlock()
		if ok {
			return e.s, e.e
		}
	}
	var snap deviceObject
	err := fmt.Errorf("invalid snapshot")
	if json.Valid(raw) {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		err = dec.Decode(&snap)
	}
	emitIf(cacheable, func() {
		lockDo(&devSnapMu, func() {
			if _, exists := devSnapCache[key]; !exists {
				if len(devSnapOrder) >= 32 {
					delete(devSnapCache, devSnapOrder[0])
					devSnapOrder = devSnapOrder[1:]
				}
				devSnapCache[key], devSnapOrder = devSnapEntry{snap, err}, append(devSnapOrder, key)
			}
		})
	})
	return snap, err
}

type hardwareSpecItem struct {
	label, value string
	icon         func()
}

func collectDeviceHardwareSpecs(hw deviceObject, pairForGrid bool) []hardwareSpecItem {
	t := design.TokensOf()
	brandIcon := func(hint string) func() {
		if svg, _ := resolveBrandHardwareIcon(hint); svg != nil {
			return func() { renderBrandHardwareIcon(hint, 14, remixicon.Cpu, t.Color.FgPrimary) }
		}
		return nil
	}
	m := func(k string, c bool) string { return deviceMeasurementFor(hw, k, c) }
	cpuModel := m("cpu_model", false)
	cpuSpec := hardwareSpecItem{tr("device.hardware.cpu"), trf("device.hardware.cpu_value", "model", cpuModel, "cores", m("logical_cpus", false)), brandIcon(pick(hw.flag("apple_silicon"), "apple "+cpuModel, cpuModel))}
	memSpec := hardwareSpecItem{tr("common.memory"), trf("device.hardware.memory_value", "total", m("memory_total_bytes", true), "available", m("memory_available_bytes", true)), nil}
	diskSpec := hardwareSpecItem{tr("device.hardware.disk_free"), m("disk_free_bytes", true), nil}
	gpu, devices, gpuSpecs := hw.object("gpu"), hw.object("gpu").list("devices"), []hardwareSpecItem(nil)
	for i, item := range devices {
		v := deviceItem(item)
		name, arch, drv := v.valueFor("name"), strings.TrimSpace(v.valueWithMissing("arch_family", "")), strings.TrimSpace(v.valueWithMissing("driver_version", ""))
		parts := appendNonEmpty([]string{name}, arch, pick(v["cores"] != nil, trf("common.gpu_cores", "cores", v.valueFor("cores")), ""), pick(v.flag("metal_supported"), tr("device.hardware.metal_supported"), ""), pick(drv != "", trf("device.hardware.driver_version", "version", drv), ""))
		hint := strings.Join(appendNonEmpty([]string{name}, arch, pick(v.flag("metal_supported"), "apple metal", "")), " ")
		lbl := pick(len(devices) > 1, fmt.Sprintf("GPU %d", i+1), "GPU")
		vram := pick(v["memory_total_bytes"] == nil && strings.TrimSpace(v.valueWithMissing("memory_kind", "")) == "shared_host", tr("device.label.shared_host_memory"), deviceMeasurementFor(v, "memory_total_bytes", true))
		gpuSpecs = append(gpuSpecs, hardwareSpecItem{lbl, joinParts(parts), brandIcon(hint)}, hardwareSpecItem{trf("device.hardware.gpu_vram", "label", lbl), vram, nil})
	}
	emitIf(len(devices) == 0, func() {
		gpuSpecs = append(gpuSpecs, hardwareSpecItem{"GPU", cmp.Or(emptyGPUReasonLabel(gpu), "—"), nil})
	})
	arch, archIcon := hw.valueFor("architecture"), (func())(nil)
	emitIf(hw.flag("apple_silicon"), func() {
		arch, archIcon = trf("device.hardware.architecture_apple_silicon", "arch", arch), func() { renderBrandHardwareIcon("apple", 14, remixicon.Cpu, t.Color.FgPrimary) }
	})
	archSpec := hardwareSpecItem{tr("device.hardware.architecture"), arch, archIcon}
	opt := func(ok bool, l, v string) []hardwareSpecItem {
		return pick[[]hardwareSpecItem](ok, []hardwareSpecItem{{l, v, nil}}, nil)
	}
	feats := hw.object("cpu_features")
	flags := appendNonEmpty(nil, pick(feats.flag("avx2"), "AVX2", ""), pick(feats.flag("avx512f") || feats.flag("avx512"), "AVX-512", ""))
	online, hasPower := hw["ac_online"].(bool)
	phys, instr, power := opt(hw["physical_cpus"] != nil, tr("device.hardware.physical_cores"), m("physical_cpus", false)), opt(len(flags) > 0, tr("device.hardware.instruction_set"), joinParts(flags)), opt(hasPower, tr("device.hardware.power"), tr(pick(online, "device.hardware.power_ac", "device.hardware.power_battery")))
	var out []hardwareSpecItem
	for _, g := range pick(pairForGrid, [][]hardwareSpecItem{{cpuSpec, memSpec}, gpuSpecs, {diskSpec, archSpec}, phys, instr, power}, [][]hardwareSpecItem{{cpuSpec}, phys, {memSpec}, gpuSpecs, instr, {diskSpec}, power, {archSpec}}) {
		out = append(out, g...)
	}
	return out
}
func deviceHardwareSpecGrid(hw deviceObject) {
	t, items := design.TokensOf(), collectDeviceHardwareSpecs(hw, true)
	if len(items) == 0 {
		return
	}
	host := ui.Box().Style(fillMin0)
	cols, lblSize := gridColumnsForWidth(containerWidth(host, 0), 220, t.Space.Rel.Group, 2), currentTheme().Rem(.86)
	host.Children(func() {
		gridCols(cols, t.Space.Rel.Group).Children(func() {
			for _, item := range items {
				aria := trf("device.row.aria_label", "label", item.label, "value", item.value)
				ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					tipTrunc(ui.Text(item.label).Style(style.FontSize(lblSize), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true)), item.label, lblSize, false)
					val := func(g style.Attr) {
						bodyTxt(item.value, t.Color.FgPrimary, style.FontWeight(500), style.FontFeatures("tnum"), style.MinWidth(0), g).Selectable().Label(aria)
					}
					if item.icon == nil {
						val(style.Of())
					} else {
						hRow(t.Space.Rel.Atomic, func() { centeredSlot(14, 14, item.icon); val(style.Grow(1)) }).Style(style.MinWidth(0))
					}
				})
			}
		})
	})
}
func emptyGPUReasonLabel(gpu deviceObject) string {
	reason := strings.TrimSpace(gpu.valueWithMissing("reason", ""))
	if reason == "nvidia_smi_not_found" {
		if amd := strings.TrimSpace(gpu.object("vendor_reasons").valueWithMissing("amd", "")); amd != "" && !strings.Contains(" no_amd_devices unsupported_platform drm_sysfs_unavailable ", " "+amd+" ") {
			return deviceLabelFor(amd)
		}
		return tr("device.label.unsupported_gpu")
	}
	return pick(reason != "", deviceLabelFor(reason), "")
}

var deviceLabelAliases = map[string]string{
	"metal": "common.accel.metal", "cuda": "common.accel.cuda", "hip": "common.accel.hip",
	"llama-cpp": "device.label.llama_cpp", "mlx-lm": "device.label.mlx_lm", "omlx": "device.label.omlx",
	"insufficient_disk_space": "device.label.insufficient_disk", "disk_usage_unavailable": "device.label.disk_space_unavailable", "unavailable": "common.unavailable",
}

func deviceLabelForLocale(locale, value string) string {
	if key, ok := deviceLabelAliases[value]; ok {
		return l10n.T(locale, key)
	}
	if msg, ok := l10nLookupPrefix(locale, "device.label.", value); ok {
		return msg
	}
	return value
}
func deviceLabel(v string) string    { return deviceLabelForLocale("", v) }
func deviceLabelFor(v string) string { return deviceLabelForLocale(design.ContextLocale(), v) }

// --- Settings State, Persistence & Preferences ---

var (
	languageOptions         = [][2]string{{core.LanguageSystem, "common.follow_system"}, {core.LanguageEn, "settings.language.en"}, {core.LanguageZhHans, "settings.language.zh_hans"}}
	notificationModeOptions = [][2]string{{core.NotificationModeAll, "settings.notifications.all"}, {core.NotificationModeErrors, "settings.notifications.errors_only"}, {core.NotificationModeMuted, "settings.notifications.muted"}}
	downloadSourceOptions   = []struct{ value, label string }{{core.DownloadSourceModelScope, "ModelScope"}, {core.DownloadSourceHuggingFace, "Hugging Face"}}
	strPrefFields           = map[string]func(*core.SettingsResponse) (*string, *string){
		"theme":     func(r *core.SettingsResponse) (*string, *string) { return &r.Settings.Theme, &r.Effective.Theme },
		"accent":    func(r *core.SettingsResponse) (*string, *string) { return &r.Settings.Accent, &r.Effective.Accent },
		"font_size": func(r *core.SettingsResponse) (*string, *string) { return &r.Settings.FontSize, &r.Effective.FontSize },
		"language":  func(r *core.SettingsResponse) (*string, *string) { return &r.Settings.Language, &r.Effective.Language },
		"download_source": func(r *core.SettingsResponse) (*string, *string) {
			return &r.Settings.DownloadSource, &r.Effective.DownloadSource
		},
		"notification_mode": func(r *core.SettingsResponse) (*string, *string) {
			return &r.Settings.NotificationMode, &r.Effective.NotificationMode
		},
	}
)

type settingPersistSpec[T any] struct {
	key                          string
	value, fallback              T
	flushOnCancel, clearSettings bool
	commit, apply                func(core.SettingsResponse)
	rollback                     func(lastSaved *core.SettingsResponse, fallback T)
}
type settingPersister[T any] struct {
	mu                    sync.Mutex
	wanted, baseVal       T
	wantedSeq             uint64
	workerRunning, saving bool
	workerDone            chan struct{}
	persistFn             func(map[string]json.RawMessage) (core.SettingsResponse, *core.ApiError)
}

func (p *settingPersister[T]) wait() {
	p.mu.Lock()
	done := p.workerDone
	p.mu.Unlock()
	emitIf(done != nil, func() { <-done })
}
func (p *settingPersister[T]) persist(s *viewState, spec settingPersistSpec[T]) {
	update := p.persistFn
	emitIf(update == nil && s.service != nil, func() { update = s.service.UpdateSettings })
	if update == nil {
		return
	}
	p.saving = true
	s.bumpSettingsEpoch()
	p.mu.Lock()
	p.wantedSeq++
	p.wanted = spec.value
	start := !p.workerRunning
	emitIf(start, func() { p.workerRunning, p.workerDone, p.baseVal = true, make(chan struct{}), spec.fallback })
	p.mu.Unlock()
	emitIf(start, func() { go p.runWorker(s, update, s.selected, spec) })
}
func (p *settingPersister[T]) runWorker(s *viewState, update func(map[string]json.RawMessage) (core.SettingsResponse, *core.ApiError), originPage string, spec settingPersistSpec[T]) {
	var lastSaved *core.SettingsResponse
	for {
		p.mu.Lock()
		val, seq, fallback := p.wanted, p.wantedSeq, p.baseVal
		var done chan struct{}
		emitIf(!spec.flushOnCancel && s.ctx != nil && s.ctx.Err() != nil, func() { done, p.workerRunning, p.workerDone = p.workerDone, false, nil })
		p.mu.Unlock()
		if done != nil {
			close(done)
			return
		}
		raw, _ := json.Marshal(val)
		resp, apiErr := update(map[string]json.RawMessage{spec.key: raw})
		emitIf(apiErr == nil, func() { v := resp; lastSaved = &v })
		p.mu.Lock()
		emitIf(seq == p.wantedSeq, func() { done, p.workerRunning, p.workerDone = p.workerDone, false, nil })
		p.mu.Unlock()
		if done == nil {
			continue
		}
		emitIf(!spec.flushOnCancel || s.ctx == nil || s.ctx.Err() == nil, func() {
			s.runOnUI(func() {
				emitIf(lastSaved != nil && spec.commit != nil, func() { spec.commit(*lastSaved); s.bumpSettingsEpoch() })
				p.mu.Lock()
				curSeq := p.wantedSeq
				p.mu.Unlock()
				if seq != curSeq {
					return
				}
				p.saving = false
				if apiErr != nil {
					emitIf(spec.rollback != nil, func() { spec.rollback(lastSaved, fallback) })
					s.failure, s.failurePage = apiErr, originPage
					return
				}
				emitIf(spec.apply != nil, func() { spec.apply(resp) })
				emitIf(spec.clearSettings && s.failurePage == "settings", func() { s.failure, s.failurePage = nil, "" })
			})
		})
		close(done)
		return
	}
}
func loadStrPref(p *settingPersister[string], eff, cfg string, norm func(string) string, apply func(string)) {
	emitIf(!p.saving, func() { apply(effectiveSettingValue(eff, cfg, norm)) })
}
func (s *viewState) saveStrPref(p *settingPersister[string], key, raw, cur string, flush bool, norm func(string) string, apply func(string)) bool {
	next := norm(raw)
	if next == norm(cur) {
		return false
	}
	f := strPrefFields[key]
	read := func(r core.SettingsResponse) string { c, e := f(&r); return effectiveSettingValue(*e, *c, norm) }
	apply(next)
	p.persist(s, settingPersistSpec[string]{
		key: key, value: next, flushOnCancel: flush, clearSettings: true,
		commit:   func(sv core.SettingsResponse) { sc, se := f(&s.settings); vc, _ := f(&sv); *sc, *se = *vc, read(sv) },
		apply:    func(r core.SettingsResponse) { apply(read(r)) },
		rollback: func(*core.SettingsResponse, string) { apply(read(s.settings)) },
	})
	return true
}
func (s *viewState) saveBoolPref(p *settingPersister[bool], key string, next bool, commit, apply func(core.SettingsResponse), rollback func()) {
	p.persist(s, settingPersistSpec[bool]{key: key, value: next, flushOnCancel: true, clearSettings: true, commit: commit, apply: apply, rollback: func(*core.SettingsResponse, bool) { rollback() }})
}
func effectiveSettingValue(eff, cfg string, norm func(string) string) string {
	return norm(pick(strings.TrimSpace(eff) != "", eff, cfg))
}
func setActiveFontSize(size string) { design.SetDefaultFontSize(size) }
func bindSettingDraft[T comparable](cur T, onChange func(T)) *T {
	d := new(T)
	*d = cur
	bindSignal(d, true, onChange)
	return d
}

type settingsViewState struct {
	settings                                                                                     core.SettingsResponse
	settingsLoaded, keepServicesOnQuit, cleanArtifactsConfirm, settingsLeaveConfirm, useHFMirror bool
	minimizeToTray, appliedMinimizeToTray, trayUnavailable                                       bool
	envConfigOpen, sidebarEnvOpen, updateDialogOpen, updateRPCBusy                               bool
	settingsTab                                                                                  int
	cleanArtifactsSeq                                                                            atomic.Uint64
	settingsEpochMu                                                                              sync.Mutex
	settingsEpoch                                                                                uint64
	workspace, tokenEnv, downloadProxy, downloadSource                                           string
	themeMode, appliedThemeMode, accentMode, fontSizeMode, languageMode, appliedLanguageMode     string
	reasoningMode, notificationMode                                                              string
	downloadSourcePersist, themePersist, accentPersist, fontSizePersist, languagePersist         settingPersister[string]
	reasoningModePersist, notificationModePersist                                                settingPersister[string]
	hfMirrorPersist, minimizeToTrayPersist, keepServicesPersist                                  settingPersister[bool]
	hfMirrorProbe                                                                                hfMirrorProbeState
	buildInfo                                                                                    func() core.BuildInfo
	cleanWorkspaceArtifactsFn                                                                    func() (core.WorkspaceCleanupResult, *core.ApiError)
	applyNativeTheme, applyNativeLocale                                                          func(string)
	applyMinimizeToTray                                                                          func(bool) error
	minimizeToTrayNow                                                                            func() error
	restoreFromTray, updateStartFn                                                               func()
	updateState                                                                                  core.UpdateState
	envState                                                                                     core.EnvironmentState
	updateCheckFn                                                                                func(context.Context) (core.UpdateState, error)
	updateCancelFn                                                                               func() core.UpdateState
	updateApplyFn                                                                                func(context.Context, bool) (core.UpdateState, error)
}

func (s *viewState) bumpSettingsEpoch() { lockDo(&s.settingsEpochMu, func() { s.settingsEpoch++ }) }
func (s *viewState) settingsSequence() uint64 {
	s.settingsEpochMu.Lock()
	defer s.settingsEpochMu.Unlock()
	return s.settingsEpoch
}
func (s *viewState) runOnUI(fn func()) { s.updateView(fn) }
func (s *viewState) applySettingsPatch(key string, patch map[string]json.RawMessage, msg string) {
	submitted := s.settingsDraft()
	s.workAs(key, func() (string, *core.ApiError) { return s.persistSettings(patch, submitted, msg) })
}
func syncNativeSetting(mode string, applied *string, hook, fallback func(string), hasWin bool) {
	fn := pick(hook != nil, hook, pick(hasWin, fallback, (func(string))(nil)))
	emitIf(*applied != mode && fn != nil, func() { *applied = mode; fn(mode) })
}
func segSettingRow(title, desc, label, selected string, pairs [][2]string, reserveDesc bool, onChange func(string)) {
	t, opts := design.TokensOf(), make([]design.NativeSelectOption[string], len(pairs))
	for i, p := range pairs {
		opts[i] = design.NativeSelectOption[string]{Label: tr(p[1]), Value: p[0]}
	}
	hWrap(t.Space.Rel.Section, func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(title).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			if reserveDesc {
				ui.Box().Style(fillMin0, style.MinHeight(captionLineHeight())).Children(func() {
					emitIf(desc != "", func() {
						tipTrunc(capTxt(desc, t.Color.FgSecondary, style.MinWidth(0), style.SingleLine(true)), desc, t.Type.Caption, false)
					})
				})
			} else if desc != "" {
				balancedText(desc).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			}
		})
		segmentedControl(label, bindSettingDraft(selected, onChange), opts)
	}).Style(style.MinWidth(0))
}
func (s *viewState) applyThemeVal(v string) {
	s.themeMode = v
	syncNativeSetting(normalizeThemeMode(v), &s.appliedThemeMode, s.applyNativeTheme, syncNativeTheme, s.win != nil)
}
func (s *viewState) applyAccentVal(v string)   { s.accentMode = v; design.SetDefaultAccent(v) }
func (s *viewState) applyFontSizeVal(v string) { s.fontSizeMode = v; setActiveFontSize(v) }
func (s *viewState) applyLangVal(v string) {
	s.languageMode = v
	syncNativeSetting(core.NormalizeLanguage(v), &s.appliedLanguageMode, s.applyNativeLocale, syncNativeLocale, s.win != nil)
}
func (s *viewState) applyNotifVal(v string) { s.notificationMode = v; s.syncWindowTitle() }
func (s *viewState) themeFor() *ui.Theme {
	design.SetWindowAccent(s.accentMode)
	design.SetWindowFontSize(s.fontSizeMode)
	design.SetDefaultAccent(s.accentMode)
	setActiveFontSize(s.fontSizeMode)
	syncNativeSetting(normalizeThemeMode(s.themeMode), &s.appliedThemeMode, s.applyNativeTheme, syncNativeTheme, s.win != nil)
	return resolveStudioTheme(s.themeMode)
}
func (s *viewState) loadThemeSettings(v core.SettingsResponse) {
	loadStrPref(&s.accentPersist, v.Effective.Accent, v.Settings.Accent, core.NormalizeAccent, s.applyAccentVal)
	loadStrPref(&s.fontSizePersist, v.Effective.FontSize, v.Settings.FontSize, core.NormalizeFontSize, s.applyFontSizeVal)
	loadStrPref(&s.themePersist, v.Effective.Theme, v.Settings.Theme, normalizeThemeMode, s.applyThemeVal)
}
func (s *viewState) loadLanguageSettings(v core.SettingsResponse) {
	loadStrPref(&s.languagePersist, v.Effective.Language, v.Settings.Language, core.NormalizeLanguage, s.applyLangVal)
}
func (s *viewState) loadDownloadSourceSettings(v core.SettingsResponse) {
	loadStrPref(&s.downloadSourcePersist, v.Effective.DownloadSource, v.Settings.DownloadSource, core.NormalizeDownloadSource, s.syncDefaultDownloadSource)
}
func (s *viewState) effectiveDownloadSource() string {
	return pick(strings.TrimSpace(s.downloadSource) != "", core.NormalizeDownloadSource(s.downloadSource), effectiveSettingValue(s.settings.Effective.DownloadSource, s.settings.Settings.DownloadSource, core.NormalizeDownloadSource))
}
func (s *viewState) syncDefaultDownloadSource(src string) {
	s.downloadSource = src
	emitIf(s.downloadsUI != nil && !s.downloadsUI.sourceCustomized, func() { s.downloadsUI.applyDefaultModelSource(src) })
}
func (s *viewState) languageSettingRow() {
	sel := core.NormalizeLanguage(s.languageMode)
	segSettingRow(tr("settings.language.heading"), pick(sel == core.LanguageSystem, trf("settings.language.current", "language", l10n.ResolvedLanguageName(design.ContextLocale())), ""),
		tr("settings.language.label"), sel, languageOptions, true, func(m string) {
			s.saveStrPref(&s.languagePersist, "language", m, s.languageMode, false, core.NormalizeLanguage, s.applyLangVal)
		})
}
func (s *viewState) downloadSourceSettingRow() {
	opts := make([]design.NativeSelectOption[string], len(downloadSourceOptions))
	for i, o := range downloadSourceOptions {
		opts[i] = design.NativeSelectOption[string]{Label: o.label, Value: o.value}
	}
	draft := bindSettingDraft(s.effectiveDownloadSource(), func(src string) {
		emitIf(s.saveStrPref(&s.downloadSourcePersist, "download_source", src, s.effectiveDownloadSource(), false, core.NormalizeDownloadSource, s.syncDefaultDownloadSource) && s.downloadsUI != nil, func() { s.downloadsUI.applyDefaultModelSource(s.downloadSource) })
	})
	cardSettingRow(tr("settings.download_source.heading"), tr("settings.download_source.description"), func() { segmentedControl(tr("settings.download_source.label"), draft, opts) })
}
func (s *viewState) changeNotificationMode(mode string) {
	emitIf(s.saveStrPref(&s.notificationModePersist, "notification_mode", mode, s.notificationMode, true, core.NormalizeNotificationMode, s.applyNotifVal) && core.NormalizeNotificationMode(mode) == core.NotificationModeMuted, func() { s.notifications().hideScreenItems() })
}
func (s *viewState) waitNotificationModePersist() { s.notificationModePersist.wait() }

// --- Appearance ---

var appearanceOptions = [3]struct {
	value, labelKey string
	icon            func() *ui.SVG
}{{core.ThemeSystem, "common.follow_system", remixicon.Monitor}, {core.ThemeLight, "common.theme.light", remixicon.Sun}, {core.ThemeDark, "common.theme.dark", remixicon.Moon}}

func (s *viewState) appearanceSettingRows() {
	t, selected, idx := design.TokensOf(), normalizeThemeMode(s.themeMode), 0
	for i, o := range appearanceOptions {
		emitIf(o.value == selected, func() { idx = i })
	}
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			bodyTxt(tr("common.appearance"), t.Color.FgPrimary, style.FontWeight(600), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			emitIf(selected == core.ThemeSystem, func() {
				secondaryCaption(tr(pick(currentTheme().Dark, "settings.appearance.current_dark", "settings.appearance.current_light"))).Style(style.SingleLine(true))
			})
		})
		seg := ui.SegmentedBase(watchDraftSig(s, idx, func(next int) {
			emitIf(next >= 0 && next < len(appearanceOptions), func() {
				s.saveStrPref(&s.themePersist, "theme", appearanceOptions[next].value, s.themeMode, false, normalizeThemeMode, s.applyThemeVal)
			})
		}))
		estTileW := max(float32(80), (containerWidth(seg.Group, 0)-t.Space.Rel.Group*2)/3)
		seg.Group.Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Align(style.Stretch)).Label(tr("settings.appearance.mode_label")).Children(func() {
			for i, opt := range appearanceOptions {
				active, optLabel, item := i == idx, tr(opt.labelKey), seg.Segment()
				item.Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Padding(t.Space.Inset.NestedY), style.Radius(t.Radius.Floating),
					style.Background(pick(active, pick(currentTheme().Dark, t.Color.Elevated, t.Color.Surface), t.Color.Sunken)),
					styleIf(!active, border1(pick(currentPreferences().HighContrast, t.Color.BorderDefault, t.Color.BorderSubtle)), style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)))).Label(optLabel)
				emitIf(active, func() {
					applyAccentBorderOverlay(item, t.Color.Accent, t.Radius.Floating)
					design.ApplyShadow(item, t.Elevation.XS)
				})
				innerW, labelEl := containerWidth(item, estTileW)-t.Space.Rel.Tight*2, ui.Element{}
				item.Children(func() {
					vStack(t.Space.Rel.Tight, func() {
						accent := design.AccentFor()
						ui.Box().Style(style.Width(style.Fill), style.Height(72), style.Radius(6)).Draw(func(p *ui.Painter, r ui.Rect) { drawThemePreview(p, r, opt.value, accent, t.Color.BorderDefault) })
						hRow(t.Space.Rel.Tight, func() {
							fg := pick(active, t.Color.FgPrimary, t.Color.FgSecondary)
							emitIf(!(innerW > 0 && innerW < 115), func() { svgGlyph(opt.icon, 14, fg) })
							labelEl = ui.Text(optLabel).Style(style.Grow(1), style.MinWidth(0), style.Shrink(1), style.SingleLine(true), style.TextColor(fg), styleIf(active, style.FontWeight(style.Bold)))
							if active {
								centeredSlot(16, 16, func() { svgGlyph(remixicon.Check, 10, t.Color.FgOnAccent) }).Style(style.Radius(t.Radius.Full), style.Background(t.Color.Accent))
							} else {
								ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Radius(t.Radius.Full), style.BorderWidth(1.5), style.BorderColor(t.Color.BorderStrong))
							}
						}).Style(style.MinWidth(0))
					}).Style(style.MinWidth(0))
				})
				tooltipOnParentIfTruncated(item, labelEl, optLabel, t.Type.Body, pick(active, 700, 400))
			}
		})
		cardDivider()
		selAccent, dark := core.NormalizeAccent(s.accentMode), currentTheme().Dark
		rim := t.Color.FgPrimary.Alpha(pick(dark, float32(.20), float32(.12)))
		hWrap(t.Space.Rel.Tight, func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				bodyTxt(tr("settings.appearance.accent_label"), t.Color.FgPrimary)
				secondaryCaption(tr(design.AccentSpecFor(selAccent).LabelKey))
			})
			chosenSig := watchDraftSig(s, selAccent, func(next string) {
				emitIf(next != "", func() {
					s.saveStrPref(&s.accentPersist, "accent", next, s.accentMode, false, core.NormalizeAccent, s.applyAccentVal)
				})
			})
			design.TooltipGroup(ui.Box(), func() {
				ui.RadioGroup(func() {
					for _, cand := range design.AllAccentSpecs() {
						active, swatch, label := cand.ID == selAccent, pick(dark, cand.Dark.Accent, cand.Light.Accent), tr(cand.LabelKey)
						ring := ui.RadioBase(chosenSig, cand.ID).Key("accent-"+cand.ID).Style(style.Width(30), style.Height(30), style.Radius(t.Radius.Full), centerXY, style.BorderWidth(2),
							pick(active, style.Of(style.BorderColor(swatch), style.Background(t.Color.Surface)), style.Of(style.BorderColor(style.Transparent), style.Hover(style.BorderColor(t.Color.BorderStrong))))).Label(label)
						ring.Children(func() {
							ui.Box().Style(style.Width(22), style.Height(22), style.Radius(t.Radius.Full), style.Background(swatch), border1(rim))
						})
						design.Tooltip(ring, label)
					}
				}).Style(style.Direction(style.Horizontal), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Label(tr("settings.appearance.accent_label"))
			})
		}).Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
		cardDivider()
		fieldLabel, specs := tr("settings.appearance.font_size_label"), design.AllFontSizeSpecs()
		fontOpts := make([]design.NativeSelectOption[string], len(specs))
		for i, sp := range specs {
			fontOpts[i] = design.NativeSelectOption[string]{Value: sp.ID, Label: tr(sp.LabelKey)}
		}
		chosenFont := bindSettingDraft(core.NormalizeFontSize(s.fontSizeMode), func(size string) {
			emitIf(s.saveStrPref(&s.fontSizePersist, "font_size", size, s.fontSizeMode, false, core.NormalizeFontSize, s.applyFontSizeVal) && s.win != nil, func() { s.win.Update(s.notify) })
		})
		hWrap(t.Space.Rel.Tight, func() {
			tipTrunc(bodyTxt(fieldLabel, t.Color.FgPrimary, style.Grow(1), style.MinWidth(120), style.SingleLine(true)), fieldLabel, t.Type.Body, false)
			segmentedControl(fieldLabel, chosenFont, fontOpts)
		}).Style(style.MinWidth(0), style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
	}).Style(style.MinWidth(0))
}
func drawThemePreview(p *ui.Painter, r ui.Rect, mode, accent string, frameBorder style.Color) {
	if r.W <= 2 || r.H <= 2 {
		return
	}
	inner, lightPal, darkPal := ui.Rect{X: r.X + 1, Y: r.Y + 1, W: r.W - 2, H: r.H - 2}, design.PaletteForAccent(accent, false), design.PaletteForAccent(accent, true)
	drawMock := func(pal design.PaletteColors) {
		type rp struct {
			x, y, w, h, rad float32
			c               style.Color
			b               bool
		}
		sideW := max(28, r.W*0.24)
		p.Fill(r, pal.Background, 0)
		items := []rp{
			{r.X, r.Y, sideW, r.H, 0, pal.Sunken, false}, {r.X + sideW, r.Y, 1, r.H, 0, pal.Border, false},
			{r.X + 7, r.Y + 7, 3.5, 3.5, 1.75, pal.BorderStrong, false}, {r.X + 13, r.Y + 7, 3.5, 3.5, 1.75, pal.BorderStrong, false}, {r.X + 19, r.Y + 7, 3.5, 3.5, 1.75, pal.BorderStrong, false},
			{r.X + 6, r.Y + 17, sideW - 12, 8, 3, pal.Accent, false}, {r.X + 6, r.Y + 30, (sideW - 14) * 0.85, 4, 2, pal.BorderStrong, false}, {r.X + 6, r.Y + 38, (sideW - 14) * 0.70, 4, 2, pal.BorderStrong, false},
		}
		if cx, cw := r.X+sideW+9, r.W-sideW-17; cw > 16 {
			items = append(items,
				rp{cx, r.Y + 7, min(44, cw*0.32), 4.5, 2, pal.Text.Alpha(.82), false}, rp{cx, r.Y + 16, cw, 24, 5, pal.Surface, true},
				rp{cx + 7, r.Y + 22, cw * 0.42, 4, 2, pal.Text.Alpha(.75), false}, rp{cx + 7, r.Y + 30, cw * 0.56, 3, 1.5, pal.Muted.Alpha(.55), false}, rp{cx + cw - 24, r.Y + 23, 17, 10, 4, pal.Accent, false})
			if kpiY, kpiH, kpiW := r.Y+45, r.H-53, (cw-6)/2; kpiH >= 12 && kpiW > 10 {
				for i, dot := range [2]style.Color{pal.Info, pal.Success} {
					kx := cx + float32(i)*(kpiW+6)
					items = append(items, rp{kx, kpiY, kpiW, kpiH, 4, pal.Surface, true}, rp{kx + 6, kpiY + 5, 4, 4, 2, dot, false},
						rp{kx + 13, kpiY + 5.5, max(8, kpiW*0.38), 3, 1.5, pal.Muted.Alpha(.55), false}, rp{kx + 6, kpiY + 12, max(12, kpiW*0.52), 4, 2, pal.Text.Alpha(.75), false})
				}
			}
		}
		for _, it := range items {
			rc := ui.Rect{X: it.x, Y: it.y, W: it.w, H: it.h}
			p.Fill(rc, it.c, it.rad)
			emitIf(it.b, func() { p.Border(rc, pal.Border, 1, it.rad) })
		}
	}
	if m := normalizeThemeMode(mode); m == core.ThemeLight || m == core.ThemeDark {
		pal := pick(m == core.ThemeLight, lightPal, darkPal)
		p.Clip(inner, 5, func() { drawMock(pal) })
		frameBorder = pal.Border
	} else {
		mid := r.W / 2
		p.Clip(inner, 5, func() {
			p.Clip(ui.Rect{X: inner.X, Y: inner.Y, W: mid - 1, H: inner.H}, 0, func() { drawMock(lightPal) })
			p.Clip(ui.Rect{X: r.X + mid, Y: inner.Y, W: r.W - mid - 1, H: inner.H}, 0, func() { drawMock(darkPal) })
			p.Fill(ui.Rect{X: r.X + mid - 0.5, Y: inner.Y, W: 1, H: inner.H}, frameBorder, 0)
		})
	}
	p.Border(r, frameBorder, 1, 6)
}

// --- CLI Link ---

type cliLinkUIState struct {
	loaded, loading, busy bool
	status                core.CLILinkStatus
}

func (s *viewState) refreshCLILinkAsync() {
	if s.service == nil || s.cliLink.loading || s.cliLink.busy {
		return
	}
	s.cliLink.loading = true
	svc := s.service
	go func() {
		st := svc.CLILinkStatus()
		s.updateViewIfActive(func() { s.cliLink.status, s.cliLink.loaded, s.cliLink.loading = st, true, false })
	}()
}
func cliLinkConflictPath(st core.CLILinkStatus) string {
	if len(st.Conflicts) > 0 && strings.TrimSpace(st.Conflicts[0].Path) != "" {
		return st.Conflicts[0].Path
	}
	return cmp.Or(strings.TrimSpace(st.ActivePath), strings.TrimSpace(st.LinkPath))
}
func cliLinkDisplayDir(p string) string {
	return pick(strings.TrimSpace(p) != "", filepath.Dir(strings.TrimSpace(p)), "~/.local/bin")
}
func cliLinkDisplayProfileFile(st core.CLILinkStatus) string {
	target := strings.TrimSpace(st.PathConfigFile)
	if target == "" {
		return ""
	}
	clean, homes := filepath.Clean(target), []string(nil)
	if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
		homes = append(homes, filepath.Clean(h))
	}
	if link := strings.TrimSpace(st.LinkPath); link != "" {
		if b := filepath.Dir(filepath.Clean(link)); filepath.Base(b) == "bin" && filepath.Base(filepath.Dir(b)) == ".local" {
			if lh := filepath.Dir(filepath.Dir(b)); lh != "" && lh != filepath.Dir(b) {
				homes = append(homes, lh)
			}
		}
	}
	for _, h := range homes {
		if clean == h {
			return "~"
		}
		if rest, ok := strings.CutPrefix(clean, h+string(filepath.Separator)); ok {
			return "~/" + filepath.ToSlash(rest)
		}
	}
	return target
}
func (s *viewState) runCLILinkAction(action func(*core.Service) (core.CLILinkStatus, *core.ApiError)) {
	if s.service == nil || s.cliLink.busy {
		return
	}
	loc, svc := design.ContextLocale(), s.service
	s.cliLink.busy = true
	go func() {
		st, apiErr := action(svc)
		s.updateViewIfActive(func() {
			s.cliLink.busy, s.cliLink.status, s.cliLink.loaded = false, st, true
			if apiErr != nil {
				s.enqueueErrorToast(l10n.Tf(loc, "settings.cli.toast.install_failed", "error", cmp.Or(stringDetail(apiErr.Details, "detail"), apiErr.Error())))
			} else if st.State == core.CLILinkLinked {
				f := cliLinkDisplayProfileFile(st)
				s.enqueueStatusToast(pick(f != "", l10n.Tf(loc, "settings.cli.toast.linked_profile_updated", "file", f), l10n.T(loc, "settings.cli.toast.linked")))
			} else if st.State == core.CLILinkLinkedNotInPATH {
				s.enqueueStatusToast(l10n.Tf(loc, "settings.cli.toast.linked_not_in_path", "dir", cliLinkDisplayDir(st.LinkPath)))
			} else if st.State == core.CLILinkConflict {
				s.enqueueErrorToast(l10n.Tf(loc, "settings.cli.toast.conflict_remains", "path", cliLinkConflictPath(st)))
			} else {
				s.enqueueErrorToast(l10n.Tf(loc, "settings.cli.toast.install_failed", "error", string(st.State)))
			}
		})
	}()
}

var cliLinkBadges = map[core.CLILinkState]struct {
	key  string
	kind design.StateKind
}{
	core.CLILinkLinked:          {"settings.cli.badge.linked", design.StateSuccess},
	core.CLILinkLinkedNotInPATH: {"settings.cli.badge.path_needed", design.StateWarning},
	core.CLILinkNotInstalled:    {"settings.cli.badge.not_linked", design.StateNeutral},
	core.CLILinkStaleLink:       {"settings.cli.badge.stale", design.StateWarning},
	core.CLILinkConflict:        {"settings.cli.badge.conflict", design.StateWarning},
}

func (s *viewState) cliSettingRow() {
	t, st, loading := design.TokensOf(), core.CLILinkStatus{State: core.CLILinkNotBundled}, false
	if s.service != nil {
		if !s.cliLink.loaded && s.win == nil {
			s.cliLink.status, s.cliLink.loaded = s.service.CLILinkStatus(), true
		} else if !s.cliLink.loaded {
			emitIf(!s.cliLink.loading, s.refreshCLILinkAsync)
			loading = true
		}
		st = s.cliLink.status
	}
	ver := strings.TrimSpace(core.Version)
	isDev := ver == "" || strings.EqualFold(ver, "dev") || (s.service != nil && s.service.BoundPaths() != nil)
	bMeta, desc, descState := cliLinkBadges[st.State], tr("settings.cli.status.checking"), design.StateNeutral
	if !loading {
		descState = pick(bMeta.kind == design.StateWarning, design.StateWarning, design.StateNeutral)
		switch st.State {
		case core.CLILinkLinked:
			desc = trf("settings.cli.status.linked", "path", cmp.Or(st.ActivePath, st.LinkPath, st.BundledPath))
		case core.CLILinkLinkedNotInPATH:
			path := cmp.Or(st.LinkPath, st.BundledPath)
			desc = trf("settings.cli.status.linked_not_in_path", "path", path, "dir", cliLinkDisplayDir(path))
		case core.CLILinkNotInstalled, core.CLILinkStaleLink:
			desc = tr(pick(st.State == core.CLILinkStaleLink, "settings.cli.status.stale", "settings.cli.status.not_installed"))
		case core.CLILinkConflict:
			path, v := cliLinkConflictPath(st), strings.TrimPrefix(strings.TrimSpace(st.ActiveVersion), "v")
			desc = pick(v != "", trf("settings.cli.status.conflict_version", "path", path, "version", v), trf("settings.cli.status.conflict", "path", path))
		default:
			desc, descState = tr(pick(isDev, "settings.cli.status.not_bundled", "settings.cli.status.missing_release")), pick(isDev, design.StateNeutral, design.StateWarning)
		}
	}
	hWrap(t.Space.Rel.Section, func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			hWrap(t.Space.Rel.Tight, func() {
				balancedText(tr("settings.cli.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
				emitIf(!loading && bMeta.key != "", func() { smBadge(tr(bMeta.key), bMeta.kind, badgeSoft) })
			})
			emitIf(desc != "", func() {
				prettyText(desc).Style(style.FontSize(t.Type.Caption), style.TextColor(pick(descState != design.StateNeutral, t.State.ForKind(descState), t.Color.FgSecondary)))
			})
		})
		emitIf(s.service != nil && !loading && st.State != core.CLILinkNotBundled, func() {
			ui.Row().Key("settings-cli-actions").Style(style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				act := func(key string, fn func(*core.Service) (core.CLILinkStatus, *core.ApiError)) {
					primaryActionButton(tr(key), s.cliLink.busy).Disabled(s.cliLink.busy).OnClick(s.withNotify(func() { s.runCLILinkAction(fn) }))
				}
				switch st.State {
				case core.CLILinkNotInstalled, core.CLILinkStaleLink:
					act("settings.cli.action.install", (*core.Service).InstallCLILink)
				case core.CLILinkConflict:
					emitIf(len(st.Conflicts) > 0 && st.Conflicts[0].CanTakeover, func() { act("settings.cli.action.takeover", (*core.Service).TakeoverStandaloneCLI) })
				case core.CLILinkLinkedNotInPATH:
					emitIf(st.CanAutoConfigurePATH, func() { act("settings.cli.action.configure_path", (*core.Service).InstallCLILink) })
					emitIf(strings.TrimSpace(st.PathExportHint) != "", func() {
						inlineButton(design.ButtonOutline, tr("settings.cli.action.copy_path")).OnClick(func() {
							s.copyToClipboardKeys(st.PathExportHint, "settings.cli.toast.path_copied", "settings.cli.toast.path_copy_failed")
						})
					})
				}
				refreshIconButton(tr("settings.cli.action.refresh"), s.cliLink.loading).Disabled(s.cliLink.loading || s.cliLink.busy).OnClick(s.withNotify(s.refreshCLILinkAsync))
			})
		})
	}).Key("settings-cli-row")
}

// --- Desktop, Tray, Proxy, Cleanup & About ---

func (s *viewState) syncMinimizeToTrayIfNeeded() error {
	if s.appliedMinimizeToTray == s.minimizeToTray {
		return nil
	}
	if s.applyMinimizeToTray != nil {
		if err := s.applyMinimizeToTray(s.minimizeToTray); err != nil {
			s.minimizeToTray, s.trayUnavailable = s.appliedMinimizeToTray, true
			return err
		}
		s.trayUnavailable = false
	}
	s.appliedMinimizeToTray = s.minimizeToTray
	return nil
}
func (s *viewState) loadTraySettings(v core.SettingsResponse) {
	loadStrPref(&s.notificationModePersist, v.Effective.NotificationMode, v.Settings.NotificationMode, core.NormalizeNotificationMode, s.applyNotifVal)
	emitIf(!s.keepServicesPersist.saving, func() {
		s.keepServicesOnQuit = pick(v.Settings.KeepServicesOnQuit == nil, v.Effective.KeepServicesOnQuit, core.EffectiveKeepServicesOnQuitValue(v.Settings))
	})
	emitIf(!s.minimizeToTrayPersist.saving, func() {
		s.minimizeToTray = v.Settings.MinimizeToTray && !s.trayUnavailable
		emitIf(!s.trayUnavailable, func() { _ = s.syncMinimizeToTrayIfNeeded() })
	})
}
func (s *viewState) traySettingRows() {
	setTray := func(v bool) { s.minimizeToTray = v; _ = s.syncMinimizeToTrayIfNeeded() }
	enabled := bindSettingDraft(s.minimizeToTray, func(next bool) {
		if s.trayUnavailable || next == s.minimizeToTray {
			return
		}
		if s.applyMinimizeToTray != nil {
			if err := s.applyMinimizeToTray(next); err != nil {
				s.trayUnavailable, s.failure, s.failurePage = true, &core.ApiError{Code: "tray_unavailable", Message: l10n.TR("settings.tray.unavailable")}, s.selected
				return
			}
			s.trayUnavailable = false
		}
		s.minimizeToTray, s.appliedMinimizeToTray = next, next
		s.saveBoolPref(&s.minimizeToTrayPersist, "minimize_to_tray", next,
			func(sv core.SettingsResponse) {
				s.settings.Settings.MinimizeToTray, s.settings.Effective.MinimizeToTray = sv.Settings.MinimizeToTray, sv.Settings.MinimizeToTray
			},
			func(r core.SettingsResponse) { setTray(r.Settings.MinimizeToTray) }, func() { setTray(s.settings.Settings.MinimizeToTray) })
	})
	labeledSwitchRowDisabledKeyed("settings-minimize-to-tray", tr("settings.tray.minimize_label"), tr("settings.tray.minimize_desc"), tr("settings.tray.switch_label"), pick(s.trayUnavailable, tr("settings.tray.unavailable"), ""), enabled, s.trayUnavailable)
	cardDivider()
	keep := bindSettingDraft(s.keepServicesOnQuit, func(next bool) {
		emitIf(next != s.keepServicesOnQuit, func() {
			s.keepServicesOnQuit = next
			s.saveBoolPref(&s.keepServicesPersist, "keep_services_on_quit", next,
				func(sv core.SettingsResponse) {
					s.settings.Settings.KeepServicesOnQuit, s.settings.Effective.KeepServicesOnQuit = sv.Settings.KeepServicesOnQuit, sv.Effective.KeepServicesOnQuit
				},
				func(r core.SettingsResponse) { s.keepServicesOnQuit = r.Effective.KeepServicesOnQuit }, func() { s.keepServicesOnQuit = s.settings.Effective.KeepServicesOnQuit })
		})
	})
	labeledSwitchRowKeyed("settings-keep-services-on-quit", tr("settings.keep_services.label"), tr("settings.keep_services.desc"), tr("settings.keep_services.switch_label"), keep)
	cardDivider()
	segSettingRow(tr("settings.notifications.heading"), tr("settings.notifications.desc"), tr("settings.notifications.label"), core.NormalizeNotificationMode(s.notificationMode), notificationModeOptions, false, s.changeNotificationMode)
}
func (s *viewState) waitMinimizeToTrayPersist() { s.minimizeToTrayPersist.wait() }
func (s *viewState) waitKeepServicesPersist()   { s.keepServicesPersist.wait() }
func (s *viewState) loadProxySettings(v core.SettingsResponse) {
	s.downloadProxy = strings.TrimSpace(emptyText(v.Settings.DownloadProxy))
}
func (s *viewState) proxyEdited() bool {
	return strings.TrimSpace(s.downloadProxy) != strings.TrimSpace(emptyText(s.settings.Settings.DownloadProxy))
}
func (s *viewState) syncSavedProxy(patch map[string]json.RawMessage, submitted settingDraft, value core.SettingsResponse) {
	if _, ok := patch["download_proxy"]; ok {
		emitIf(strings.TrimSpace(s.downloadProxy) == strings.TrimSpace(submitted.downloadProxy), func() { s.loadProxySettings(value) })
		s.loadHFMirrorSettings(value)
	}
}
func (s *viewState) proxySettingRows() {
	t := design.TokensOf()
	bindSignal(&s.downloadProxy, true)
	trimmed := strings.TrimSpace(s.downloadProxy)
	invalid := trimmed != "" && !core.ValidateDownloadProxy(trimmed)
	canSave := s.settingsLoaded && !s.busy && s.proxyEdited() && !invalid
	saveProxy := s.withNotify(func() {
		emitIf(canSave, func() {
			raw, _ := json.Marshal(pick[any](trimmed != "", strings.TrimRight(trimmed, "/"), nil))
			s.applySettingsPatch("save-proxy", map[string]json.RawMessage{"download_proxy": raw}, tr("settings.proxy.saved"))
		})
	})
	vStack(t.Space.Rel.Tight, func() {
		vStack(t.Space.Scale.Zero, func() {
			hWrap(t.Space.Rel.Tight, func() {
				balancedText(tr("settings.proxy.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
				emitIf(s.proxyEdited(), func() { smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft) })
			}).Style(style.MinHeight(badgeRowMinHeight()))
			prettyText(tr("settings.proxy.description")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		hWrap(t.Space.Rel.Tight, func() {
			studioTextBox(&s.downloadProxy, design.TextBoxOptions{Placeholder: "http://127.0.0.1:7890", OnSubmit: saveProxy}).Style(style.Grow(1), style.MinWidth(220)).Label(tr("settings.proxy.url_label"))
			button(tr("settings.proxy.clear")).Style(style.NoShrink(true)).Disabled(s.busy || (trimmed == "" && s.settings.Settings.DownloadProxy == nil)).OnClick(s.withNotify(func() {
				s.downloadProxy = ""
				emitIf(s.settings.Settings.DownloadProxy != nil, func() {
					s.applySettingsPatch("save-proxy", map[string]json.RawMessage{"download_proxy": json.RawMessage("null")}, tr("settings.proxy.cleared"))
				})
			}))
			primaryActionButton(tr("settings.proxy.save"), s.actionBusy("save-proxy")).Style(style.NoShrink(true)).Disabled(!canSave).OnClick(saveProxy)
		})
		stableFieldMessageSlot("", pick(invalid, l10n.T(design.ContextLocale(), "settings.proxy.invalid"), ""))
	})
}
func (s *viewState) nodeCleanupDangerRows() {
	collapseReveal("settings-node-cleanup", s.remoteView() || len(s.nodes.snapshots) > 1 || s.hasCachedRemoteReports(), design.TokensOf().Space.Rel.Group, func() {
		node := s.activeNode()
		isLocal := node.Record.NodeID == core.LocalNodeID
		row := func(key, title, desc, btn string, disabled bool, click func()) {
			cardDivider()
			ui.Column().Key(key).Style(fillMin0, siblingPositionTransition()).Children(func() {
				cardSettingRow(title, desc, func() { quietDangerButton(btn).Disabled(disabled).OnClick(click) })
			})
		}
		ui.Column().Key("settings-node-cleanup-rows").Style(fillMin0, style.Gap(design.TokensOf().Space.Rel.Group), sizeHeightTransition()).Children(func() {
			row("settings-node-cleanup-current", tr("nodes.settings.cleanup_title"), trf("nodes.settings.clean_current_desc", "node", nodeDisplayName(node)), tr("nodes.settings.clean_current"),
				s.busy || !node.Online || (isLocal && !s.canCleanWorkspaceArtifacts()), s.flagClick(pick(isLocal, &s.cleanArtifactsConfirm, &s.nodes.cleanNodeConfirm), true))
			row("settings-node-cleanup-cache", tr("nodes.settings.clean_cache_title"), tr("nodes.settings.clean_cache_desc"), tr("nodes.settings.clean_cache"), s.busy, s.flagClick(&s.nodes.cleanCacheConfirm, true))
		})
	})
}
func (s *viewState) nodeCleanupDialogs() {
	runClean := func(key, toast string, run func() *core.ApiError, onOK func()) {
		s.workAs(key, func() (string, *core.ApiError) { err := run(); emitIf(err == nil, onOK); return l10n.TR(toast), err })
	}
	confirmAlertDialog(&s.nodes.cleanNodeConfirm, tr("nodes.settings.cleanup_title"), trf("nodes.settings.clean_node_title", "node", nodeDisplayName(s.activeNode())), tr("nodes.settings.clean_node_message"), tr("nodes.settings.clean_current"), "", true, func() {
		if nodeID := s.activeNode().Record.NodeID; nodeID != core.LocalNodeID {
			runClean("clean-remote-node", "nodes.settings.clean_done", func() *core.ApiError {
				clean := s.nodes.cleanNodeFn
				emitIf(clean == nil && s.service != nil, func() { clean = s.service.CleanNodeWorkspace })
				if clean == nil {
					return core.Err("not_found")
				}
				_, err := clean(s.nodeContext(), nodeID)
				return err
			}, func() { s.syncNodeStateFromBG(false) })
		}
	})
	confirmAlertDialog(&s.nodes.cleanCacheConfirm, tr("nodes.settings.clean_cache_title"), tr("nodes.settings.clean_cache_title"), tr("nodes.settings.clean_cache_message"), tr("nodes.settings.clean_cache"), "", true, func() {
		clean := s.nodes.cleanReportCacheFn
		emitIf(clean == nil && s.service != nil, func() { clean = s.service.CleanRemoteReportCache })
		emitIf(clean != nil, func() {
			runClean("clean-remote-report-cache", "nodes.settings.cache_clean_done", func() *core.ApiError { _, err := clean(); return err }, func() {
				repSnap := s.captureUnifiedReportsSnapshot()
				s.updateViewIfActive(func() { s.nodes.remoteReportExclusivities = nil; s.applyNodeStateSnapshot(repSnap) })
			})
		})
	})
}
func (s *viewState) canCleanWorkspaceArtifacts() bool {
	return !s.busy && !s.actionBusy("clean-workspace-artifacts") && s.running() == nil &&
		(s.cleanWorkspaceArtifactsFn != nil || (s.service != nil && (s.service.BoundPaths() != nil || (emptyText(s.settings.Effective.WorkspaceRoot) != "" && s.ready.Workspace.Initialized))))
}
func (s *viewState) cleanWorkspaceArtifactsButton() {
	quietDangerButton(tr("settings.workspace.cleanup.action")).Disabled(!s.canCleanWorkspaceArtifacts()).OnClick(s.flagClick(&s.cleanArtifactsConfirm, true))
}
func (s *viewState) cleanWorkspaceArtifactsDialog() {
	title := tr("settings.workspace.cleanup.title")
	confirmAlertDialog(&s.cleanArtifactsConfirm, title, title, tr("settings.workspace.cleanup.message"), tr("settings.workspace.cleanup.confirm"), "", true, s.cleanWorkspaceArtifacts)
}
func (s *viewState) cleanWorkspaceArtifacts() {
	if !s.canCleanWorkspaceArtifacts() {
		return
	}
	doneMsg := l10n.TR("settings.workspace.cleanup.done")
	s.workAs("clean-workspace-artifacts", func() (string, *core.ApiError) {
		fn := s.cleanWorkspaceArtifactsFn
		emitIf(fn == nil, func() { fn = s.service.CleanWorkspaceArtifacts })
		if _, apiErr := fn(); apiErr != nil {
			return "", apiErr
		}
		s.cleanArtifactsSeq.Add(1)
		s.bumpSettingsEpoch()
		s.updateView(s.clearCleanedWorkspaceState)
		return doneMsg, nil
	})
}
func (s *viewState) clearCleanedWorkspaceState() {
	s.clearBenchmark()
	s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K}
	s.failure, s.failurePage, s.refreshFailure, s.progress, s.candidate, s.candidateInvalid, s.bindingStale = nil, "", nil, nil, "", false, false
	s.history, s.historyError, s.tasks, s.reports, s.reportsError = core.RunHistoryResponse{}, nil, nil, nil, nil
	s.dropLocalUnifiedReports()
	s.detail, s.detailError, s.detailID = nil, nil, ""
	lockDo(&s.detailMu, func() { s.requestedDetail = "" })
	s.resetReportCompare()
	s.closeOpenedReport()
}
func (s *viewState) aboutBuildInfo() core.BuildInfo {
	if s.buildInfo != nil {
		return s.buildInfo()
	}
	return core.CurrentBuildInfo()
}
func formatAboutCommit(commit string, dirty bool) string {
	v := strings.TrimSpace(commit)
	return pick(v != "" && dirty, v+"-dirty", v)
}
func (s *viewState) aboutSettingsView() {
	info, cli, t := s.aboutBuildInfo(), s.ready.CLI, design.TokensOf()
	fmtVer := func(raw string) string {
		v := strings.TrimSpace(raw)
		return pick(v == "" || strings.EqualFold(v, "dev"), strings.ToLower(v), "v"+strings.TrimPrefix(v, "v"))
	}
	buildTime := strings.TrimSpace(info.BuildTime)
	if parsed, err := time.Parse(time.RFC3339Nano, buildTime); err == nil {
		buildTime = parsed.UTC().Format("2006-01-02 15:04:05 UTC")
	}
	cliVal, unk := tr(pick(cli.Status == "not_found", "common.not_installed", unkKey)), tr(unkKey)
	if ver := fmtVer(emptyText(cli.Version)); ver != "" {
		cliVal = pick(cli.Status == "outdated", trf("settings.about.cli_outdated", "version", ver), ver)
	}
	rows := [4][2]string{
		{tr("settings.about.version"), cmp.Or(fmtVer(info.Version), unk)},
		{tr(pick(cli.Source == "builtin", "common.builtin_core_version_label", "common.cli_version_label")), cliVal},
		{tr("settings.about.build_time"), cmp.Or(buildTime, unk)},
		{tr("settings.about.git_commit"), cmp.Or(formatAboutCommit(info.GitCommit, info.Dirty), unk)},
	}
	copyAbout := func(v string) {
		s.copyToClipboardKeys(v, "settings.about.toast.copied", "settings.about.toast.copy_failed")
	}
	cardColumn(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			heading(tr("settings.about.title"), 2).Style(style.Grow(1))
			leadingIconButton(design.ButtonOutline, remixicon.MessageSquare, tr("feedback.action.send")).OnClick(s.withNotify(s.openFeedbackDialogGeneral))
			outlineIconButton(remixicon.Copy, tr("settings.about.copy")).OnClick(func() {
				copyAbout(fmt.Sprintf("InferYard Studio (%s/%s)\n%s: %s\n%s: %s\n%s: %s\n%s: %s", runtime.GOOS, runtime.GOARCH, rows[0][0], rows[0][1], rows[1][0], rows[1][1], rows[2][0], rows[2][1], rows[3][0], rows[3][1]))
			})
		})
		for _, r := range rows[:3] {
			keyValueRow(r[0], r[1], true)
		}
		base := strings.TrimSpace(info.GitCommit)
		if disp := truncateCodeGroups(base, 2, 2) + pick(info.Dirty && base != "", "-dirty", ""); base != "" && disp != rows[3][1] {
			kvRow := ui.Row().Style(fillMin0, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section), style.Padding(t.Space.Inset.ControlY, 0))
			kvRow.Children(func() {
				ui.Box().Style(style.Width(kvLabelWidthFor(containerWidth(kvRow, 0))), style.NoShrink(true)).Children(func() { secondaryCaption(rows[3][0]) })
				hCenter(t.Space.Rel.Atomic, func() {
					design.TooltipIfTruncatedStyled(bodyTxt(disp, t.Color.FgPrimary, style.Font("monospace"), style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true)).Selectable(), disp, rows[3][1], design.TooltipStyleOptions{FontSize: t.Type.Body, Monospace: true, AlignStart: true, ShowArrow: true})
					outlineIconButton(remixicon.Copy, tr("common.copy")).OnClick(func() { copyAbout(rows[3][1]) })
				}).Style(style.Grow(1), style.MinWidth(0))
			})
		} else {
			keyValueRow(rows[3][0], rows[3][1], true)
		}
	})
}

// --- Hugging Face Mirror ---

type hfMirrorProbeSnapshot struct {
	probing, hasResult bool
	result             core.HFMirrorProbeResponse
}
type hfMirrorProbeState struct {
	mu                               sync.Mutex
	seq                              uint64
	probing, hasResult, lastNetKnown bool
	result                           core.HFMirrorProbeResponse
	config, lastNet                  string
	cancel                           context.CancelFunc
}

func hfMirrorProbeTarget(eff core.EffectiveSettings) string {
	return pick(eff.HFEndpointSource == core.HFEndpointSourceEnv && strings.TrimSpace(eff.EffectiveHFEndpoint) != "", strings.TrimSpace(eff.EffectiveHFEndpoint), core.HFMirrorEndpoint)
}
func (p *hfMirrorProbeState) snapshot() hfMirrorProbeSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return hfMirrorProbeSnapshot{p.probing, p.hasResult, p.result}
}
func (p *hfMirrorProbeState) resetLocked() {
	emitIf(p.cancel != nil, func() { p.cancel(); p.cancel = nil })
	p.seq++
	p.probing, p.hasResult, p.result, p.config = false, false, core.HFMirrorProbeResponse{}, ""
}
func (s *viewState) clearHFMirrorProbe()  { lockDo(&s.hfMirrorProbe.mu, s.hfMirrorProbe.resetLocked) }
func (s *viewState) waitHFMirrorPersist() { s.hfMirrorPersist.wait() }
func (s *viewState) startHFMirrorProbe(requireMirrorOn bool) {
	p, target, svc := &s.hfMirrorProbe, hfMirrorProbeTarget(s.settings.Effective), s.service
	p.mu.Lock()
	p.resetLocked()
	if svc == nil {
		p.mu.Unlock()
		return
	}
	reqCtx, cancel := context.WithCancel(cmp.Or[context.Context](s.ctx, context.Background()))
	seq := p.seq
	p.cancel, p.probing, p.config, p.lastNet, p.lastNetKnown = cancel, true, target, target, true
	p.mu.Unlock()
	go func() {
		defer cancel()
		s.hfMirrorPersist.wait()
		if reqCtx.Err() != nil {
			return
		}
		if requireMirrorOn && !svc.UseHFMirror() {
			lockDo(&p.mu, func() { emitIf(p.seq == seq, func() { p.probing = false }) })
			return
		}
		res, apiErr := svc.ProbeHFMirror(reqCtx)
		if reqCtx.Err() != nil {
			return
		}
		stale := false
		lockDo(&p.mu, func() {
			stale = p.seq != seq
			emitIf(!stale, func() { p.probing = false; emitIf(apiErr == nil, func() { p.hasResult, p.result = true, res }) })
		})
		emitIf(!stale && reqCtx.Err() == nil, func() { s.updateViewIfActive(func() {}) })
	}()
}
func (s *viewState) loadHFMirrorSettings(v core.SettingsResponse) {
	prevUse, nextUse, nextNet, p := s.useHFMirror, v.Effective.UseHFMirror, hfMirrorProbeTarget(v.Effective), &s.hfMirrorProbe
	emitIf(!s.hfMirrorPersist.saving, func() { s.useHFMirror = nextUse })
	p.mu.Lock()
	prevKnown, prevNet, mismatch := p.lastNetKnown, p.lastNet, (p.probing || p.hasResult) && p.config != nextNet
	p.lastNet, p.lastNetKnown = nextNet, true
	p.mu.Unlock()
	changedNet := (prevKnown && prevNet != nextNet) || mismatch
	emitIf(changedNet || (!s.hfMirrorPersist.saving && prevUse && !nextUse), s.clearHFMirrorProbe)
	emitIf(nextUse && (changedNet || (!s.hfMirrorPersist.saving && prevKnown && !prevUse)), func() { s.startHFMirrorProbe(true) })
}
func (p *hfMirrorProbeState) setNet(net string) {
	lockDo(&p.mu, func() { p.lastNet, p.lastNetKnown = net, true })
}
func (s *viewState) hfMirrorSettingRow() {
	t, eff := design.TokensOf(), &s.settings.Effective
	enabledSig := watchDraftSig(s, s.useHFMirror, func(next bool) {
		emitIf(next != s.useHFMirror, func() {
			s.useHFMirror = next
			emitIf(!next, func() { s.clearHFMirrorProbe(); s.hfMirrorProbe.setNet(hfMirrorProbeTarget(*eff)) })
			s.saveBoolPref(&s.hfMirrorPersist, "use_hf_mirror", next, func(sv core.SettingsResponse) {
				s.settings.Settings.UseHFMirror = sv.Settings.UseHFMirror
				eff.UseHFMirror, eff.EffectiveHFEndpoint, eff.HFEndpointSource, eff.DownloadProxy = sv.Effective.UseHFMirror, sv.Effective.EffectiveHFEndpoint, sv.Effective.HFEndpointSource, sv.Effective.DownloadProxy
			}, s.loadHFMirrorSettings, func() {
				s.useHFMirror = eff.UseHFMirror
				s.hfMirrorProbe.setNet(hfMirrorProbeTarget(*eff))
				emitIf(!s.useHFMirror, s.clearHFMirrorProbe)
			})
			emitIf(next, func() { s.startHFMirrorProbe(true) })
		})
	})
	snap, envOverride := s.hfMirrorProbe.snapshot(), eff.HFEndpointSource == core.HFEndpointSourceEnv && strings.TrimSpace(eff.EffectiveHFEndpoint) != ""
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Section, func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).OnClick(func() { enabledSig.Set(!enabledSig.Peek()) }).Children(func() {
				bodyTxt(tr("settings.hf_mirror.label"), t.Color.FgPrimary, style.FontWeight(600), style.Pretty(true))
				prettyText(tr("settings.hf_mirror.description")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			})
			hShrink(t.Space.Rel.Tight, func() {
				sizedButton(design.ButtonOutline, design.SizeSM, tr("settings.hf_mirror.probe_action")).Disabled(snap.probing || s.service == nil).OnClick(s.withNotify(func() { s.startHFMirrorProbe(false) }))
				design.Switch(enabledSig, tr("settings.hf_mirror.switch_label"), design.SwitchOptions{HideLabel: true})
			})
		})
		emitIf(envOverride, func() {
			capTxt(trf("settings.hf_mirror.env_override", "endpoint", eff.EffectiveHFEndpoint), t.Color.FgTertiary, style.Pretty(true))
		})
		if snap.probing {
			hCenter(t.Space.Rel.Atomic, func() {
				design.DotLoader(dots.PatternOrbit, 12, t.Color.Active.Solid, "")
				capTxt(tr("settings.hf_mirror.status.probing"), t.Color.FgSecondary)
			})
		} else if snap.hasResult {
			host := provisioning.HFMirrorHost
			if u, err := url.Parse(strings.TrimSpace(snap.result.Endpoint)); err == nil && u.Host != "" {
				host = strings.ToLower(u.Host)
			}
			active := snap.result.Status == provisioning.HFMirrorProbeActive
			sc := design.StateScale(pick(active, design.StateSuccess, design.StateDanger))
			hCenter(t.Space.Rel.Atomic, func() {
				svgGlyph(pick(active, remixicon.CircleCheck, remixicon.CircleAlert), 14, sc.Fg)
				capTxt(trf(pick(active, "settings.hf_mirror.status.active", "settings.hf_mirror.status.unreachable"), "host", host), sc.Fg, style.Pretty(true))
			})
		}
	})
}
