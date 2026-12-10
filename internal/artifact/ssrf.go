package artifact

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// ErrBlockedAddress is returned when SSRF protection blocks a dial to a
// loopback, private, link-local, metadata, or otherwise restricted IP/host.
var ErrBlockedAddress = errors.New("connection to private or restricted address is blocked")

var extraBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),   // Carrier-grade NAT / internal cloud VPCs
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF Protocol Assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // Reserved
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("2001:db8::/32"), // IPv6 documentation
}

// IsRestrictedIP reports whether ip is a loopback, private, link-local (including
// cloud metadata 169.254.169.254), multicast, unspecified, or reserved address.
func IsRestrictedIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	// Unmap IPv4-mapped IPv6 addresses (e.g. ::ffff:127.0.0.1 or ::ffff:169.254.169.254).
	ip = ip.Unmap()
	if ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	for _, pfx := range extraBlockedPrefixes {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

// isBlockedHostname performs an early check for obvious local/internal hostnames
// before DNS resolution. Actual IP enforcement still happens post-DNS in safeDialControl.
func isBlockedHostname(hostPort string) bool {
	host := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(strings.TrimSuffix(host, ".")), "[]")
	if host == "" || host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".local") {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return IsRestrictedIP(addr)
	}
	return false
}

// safeDialControl validates the resolved socket IP right before connect(),
// preventing SSRF via DNS rebinding or malicious HTTP redirects (e.g. to
// 169.254.169.254 or internal VPC hosts).
func safeDialControl(_ string, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: invalid dial address %q", ErrBlockedAddress, address)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: unparseable IP %q", ErrBlockedAddress, host)
	}
	if IsRestrictedIP(addr) {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, addr.Unmap())
	}
	return nil
}

// NewSafeTransport returns an *http.Transport that blocks connections to private,
// loopback, link-local, and metadata IP addresses at socket connect time.
func NewSafeTransport(base *http.Transport) *http.Transport {
	var t *http.Transport
	if base != nil {
		t = base.Clone()
	} else if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t = dt.Clone()
	} else {
		t = &http.Transport{}
	}
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   safeDialControl,
	}
	t.DialContext = dialer.DialContext
	return t
}
