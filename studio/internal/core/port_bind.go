package core

import (
	"errors"
	"net"
	"strconv"

	"inferyard/internal/supervisor"
)

func listenTCPPort(host string, port int) (int, error) {
	if host == "" || host == "127.0.0.1" || host == "localhost" {
		return supervisor.ReserveLoopbackPort(port)
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return 0, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	if !ok || addr.Port <= 0 {
		return 0, errors.New("unexpected listener address")
	}
	return addr.Port, nil
}
