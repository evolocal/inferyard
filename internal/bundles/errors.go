package bundles

import "fmt"

type ContractError struct {
	Field  string
	Reason string
}

func (e *ContractError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Reason)
}

func (e *ContractError) ContractField() string  { return e.Field }
func (e *ContractError) ContractReason() string { return e.Reason }
