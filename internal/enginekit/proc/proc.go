// Package proc provides engine-agnostic subprocess group configuration and
// graceful/forced process-tree termination helpers.
package proc

import "context"

// ContextErr returns ctx.Err() safely when ctx may be nil.
func ContextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
