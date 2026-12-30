package community

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
)

const maxRoundedInt64Float = float64(uint64(1) << 63)

type optionalRoundedInt64 struct {
	set bool
	val *int64
}

func (o *optionalRoundedInt64) UnmarshalJSON(data []byte) error {
	o.set = true
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		o.val = nil
		return nil
	}
	if trimmed[0] == '"' {
		return errors.New("expected JSON number for memory bytes")
	}
	if !bytes.ContainsAny(trimmed, ".eE") {
		n, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return err
		}
		if n < 0 {
			return errors.New("negative memory bytes not allowed")
		}
		o.val = &n
		return nil
	}
	f, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil {
		return err
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f >= maxRoundedInt64Float {
		return errors.New("invalid memory bytes number")
	}
	rounded := math.Round(f)
	if math.IsNaN(rounded) || math.IsInf(rounded, 0) || rounded < 0 || rounded >= maxRoundedInt64Float {
		return errors.New("invalid rounded memory bytes number")
	}
	n := int64(rounded)
	o.val = &n
	return nil
}

func (a *AggregateEntry) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	type alias AggregateEntry
	aux := struct {
		*alias
		MedianPeakMemBytes    optionalRoundedInt64 `json:"median_peak_mem_bytes"`
		MedianPeakGPUMemBytes optionalRoundedInt64 `json:"median_peak_gpu_mem_bytes"`
	}{
		alias: (*alias)(a),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.MedianPeakMemBytes.set {
		a.MedianPeakMemBytes = aux.MedianPeakMemBytes.val
	}
	if aux.MedianPeakGPUMemBytes.set {
		a.MedianPeakGPUMemBytes = aux.MedianPeakGPUMemBytes.val
	}
	return nil
}
