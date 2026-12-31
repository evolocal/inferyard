package supervisor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"syscall"
	"time"
)

func CheckLoopbackPortAvailable(port int, lanAccess bool) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid port %d", port)
	}
	hosts := []string{"127.0.0.1"}
	if lanAccess {
		hosts = []string{"127.0.0.1", "0.0.0.0"}
	}
	for _, host := range hosts {
		ln, err := net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return err
		}
		_ = ln.Close()
	}
	if err := checkExclusiveLoopback(port); err != nil {
		return err
	}
	if ln6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port))); err != nil {
		if !isIPv6UnavailableErr(err) {
			return err
		}
	} else {
		_ = ln6.Close()
	}
	return nil
}

func IsLoopbackPortAvailable(port int, lanAccess bool) bool {
	return CheckLoopbackPortAvailable(port, lanAccess) == nil
}

func ReserveLoopbackPort(preferred int) (int, error) {
	if preferred > 0 {
		if err := CheckLoopbackPortAvailable(preferred, false); err != nil {
			return 0, err
		}
		return preferred, nil
	}
	for range 32 {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		addr, ok := ln.Addr().(*net.TCPAddr)
		_ = ln.Close()
		if !ok || addr.Port <= 0 {
			return 0, errors.New("unexpected listener address")
		}
		if CheckLoopbackPortAvailable(addr.Port, false) == nil {
			return addr.Port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func checkExclusiveLoopback(port int) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	lc := net.ListenConfig{Control: disableReuseAddrControl}
	ln, err := lc.Listen(context.Background(), "tcp4", addr)
	if err == nil {
		_ = ln.Close()
		return nil
	}
	if isExclusiveBindCollisionErr(err) {
		return err
	}
	if conn, dErr := net.DialTimeout("tcp4", addr, 50*time.Millisecond); dErr == nil {
		_ = conn.Close()
		return err
	}
	return nil
}

func isIPv6UnavailableErr(err error) bool {
	return errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EPROTONOSUPPORT)
}
