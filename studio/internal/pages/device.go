package pages

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type deviceObject map[string]any

func (v deviceObject) object(key string) deviceObject {
	value, _ := v[key].(map[string]any)
	return deviceObject(value)
}
func (v deviceObject) list(key string) []any { value, _ := v[key].([]any); return value }
func (v deviceObject) flag(key string) bool  { value, _ := v[key].(bool); return value }
func (v deviceObject) value(key string) string {
	return v.valueWithMissing(key, l10n.TR("common.unknown"))
}
func (v deviceObject) valueFor(c *ui.Context, key string) string {
	return v.valueWithMissing(key, tr(c, "common.unknown"))
}
func (v deviceObject) valueWithMissing(key, missing string) string {
	if v[key] == nil {
		return missing
	}
	return fmt.Sprint(v[key])
}
func (v deviceObject) label(key string) string { return deviceLabel(v.value(key)) }
func deviceItem(value any) deviceObject        { item, _ := value.(map[string]any); return deviceObject(item) }

func deviceBytes(value any) string { return deviceBytesWithMissing(value, l10n.TR("common.unknown")) }
func deviceBytesFor(c *ui.Context, value any) string {
	return deviceBytesWithMissing(value, tr(c, "common.unknown"))
}
func deviceBytesWithMissing(value any, missing string) string {
	n, ok := value.(json.Number)
	if !ok {
		return missing
	}
	v, err := n.Int64()
	if err != nil {
		return missing
	}
	for _, unit := range []struct {
		size int64
		name string
	}{{1 << 40, "TiB"}, {1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if v >= unit.size {
			return fmt.Sprintf("%.2f %s", float64(v)/float64(unit.size), unit.name)
		}
	}
	return fmt.Sprintf("%d B", v)
}

func deviceMeasurement(v deviceObject, key string, capacity bool) string {
	return deviceMeasurementWith(v, key, capacity, l10n.TR("common.unknown"), deviceLabel)
}
func deviceMeasurementFor(c *ui.Context, v deviceObject, key string, capacity bool) string {
	return deviceMeasurementWith(v, key, capacity, tr(c, "common.unknown"), func(code string) string { return deviceLabelFor(c, code) })
}
func deviceMeasurementWith(v deviceObject, key string, capacity bool, missing string, label func(string) string) string {
	value := v.valueWithMissing(key, missing)
	if capacity {
		value = deviceBytesWithMissing(v[key], missing)
	}
	if value == missing && v.object("missing")[key] != nil {
		reason := strings.TrimSpace(v.object("missing").valueWithMissing(key, ""))
		if reason == "shared_host_memory" {
			return label(reason)
		}
		value += " — " + label(reason)
	}
	return value
}

func deviceGPUVRAMFor(c *ui.Context, v deviceObject) string {
	if v["memory_total_bytes"] == nil && strings.TrimSpace(v.valueWithMissing("memory_kind", "")) == "shared_host" {
		return tr(c, "device.label.shared_host_memory")
	}
	return deviceMeasurementFor(c, v, "memory_total_bytes", true)
}

func deviceRow(c *ui.Context, label, value string) { deviceRowWithIcon(c, label, value, nil) }

func deviceRowWithIcon(c *ui.Context, label, value string, icon func()) {
	t := tokens(c)
	ariaLabel := trf(c, "device.row.aria_label", "label", label, "value", value)
	renderValue := func() {
		if icon == nil {
			ui.Text(c, value).Grow(1).MinWidth(0).FontFeatures("tnum").Selectable().Label(ariaLabel)
			return
		}
		hCenter(c, t.Space.Rel.Atomic, func() {
			ui.Box(c).Size(15, 15).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(icon)
			ui.Text(c, value).Grow(1).MinWidth(0).FontFeatures("tnum").Selectable().Label(ariaLabel)
		}).Grow(1).MinWidth(0)
	}
	host := ui.Box(c).FillWidth().MinWidth(0)
	stacked := compactForWidth(c, containerWidth(c, host, 0), 420)
	host.Children(func() {
		if stacked {
			vStack(c, t.Space.Rel.Atomic, func() {
				secondaryCaption(c, label)
				renderValue()
			})
			return
		}
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Section).Padding(t.Space.Inset.ControlY, 0).Children(func() {
			ui.Box(c).Width(c.Theme().Rem(10)).Shrink(0).Children(func() { secondaryCaption(c, label) })
			renderValue()
		})
	})
}

