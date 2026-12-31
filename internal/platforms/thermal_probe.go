package platforms

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
)

type ThermalReading struct {
	Available       bool               `json:"available"`
	Source          string             `json:"source,omitempty"`
	PeakTempC       *float64           `json:"peak_temp_c,omitempty"`
	SensorTemps     map[string]float64 `json:"sensor_temps,omitempty"`
	TempSensorCount int                `json:"temp_sensor_count,omitempty"`
	MedianFreqHz    *float64           `json:"median_freq_hz,omitempty"`
	SensorFreqs     map[string]float64 `json:"sensor_freqs,omitempty"`
	FreqSensorCount int                `json:"freq_sensor_count,omitempty"`
}

type HostThermalSampler interface {
	Sample(ctx context.Context) ThermalReading
	Close()
}

func NewHostThermalSampler() HostThermalSampler {
	return newHostThermalSampler()
}

func NewThermalReading(source string, temps map[string]float64, freqs map[string]float64) ThermalReading {
	return buildThermalReading(source, temps, freqs)
}

func LinuxFreqPolicyKey(source string) (string, bool) {
	clean := strings.TrimSpace(strings.ReplaceAll(source, `\`, "/"))
	if strings.HasSuffix(clean, "/cpuinfo_cur_freq") {
		return path.Dir(clean), true
	}
	if strings.HasSuffix(clean, "/scaling_cur_freq") {
		return path.Dir(clean), false
	}
	return clean, true
}

func buildThermalReading(source string, temps map[string]float64, freqs map[string]float64) ThermalReading {
	var cleanTemps map[string]float64
	var peakTemp *float64
	for rawKey, val := range temps {
		key := strings.TrimSpace(rawKey)
		if key == "" || math.IsNaN(val) || math.IsInf(val, 0) || val < -273.15 || val > 200.0 {
			continue
		}
		if cleanTemps == nil {
			cleanTemps = make(map[string]float64, len(temps))
		}
		cleanTemps[key] = val
		if peakTemp == nil || val > *peakTemp {
			v := val
			peakTemp = &v
		}
	}

	var cleanFreqs map[string]float64
	var freqVals []float64
	for rawKey, val := range freqs {
		key := strings.TrimSpace(rawKey)
		if key == "" || math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
			continue
		}
		if cleanFreqs == nil {
			cleanFreqs = make(map[string]float64, len(freqs))
		}
		cleanFreqs[key] = val
		freqVals = append(freqVals, val)
	}

	var medianFreq *float64
	if len(freqVals) > 0 {
		slices.Sort(freqVals)
		mid := len(freqVals) / 2
		var m float64
		if len(freqVals)%2 == 1 {
			m = freqVals[mid]
		} else {
			m = (freqVals[mid-1] + freqVals[mid]) / 2.0
		}
		medianFreq = &m
	}

	available := len(cleanTemps) > 0 || len(cleanFreqs) > 0
	if !available {
		return ThermalReading{}
	}
	return ThermalReading{
		Available:       true,
		Source:          strings.TrimSpace(source),
		PeakTempC:       peakTemp,
		SensorTemps:     cleanTemps,
		TempSensorCount: len(cleanTemps),
		MedianFreqHz:    medianFreq,
		SensorFreqs:     cleanFreqs,
		FreqSensorCount: len(cleanFreqs),
	}
}

func parseThermalFloat(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case int32:
		f = float64(n)
	case uint:
		f = float64(n)
	case uint64:
		f = float64(n)
	case uint32:
		f = float64(n)
	case json.Number:
		parsed, err := strconv.ParseFloat(n.String(), 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func extractMacOSSamples(samples []map[string]any) map[string]float64 {
	var temps map[string]float64
	for _, row := range samples {
		if asString(row["metric_name"]) != "temperature" || row["missing_reason"] != nil {
			continue
		}
		val, ok := parseThermalFloat(row["value"])
		if !ok || val < -273.15 || val > 200.0 {
			continue
		}
		src := strings.TrimSpace(asString(row["source"]))
		if src == "" {
			continue
		}
		if temps == nil {
			temps = make(map[string]float64, len(samples))
		}
		temps[src] = val
	}
	return temps
}

func extractLinuxSamples(samples []map[string]any) (map[string]float64, map[string]float64) {
	var temps map[string]float64
	var freqs map[string]float64
	hasHardwareFreq := map[string]bool{}
	for _, row := range samples {
		if row["missing_reason"] != nil {
			continue
		}
		metric := asString(row["metric_name"])
		src := strings.TrimSpace(asString(row["source"]))
		if src == "" {
			continue
		}
		val, ok := parseThermalFloat(row["value"])
		if !ok {
			continue
		}
		switch metric {
		case "temperature":
			if val < -273.15 || val > 200.0 {
				continue
			}
			if temps == nil {
				temps = map[string]float64{}
			}
			temps[src] = val
		case "frequency":
			if val <= 0 {
				continue
			}
			key, isHardware := LinuxFreqPolicyKey(src)
			if key == "" {
				continue
			}
			if freqs == nil {
				freqs = map[string]float64{}
			}
			if isHardware {
				hasHardwareFreq[key] = true
				freqs[key] = val
			} else if !hasHardwareFreq[key] {
				freqs[key] = val
			}
		}
	}
	return temps, freqs
}

func extractLinuxPolicyMaxFreqs(snap map[string]any) map[string]float64 {
	if snap == nil {
		return nil
	}
	policies := asMapSlice(snap["policies"])
	if len(policies) == 0 {
		return nil
	}
	var freqs map[string]float64
	for _, pol := range policies {
		pid := strings.TrimSpace(asString(pol["policy_id"]))
		if pid == "" {
			continue
		}
		khz, ok := parseThermalFloat(pol["scaling_max_freq"])
		if !ok || khz <= 0 {
			continue
		}
		if freqs == nil {
			freqs = make(map[string]float64, len(policies))
		}
		freqs["devices/system/cpu/cpufreq/"+pid] = khz * 1000.0
	}
	return freqs
}

func extractNvidiaGPUTemps(snap map[string]any) map[string]float64 {
	if snap == nil || asString(snap["status"]) != "observed" {
		return nil
	}
	devs := asMapSlice(snap["devices"])
	if len(devs) == 0 {
		return nil
	}
	var temps map[string]float64
	for i, dev := range devs {
		val, ok := parseThermalFloat(dev["temperature_c"])
		if !ok || val < -273.15 || val > 200.0 {
			continue
		}
		idx := asInt64Default(dev["index"], int64(i))
		if idx < 0 {
			idx = int64(i)
		}
		if temps == nil {
			temps = make(map[string]float64, len(devs))
		}
		temps[fmt.Sprintf("nvidia:gpu%d", idx)] = val
	}
	return temps
}

func sampleNvidiaGPUTemps(ctx context.Context) map[string]float64 {
	baseCtx := ctxOrBg(ctx)
	if baseCtx.Err() != nil {
		return nil
	}
	return extractNvidiaGPUTemps(NVIDIASnapshotFresh(baseCtx))
}
