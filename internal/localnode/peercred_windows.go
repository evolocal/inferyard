//go:build windows

package localnode

import "net"

func verifyPeerCredentials(net.Conn) error {
	return nil
}
