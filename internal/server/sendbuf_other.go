//go:build !linux

package server

import "net"

func growSendBuffer(*net.UDPConn) {}