func (s *viewState) refreshDevice() {
	s.workAsWithRefresh("refresh-device", refreshNone, func() (string, *core.ApiError) {
		apiErr := s.service.RefreshDevice()
		if apiErr == nil && s.service != nil {
			dev := s.service.Device()
			s.updateViewIfActive(func() {
				s.device = dev
				s.syncLocalNodeDeviceSnapshot()
			})
		}
		return l10n.TR("device.action.refreshed"), apiErr
	})
}

func (s *viewState) deviceCollectionBlocked() bool { return s.busy || s.device.Refreshing }

const (
	deviceSnapshotCacheLimit    = 32
	deviceSnapshotCacheMaxBytes = 512 << 10
)

type deviceSnapshotCacheEntry struct {
	snapshot deviceObject
	err      error
}

var (
	deviceSnapshotCacheMu    sync.RWMutex
	deviceSnapshotCache      = map[string]deviceSnapshotCacheEntry{}
	deviceSnapshotOrder      []string
	deviceSnapshotParseCount atomic.Int64
)

func decodeDeviceSnapshot(raw json.RawMessage) (deviceObject, error) {
	if !json.Valid(raw) {
		return nil, fmt.Errorf("invalid snapshot")
	}
	var snapshot deviceObject
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return snapshot, decoder.Decode(&snapshot)
}

// parseDeviceSnapshot returns a read-only decoded device snapshot map memoized
// by raw JSON content; callers must never mutate the returned map or nested values.
func parseDeviceSnapshot(raw json.RawMessage) (deviceObject, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if len(raw) > deviceSnapshotCacheMaxBytes {
		deviceSnapshotParseCount.Add(1)
		return decodeDeviceSnapshot(raw)
	}
	deviceSnapshotCacheMu.RLock()
	entry, ok := deviceSnapshotCache[string(raw)]
	deviceSnapshotCacheMu.RUnlock()
	if ok {
		return entry.snapshot, entry.err
	}
	snapshot, err := decodeDeviceSnapshot(raw)
	deviceSnapshotParseCount.Add(1)
	key := string(raw)
	deviceSnapshotCacheMu.Lock()
	if existing, found := deviceSnapshotCache[key]; found {
		deviceSnapshotCacheMu.Unlock()
		return existing.snapshot, existing.err
	}
	if len(deviceSnapshotOrder) >= deviceSnapshotCacheLimit {
		delete(deviceSnapshotCache, deviceSnapshotOrder[0])
		deviceSnapshotOrder = deviceSnapshotOrder[1:]
	}
	deviceSnapshotCache[key] = deviceSnapshotCacheEntry{snapshot: snapshot, err: err}
	deviceSnapshotOrder = append(deviceSnapshotOrder, key)
	deviceSnapshotCacheMu.Unlock()
	return snapshot, err
}

type hardwareSpecItem struct {
	label string
	value string
	icon  func()
}

