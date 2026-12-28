// Package discovery advertises the local HTTP listener over DNS-SD.
package discovery

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/brutella/dnssd"
)

func service(addr *net.TCPAddr, hostname string) (dnssd.Service, error) {
	// The responder publishes interface addresses. A specific bind could
	// advertise the service on networks where it isn't listening.
	if !addr.IP.IsUnspecified() {
		return dnssd.Service{}, fmt.Errorf("discovery requires a wildcard listen address such as -addr :8000")
	}
	name, _, _ := strings.Cut(hostname, ".")
	return dnssd.NewService(dnssd.Config{
		Name: name, Type: "_urdp._tcp", Port: addr.Port,
		Text: map[string]string{"v": "1"},
	})
}

func Advertise(ctx context.Context, addr *net.TCPAddr) error {
	hostname, err := os.Hostname()
	if err != nil {
		return err
	}
	s, err := service(addr, hostname)
	if err != nil {
		return err
	}
	r, err := dnssd.NewResponder()
	if err != nil {
		return err
	}
	if _, err := r.Add(s); err != nil {
		return err
	}
	return r.Respond(ctx)
}
