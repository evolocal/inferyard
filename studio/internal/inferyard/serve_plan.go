package inferyard

import (
	"errors"

	"inferyard/internal/preparation"
)

// Keep Studio's ServePlan on the same type as internal/preparation.
type ServePlan = preparation.ServePlan

func ParseServePlan(raw []byte) (ServePlan, error) {
	data, err := validateUniqueJSONObject(raw)
	if err != nil {
		return ServePlan{}, err
	}
	var plan ServePlan
	if err := decodeStrictShape(data, &plan); err != nil {
		return ServePlan{}, errors.New("invalid serve plan fields")
	}
	if err := plan.Validate(); err != nil {
		return ServePlan{}, err
	}
	return plan, nil
}
