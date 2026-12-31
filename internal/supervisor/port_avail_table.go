package supervisor

import (
	"encoding/binary"
	"net"
)

const (
	mibTCPStateListen       = 2
	mibTCPRowOwnerPIDSize   = 24
	mibTCP6RowOwnerPIDSize  = 56
	mibTableHeaderSize      = 4
)

func tcpv4ListenerConflicts(buf []byte, port int, lanAccess bool) bool {
	if len(buf) < mibTableHeaderSize {
		return false
	}
	numEntries := int(binary.LittleEndian.Uint32(buf[0:4]))
	maxRows := (len(buf) - mibTableHeaderSize) / mibTCPRowOwnerPIDSize
	count := min(numEntries, maxRows)
	for i := range count {
		row := buf[mibTableHeaderSize+i*mibTCPRowOwnerPIDSize:]
		if binary.LittleEndian.Uint32(row[0:4]) != mibTCPStateListen {
			continue
		}
		if int(binary.BigEndian.Uint16(row[8:10])) != port {
			continue
		}
		ip := net.IPv4(row[4], row[5], row[6], row[7])
		if lanAccess || ip.IsUnspecified() || ip.Equal(net.IPv4(127, 0, 0, 1)) {
			return true
		}
	}
	return false
}

func tcpv6ListenerConflicts(buf []byte, port int, lanAccess bool) bool {
	if len(buf) < mibTableHeaderSize {
		return false
	}
	numEntries := int(binary.LittleEndian.Uint32(buf[0:4]))
	maxRows := (len(buf) - mibTableHeaderSize) / mibTCP6RowOwnerPIDSize
	count := min(numEntries, maxRows)
	for i := range count {
		row := buf[mibTableHeaderSize+i*mibTCP6RowOwnerPIDSize:]
		if binary.LittleEndian.Uint32(row[48:52]) != mibTCPStateListen {
			continue
		}
		if int(binary.BigEndian.Uint16(row[20:22])) != port {
			continue
		}
		ip := net.IP(row[0:16])
		if lanAccess || ip.IsUnspecified() || ip.IsLoopback() {
			return true
		}
	}
	return false
}
