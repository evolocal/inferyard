package engine

import (
	"fmt"
	"regexp"
	"strings"
)

// canonicalIDPattern matches website-2 community submission regex and stays
// within the 40-char MCP query limit (website-2/src/modules/agent-ready/mcp.ts).
var canonicalIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

// NormalizeID trims and lowercases an engine family or alias identifier.
func NormalizeID(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// IsValidCanonicalID reports whether id conforms to the cross-repo canonical
// engine identifier contract (lowercase ASCII, 1..40 chars).
func IsValidCanonicalID(id string) bool {
	return canonicalIDPattern.MatchString(id)
}

// ValidateDriver checks structural invariants before registering a driver.
func ValidateDriver(d Driver) error {
	if d == nil {
		return fmt.Errorf("engine: cannot register nil driver")
	}
	id := d.ID()
	if !IsValidCanonicalID(id) {
		return fmt.Errorf("engine: invalid canonical driver id %q (must match %s)", id, canonicalIDPattern.String())
	}
	meta := d.Meta()
	if meta.ID != "" && meta.ID != id {
		return fmt.Errorf("engine: driver %q metadata ID mismatch (%q)", id, meta.ID)
	}
	if strings.TrimSpace(meta.DisplayName) == "" {
		return fmt.Errorf("engine: driver %q must declare a non-empty DisplayName", id)
	}
	proto := d.Protocol()
	if strings.TrimSpace(proto.DefaultAdapterID) == "" {
		return fmt.Errorf("engine: driver %q must declare a non-empty DefaultAdapterID", id)
	}
	for _, alias := range d.Aliases() {
		norm := NormalizeID(alias)
		if norm == "" {
			return fmt.Errorf("engine: driver %q has blank alias", id)
		}
		if norm == id {
			return fmt.Errorf("engine: driver %q alias %q duplicates its own ID", id, alias)
		}
	}
	return nil
}

// As checks whether driver d implements an optional capability interface T.
func As[T any](d Driver) (T, bool) {
	if d == nil {
		var zero T
		return zero, false
	}
	v, ok := d.(T)
	return v, ok
}
