package pages

import (
	"encoding/json"
	"inferyard/studio/internal/design"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

// INF-SUI1-5c22be58-59: shared_host memory omits "Unknown — " prefix in deviceMeasurementWith and deviceGPUVRAMFor.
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
			"memory_kind": memKind,
			"missing":     map[string]any{"memory_total_bytes": missReason},
		}
		if hasBytes {
			obj["memory_total_bytes"] = json.Number("17179869184")
		}

		missingPrefix := "Unknown"
		labelFn := func(code string) string { return "LBL:" + code }
		gotMeas := deviceMeasurementWith(obj, "memory_total_bytes", true, missingPrefix, labelFn)
		if hasBytes {
			if !strings.Contains(gotMeas, "GiB") {
				rt.Fatalf("positive bytes should format as GiB regardless of missing map, got %q", gotMeas)
			}
		} else if missReason == "shared_host_memory" {
			if gotMeas != "LBL:shared_host_memory" || strings.Contains(gotMeas, missingPrefix) {
				rt.Fatalf("shared_host_memory prepended unknown prefix: %q", gotMeas)
			}
		} else {
			want := missingPrefix + " — LBL:" + missReason
			if gotMeas != want {
				rt.Fatalf("deviceMeasurementWith(%q)=%q want=%q", missReason, gotMeas, want)
			}
		}

		// deviceGPUVRAMFor with nil memory_total_bytes and memory_kind=="shared_host".
		var gotVRAM, wantShared, wantUnknown string
		fn = func() {
			gotVRAM = deviceGPUVRAMFor(obj)
			wantShared = tr("device.label.shared_host_memory")
			wantUnknown = tr("common.unknown")
		}
		bumpTestTester(tt)
		tt.Frame()
		if !hasBytes && memKind == "shared_host" {
			if gotVRAM != wantShared || strings.Contains(gotVRAM, wantUnknown) {
				rt.Fatalf("deviceGPUVRAMFor(shared_host)=%q want=%q without %q", gotVRAM, wantShared, wantUnknown)
			}
		}
	})
}

// INF-SUI1-bfa1337b-66: updateSettingCLIStatus and formatAboutCLIVersion distinguish not_found vs not_executable/error/versioned.
func TestPropCLIStatusDisplayNotFoundVsNotExecutableDistinction(t *testing.T) {
	statuses := []string{"ok", "outdated", "not_found", "not_executable", "error", ""}
	versions := []string{"", "  ", "v1.2.3", "1.2.3"}
	sources := []string{"builtin", "path", ""}
	locales := []string{l10n.LanguageEn, l10n.LanguageZhHans}

	var fn func()
	tt := renderThemed(func() {
		if fn != nil {
			fn()
		}
	}, 240, 80)
	defer tt.Close()

	rapid.Check(t, func(rt *rapid.T) {
		status := rapid.SampledFrom(statuses).Draw(rt, "status")
		verRaw := rapid.SampledFrom(versions).Draw(rt, "ver")
		source := rapid.SampledFrom(sources).Draw(rt, "source")
		loc := rapid.SampledFrom(locales).Draw(rt, "locale")

		var verPtr *string
		if verRaw != "" {
			verPtr = ptr(verRaw)
		}
		probe := core.InferyardProbe{Status: status, Version: verPtr, Source: source}
		stripped := strings.TrimPrefix(strings.TrimSpace(verRaw), "v")

		about := formatAboutCLIVersion(loc, probe)
		notInstAbout := l10n.T(loc, "common.not_installed")
		unknownAbout := l10n.T(loc, "common.unknown")

		if stripped != "" {
			if !strings.Contains(about, stripped) || about == notInstAbout {
				rt.Fatalf("formatAboutCLIVersion(ver=%q)=%q must display stripped version", verRaw, about)
			}
		} else if status == "not_found" {
			if about != notInstAbout {
				rt.Fatalf("formatAboutCLIVersion(not_found)=%q want=%q", about, notInstAbout)
			}
		} else {
			if about != unknownAbout || about == notInstAbout {
				rt.Fatalf("formatAboutCLIVersion(status=%q)=%q must be unknown (never not_installed)", status, about)
			}
		}

		// updateSettingCLIStatus inside themed frame.
		s := readyState("settings")
		s.ready.CLI = probe
		var cliText, notInstUpdate string
		var cliKind design.StateKind
		var cliHighlight bool
		fn = func() {
			cliText, cliKind, cliHighlight = s.updateSettingCLIStatus()
			notInstUpdate = tr("update.cli_not_installed")
		}
		bumpTestTester(tt)
		tt.Frame()

		if stripped != "" {
			if !strings.Contains(cliText, stripped) || cliText == notInstUpdate {
				rt.Fatalf("updateSettingCLIStatus(ver=%q)=%q", verRaw, cliText)
			}
			wantWarn := status == "outdated"
			if cliHighlight != wantWarn || (wantWarn && cliKind != design.StateWarning) {
				rt.Fatalf("updateSettingCLIStatus(status=%q) highlight=%v kind=%v wantWarn=%v", status, cliHighlight, cliKind, wantWarn)
			}
		} else if status == "not_found" {
			if cliText != notInstUpdate || cliKind != design.StateWarning || !cliHighlight {
				rt.Fatalf("updateSettingCLIStatus(not_found)=(%q,%v,%v)", cliText, cliKind, cliHighlight)
			}
		} else {
			if cliText != "" || cliKind != design.StateNeutral || cliHighlight {
				rt.Fatalf("updateSettingCLIStatus(status=%q)=(%q,%v,%v) want empty neutral false", status, cliText, cliKind, cliHighlight)
			}
		}
	})
}
