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
// right now (addrs lists them), so a typo or a stale address after a DHCP
// change is reported instead of handed to clients.
func InferenceStatus(configured string, addrs func() ([]netip.Addr, error)) (string, string) {
	if configured == "" {
		return "", "No inference URL is configured on this host: set inferenceURL in agent.yaml to the private LAN address llama-swap listens on."
	}
	normalized, err := hostapi.ValidateInferenceURL(configured)
	if err != nil {
		return "", "inferenceURL in agent.yaml was refused: " + err.Error()
	}
	if addrs == nil {
		return normalized, ""
	}
	u, _ := url.Parse(normalized)
	want, _ := netip.ParseAddr(u.Hostname())
	have, err := addrs()
	if err != nil {
		return "", "Couldn't list this host's addresses to check inferenceURL: " + err.Error()
	}
	for _, a := range have {
		if a.Unmap() == want.Unmap() {
			return normalized, ""
		}
	}
	return "", "inferenceURL in agent.yaml uses " + want.String() + ", which isn't an address of this host right now."
}

func localIPv4s() ([]netip.Addr, error) {
	raw, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range raw {
		// Point-to-point and tunnel interfaces may report a bare *net.IPAddr.
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			if addr = addr.Unmap(); addr.Is4() {
				out = append(out, addr)
			}
		}
	}
	return out, nil
}
