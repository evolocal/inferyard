package inferyard

import (
	"errors"

	"inferyard/internal/provisioning"
)

const ModelResolveDefinition = provisioning.ModelResolveDefinition

// Keep Studio's model resolve type on the same definition as internal/provisioning.
type ModelResolve = provisioning.ModelResolve

func ParseModelResolve(raw []byte) (ModelResolve, error) {
	invalid := errors.New("invalid model resolve result")
	data, err := unwrapStrictCommandDetails(raw, "model resolve", "resolved", true)
	if err != nil {
		return ModelResolve{}, invalid
	}
	var out ModelResolve
	if err := decodeStrictShape(data, &out); err != nil || out.Validate() != nil {
		return ModelResolve{}, invalid
	}
	return out, nil
}
