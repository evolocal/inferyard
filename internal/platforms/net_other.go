//go:build !darwin && !linux && !windows

package platforms

import "errors"

func ListProcessTreeTCPSockets(_ []int) ([]TCPSocket, error) {
	return nil, errors.New("unsupported platform")
}

func FindLoopbackTCPClientOwners(_ int, _, _ map[int]bool) ([]LoopbackClientOwner, bool) {
	return nil, false
}
