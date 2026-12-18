//go:build !darwin && !linux && !windows

package platforms

import "errors"

// ListProcessTreeTCPSockets is unsupported on this platform.
func ListProcessTreeTCPSockets(_ []int) ([]TCPSocket, error) {
	return nil, errors.New("unsupported platform")
}

// FindLoopbackTCPClientOwners is unsupported on this platform.
func FindLoopbackTCPClientOwners(_ int, _ map[int]bool, _ map[int]bool) ([]LoopbackClientOwner, bool) {
	return nil, false
}
