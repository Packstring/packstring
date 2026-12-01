package main

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/hostapi"
)

// remoteTestControl is a host's llama-swap as the agent's controller sees it.
type remoteTestControl struct {
	mu    sync.Mutex
	calls []string
}

func (c *remoteTestControl) ModelIDs() ([]string, error) {
	return []string{"gemma4-12b", "qwen3-8b"}, nil
}
func (c *remoteTestControl) Unload(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "unload "+id)
	return nil
}
func (c *remoteTestControl) StartLoad(id string, done func(error)) error {
	c.mu.Lock()
	c.calls = append(c.calls, "load "+id)
	c.mu.Unlock()
	go done(nil)
	return nil
}
func (c *remoteTestControl) list() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.calls, ",")
}

func TestRemoteActionsNeedControlScope(t *testing.T) {
	base := t.TempDir()
	control := &remoteTestControl{}
	var audit []adminapi.AuditRecord
	var auditMu sync.Mutex
	authority, addr, device := pairedHostWith(t, base, func(a *adminapi.Authority) {
		a.SetControl(control, func(r adminapi.AuditRecord) { auditMu.Lock(); audit = append(audit, r); auditMu.Unlock() })
	})
	s := testRemoteService(base, addr, &tunnelLog{})
	t.Cleanup(s.closeAll)

	// Paired as view: the snapshot says so and actions are refused.
	snap, err := s.Snapshot(hostID)
	if err != nil || snap.Error != "" {
		t.Fatalf("snapshot = %+v, %v", snap, err)
	}
	if snap.Session == nil || snap.Session.Scope != adminapi.ScopeView || snap.Session.DeviceID != device || len(snap.Session.Actions) != 0 {
		t.Fatalf("view session = %+v", snap.Session)
	}
	if _, err := s.Act(hostID, hostapi.ActionUnload, "gemma4-12b", ""); err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "grant "+device+" control") {
		t.Fatalf("view unload = %v", err)
	}
	if control.list() != "" {
		t.Fatalf("view device reached the controller: %s", control.list())
	}

	// Granted on the host: the same pairing can act.
	if _, err := authority.SetScope(device, adminapi.ScopeControl); err != nil {
		t.Fatal(err)
	}
	snap, _ = s.Snapshot(hostID)
	if snap.Session == nil || snap.Session.Scope != adminapi.ScopeControl || len(snap.Session.Actions) != 3 {
		t.Fatalf("control session = %+v", snap.Session)
	}
	result, err := s.Act(hostID, hostapi.ActionSwap, "qwen3-8b", "gemma4-12b")
	if err != nil || result.Result != hostapi.ResultAccepted || !strings.HasPrefix(result.RequestID, "desk-") {
		t.Fatalf("swap = %+v, %v", result, err)
	}
	if result, err := s.Act(hostID, hostapi.ActionUnload, "qwen3-8b", ""); err != nil || result.Result != hostapi.ResultOK {
		t.Fatalf("unload = %+v, %v", result, err)
	}
	if got := control.list(); got != "unload gemma4-12b,load qwen3-8b,unload qwen3-8b" {
		t.Fatalf("calls = %s", got)
	}

	// The host checks model IDs, not just the desktop.
	if _, err := s.Act(hostID, hostapi.ActionLoad, "not-configured", ""); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("unknown model = %v", err)
	}
	// Bad requests never leave the desktop.
	if _, err := s.Act(hostID, "restart", "gemma4-12b", ""); err == nil {
		t.Fatal("unknown action accepted")
	}
	if _, err := s.Act("../../etc", hostapi.ActionLoad, "gemma4-12b", ""); err == nil {
		t.Fatal("bad host ID accepted")
	}
	auditMu.Lock()
	defer auditMu.Unlock()
	if len(audit) < 4 || audit[0].Result != hostapi.ResultRefused {
		t.Fatalf("audit = %+v", audit)
	}
}
