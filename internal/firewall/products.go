package firewall

// Product is a firewall registered with Windows Security Center. Windows
// Defender Firewall is not listed there; only third-party products are.
type Product struct {
	Name    string
	Enabled bool
}

// productEnabled decodes Security Center's productState: bits 8-15 hold the
// product's state, and 0x10 in that byte means it is on.
func productEnabled(state uint32) bool {
	return (state>>8)&0x10 != 0
}
