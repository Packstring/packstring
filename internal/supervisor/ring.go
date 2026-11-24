package supervisor

import "sync"

// ring keeps the most recent log lines.
type ring struct {
	mu    sync.Mutex
	lines []string
	next  int
	full  bool
}

func newRing(size int) *ring { return &ring{lines: make([]string, size)} }

func (r *ring) add(line string) {
	r.mu.Lock()
	r.lines[r.next] = line
	r.next = (r.next + 1) % len(r.lines)
	if r.next == 0 {
		r.full = true
	}
	r.mu.Unlock()
}

func (r *ring) reset() {
	r.mu.Lock()
	r.next, r.full = 0, false
	r.mu.Unlock()
}

func (r *ring) last(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) == 0 { // a zero-size ring holds nothing (and % 0 would panic)
		return nil
	}
	count := r.next
	if r.full {
		count = len(r.lines)
	}
	if n <= 0 || n > count {
		n = count
	}
	out := make([]string, n)
	start := (r.next - n + len(r.lines)) % len(r.lines)
	for i := range out {
		out[i] = r.lines[(start+i)%len(r.lines)]
	}
	return out
}