func collectDeviceHardwareSpecs(c *ui.Context, hw deviceObject, pairForGrid bool) []hardwareSpecItem {
	t := tokens(c)
	brandIcon := func(hint string) func() {
		if svg, _ := resolveBrandHardwareIcon(hint); svg != nil {
			return func() { renderBrandHardwareIcon(c, hint, 14, remixicon.Cpu, t.Color.FgPrimary) }
		}
		return nil
	}
	cpuModel := deviceMeasurementFor(c, hw, "cpu_model", false)
	cpuHint := pick(hw.flag("apple_silicon"), "apple "+cpuModel, cpuModel)
	cpuSpec := hardwareSpecItem{
		label: tr(c, "device.hardware.cpu"),
		value: trf(c, "device.hardware.cpu_value", "model", cpuModel, "cores", deviceMeasurementFor(c, hw, "logical_cpus", false)),
		icon:  brandIcon(cpuHint),
	}
	var physicalSpec *hardwareSpecItem
	if hw["physical_cpus"] != nil {
		spec := hardwareSpecItem{
			label: tr(c, "device.hardware.physical_cores"),
			value: deviceMeasurementFor(c, hw, "physical_cpus", false),
		}
		physicalSpec = &spec
	}
	memorySpec := hardwareSpecItem{
		label: tr(c, "common.memory"),
		value: trf(c, "device.hardware.memory_value", "total", deviceMeasurementFor(c, hw, "memory_total_bytes", true), "available", deviceMeasurementFor(c, hw, "memory_available_bytes", true)),
	}

	var gpuSpecs []hardwareSpecItem
	gpu := hw.object("gpu")
	devices := gpu.list("devices")
	for i, item := range devices {
		v := deviceItem(item)
		name := v.valueFor(c, "name")
		parts, gpuHint := []string{name}, name
		if arch := strings.TrimSpace(fmt.Sprint(v["arch_family"])); v["arch_family"] != nil && arch != "" {
			parts, gpuHint = append(parts, arch), gpuHint+" "+arch
		}
		if v["cores"] != nil {
			parts = append(parts, trf(c, "common.gpu_cores", "cores", v.valueFor(c, "cores")))
		}
		if v.flag("metal_supported") {
			parts, gpuHint = append(parts, tr(c, "device.hardware.metal_supported")), gpuHint+" apple metal"
		}
		if drv := strings.TrimSpace(fmt.Sprint(v["driver_version"])); v["driver_version"] != nil && drv != "" {
			parts = append(parts, trf(c, "device.hardware.driver_version", "version", drv))
		}
		label := pick(len(devices) > 1, fmt.Sprintf("GPU %d", i+1), "GPU")
		gpuSpecs = append(gpuSpecs,
			hardwareSpecItem{label: label, value: joinParts(parts), icon: brandIcon(gpuHint)},
			hardwareSpecItem{label: trf(c, "device.hardware.gpu_vram", "label", label), value: deviceGPUVRAMFor(c, v)},
		)
	}
	if len(devices) == 0 {
		gpuSpecs = append(gpuSpecs, hardwareSpecItem{label: "GPU", value: cmp.Or(emptyGPUReasonLabel(c, gpu), "—")})
	}

	var instrSpec *hardwareSpecItem
	if feats := hw.object("cpu_features"); len(feats) > 0 {
		flags := appendNonEmpty(nil, pick(feats.flag("avx2"), "AVX2", ""), pick(feats.flag("avx512f") || feats.flag("avx512"), "AVX-512", ""))
		if len(flags) > 0 {
			spec := hardwareSpecItem{label: tr(c, "device.hardware.instruction_set"), value: joinParts(flags)}
			instrSpec = &spec
		}
	}

	diskSpec := hardwareSpecItem{
		label: tr(c, "device.hardware.disk_free"),
		value: deviceMeasurementFor(c, hw, "disk_free_bytes", true),
	}

	var powerSpec *hardwareSpecItem
	if online, ok := hw["ac_online"].(bool); ok {
		spec := hardwareSpecItem{
			label: tr(c, "device.hardware.power"),
			value: pick(online, tr(c, "device.hardware.power_ac"), tr(c, "device.hardware.power_battery")),
		}
		powerSpec = &spec
	}

	architecture := hw.valueFor(c, "architecture")
	var archIcon func()
	if hw.flag("apple_silicon") {
		architecture = trf(c, "device.hardware.architecture_apple_silicon", "arch", architecture)
		archIcon = func() { renderBrandHardwareIcon(c, "apple", 14, remixicon.Cpu, t.Color.FgPrimary) }
	}
	archSpec := hardwareSpecItem{
		label: tr(c, "device.hardware.architecture"),
		value: architecture,
		icon:  archIcon,
	}

	if pairForGrid {
		items := make([]hardwareSpecItem, 0, 8+len(gpuSpecs))
		items = append(items, cpuSpec, memorySpec)
		items = append(items, gpuSpecs...)
		items = append(items, diskSpec, archSpec)
		if physicalSpec != nil {
			items = append(items, *physicalSpec)
		}
		if instrSpec != nil {
			items = append(items, *instrSpec)
		}
		if powerSpec != nil {
			items = append(items, *powerSpec)
		}
		return items
	}

	items := make([]hardwareSpecItem, 0, 8+len(gpuSpecs))
	items = append(items, cpuSpec)
	if physicalSpec != nil {
		items = append(items, *physicalSpec)
	}
	items = append(items, memorySpec)
	items = append(items, gpuSpecs...)
	if instrSpec != nil {
		items = append(items, *instrSpec)
	}
	items = append(items, diskSpec)
	if powerSpec != nil {
		items = append(items, *powerSpec)
	}
	items = append(items, archSpec)
	return items
}

