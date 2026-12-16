package security

import (
	"fmt"
	"net"
	"strings"
)

// DefaultLANAllowlist covers standard loopback and RFC 1918 / RFC 4193 private networks.
var DefaultLANAllowlist = []string{
	"127.0.0.0/8",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"::1/128",
	"fc00::/7",
}

// IPFilter enforces optional IP/CIDR allowlist and denylist rules.
type IPFilter struct {
	allowNets []*net.IPNet
	denyNets  []*net.IPNet
}

// ParseRule parses a single IP address or CIDR string into a *net.IPNet.
func ParseRule(raw string) (*net.IPNet, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if strings.Contains(s, "/") {
		_, ipNet, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q: %w", s, err)
		}
		return ipNet, nil
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return nil, fmt.Errorf("invalid IP address %q", s)
	}
	if ip4 := ip.To4(); ip4 != nil {
		return &net.IPNet{IP: ip4, Mask: net.CIDRMask(32, 32)}, nil
	}
	return &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}, nil
}

// ValidateRules validates a slice of IP or CIDR strings, returning the first syntax error if any.
func ValidateRules(rules []string) error {
	for _, r := range rules {
		if strings.TrimSpace(r) == "" {
			continue
		}
		if _, err := ParseRule(r); err != nil {
			return err
		}
	}
	return nil
}

// NewIPFilter compiles allowlist and denylist IP/CIDR rules.
func NewIPFilter(allowRules, denyRules []string) (*IPFilter, error) {
	f := &IPFilter{}
	for _, r := range allowRules {
		n, err := ParseRule(r)
		if err != nil {
			return nil, fmt.Errorf("allowlist: %w", err)
		}
		if n != nil {
			f.allowNets = append(f.allowNets, n)
		}
	}
	for _, r := range denyRules {
		n, err := ParseRule(r)
		if err != nil {
			return nil, fmt.Errorf("denylist: %w", err)
		}
		if n != nil {
			f.denyNets = append(f.denyNets, n)
		}
	}
	return f, nil
}

// Allowed reports whether clientIP is permitted. Denylist always wins over allowlist.
// When allowlist is empty, any non-denied IP is allowed.
func (f *IPFilter) Allowed(clientIP string) (bool, string) {
	if f == nil || (len(f.allowNets) == 0 && len(f.denyNets) == 0) {
		return true, ""
	}
	host := strings.TrimSpace(clientIP)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// Strip IPv6 zone if present (e.g. fe80::1%eth0).
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false, "unrecognized client IP"
	}

	for _, dn := range f.denyNets {
		if dn.Contains(ip) {
			return false, "client IP is in denylist"
		}
	}
	if len(f.allowNets) > 0 {
		for _, an := range f.allowNets {
			if an.Contains(ip) {
				return true, ""
			}
		}
		return false, "client IP is not in allowlist"
	}
	return true, ""
}
