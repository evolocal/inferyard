package store

import (
	"fmt"
	"math"
)

type floatField struct {
	name string
	val  *float64
}

func validateFiniteFloats(fields ...floatField) error {
	for _, f := range fields {
		if f.val != nil && (math.IsNaN(*f.val) || math.IsInf(*f.val, 0)) {
			return fmt.Errorf("store: %s must be finite, got %v", f.name, *f.val)
		}
	}
	return nil
}

func IsValidHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		if c := s[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
