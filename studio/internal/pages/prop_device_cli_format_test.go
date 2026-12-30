package pages

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

func TestPropDeviceSharedHostMemoryOmitsUnknownPrefix(t *testing.T) {
	var fn func()
	tt := renderThemed(func() {
		if fn != nil {
			fn()
		}
	}, 240, 80)
	defer tt.Close()

	rapid.Check(t, func(rt *rapid.T) {
		hasBytes := rapid.Bool().Draw(rt, "hasBytes")
		memKind := rapid.SampledFrom([]string{"shared_host", "dedicated", ""}).Draw(rt, "memKind")
		missReason := rapid.SampledFrom([]string{"shared_host_memory", "driver_unavailable", "permission_denied"}).Draw(rt, "missReason")

		obj := deviceObject{
			"name":        "Integrated GPU",
			"memory_kind": memKind,
			"missing":     map[string]any{"memory_total_bytes": missReason},
		}
		if hasBytes {
			obj["memory_total_bytes"] = json.Number("17179869184")
		}
		hw := deviceObject{
			"gpu": map[string]any{"devices": []any{map[string]any(obj)}},
		}

		var gotMeas, gotVRAM, wantShared, wantUnknown, wantReasonLabel string
		fn = func() {
			gotMeas = deviceMeasurementFor(obj, "memory_total_bytes", true)
			wantShared = tr("device.label.shared_host_memory")
			wantUnknown = tr("common.unknown")
			wantReasonLabel = deviceLabelFor(missReason)
			specs := collectDeviceHardwareSpecs(hw, false)
			vramLbl := trf("device.hardware.gpu_vram", "label", "GPU")
			for _, sp := range specs {
				if sp.label == vramLbl {
					gotVRAM = sp.value
					break
				}
			}
		}
		bumpTestTester(tt)
		tt.Frame()

		if hasBytes {
			if !strings.Contains(gotMeas, "GiB") {
				rt.Fatalf("positive bytes should format as GiB regardless of missing map, got %q", gotMeas)
			}
		} else if missReason == "shared_host_memory" {
			if gotMeas != wantReasonLabel || strings.Contains(gotMeas, wantUnknown) {
				rt.Fatalf("shared_host_memory prepended unknown prefix: %q", gotMeas)
			}
		} else {
			want := wantUnknown + " — " + wantReasonLabel
			if gotMeas != want {
				rt.Fatalf("deviceMeasurementFor(%q)=%q want=%q", missReason, gotMeas, want)
			}
		}

		if !hasBytes && memKind == "shared_host" {
			if gotVRAM != wantShared || strings.Contains(gotVRAM, wantUnknown) {
				rt.Fatalf("GPU VRAM(shared_host)=%q want=%q without %q", gotVRAM, wantShared, wantUnknown)
			}
		}
	})
}

func TestPropCLIStatusDisplayNotFoundVsNotExecutableDistinction(t *testing.T) {
	statuses := []string{"ok", "outdated", "not_found", "not_executable", "error", ""}
	versions := []string{"", "  ", "v1.2.3", "1.2.3"}
	sources := []string{"builtin", "path", ""}
	locales := []string{l10n.LanguageEn, l10n.LanguageZhHans}

	rapid.Check(t, func(rt *rapid.T) {
		status := rapid.SampledFrom(statuses).Draw(rt, "status")
		verRaw := rapid.SampledFrom(versions).Draw(rt, "ver")
		source := rapid.SampledFrom(sources).Draw(rt, "source")
		loc := rapid.SampledFrom(locales).Draw(rt, "locale")

		restore := l10n.SetTestLocale(loc)
		defer restore()

		var verPtr *string
		if verRaw != "" {
			verPtr = ptr(verRaw)
		}
		probe := core.InferyardProbe{Status: status, Version: verPtr, Source: source}
		stripped := strings.TrimPrefix(strings.TrimSpace(verRaw), "v")

		s := readyState("settings")
		s.ready.CLI = probe
		s.buildInfo = func() core.BuildInfo {
			return core.BuildInfo{Version: "9.9.9", BuildTime: "2026-12-20T00:00:00Z", GitCommit: "abcdef12"}
		}
		s.updateState = core.UpdateState{CurrentVersion: "9.9.9"}

		aboutTT := renderThemed(func() { s.aboutSettingsView() }, 640, 400)
		defer aboutTT.Close()
		settleFrames(aboutTT)

		notInstAbout := l10n.T(loc, "common.not_installed")
		unknownAbout := l10n.T(loc, "common.unknown")
		aboutTexts := aboutTT.Texts()

		if stripped != "" {
			wantVer := "v" + stripped
			if status == "outdated" {
				wantVer = l10n.Tf(loc, "settings.about.cli_outdated", "version", wantVer)
			}
			if !slices.Contains(aboutTexts, wantVer) || slices.Contains(aboutTexts, notInstAbout) {
				rt.Fatalf("aboutSettingsView(ver=%q,status=%q) texts=%v missing %q", verRaw, status, aboutTexts, wantVer)
			}
		} else if status == "not_found" {
			if !slices.Contains(aboutTexts, notInstAbout) {
				rt.Fatalf("aboutSettingsView(not_found) missing %q in %v", notInstAbout, aboutTexts)
			}
		} else {
			if !slices.Contains(aboutTexts, unknownAbout) || slices.Contains(aboutTexts, notInstAbout) {
				rt.Fatalf("aboutSettingsView(status=%q) must display %q and never %q: %v", status, unknownAbout, notInstAbout, aboutTexts)
			}
		}

		updTT := renderThemed(func() { s.updateSettingRow() }, 640, 200)
		defer updTT.Close()
		settleFrames(updTT)

		notInstUpdate := l10n.T(loc, "update.cli_not_installed")
		if stripped != "" {
			key := pick(status != "outdated" && source == "builtin", "common.builtin_core_version", "common.cli_version")
			wantCLI := l10n.Tf(loc, key, "version", stripped)
			if !hasTextContaining(updTT, wantCLI) || hasTextContaining(updTT, notInstUpdate) {
				rt.Fatalf("updateSettingRow(ver=%q,status=%q) texts=%v want %q", verRaw, status, updTT.Texts(), wantCLI)
			}
		} else if status == "not_found" {
			if !hasTextContaining(updTT, notInstUpdate) {
				rt.Fatalf("updateSettingRow(not_found) missing %q in %v", notInstUpdate, updTT.Texts())
			}
		} else {
			if hasTextContaining(updTT, notInstUpdate) || hasTextContaining(updTT, "CLI v") {
				rt.Fatalf("updateSettingRow(status=%q) should omit CLI status, got %v", status, updTT.Texts())
			}
		}
	})
}
