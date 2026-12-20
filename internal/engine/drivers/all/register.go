// Package all is the single wiring point that registers all compiled-in local
// inference engine drivers into an engine.Registry.
//
// Architectural boundary:
//   - Only top-level binaries (cmd/inferyard, studio/cmd/inferyardd, studio) and
//     tests should import this package.
//   - Individual driver packages MUST NOT import each other or this package.
package all

import (
	"sync"

	"inferyard/internal/engine"
	"inferyard/internal/engine/drivers/llamacpp"
	"inferyard/internal/engine/drivers/mlxlm"
	"inferyard/internal/engine/drivers/ninfer"
	"inferyard/internal/engine/drivers/omlx"
	"inferyard/internal/engine/drivers/polystrata"
	"inferyard/internal/engine/drivers/strata"
	"inferyard/internal/engine/drivers/vllm"
)

var registerDefaultOnce sync.Once

// Drivers returns fresh instances of every built-in engine driver.
func Drivers() []engine.Driver {
	return []engine.Driver{
		llamacpp.New(),
		mlxlm.New(),
		vllm.New(),
		omlx.New(),
		polystrata.New(),
		strata.New(),
		ninfer.New(),
	}
}

// RegisterAll registers every built-in engine driver into reg.
func RegisterAll(reg *engine.Registry) error {
	for _, d := range Drivers() {
		if err := reg.Register(d); err != nil {
			return err
		}
	}
	return nil
}

// EnsureDefault registers all built-in drivers into engine.Default() exactly once.
func EnsureDefault() {
	registerDefaultOnce.Do(func() {
		for _, d := range Drivers() {
			if !engine.Has(d.ID()) {
				engine.MustRegister(d)
			}
		}
	})
}

func init() {
	EnsureDefault()
}
