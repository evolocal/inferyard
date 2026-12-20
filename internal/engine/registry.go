package engine

import (
	"fmt"
	"slices"
	"sync"
)

// Registry stores registered engine drivers indexed by canonical ID and
// read-only compatibility aliases.
type Registry struct {
	mu      sync.RWMutex
	drivers map[string]Driver
	aliases map[string]string
	order   []string
}

// NewRegistry creates an empty, isolated Registry (ideal for unit tests).
func NewRegistry() *Registry {
	return &Registry{
		drivers: make(map[string]Driver),
		aliases: make(map[string]string),
	}
}

var defaultRegistry = NewRegistry()

// Default returns the process-wide default driver registry.
func Default() *Registry {
	return defaultRegistry
}

// Register adds a driver to the registry, rejecting duplicate IDs or aliases.
func (r *Registry) Register(d Driver) error {
	if err := ValidateDriver(d); err != nil {
		return err
	}
	id := d.ID()

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.drivers[id]; exists {
		return fmt.Errorf("engine: duplicate driver id %q", id)
	}
	if owner, taken := r.aliases[id]; taken {
		return fmt.Errorf("engine: driver id %q collides with alias of %q", id, owner)
	}

	seenAliases := make(map[string]struct{}, len(d.Aliases()))
	for _, raw := range d.Aliases() {
		alias := NormalizeID(raw)
		if _, dup := seenAliases[alias]; dup {
			return fmt.Errorf("engine: driver %q declares duplicate alias %q", id, alias)
		}
		if _, taken := r.drivers[alias]; taken {
			return fmt.Errorf("engine: driver %q alias %q collides with registered driver", id, alias)
		}
		if owner, taken := r.aliases[alias]; taken {
			return fmt.Errorf("engine: driver %q alias %q already claimed by %q", id, alias, owner)
		}
		seenAliases[alias] = struct{}{}
	}

	r.drivers[id] = d
	r.order = append(r.order, id)
	for alias := range seenAliases {
		r.aliases[alias] = id
	}
	return nil
}

// MustRegister registers a driver or panics on contract violation.
func (r *Registry) MustRegister(d Driver) {
	if err := r.Register(d); err != nil {
		panic(err)
	}
}

// Get returns the driver matching exact canonical ID (after trim/lowercase).
func (r *Registry) Get(id string) (Driver, bool) {
	norm := NormalizeID(id)
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.drivers[norm]
	return d, ok
}

// Lookup resolves either a canonical ID or a registered compatibility alias.
func (r *Registry) Lookup(idOrAlias string) (Driver, bool) {
	norm := NormalizeID(idOrAlias)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if d, ok := r.drivers[norm]; ok {
		return d, true
	}
	if canonical, ok := r.aliases[norm]; ok {
		d, exists := r.drivers[canonical]
		return d, exists
	}
	return nil, false
}

// Has reports whether id is a registered canonical driver ID.
func (r *Registry) Has(id string) bool {
	_, ok := r.Get(id)
	return ok
}

// IDs returns a sorted snapshot of registered canonical driver IDs.
func (r *Registry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := slices.Clone(r.order)
	slices.Sort(ids)
	return ids
}

// All returns registered drivers in deterministic registration order.
func (r *Registry) All() []Driver {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Driver, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.drivers[id])
	}
	return out
}

// CapabilitiesOf returns the capabilities of the driver matching idOrAlias.
func (r *Registry) CapabilitiesOf(idOrAlias string) (Capabilities, bool) {
	d, ok := r.Lookup(idOrAlias)
	if !ok {
		return Capabilities{}, false
	}
	return d.Capabilities(), true
}

// ProtocolOf returns the protocol specification of the driver matching idOrAlias.
func (r *Registry) ProtocolOf(idOrAlias string) (ProtocolSpec, bool) {
	d, ok := r.Lookup(idOrAlias)
	if !ok {
		return ProtocolSpec{}, false
	}
	return d.Protocol(), true
}

// Package-level helpers operating on Default().

func Register(d Driver) error                  { return defaultRegistry.Register(d) }
func MustRegister(d Driver)                    { defaultRegistry.MustRegister(d) }
func Get(id string) (Driver, bool)             { return defaultRegistry.Get(id) }
func Lookup(idOrAlias string) (Driver, bool)   { return defaultRegistry.Lookup(idOrAlias) }
func Has(id string) bool                       { return defaultRegistry.Has(id) }
func IDs() []string                            { return defaultRegistry.IDs() }
func All() []Driver                            { return defaultRegistry.All() }
func CapabilitiesOf(id string) (Capabilities, bool) { return defaultRegistry.CapabilitiesOf(id) }
func ProtocolOf(id string) (ProtocolSpec, bool)     { return defaultRegistry.ProtocolOf(id) }
