package main

import (
	"net"
	"testing"
)

func TestLANAddress(t *testing.T) {
	for _, tc := range []struct {
		bind, ip string
		want     bool
	}{
		{"::", "192.168.1.5", true}, {"::", "fd00::1", true}, {"0.0.0.0", "fd00::1", false},
		{"::", "127.0.0.1", false}, {"::", "8.8.8.8", false}, {"::", "100.64.1.2", false},
		{"127.0.0.1", "10.0.0.2", false}, {"10.0.0.2", "10.0.0.3", false}, {"10.0.0.2", "10.0.0.2", true},
	} {
		if lanAddress(net.ParseIP(tc.bind), net.ParseIP(tc.ip)) != tc.want {
			t.Errorf("bind %s, interface %s: want %t", tc.bind, tc.ip, tc.want)
		}
	}
}
