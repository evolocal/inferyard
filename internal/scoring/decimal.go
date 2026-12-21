package scoring

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// ParseExactRat parses a finite decimal string (optional sign, fraction, exponent)
// into an exact *big.Rat.
func ParseExactRat(raw string) (*big.Rat, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty decimal")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || c == '.' || c == '+' || c == '-' || c == 'e' || c == 'E') {
			return nil, fmt.Errorf("invalid decimal %q", raw)
		}
	}
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		if err != nil || exp > 100000 || exp < -100000 {
			return nil, fmt.Errorf("decimal exponent out of range in %q", raw)
		}
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("invalid decimal %q", raw)
	}
	return r, nil
}

// WithinTolerance checks expected - tol <= actual <= expected + tol where
// tol = max(absTol, relTol * |expected|) using exact rational arithmetic.
func WithinTolerance(actual, expected, absTol, relTol *big.Rat) bool {
	absExp := new(big.Rat).Abs(expected)
	relBound := new(big.Rat).Mul(relTol, absExp)
	tol := new(big.Rat).Set(absTol)
	if relBound.Cmp(tol) > 0 {
		tol.Set(relBound)
	}
	low := new(big.Rat).Sub(expected, tol)
	high := new(big.Rat).Add(expected, tol)
	return actual.Cmp(low) >= 0 && actual.Cmp(high) <= 0
}
