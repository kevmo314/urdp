//go:build !linux && !darwin

package server

import "net"

func markQUIC(c *net.UDPConn, _ int) net.PacketConn { return c }
