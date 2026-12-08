package distributed

import (
	"net"
	"strings"
)

// IsLoopbackAddr reports whether a listen address is safely loopback-only.
// An empty host means "all interfaces" and is deliberately not loopback.
// Hostnames other than localhost are treated as public because their
// resolution can change after startup.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if zone := strings.LastIndex(host, "%"); zone >= 0 {
		host = host[:zone]
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
