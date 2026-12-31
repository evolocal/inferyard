package platforms

import (
	"context"
	"encoding/json"
	"math"
	"testing"
)

func TestBuildThermalReadingValidationAndAggregation(t *testing.T) {
	empty := NewThermalReading("macos-smc.v1", nil, nil)
	if empty.Available || empty.PeakTempC != nil || empty.MedianFreqHz != nil || empty.Source != "" {
		t.Fatalf("expected empty reading, got %+v", empty)
	}

	invalid := NewThermalReading("test", map[string]float64{
		"":     50.0,
		"nan":  math.NaN(),
		"inf":  math.Inf(1),
		"cold": -300.0,
		"hot":  250.0,
	}, map[string]float64{
		"":     3e9,
		"zero": 0,
		"neg":  -100,
		"nan":  math.NaN(),
	})
	if invalid.Available || invalid.PeakTempC != nil || invalid.MedianFreqHz != nil {
		t.Fatalf("expected all invalid values filtered to unavailable, got %+v", invalid)
	}

	odd := NewThermalReading("linux-sensors.v2", map[string]float64{
		"zone0": 48.5,
		"zone1": 55.2,
		"zone2": 51.0,
	}, map[string]float64{
		"p0": 3.0e9,
		"p1": 2.4e9,
		"p2": 3.6e9,
	})
	if !odd.Available || odd.Source != "linux-sensors.v2" || odd.TempSensorCount != 3 || odd.FreqSensorCount != 3 {
		t.Fatalf("unexpected odd reading metadata: %+v", odd)
	}
	if odd.PeakTempC == nil || *odd.PeakTempC != 55.2 {
		t.Fatalf("PeakTempC = %v, want 55.2", odd.PeakTempC)
	}
	if odd.MedianFreqHz == nil || *odd.MedianFreqHz != 3.0e9 {
		t.Fatalf("MedianFreqHz = %v, want 3e9", odd.MedianFreqHz)
	}

	even := NewThermalReading("linux-sensors.v2", nil, map[string]float64{
		"p0": 2.0e9,
		"p1": 3.0e9,
		"p2": 4.0e9,
		"p3": 5.0e9,
	})
	if !even.Available || even.PeakTempC != nil || even.MedianFreqHz == nil || *even.MedianFreqHz != 3.5e9 {
		t.Fatalf("unexpected even freq reading: %+v", even)
	}
}

