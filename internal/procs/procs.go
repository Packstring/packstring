// Package procs reads the process list (name, parent) and command lines, so
// the GUI can say which app is using a GPU.
package procs

// Proc is one running process.
type Proc struct {
	PID    int    `json:"pid"`
	Parent int    `json:"parent"`
	Exe    string `json:"exe"` // file name, e.g. "llama-server.exe"
}

// IsDescendant reports whether pid is root or one of its descendants.
func IsDescendant(all map[int]Proc, pid, root int) bool {
	if root <= 0 {
		return false
	}
	for range 64 { // PIDs get reused; bound the walk in case of a cycle
		if pid == root {
			return true
		}
		p, ok := all[pid]
		if !ok || p.Parent == 0 || p.Parent == pid {
			return false
		}
		pid = p.Parent
	}
	return false
}
