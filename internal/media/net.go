package media

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	neturl "net/url"
	"time"
)

var blockedIPPrefixes = func() []netip.Prefix {
	cidrs := []string{
		"0.0.0.0/8",
		"100.64.0.0/10",   // CGNAT / shared address space
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // TEST-NET-1
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"240.0.0.0/4",     // reserved Class E
		"::/96",           // deprecated IPv4-compatible IPv6
		"64:ff9b::/96",    // NAT64 well-known prefix
		"64:ff9b:1::/48",  // NAT64 local-use prefix
		"100::/64",        // discard-only
		"2001::/32",       // Teredo
		"2001:2::/48",     // benchmarking IPv6
		"2001:db8::/32",   // documentation IPv6
		"2002::/16",       // 6to4
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, s := range cidrs {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// CheckPublicHTTPURL validates that raw uses http or https and has a non-empty host.
func CheckPublicHTTPURL(raw string) error {
	u, err := neturl.Parse(raw)
	if err != nil {
		return fmt.Errorf("bad URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("refusing non-http(s) URL scheme %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("refusing URL with empty host")
	}
	return nil
}

// IsBlockedIP reports whether ip belongs to a loopback, private, link-local,
// multicast, CGNAT, NAT64, or otherwise non-public address range.
func IsBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsLoopback() ||
		addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() ||
		addr.IsUnspecified() || addr.IsInterfaceLocalMulticast() {
		return true
	}
	for _, p := range blockedIPPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

var safeDialer = &net.Dialer{
	Timeout:   30 * time.Second,
	KeepAlive: 30 * time.Second,
}

// NewSafeHTTPClient builds an HTTP client that disables proxies, blocks connections
// to non-public IPs (including after DNS resolution and across up to 5 redirects),
// and dials resolved public IP literals directly to prevent DNS rebinding.
func NewSafeHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, err
				}
				for _, ip := range ips {
					if IsBlockedIP(ip.IP) {
						return nil, fmt.Errorf("refusing connection to non-public IP %s", ip.IP)
					}
				}
				for _, ip := range ips {
					conn, derr := safeDialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
					if derr == nil {
						return conn, nil
					}
					err = derr
				}
				if err == nil {
					err = errors.New("no addresses returned for host")
				}
				return nil, err
			},
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return CheckPublicHTTPURL(req.URL.String())
		},
	}
}
