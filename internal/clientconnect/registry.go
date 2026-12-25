package clientconnect

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

var (
	clientIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

	registryMu    sync.RWMutex
	builtinConns  = map[string]Connector{}
	externalConns = map[string]Connector{}
)

// NormalizeID trims and lowercases a client connector identifier.
func NormalizeID(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// ValidClientID reports whether id matches the canonical client identifier contract.
func ValidClientID(id string) bool {
	return clientIDPattern.MatchString(id)
}

// ValidWireAPI reports whether wireAPI is a supported wire protocol identifier.
func ValidWireAPI(wireAPI string) bool {
	return wireAPI == WireAPIChatCompletions || wireAPI == WireAPIResponses
}

func validateConnector(c Connector) (ClientMeta, error) {
	if c == nil {
		return ClientMeta{}, errors.New("clientconnect: nil connector")
	}
	meta := c.Meta()
	if !ValidClientID(meta.ID) {
		return ClientMeta{}, fmt.Errorf("clientconnect: invalid client id %q (must match %s)", meta.ID, clientIDPattern.String())
	}
	if strings.TrimSpace(meta.DisplayName) == "" {
		return ClientMeta{}, fmt.Errorf("clientconnect: connector %q must declare a non-empty display_name", meta.ID)
	}
	if meta.WireAPI != "" && !ValidWireAPI(meta.WireAPI) {
		return ClientMeta{}, fmt.Errorf("clientconnect: connector %q unsupported wire_api %q", meta.ID, meta.WireAPI)
	}
	return meta, nil
}

// RegisterBuiltin registers a built-in client connector, rejecting duplicates.
func RegisterBuiltin(c Connector) error {
	meta, err := validateConnector(c)
	if err != nil {
		return err
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, exists := builtinConns[meta.ID]; exists {
		return fmt.Errorf("clientconnect: built-in connector %q already registered", meta.ID)
	}
	builtinConns[meta.ID] = c
	delete(externalConns, meta.ID)
	return nil
}

// SetBuiltin registers or replaces a built-in client connector cleanly.
func SetBuiltin(c Connector) error {
	meta, err := validateConnector(c)
	if err != nil {
		return err
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	builtinConns[meta.ID] = c
	delete(externalConns, meta.ID)
	return nil
}

// IsBuiltin reports whether id (case-insensitive) identifies a registered built-in connector.
func IsBuiltin(id string) bool {
	registryMu.RLock()
	defer registryMu.RUnlock()
	_, ok := builtinConns[NormalizeID(id)]
	return ok
}

// SetExternalConnectors atomically replaces all external connectors without ever overriding
// built-ins. Nil, invalid, colliding, or duplicate connectors are skipped and reported.
func SetExternalConnectors(conns []Connector) []error {
	registryMu.Lock()
	defer registryMu.Unlock()
	if len(conns) == 0 {
		externalConns = map[string]Connector{}
		return nil
	}
	next := make(map[string]Connector, len(conns))
	var errs []error
	for _, c := range conns {
		meta, err := validateConnector(c)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if _, isBuiltin := builtinConns[meta.ID]; isBuiltin {
			errs = append(errs, fmt.Errorf("clientconnect: external connector %q conflicts with built-in connector", meta.ID))
			continue
		}
		if _, dup := next[meta.ID]; dup {
			errs = append(errs, fmt.Errorf("clientconnect: duplicate external connector %q", meta.ID))
			continue
		}
		next[meta.ID] = c
	}
	externalConns = next
	return errs
}

func effectiveBuiltinPriority(meta ClientMeta) int {
	if meta.Priority > 0 {
		return meta.Priority
	}
	if meta.ID == "magpie" {
		return 10
	}
	return 100
}

// List returns all registered connectors in deterministic order: built-ins by priority
// (magpie first if registered, then dima, codex, pi, dsh, ...) followed by external
// connectors sorted by ID.
func List() []Connector {
	registryMu.RLock()
	builtins := make([]Connector, 0, len(builtinConns))
	for _, c := range builtinConns {
		builtins = append(builtins, c)
	}
	externals := make([]Connector, 0, len(externalConns))
	for _, c := range externalConns {
		externals = append(externals, c)
	}
	registryMu.RUnlock()

	slices.SortFunc(builtins, func(a, b Connector) int {
		ma, mb := a.Meta(), b.Meta()
		return cmp.Or(cmp.Compare(effectiveBuiltinPriority(ma), effectiveBuiltinPriority(mb)), strings.Compare(ma.ID, mb.ID))
	})
	slices.SortFunc(externals, func(a, b Connector) int {
		return strings.Compare(a.Meta().ID, b.Meta().ID)
	})
	out := make([]Connector, 0, len(builtins)+len(externals))
	out = append(out, builtins...)
	out = append(out, externals...)
	return out
}

// Lookup returns the registered connector matching id (case-insensitive).
func Lookup(id string) (Connector, bool) {
	norm := NormalizeID(id)
	registryMu.RLock()
	defer registryMu.RUnlock()
	if c, ok := builtinConns[norm]; ok {
		return c, true
	}
	c, ok := externalConns[norm]
	return c, ok
}

// AllStripHeaderPrefixes returns a sorted, deduplicated list of lowercase HTTP header
// prefixes to strip when forwarding local gateway requests. Always includes "x-magpie-".
func AllStripHeaderPrefixes() []string {
	seen := map[string]struct{}{
		"x-magpie-": {},
	}
	for _, c := range List() {
		for _, p := range c.Meta().StripHeaderPrefixes {
			norm := strings.ToLower(strings.TrimSpace(p))
			if norm != "" {
				seen[norm] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// IsExcludedProcess reports whether a local listening process belongs to a known client
// application (rather than an inference engine) and should be excluded from service discovery.
// Default Magpie exclusions remain active even in headless CLI runs.
func IsExcludedProcess(processName, executable string) bool {
	stem := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(processName)), ".exe")
	exeNorm := strings.ToLower(strings.TrimSpace(executable))
	exeParts := strings.FieldsFunc(exeNorm, func(r rune) bool { return r == '/' || r == '\\' })

	if matchesProcessName(stem, "magpie") || matchesMagpieExecutable(exeParts) ||
		matchesStudioProcess(stem, exeParts) {
		return true
	}

	for _, c := range List() {
		meta := c.Meta()
		for _, procPat := range meta.ProcessExcludes {
			pat := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(procPat)), ".exe")
			if pat != "" && matchesProcessName(stem, pat) {
				return true
			}
		}
		for _, exePat := range meta.ExecutableExcludes {
			if matchesExecutablePattern(exeNorm, exeParts, exePat) {
				return true
			}
		}
	}
	return false
}

func matchesStudioProcess(stem string, exeParts []string) bool {
	if matchesProcessName(stem, "inferyard-studio") || stem == "inferyard studio" {
		return true
	}
	if len(exeParts) == 0 {
		return false
	}
	if slices.Contains(exeParts, "inferyard studio.app") {
		return true
	}
	baseStem := strings.TrimSuffix(exeParts[len(exeParts)-1], ".exe")
	return matchesProcessName(baseStem, "inferyard-studio") || baseStem == "inferyard studio"
}

func matchesProcessName(stem, pat string) bool {
	if stem == "" || pat == "" {
		return false
	}
	return stem == pat ||
		strings.HasPrefix(stem, pat+"-") ||
		strings.HasPrefix(stem, pat+"_") ||
		strings.HasPrefix(stem, pat+" ")
}

func matchesMagpieExecutable(parts []string) bool {
	for i, part := range parts {
		if part == "magpie.app" || (i > 0 && part == "magpie" && (parts[i-1] == ".cache" || parts[i-1] == "application support")) {
			return true
		}
	}
	return false
}

func matchesExecutablePattern(exeNorm string, exeParts []string, rawPat string) bool {
	pat := strings.ToLower(strings.TrimSpace(rawPat))
	if pat == "" || exeNorm == "" {
		return false
	}
	if strings.ContainsAny(pat, `/\`) {
		slashExe := strings.ReplaceAll(exeNorm, `\`, `/`)
		slashPat := strings.ReplaceAll(pat, `\`, `/`)
		return strings.Contains(slashExe, slashPat)
	}
	for _, part := range exeParts {
		if part == pat {
			return true
		}
	}
	return false
}