func deviceHardwareRows(c *ui.Context, hw deviceObject) {
	for _, item := range collectDeviceHardwareSpecs(c, hw, false) {
		deviceRowWithIcon(c, item.label, item.value, item.icon)
	}
}

func deviceHardwareSpecGrid(c *ui.Context, hw deviceObject) {
	t := tokens(c)
	items := collectDeviceHardwareSpecs(c, hw, true)
	if len(items) == 0 {
		return
	}
	host := ui.Box(c).FillWidth().MinWidth(0)
	cols := gridColumnsForWidth(c, containerWidth(c, host, 0), 220, t.Space.Rel.Group, 2)
	host.Children(func() {
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Group).Children(func() {
			for _, item := range items {
				deviceHardwareSpecCell(c, item)
			}
		})
	})
}

func deviceHardwareSpecCell(c *ui.Context, item hardwareSpecItem) {
	t := tokens(c)
	ariaLabel := trf(c, "device.row.aria_label", "label", item.label, "value", item.value)
	ui.Column(c).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
		lblSize := c.Theme().Rem(.86)
		lblEl := ui.Text(c, item.label).FontSize(lblSize).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
		studioTooltipIfTruncated(c, lblEl, item.label, item.label, lblSize, false)
		if item.icon == nil {
			ui.Text(c, item.value).FontSize(t.Type.Body).FontWeight(500).FontFeatures("tnum").
				TextColor(t.Color.FgPrimary).MinWidth(0).Selectable().Label(ariaLabel)
			return
		}
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(item.icon)
			ui.Text(c, item.value).Grow(1).MinWidth(0).FontSize(t.Type.Body).FontWeight(500).FontFeatures("tnum").
				TextColor(t.Color.FgPrimary).Selectable().Label(ariaLabel)
		})
	})
}

func emptyGPUReasonLabel(c *ui.Context, gpu deviceObject) string {
	reason := strings.TrimSpace(gpu.valueWithMissing("reason", ""))
	if reason == "" {
		return ""
	}
	if reason == "nvidia_smi_not_found" {
		amd := strings.TrimSpace(gpu.object("vendor_reasons").valueWithMissing("amd", ""))
		if amd != "" && amd != "no_amd_devices" && amd != "unsupported_platform" && amd != "drm_sysfs_unavailable" {
			return deviceLabelFor(c, amd)
		}
		return tr(c, "device.label.unsupported_gpu")
	}
	return deviceLabelFor(c, reason)
}

var deviceLabelAliases = map[string]string{
	"metal":                   "common.accel.metal",
	"cuda":                    "common.accel.cuda",
	"hip":                     "common.accel.hip",
	"llama-cpp":               "device.label.llama_cpp",
	"mlx-lm":                  "device.label.mlx_lm",
	"omlx":                    "device.label.omlx",
	"insufficient_disk_space": "device.label.insufficient_disk",
	"disk_usage_unavailable":  "device.label.disk_space_unavailable",
	"unavailable":             "common.unavailable",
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

func deviceLabel(value string) string { return deviceLabelForLocale("", value) }
func deviceLabelFor(c *ui.Context, value string) string {
	return deviceLabelForLocale(contextLocale(c), value)
}
func localizedDeviceNotes(notes []string) []string {
	return localizedDeviceNotesWith(notes, deviceLabel)
}

func localizedDeviceNotesWith(notes []string, lookup func(string) string) []string {
	if len(notes) == 0 {
		return nil
	}
	seen, out := make(map[string]bool, len(notes)), make([]string, 0, len(notes))
	for _, note := range notes {
		key := strings.TrimSpace(note)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if label := strings.TrimSpace(lookup(key)); label != "" {
			out = append(out, label)
		}
	}
	return out
}
