package inferyard

import (
	"encoding/json"
	"math"
)

func strictAnyValue(v any) bool {
	switch val := v.(type) {
	case nil, bool, string:
		return true
	case json.Number:
		f, err := val.Float64()
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return !math.IsNaN(val) && !math.IsInf(val, 0)
	case []any:
		for _, elem := range val {
			if !strictAnyValue(elem) {
				return false
			}
		}
		return true
	case map[string]any:
		for _, mv := range val {
			if !strictAnyValue(mv) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
