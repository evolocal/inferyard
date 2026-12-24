package version

import "testing"

func TestNInferCalverAndLegacyComparison(t *testing.T) {
	cases := []struct {
		raw   string
		ok    bool
		major int
		minor int
	}{
		{"2026-12-24.4", true, 20261224, 4},
		{"2026-12-24.4+a6d1d22", true, 20261224, 4},
		{"ninfer-serve 2026-12-24.3+11eed3b", true, 20261224, 3},
		{"2026-12-24", true, 20261224, 0},
		{"0.19.ninfer1", true, 0, 19},
		{"2026-13-01.1", false, 0, 0},
		{"2026-12-32.1", false, 0, 0},
	}
	for _, tc := range cases {
		got, ok := ParseSemverVersion(tc.raw)
		if ok != tc.ok {
			t.Fatalf("ParseSemverVersion(%q) ok=%v, want %v", tc.raw, ok, tc.ok)
		}
		if ok && (got.Major != tc.major || got.Minor != tc.minor) {
			t.Fatalf("ParseSemverVersion(%q) = %+v, want Major=%d Minor=%d", tc.raw, got, tc.major, tc.minor)
		}
		if IsKnownEngineVersion(tc.raw) != tc.ok {
			t.Fatalf("IsKnownEngineVersion(%q) = %v, want %v", tc.raw, !tc.ok, tc.ok)
		}
	}

	cmps := []struct {
		a, b string
		want int
	}{
		{"0.19.ninfer1", "2026-12-24.4", -1},
		{"2026-12-24.3+11eed3b", "2026-12-24.4", -1},
		{"2026-12-24.4+a6d1d22", "2026-12-24.4", 0},
		{"ninfer-serve 2026-12-24.4+a6d1d22", "2026-12-24.4", 0},
		{"2026-12-25.1", "2026-12-24.4", 1},
	}
	for _, tc := range cmps {
		got, ok := CompareEngineVersions(tc.a, tc.b)
		if !ok || got != tc.want {
			t.Fatalf("CompareEngineVersions(%q, %q) = (%d, %v), want (%d, true)", tc.a, tc.b, got, ok, tc.want)
		}
	}
}
