package adminapi

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Authority joins the host identity and its device trust store.
type Authority struct {
	identity *Identity
	devices  *DeviceStore
	now      func() time.Time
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
