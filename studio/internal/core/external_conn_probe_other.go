//go:build !darwin && !linux

package core

func sampleProcessTreeRSSNativeGB(_ []int) (*float64, bool) {
	return nil, false
}
