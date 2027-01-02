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

func TestPEP440DevAndPrereleaseEngineVersions(t *testing.T) {
	cases := []struct {
		raw       string
		ok        bool
		wantPre   string
		strictSem bool
	}{
		{"0.8.10.dev1", true, "dev.1", false},
		{"v0.8.10.dev12", true, "dev.12", false},
		{"0.8.6rc2", true, "rc.2", false},
		{"0.8.6a1", true, "a.1", false},
		{"0.8.6b2", true, "b.2", false},
		{"0.8.10", true, "", true},
		{"0.8.10.post1", true, "", false},
	}
	for _, tc := range cases {
		got, ok := ParseSemverVersion(tc.raw)
		if ok != tc.ok || (ok && got.Pre != tc.wantPre) {
			t.Fatalf("ParseSemverVersion(%q) = (%+v, %v), want pre=%q ok=%v", tc.raw, got, ok, tc.wantPre, tc.ok)
		}
		if _, strictOK := ParseSemver(tc.raw); strictOK != tc.strictSem {
			t.Fatalf("ParseSemver(%q) = %v, want %v", tc.raw, strictOK, tc.strictSem)
		}
	}

	cmps := []struct {
		a, b string
		want int
	}{
		{"0.8.7", "0.8.10.dev1", -1},
		{"0.8.9", "0.8.10.dev1", -1},
		{"0.8.10.dev1", "0.8.10.dev1", 0},
		{"0.8.10.dev1", "0.8.10.dev2", -1},
		{"0.8.10.dev2", "0.8.10.dev10", -1},
		{"0.8.10.dev1", "0.8.10a1", -1},
		{"0.8.10a1", "0.8.10-alpha.1", 0},
		{"0.8.10a1", "0.8.10-alpha.2", -1},
		{"0.8.10-alpha.2", "0.8.10a1", 1},
		{"0.8.10a1", "0.8.10b1", -1},
		{"0.8.10-beta.1", "0.8.10b1", 0},
		{"0.8.10-beta.1", "0.8.10b2", -1},
		{"0.8.10b2", "0.8.10-beta.1", 1},
		{"0.8.10b1", "0.8.10rc1", -1},
		{"0.8.10rc1", "0.8.10", -1},
		{"0.8.10.dev1", "0.8.10", -1},
		{"0.8.10", "0.8.10.dev1", 1},
		{"0.8.10", "0.8.10.post1", -1},
		{"1.0.0-a.14", "1.0.0-a.14.post1", -1},
		{"1.0.0-a.14.post1", "1.0.0-a.14.post2", -1},
		{"1.0.0-a.14.post2", "1.0.0-a.14.post1", 1},
		{"1.0.0-a.14.post1", "1.0.0a14.post1", 0},
	}
	for _, tc := range cmps {
		got, ok := CompareEngineVersions(tc.a, tc.b)
		if !ok || got != tc.want {
			t.Fatalf("CompareEngineVersions(%q, %q) = (%d, %v), want (%d, true)", tc.a, tc.b, got, ok, tc.want)
		}
	}
}
