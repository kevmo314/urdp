package discovery

import (
	"net"
	"testing"
)

func TestService(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1", "192.168.1.2", "2001:db8::1"} {
		if _, err := service(&net.TCPAddr{IP: net.ParseIP(ip), Port: 8000}, "desk"); err == nil {
			t.Errorf("advertised specific bind %s", ip)
		}
	}
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().(*net.TCPAddr)
	s, err := service(addr, "desk.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "desk" || s.Type != "_urdp._tcp" || s.Domain != "local" || s.Port != addr.Port || s.Text["v"] != "1" || len(s.Text) != 1 {
		t.Fatalf("unexpected service: %+v", s)
	}
}
