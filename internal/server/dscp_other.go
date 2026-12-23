//go:build !linux && !darwin

package server

import "net"

// Windows ignores IP_TOS. Its qWAVE API needs a flow per remote address,
// and elevation to choose the DSCP value.
const canMark = false

func setDSCP(*net.UDPConn, int) {}
