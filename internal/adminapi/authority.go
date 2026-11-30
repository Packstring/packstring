package adminapi

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Authority joins the host identity and its device trust store.
type Authority struct {
	identity *Identity
	devices  *DeviceStore
	now      func() time.Time
	logError func(path string, err error)
	control  Controller
	audit    func(AuditRecord)
	// acting serializes the synchronous part of model actions.
	acting sync.Mutex
}

// SetControl lets control-scope devices call model actions through c, with
// every attempt passed to audit. Without it the actions route answers 501.
// Call it before Listen.
func (a *Authority) SetControl(c Controller, audit func(AuditRecord)) {
	if a != nil {
		a.control, a.audit = c, audit
	}
}

// SetScope changes a paired device's scope; see DeviceStore.SetScope.
func (a *Authority) SetScope(id, scope string) (Device, error) {
	if a == nil || a.devices == nil {
		return Device{}, errors.New("admin authority is incomplete")
	}
	return a.devices.SetScope(id, scope)
}

// SetErrorLog records why snapshots fail, on the host only: clients just see
// "snapshot unavailable". Call it before Listen.
func (a *Authority) SetErrorLog(log func(path string, err error)) {
	if a != nil {
		a.logError = log
	}
}

func NewAuthority(dir string) (*Authority, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	identity, err := LoadOrCreateIdentity(filepath.Join(dir, "admin"))
	if err != nil {
		return nil, err
	}
	devices, err := OpenDeviceStore(filepath.Join(dir, "admin-devices.json"))
	if err != nil {
		return nil, err
	}
	return &Authority{identity: identity, devices: devices, now: time.Now}, nil
}

func (a *Authority) Identity() *Identity {
	if a == nil {
		return nil
	}
	return a.identity
}

func (a *Authority) Devices() []Device {
	if a == nil || a.devices == nil {
		return nil
	}
	return a.devices.List()
}

func (a *Authority) Enroll(label string, csrDER, publicKeyDER []byte) (Enrollment, error) {
	if a == nil || a.identity == nil || a.devices == nil {
		return Enrollment{}, errors.New("admin authority is incomplete")
	}
	return a.identity.Enroll(a.devices, label, csrDER, publicKeyDER)
}

func (a *Authority) Revoke(id string) error {
	if a == nil || a.devices == nil {
		return errors.New("admin authority is incomplete")
	}
	return a.devices.Revoke(id)
}
