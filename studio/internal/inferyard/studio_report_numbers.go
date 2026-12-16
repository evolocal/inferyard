package inferyard

import (
	"math"
	"strconv"
)

const scalarSlabChunk = 64

var pow10Table = [...]float64{
	1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10,
	1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19, 1e20, 1e21, 1e22,
}

func (s *studioJSONScanner) allocInt64(v int64) *int64 {
	if len(s.intSlab) == 0 {
		s.intSlab = make([]int64, scalarSlabChunk)
	}
	p := &s.intSlab[0]
	*p = v
	s.intSlab = s.intSlab[1:]
	return p
}

func (s *studioJSONScanner) allocFloat64(v float64) *float64 {
	if len(s.floatSlab) == 0 {
		s.floatSlab = make([]float64, scalarSlabChunk)
	}
	p := &s.floatSlab[0]
	*p = v
	s.floatSlab = s.floatSlab[1:]
	return p
}

func (s *studioJSONScanner) readInt64(pos bool) (int64, error) {
	s.skipWS()
	data := s.data
	if s.pos >= len(data) {
		return 0, errInvalidStudioReport
	}
	if data[s.pos] == '-' {
		s.pos++
		if s.pos < len(data) && data[s.pos] == '0' {
			s.pos++
			if s.pos < len(data) {
				next := data[s.pos]
				if (next >= '0' && next <= '9') || next == '.' || next == 'e' || next == 'E' {
					return 0, errInvalidStudioReport
				}
			}
			if pos {
				return 0, errInvalidStudioReport
			}
			return 0, nil
		}
		return 0, errInvalidStudioReport
	}
	c := data[s.pos]
	if c == '0' {
		s.pos++
		if s.pos < len(data) {
			next := data[s.pos]
			if (next >= '0' && next <= '9') || next == '.' || next == 'e' || next == 'E' {
				return 0, errInvalidStudioReport
			}
		}
		if pos {
			return 0, errInvalidStudioReport
		}
		return 0, nil
	}
	if c < '1' || c > '9' {
		return 0, errInvalidStudioReport
	}
	val := uint64(c - '0')
	i := s.pos + 1
	for i < len(data) {
		d := data[i]
		if d < '0' || d > '9' {
			if d == '.' || d == 'e' || d == 'E' {
				return 0, errInvalidStudioReport
			}
			break
		}
		digit := uint64(d - '0')
		if val > (math.MaxInt64-digit)/10 {
			return 0, errInvalidStudioReport
		}
		val = val*10 + digit
		i++
	}
	s.pos = i
	return int64(val), nil
}

func (s *studioJSONScanner) readInt64Ptr(pos bool) (*int64, error) {
	v, err := s.readInt64(pos)
	if err != nil {
		return nil, err
	}
	return s.allocInt64(v), nil
}

func (s *studioJSONScanner) readNullableInt64(pos bool) (*int64, error) {
	s.skipWS()
	if s.consumeNull() {
		return nil, nil
	}
	return s.readInt64Ptr(pos)
}

func (s *studioJSONScanner) readFloat64() (float64, error) {
	s.skipWS()
	data := s.data
	start := s.pos
	if start >= len(data) {
		return 0, errInvalidStudioReport
	}
	i := start
	neg := false
	if data[i] == '-' {
		neg = true
		i++
		if i >= len(data) {
			return 0, errInvalidStudioReport
		}
	}
	exact := !neg
	var mantissa uint64
	sigDigits := 0
	c := data[i]
	if c == '0' {
		i++
		if i < len(data) && data[i] >= '0' && data[i] <= '9' {
			return 0, errInvalidStudioReport
		}
	} else if c >= '1' && c <= '9' {
		mantissa = uint64(c - '0')
		sigDigits = 1
		i++
		for i < len(data) {
			d := data[i]
			if d < '0' || d > '9' {
				break
			}
			if sigDigits < 15 {
				mantissa = mantissa*10 + uint64(d-'0')
				sigDigits++
			} else {
				exact = false
			}
			i++
		}
	} else {
		return 0, errInvalidStudioReport
	}

	fracDigits := 0
	if i < len(data) && data[i] == '.' {
		i++
		fracStart := i
		for i < len(data) {
			d := data[i]
			if d < '0' || d > '9' {
				break
			}
			if exact {
				if sigDigits == 0 && d == '0' {
					fracDigits++
				} else if sigDigits < 15 {
					mantissa = mantissa*10 + uint64(d-'0')
					sigDigits++
					fracDigits++
				} else {
					exact = false
				}
			}
			i++
		}
		if i == fracStart {
			return 0, errInvalidStudioReport
		}
		if fracDigits > 22 {
			exact = false
		}
	}

	if i < len(data) && (data[i] == 'e' || data[i] == 'E') {
		exact = false
		i++
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		expStart := i
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
		if i == expStart {
			return 0, errInvalidStudioReport
		}
	}

	s.pos = i
	if exact {
		if fracDigits == 0 {
			return float64(mantissa), nil
		}
		return float64(mantissa) / pow10Table[fracDigits], nil
	}
	v, err := strconv.ParseFloat(string(data[start:i]), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, errInvalidStudioReport
	}
	return v, nil
}

func (s *studioJSONScanner) readNullableFloat64() (*float64, error) {
	s.skipWS()
	if s.consumeNull() {
		return nil, nil
	}
	v, err := s.readFloat64()
	if err != nil {
		return nil, err
	}
	return s.allocFloat64(v), nil
}

func internKnownStudioString(b []byte) (string, bool) {
	if len(b) > 24 {
		return "", false
	}
	switch string(b) {
	case "completed":
		return "completed", true
	case "failed":
		return "failed", true
	case "cancelled":
		return "cancelled", true
	case "invalid":
		return "invalid", true
	case "not_executed":
		return "not_executed", true
	case "pass":
		return "pass", true
	case "fail":
		return "fail", true
	case "unscorable":
		return "unscorable", true
	case "not_applicable":
		return "not_applicable", true
	case "not_scored":
		return "not_scored", true
	case "cpu":
		return "cpu", true
	case "cuda":
		return "cuda", true
	case "hip":
		return "hip", true
	case "metal":
		return "metal", true
	case "instruction":
		return "instruction", true
	case "extraction":
		return "extraction", true
	case "qa":
		return "qa", true
	case "math":
		return "math", true
	case "classification":
		return "classification", true
	case "structured":
		return "structured", true
	case "os_windows":
		return "os_windows", true
	case "os_linux":
		return "os_linux", true
	case "os_macos":
		return "os_macos", true
	case "ok":
		return "ok", true
	case "not_found":
		return "not_found", true
	case "malformed":
		return "malformed", true
	case "too_large":
		return "too_large", true
	case StudioReportKind:
		return StudioReportKind, true
	case "no_samples":
		return "no_samples", true
	case "insufficient_samples":
		return "insufficient_samples", true
	default:
		return "", false
	}
}
