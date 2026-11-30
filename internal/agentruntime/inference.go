package agentruntime

import (
	"net"
	"net/netip"
	"net/url"

	"github.com/packstring/packstring/internal/hostapi"
)

// InferenceStatus returns the URL the agent advertises for its models, or an
// empty URL and the reason. The configured URL must pass
// hostapi.ValidateInferenceURL and its address must be one this host holds
// right now (holds checks that), so a typo or a stale address after a DHCP
// change is reported instead of handed to clients.
func InferenceStatus(configured string, holds func(netip.Addr) error) (string, string) {
	if configured == "" {
		return "", "No inference URL is configured on this host: set inferenceURL in agent.yaml to the private LAN address llama-swap listens on."
	}
	normalized, err := hostapi.ValidateInferenceURL(configured)
	if err != nil {
		return "", "inferenceURL in agent.yaml was refused: " + err.Error()
	}
	if holds == nil {
		return normalized, ""
	}
	u, _ := url.Parse(normalized)
	want, _ := netip.ParseAddr(u.Hostname())
	if err := holds(want); err != nil {
		return "", "inferenceURL in agent.yaml uses " + want.String() + ", which isn't an address of this host right now (" + err.Error() + ")."
	}
	return normalized, ""
}

// hostHolds checks that ip is assigned to this host by binding a UDP socket
// to it on an ephemeral port: the kernel refuses an address it doesn't hold.
// Listing interfaces instead would need netlink (AF_NETLINK), which the
// systemd unit's RestrictAddressFamilies deliberately doesn't allow.
//
// "udp4" on purpose: inference URLs are IPv4-only (hostapi.ValidateInferenceURL
// refuses IPv6 and mapped forms), and the address is unmapped first.
func hostHolds(ip netip.Addr) error {
	conn, err := net.ListenPacket("udp4", netip.AddrPortFrom(ip.Unmap(), 0).String())
	if err != nil {
		return err
	}
	return conn.Close()
}
