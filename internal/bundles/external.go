package bundles

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
)

// ExternalPrefix namespaces read-only third-party benchmark suites so they
// remain strictly separated from built-in official InferYard suites.
const ExternalPrefix = "ext:"

var externalNameRe = regexp.MustCompile("^ext:[a-z0-9][a-z0-9._-]{0,39}$")

// ExternalSuite describes a read-only external benchmark suite registered
// outside the embedded official catalog.
type ExternalSuite struct {
	Name          string
	Version       string
	DisplayName   string
	Description   string
	Tags          []string
	ScorerVersion string
	NeedsJudge    bool
	Cases         []map[string]any
	LoadCases     func(ctx context.Context) ([]map[string]any, error)
}

type externalSuiteTable struct {
	byName map[string]ExternalSuite
	sorted []string
}

var externalSuites atomic.Pointer[externalSuiteTable]

// IsExternalName reports whether name carries the external suite prefix ("ext:").
func IsExternalName(name string) bool {
	return strings.HasPrefix(name, ExternalPrefix)
}

// SetExternalSuites atomically replaces the registered external suites table.
// Passing nil or an empty slice clears all external suites.
//
// Each suite must have a valid ext: name, must not conflict with any built-in
// bundle name/ID or earlier duplicate in the slice, must declare a non-empty
// Version, and must supply either inline Cases or a LoadCases loader. Invalid
// entries are skipped and reported in the returned error slice while valid
// entries are published atomically.
func SetExternalSuites(suites []ExternalSuite) []error {
	if len(suites) == 0 {
		externalSuites.Store(nil)
		return nil
	}

	builtins := builtinBundleNameSet()
	byName := make(map[string]ExternalSuite, len(suites))
	sorted := make([]string, 0, len(suites))
	var errs []error

	for _, suite := range suites {
		if _, conflict := builtins[suite.Name]; conflict {
			errs = append(errs, fmt.Errorf("bundles: external suite %q conflicts with built-in bundle", suite.Name))
			continue
		}
		if !externalNameRe.MatchString(suite.Name) {
			errs = append(errs, fmt.Errorf("bundles: invalid external suite name %q (must match %s)", suite.Name, externalNameRe.String()))
			continue
		}
		if _, dup := byName[suite.Name]; dup {
			errs = append(errs, fmt.Errorf("bundles: duplicate external suite %q", suite.Name))
			continue
		}
		if strings.TrimSpace(suite.Version) == "" {
			errs = append(errs, fmt.Errorf("bundles: external suite %q requires non-empty Version", suite.Name))
			continue
		}
		if len(suite.Cases) == 0 && suite.LoadCases == nil {
			errs = append(errs, fmt.Errorf("bundles: external suite %q must provide Cases or LoadCases", suite.Name))
			continue
		}
		byName[suite.Name] = cloneExternalSuite(suite)
		sorted = append(sorted, suite.Name)
	}

	if len(byName) == 0 {
		externalSuites.Store(nil)
		return errs
	}

	slices.Sort(sorted)
	externalSuites.Store(&externalSuiteTable{
		byName: byName,
		sorted: sorted,
	})
	return errs
}

// ExternalSuites returns deep copies of all registered external suites sorted by Name.
func ExternalSuites() []ExternalSuite {
	tbl := externalSuites.Load()
	if tbl == nil || len(tbl.sorted) == 0 {
		return nil
	}
	out := make([]ExternalSuite, 0, len(tbl.sorted))
	for _, name := range tbl.sorted {
		out = append(out, cloneExternalSuite(tbl.byName[name]))
	}
	return out
}

// LookupExternalSuite looks up a registered external suite by exact name and returns a copy.
func LookupExternalSuite(name string) (ExternalSuite, bool) {
	tbl := externalSuites.Load()
	if tbl == nil {
		return ExternalSuite{}, false
	}
	suite, ok := tbl.byName[name]
	if !ok {
		return ExternalSuite{}, false
	}
	return cloneExternalSuite(suite), true
}

// ExternalSuiteNames returns a sorted copy of all registered external suite names.
func ExternalSuiteNames() []string {
	tbl := externalSuites.Load()
	if tbl == nil || len(tbl.sorted) == 0 {
		return nil
	}
	return slices.Clone(tbl.sorted)
}

func builtinBundleNameSet() map[string]struct{} {
	names := map[string]struct{}{}
	if _, entries, err := loadCatalogOnce(); err == nil {
		for _, entry := range entries {
			if n, ok := entry["name"].(string); ok && n != "" {
				names[n] = struct{}{}
			}
		}
	}
	for bid := range loadBundleIDIndex() {
		if bid != "" {
			names[bid] = struct{}{}
		}
	}
	return names
}

func cloneExternalSuite(s ExternalSuite) ExternalSuite {
	out := s
	out.Tags = slices.Clone(s.Tags)
	if len(s.Cases) > 0 {
		out.Cases = make([]map[string]any, len(s.Cases))
		for i, c := range s.Cases {
			out.Cases[i] = deepCopyMap(c)
		}
	} else if s.Cases != nil {
		out.Cases = []map[string]any{}
	}
	return out
}
