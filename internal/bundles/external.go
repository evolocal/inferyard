package bundles

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
)

const ExternalPrefix = "ext:"

var externalNameRe = regexp.MustCompile("^ext:[a-z0-9][a-z0-9._-]{0,39}$")

type ExternalSuite struct {
	Name             string
	Version          string
	DisplayName      string
	Description      string
	PredictsWorkload string
	Tags             []string
	ScorerVersion    string
	NeedsJudge       bool
	Cases            []map[string]any
	LoadCases        func(ctx context.Context) ([]map[string]any, error)
}

type externalSuiteTable struct {
	byName map[string]ExternalSuite
	sorted []string
}

var externalSuites atomic.Pointer[externalSuiteTable]

func IsExternalName(name string) bool {
	return strings.HasPrefix(name, ExternalPrefix)
}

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
		if strings.TrimSpace(suite.PredictsWorkload) == "" {
			errs = append(errs, fmt.Errorf("bundles: external suite %q requires non-empty PredictsWorkload", suite.Name))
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
