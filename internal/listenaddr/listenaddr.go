// Package listenaddr holds the listen-address rule the agent and kedgr node share, and the private-address rule behind it.
// It imports only the standard library, so the node can use it without carrying the agent's code.
package listenaddr

import (
	"fmt"
	"net"
	"strconv"
)

// Check checks a listen ADDRESS:PORT: a specific loopback, private or VPN address, never unspecified or multicast, and a
// port from 1 to 65535.
func Check(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("invalid listen address: %w", err)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("invalid listen port")
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || !Private(ip) {
		return fmt.Errorf("listen address must be a loopback, private, or VPN IP")
	}
	return nil
}

// vpnRange is the range of the VPN that the agent may listen on, and that the host checks do not call public.
var vpnRange = &net.IPNet{IP: net.ParseIP("100.64.0.0"), Mask: net.CIDRMask(10, 32)}

// Private reports whether ip is loopback, private (RFC 1918 or ULA) or on the VPN range. It is the rule for a listen
// address, and the agent's host checks count anything else that listens as public.
func Private(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || vpnRange.Contains(ip)
}
