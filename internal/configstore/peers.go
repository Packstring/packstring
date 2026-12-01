package configstore

import "gopkg.in/yaml.v3"

// PeerSummary is the configured identity and proxy URL for a llama-swap peer.
// GET /api/peers deliberately does not contain the URL, so callers combine
// this with the endpoint's status response.
type PeerSummary struct {
	ID    string `json:"id"`
	Proxy string `json:"proxy"`
}

// Peers lists configured llama-swap peers in config.yaml order.
func Peers(src string) ([]PeerSummary, error) {
	root, err := parseRoot(src)
	if err != nil {
		return nil, err
	}
	n, _ := child(root, "peers")
	n = deref(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, nil
	}
	out := make([]PeerSummary, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		id := n.Content[i].Value
		entry := deref(n.Content[i+1])
		if entry == nil || entry.Kind != yaml.MappingNode {
			continue
		}
		proxy, _ := child(entry, "proxy")
		proxy = deref(proxy)
		if proxy == nil || proxy.Kind != yaml.ScalarNode {
			continue
		}
		out = append(out, PeerSummary{ID: id, Proxy: proxy.Value})
	}
	return out, nil
}
