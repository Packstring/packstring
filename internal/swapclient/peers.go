package swapclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// ParsePeers accepts the v278 array shape and ignores unknown fields. The
// endpoint sorts peers by id, but sorting here keeps callers deterministic if
// an older or proxying server returns a different order.
func ParsePeers(data []byte) ([]Peer, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	var peers []Peer
	if err := dec.Decode(&peers); err != nil {
		return nil, fmt.Errorf("parse llama-swap peers: %w", err)
	}
	sort.SliceStable(peers, func(i, j int) bool { return peers[i].ID < peers[j].ID })
	return peers, nil
}
