//go:build !windows

package supervisor

import (
	"os"
	"os/exec"
)

// job is a no-op outside Windows; terminate kills just the main process.
type job struct{ p *os.Process }

func newJob() (*job, error)               { return &job{}, nil }
func (j *job) assign(p *os.Process) error { j.p = p; return nil }
func (j *job) terminate() {
	if j != nil && j.p != nil {
		_ = j.p.Kill()
	}
}
func (j *job) close()          {}
func hideWindow(cmd *exec.Cmd) {}
