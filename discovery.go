package main

import (
	"log"
	"net"
	"os"
	"strings"

	"github.com/libp2p/zeroconf/v2"
)

func lanAddress(bind, ip net.IP) bool {
	return ip.IsPrivate() && (bind.Equal(ip) || bind.IsUnspecified() && (bind.To4() == nil || ip.To4() != nil))
}

func advertiseLAN(bind *net.TCPAddr) {
	host, err := os.Hostname()
	if err != nil {
		log.Print(err)
		return
	}
	name, _, _ := strings.Cut(host, ".")
	interfaces, err := net.Interfaces()
	if err != nil {
		log.Print(err)
		return
	}
	for _, iface := range interfaces {
		if iface.Flags&(net.FlagUp|net.FlagMulticast|net.FlagLoopback|net.FlagPointToPoint) != net.FlagUp|net.FlagMulticast {
			continue
		}
		var ips []string
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			if n, ok := addr.(*net.IPNet); ok && lanAddress(bind.IP, n.IP) {
				ips = append(ips, n.IP.String())
			}
		}
		// An empty interface or address list lets zeroconf choose its own.
		if len(ips) == 0 {
			continue
		}
		if _, err := zeroconf.RegisterProxy(name, "_urdp._tcp", "local", bind.Port, name+"-urdp", ips, []string{""}, []net.Interface{iface}); err != nil {
			log.Printf("Bonjour on %s: %v", iface.Name, err)
		}
	}
}
