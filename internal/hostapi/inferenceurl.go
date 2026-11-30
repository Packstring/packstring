package hostapi

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// privateIPv4 are the RFC 1918 ranges. An inference URL is meant for other
// machines on the owner's LAN, so loopback, link-local, CGNAT, and public
// addresses are all refused: a public one would expose llama-swap to the
// internet, and the others don't reach another machine.
var privateIPv4 = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
}

// IsPrivateIPv4 reports whether ip is in an RFC 1918 range.
func IsPrivateIPv4(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.Is4() {
		return false
	}
	for _, p := range privateIPv4 {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateInferenceURL checks an OpenAI-compatible base URL a host advertises
// to LAN clients and returns it normalized (no trailing slash, "/v1" added
// when the path is empty). The host must be a literal private IPv4 address:
// a name could resolve anywhere, so it is refused too.
func ValidateInferenceURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("inference URL is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("inference URL %q doesn't parse: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("inference URL %q must start with http:// or https://", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("inference URL %q must not carry credentials, a query, or a fragment", raw)
	}
	host := u.Hostname()
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "", fmt.Errorf("inference URL host %q must be a private IPv4 address, not a name", host)
	}
	if !ip.Is4() {
		// IPv6, including IPv4-mapped forms like [::ffff:10.0.0.1].
		return "", fmt.Errorf("inference URL host %s must be a plain IPv4 address", host)
	}
	if !IsPrivateIPv4(ip) {
		return "", fmt.Errorf("inference URL host %s is not a private IPv4 address (10/8, 172.16/12, 192.168/16)", host)
	}
	if port := u.Port(); port != "" {
		if _, err := net.LookupPort("tcp", port); err != nil || port == "0" {
			return "", fmt.Errorf("inference URL port %q is not valid", port)
		}
	}
	path := strings.TrimRight(u.Path, "/")
	if path == "" {
		path = "/v1"
	}
	return u.Scheme + "://" + u.Host + path, nil
}