func TestExtractMacOSLinuxAndNvidiaSamples(t *testing.T) {
	macSamples := []map[string]any{
		SensorSample("macos-smc.v1", "washout", nil, "temperature", "AppleSMC:Tp01", "celsius", "smc_key_reported", 52.5, 52.5, nil, 1, 2),
		SensorSample("macos-smc.v1", "washout", nil, "temperature", "AppleSMC:Tg05", "celsius", "smc_key_reported", 61.0, 61.0, nil, 1, 2),
		SensorSample("macos-smc.v1", "washout", nil, "temperature", "AppleSMC:Tp02", "celsius", "smc_key_reported", nil, nil, "source_changed", 1, 2),
		SensorSample("macos-smc.v1", "washout", nil, "service_rss", "proc:1", "bytes", "rss", 1024, 1024, nil, 1, 2),
	}
	macTemps := extractMacOSSamples(macSamples)
	macReading := buildThermalReading("macos-smc.v1", macTemps, nil)
	if !macReading.Available || macReading.TempSensorCount != 2 || macReading.PeakTempC == nil || *macReading.PeakTempC != 61.0 || macReading.MedianFreqHz != nil {
		t.Fatalf("unexpected mac reading: %+v", macReading)
	}

	linuxSamples := []map[string]any{
		SensorSample("linux-sensors.v2", "washout", nil, "temperature", "class/thermal/thermal_zone0/temp", "celsius", "thermal_zone_reported", 58000, 58.0, nil, 1, 2),
		SensorSample("linux-sensors.v2", "washout", nil, "temperature", "class/thermal/thermal_zone1/temp", "celsius", "thermal_zone_reported", 63500, 63.5, nil, 1, 2),
		SensorSample("linux-sensors.v2", "washout", nil, "frequency", "devices/system/cpu/cpufreq/policy0/scaling_cur_freq", "Hz", "requested_or_driver_reported", 2200000, 2.2e9, nil, 1, 2),
		SensorSample("linux-sensors.v2", "washout", nil, "frequency", "devices/system/cpu/cpufreq/policy0/cpuinfo_cur_freq", "Hz", "hardware_reported", 3400000, 3.4e9, nil, 1, 2),
		SensorSample("linux-sensors.v2", "washout", nil, "frequency", "devices/system/cpu/cpufreq/policy1/cpuinfo_cur_freq", "Hz", "hardware_reported", nil, nil, "permission_denied", 1, 2),
		SensorSample("linux-sensors.v2", "washout", nil, "frequency", "devices/system/cpu/cpufreq/policy1/scaling_cur_freq", "Hz", "requested_or_driver_reported", 3000000, 3.0e9, nil, 1, 2),
	}
	lTemps, lFreqs := extractLinuxSamples(linuxSamples)
	lReading := buildThermalReading("linux-sensors.v2", lTemps, lFreqs)
	if !lReading.Available || lReading.TempSensorCount != 2 || lReading.FreqSensorCount != 2 {
		t.Fatalf("expected 2 temps and 2 deduplicated policies, got %+v", lReading)
	}
	if got := lReading.SensorFreqs["devices/system/cpu/cpufreq/policy0"]; got != 3.4e9 {
		t.Fatalf("policy0 expected cpuinfo_cur_freq 3.4e9, got %g", got)
	}
	if got := lReading.SensorFreqs["devices/system/cpu/cpufreq/policy1"]; got != 3.0e9 {
		t.Fatalf("policy1 expected fallback scaling_cur_freq 3.0e9, got %g", got)
	}
	if lReading.MedianFreqHz == nil || *lReading.MedianFreqHz != 3.2e9 {
		t.Fatalf("MedianFreqHz = %v, want 3.2e9", lReading.MedianFreqHz)
	}

	nvSnap := map[string]any{
		"status": "observed",
		"devices": []map[string]any{
			{"index": 0, "temperature_c": 67.0},
			{"index": 1, "temperature_c": nil},
			{"index": 2, "temperature_c": json.Number("72.5")},
		},
	}
	nvTemps := extractNvidiaGPUTemps(nvSnap)
	if len(nvTemps) != 2 || nvTemps["nvidia:gpu0"] != 67.0 || nvTemps["nvidia:gpu2"] != 72.5 {
		t.Fatalf("unexpected nvidia temps: %+v", nvTemps)
	}
	if _, hasMissing := nvTemps["nvidia:gpu1"]; hasMissing {
		t.Fatalf("missing GPU temp must not be recorded: %+v", nvTemps)
	}
	if unavail := extractNvidiaGPUTemps(unavailGPU("nvidia_smi_not_found")); len(unavail) != 0 {
		t.Fatalf("unavailable nvidia snap should return nil, got %+v", unavail)
	}

	policyMax := extractLinuxPolicyMaxFreqs(map[string]any{
		"policies": []map[string]any{
			{"policy_id": "policy0", "scaling_max_freq": int64(4200000)},
			{"policy_id": "policy1", "scaling_max_freq": int64(3800000)},
			{"policy_id": "policy2", "scaling_max_freq": nil},
		},
	})
	if len(policyMax) != 2 || policyMax["devices/system/cpu/cpufreq/policy0"] != 4.2e9 || policyMax["devices/system/cpu/cpufreq/policy1"] != 3.8e9 {
		t.Fatalf("unexpected policy max freqs: %+v", policyMax)
	}
}

func TestHostThermalSamplerLiveSmokeAndIdempotentClose(t *testing.T) {
	s := NewHostThermalSampler()
	if s == nil {
		t.Fatal("NewHostThermalSampler returned nil")
	}
	r := s.Sample(context.Background())
	if r.PeakTempC != nil {
		t.Logf("live sampler: available=%v source=%q temp_sensors=%d peak_temp_c=%.2f freq_sensors=%d", r.Available, r.Source, r.TempSensorCount, *r.PeakTempC, r.FreqSensorCount)
	} else {
		t.Logf("live sampler: available=%v source=%q temp_sensors=%d peak_temp_c=nil freq_sensors=%d", r.Available, r.Source, r.TempSensorCount, r.FreqSensorCount)
	}
	if r.Available {
		if r.PeakTempC == nil && r.MedianFreqHz == nil {
			t.Fatalf("available reading must expose at least one measurement: %+v", r)
		}
		if r.PeakTempC != nil && (*r.PeakTempC < -273.15 || *r.PeakTempC > 200.0) {
			t.Fatalf("invalid live PeakTempC: %v", *r.PeakTempC)
		}
		if r.MedianFreqHz != nil && *r.MedianFreqHz <= 0 {
			t.Fatalf("invalid live MedianFreqHz: %v", *r.MedianFreqHz)
		}
	} else if r.PeakTempC != nil || r.MedianFreqHz != nil {
		t.Fatalf("unavailable reading must keep nil measurements: %+v", r)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if cr := s.Sample(canceled); cr.Available {
		t.Fatalf("expected unavailable reading on canceled ctx, got %+v", cr)
	}

	s.Close()
	s.Close()
}
