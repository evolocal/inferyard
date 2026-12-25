package bundles

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

func sampleExternalCase(id string) map[string]any {
	return map[string]any{
		"case_id": id,
		"prompt":  "hello",
		"nested":  map[string]any{"score": 1},
	}
}

func TestIsExternalName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{name: "ext:custom", want: true},
		{name: "ext:my.suite_v1-beta", want: true},
		{name: "ext:", want: true},
		{name: "zh-core", want: false},
		{name: "EXT:custom", want: false},
		{name: " custom", want: false},
		{name: "", want: false},
	}
	for _, tc := range tests {
		if got := IsExternalName(tc.name); got != tc.want {
			t.Errorf("IsExternalName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSetExternalSuitesValidationAndConflicts(t *testing.T) {
	t.Cleanup(func() { SetExternalSuites(nil) })

	builtins, err := BundleNames()
	if err != nil || len(builtins) == 0 {
		t.Fatalf("BundleNames() failed: names=%v err=%v", builtins, err)
	}
	builtinName := builtins[0]

	// Pick a built-in bundle_id from embedded bundles to verify bundle_id conflict check.
	var builtinID string
	for bid := range loadBundleIDIndex() {
		builtinID = bid
		break
	}

	loader := func(context.Context) ([]map[string]any, error) {
		return []map[string]any{sampleExternalCase("lazy-1")}, nil
	}

	longSuffix := strings.Repeat("a", 41) // exceeds [a-z0-9][a-z0-9._-]{0,39} (max 40)
	maxSuffix := strings.Repeat("a", 40)

	errs := SetExternalSuites([]ExternalSuite{
		// Valid inline-cases suite
		{
			Name:          "ext:zeta.v1",
			Version:       "1.0.0",
			DisplayName:   "Zeta Eval",
			Description:   "External zeta suite",
			Tags:          []string{"custom", "code"},
			ScorerVersion: "ext-scorer.v1",
			NeedsJudge:    true,
			Cases:         []map[string]any{sampleExternalCase("z1")},
		},
		// Valid lazy-loader suite at max suffix length
		{
			Name:      "ext:" + maxSuffix,
			Version:   "2.0.0",
			LoadCases: loader,
		},
		// Duplicate of ext:zeta.v1 -> rejected
		{
			Name:    "ext:zeta.v1",
			Version: "9.9.9",
			Cases:   []map[string]any{sampleExternalCase("dup")},
		},
		// Missing ext: prefix -> rejected
		{
			Name:    "custom-suite",
			Version: "1.0.0",
			Cases:   []map[string]any{sampleExternalCase("c1")},
		},
		// Built-in bundle name conflict -> rejected
		{
			Name:    builtinName,
			Version: "1.0.0",
			Cases:   []map[string]any{sampleExternalCase("b1")},
		},
		// Empty suffix -> rejected
		{
			Name:    "ext:",
			Version: "1.0.0",
			Cases:   []map[string]any{sampleExternalCase("e1")},
		},
		// Uppercase -> rejected
		{
			Name:    "ext:UpperCase",
			Version: "1.0.0",
			Cases:   []map[string]any{sampleExternalCase("u1")},
		},
		// Bad leading character after ext: -> rejected
		{
			Name:    "ext:-bad-start",
			Version: "1.0.0",
			Cases:   []map[string]any{sampleExternalCase("s1")},
		},
		// Too long suffix -> rejected
		{
			Name:    "ext:" + longSuffix,
			Version: "1.0.0",
			Cases:   []map[string]any{sampleExternalCase("l1")},
		},
		// Empty version -> rejected
		{
			Name:    "ext:no-version",
			Version: "   ",
			Cases:   []map[string]any{sampleExternalCase("v1")},
		},
		// Missing both Cases and LoadCases -> rejected
		{
			Name:    "ext:empty-cases",
			Version: "1.0.0",
		},
	})

	if len(errs) != 9 {
		t.Fatalf("expected 9 validation errors, got %d: %v", len(errs), errs)
	}

	if builtinID != "" {
		idErrs := SetExternalSuites([]ExternalSuite{
			{Name: builtinID, Version: "1.0.0", Cases: []map[string]any{sampleExternalCase("id1")}},
			{Name: "ext:zeta.v1", Version: "1.0.0", Tags: []string{"custom"}, Cases: []map[string]any{sampleExternalCase("z1")}},
			{Name: "ext:" + maxSuffix, Version: "2.0.0", LoadCases: loader},
		})
		if len(idErrs) != 1 || !strings.Contains(idErrs[0].Error(), "built-in") {
			t.Fatalf("expected built-in bundle_id conflict error, got %v", idErrs)
		}
	}

	wantNames := []string{"ext:" + maxSuffix, "ext:zeta.v1"}
	if got := ExternalSuiteNames(); !slices.Equal(got, wantNames) {
		t.Fatalf("ExternalSuiteNames() = %v, want %v", got, wantNames)
	}

	gotSuites := ExternalSuites()
	if len(gotSuites) != 2 {
		t.Fatalf("ExternalSuites() len = %d, want 2", len(gotSuites))
	}
	if gotSuites[0].Name != "ext:"+maxSuffix || gotSuites[1].Name != "ext:zeta.v1" {
		t.Fatalf("ExternalSuites() not sorted: %q, %q", gotSuites[0].Name, gotSuites[1].Name)
	}
	if gotSuites[1].Version != "1.0.0" {
		t.Fatalf("duplicate overwrote original version: got %q, want 1.0.0", gotSuites[1].Version)
	}

	// Verify deep copy isolation on returned values.
	gotSuites[1].Tags[0] = "mutated"
	gotSuites[1].Cases[0]["prompt"] = "mutated"
	gotSuites[1].Cases[0]["nested"].(map[string]any)["score"] = 999

	looked, ok := LookupExternalSuite("ext:zeta.v1")
	if !ok {
		t.Fatal("LookupExternalSuite(ext:zeta.v1) returned false")
	}
	if looked.Tags[0] != "custom" || looked.Cases[0]["prompt"] != "hello" {
		t.Fatalf("returned copy mutation leaked into registry: %+v", looked)
	}
	if looked.Cases[0]["nested"].(map[string]any)["score"] != 1 {
		t.Fatalf("nested map mutation leaked into registry: %+v", looked.Cases[0]["nested"])
	}

	if _, ok := LookupExternalSuite("ext:missing"); ok {
		t.Fatal("LookupExternalSuite(ext:missing) unexpectedly succeeded")
	}

	// Clearing with nil and empty slice.
	if clearErrs := SetExternalSuites(nil); len(clearErrs) != 0 {
		t.Fatalf("SetExternalSuites(nil) returned errors: %v", clearErrs)
	}
	if got := ExternalSuiteNames(); len(got) != 0 {
		t.Fatalf("expected empty names after clear, got %v", got)
	}
	if got := ExternalSuites(); len(got) != 0 {
		t.Fatalf("expected empty suites after clear, got %v", got)
	}
}

func TestExternalSuitesDoNotPolluteBuiltins(t *testing.T) {
	t.Cleanup(func() { SetExternalSuites(nil) })

	baseNames, err := BundleNames()
	if err != nil {
		t.Fatalf("BundleNames: %v", err)
	}
	baseDefaults, err := DefaultBundles()
	if err != nil {
		t.Fatalf("DefaultBundles: %v", err)
	}
	baseWorkspace, err := WorkspaceBundles()
	if err != nil {
		t.Fatalf("WorkspaceBundles: %v", err)
	}
	baseEntries, err := Entries()
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	baseMajors := SuiteMajorVersions()

	errs := SetExternalSuites([]ExternalSuite{
		{
			Name:        "ext:bench-alpha",
			Version:     "3.1.0",
			DisplayName: "Bench Alpha",
			Tags:        []string{"quality", "agent"},
			Cases:       []map[string]any{sampleExternalCase("a1")},
		},
		{
			Name:    "ext:bench-beta",
			Version: "1.0.0",
			Cases:   []map[string]any{sampleExternalCase("b1")},
		},
	})
	if len(errs) != 0 {
		t.Fatalf("SetExternalSuites errors: %v", errs)
	}

	gotNames, err := BundleNames()
	if err != nil || !slices.Equal(gotNames, baseNames) {
		t.Fatalf("BundleNames polluted: got %v (err %v), want %v", gotNames, err, baseNames)
	}
	gotDefaults, err := DefaultBundles()
	if err != nil || !slices.Equal(gotDefaults, baseDefaults) {
		t.Fatalf("DefaultBundles polluted: got %v (err %v), want %v", gotDefaults, err, baseDefaults)
	}
	gotWorkspace, err := WorkspaceBundles()
	if err != nil || !slices.Equal(gotWorkspace, baseWorkspace) {
		t.Fatalf("WorkspaceBundles polluted: got %v (err %v), want %v", gotWorkspace, err, baseWorkspace)
	}
	gotEntries, err := Entries()
	if err != nil || len(gotEntries) != len(baseEntries) {
		t.Fatalf("Entries polluted: len=%d (err %v), want %d", len(gotEntries), err, len(baseEntries))
	}
	gotMajors := SuiteMajorVersions()
	if len(gotMajors) != len(baseMajors) {
		t.Fatalf("SuiteMajorVersions polluted: got %v, want %v", gotMajors, baseMajors)
	}
	for k, v := range baseMajors {
		if gotMajors[k] != v {
			t.Fatalf("SuiteMajorVersions[%q] = %d, want %d", k, gotMajors[k], v)
		}
	}
	if _, exists := gotMajors["ext:bench-alpha"]; exists {
		t.Fatal("SuiteMajorVersions unexpectedly contains ext:bench-alpha")
	}
	if entry := CatalogEntry("ext:bench-alpha"); entry != nil {
		t.Fatalf("CatalogEntry(ext:bench-alpha) = %v, want nil", entry)
	}
	if _, _, _, err := ResolveSpec("ext:bench-alpha"); err == nil {
		t.Fatal("ResolveSpec(ext:bench-alpha) unexpectedly succeeded")
	}
}

func TestExternalSuitesConcurrentRace(t *testing.T) {
	t.Cleanup(func() { SetExternalSuites(nil) })

	const workers = 8
	const iters = 60

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				if i%3 == 0 {
					SetExternalSuites([]ExternalSuite{
						{
							Name:    fmt.Sprintf("ext:suite-%d", id%4),
							Version: fmt.Sprintf("1.%d.0", i),
							Tags:    []string{"race"},
							Cases:   []map[string]any{sampleExternalCase(fmt.Sprintf("c-%d-%d", id, i))},
						},
					})
				} else if i%7 == 0 {
					SetExternalSuites(nil)
				}
				for _, s := range ExternalSuites() {
					if len(s.Tags) > 0 {
						s.Tags[0] = "caller-write"
					}
					if len(s.Cases) > 0 {
						s.Cases[0]["prompt"] = "caller-write"
					}
				}
				_, _ = LookupExternalSuite("ext:suite-0")
				_ = ExternalSuiteNames()
			}
		}(w)
	}
	wg.Wait()
}
