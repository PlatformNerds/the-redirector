package config

import (
	"net"
	"net/netip"
	"strings"
)

// NormalizeHost returns the form in which hosts are compared: lower case,
// without port, trailing dot and IPv6 brackets. Everything that compares hosts
// has to use it, or rules for one host could pass as rules for another.
func NormalizeHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// IsLoopbackHost reports whether a Host header names this machine itself.
func IsLoopbackHost(host string) bool {
	host = NormalizeHost(host)
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}
