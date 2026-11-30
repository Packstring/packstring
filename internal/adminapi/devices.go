// Package adminapi implements Packstring's authenticated host API: read-only
// snapshots for every paired device, model actions for control devices.
package adminapi

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/hostapi"
)

// A view device reads snapshots; a control device can also call model
// actions. Pairing always issues view; control is granted on the host.
const (
	ScopeView    = hostapi.ScopeView
	ScopeControl = hostapi.ScopeControl
)

// ValidScope reports whether scope is one the store accepts.
func ValidScope(scope string) bool { return scope == ScopeView || scope == ScopeControl }

const lastUsedPersistInterval = time.Minute

var (
	ErrUnknownDevice = errors.New("unknown admin device")
	ErrRevokedDevice = errors.New("admin device is revoked")
	ErrInvalidScope  = errors.New("admin device scope is not allowed")
)

// Device is the service-owned identity record. Client private keys never
// appear here.
type Device struct {
	ID                     string    `json:"id"`
	Label                  string    `json:"label"`
	CertificateFingerprint string    `json:"certificateFingerprint"`
	Serial                 string    `json:"serial"`
	Scope                  string    `json:"scope"`
	CreatedAt              time.Time `json:"createdAt"`
	LastUsedAt             time.Time `json:"lastUsedAt,omitempty"`
	Revoked                bool      `json:"revoked"`
}

type DeviceStore struct {
	path    string
	mu      sync.Mutex
	devices []Device
}

// OpenDeviceStore loads an existing store or starts an empty one.
func OpenDeviceStore(path string) (*DeviceStore, error) {
	if path == "" {
		return nil, errors.New("device store path is empty")
	}
	s := &DeviceStore{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(b, &s.devices); err != nil {
		return nil, fmt.Errorf("decode admin devices: %w", err)
	}
	for _, d := range s.devices {
		if d.ID == "" || d.CertificateFingerprint == "" || d.Serial == "" || d.Scope == "" {
			return nil, errors.New("admin device store contains an incomplete record")
		}
	}
	return s, nil
}

func (s *DeviceStore) List() []Device {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Device(nil), s.devices...)
}

func (s *DeviceStore) Add(device Device) error {
	if s == nil {
		return errors.New("device store is nil")
	}
	if device.ID == "" || device.CertificateFingerprint == "" || device.Serial == "" || device.Label == "" {
		return errors.New("admin device is incomplete")
	}
	if device.Scope == "" {
		device.Scope = ScopeView
	}
	if !ValidScope(device.Scope) {
		return ErrInvalidScope
	}
	if device.CreatedAt.IsZero() {
		device.CreatedAt = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.devices {
		if existing.ID == device.ID || existing.CertificateFingerprint == device.CertificateFingerprint || existing.Serial == device.Serial {
			return errors.New("admin device already exists")
		}
	}
	s.devices = append(s.devices, device)
	return s.writeLocked()
}

func (s *DeviceStore) Revoke(id string) error {
	if s == nil || id == "" {
		return ErrUnknownDevice
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.devices {
		if s.devices[i].ID != id {
			continue
		}
		if !s.devices[i].Revoked {
			s.devices[i].Revoked = true
			return s.writeLocked()
		}
		return nil
	}
	return ErrUnknownDevice
}

// SetScope changes a device's scope. A revoked device stays revoked: its
// scope can change, but it is still refused.
func (s *DeviceStore) SetScope(id, scope string) (Device, error) {
	if !ValidScope(scope) {
		return Device{}, ErrInvalidScope
	}
	if s == nil || id == "" {
		return Device{}, ErrUnknownDevice
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.devices {
		if s.devices[i].ID != id {
			continue
		}
		if s.devices[i].Scope != scope {
			previous := s.devices[i].Scope
			s.devices[i].Scope = scope
			if err := s.writeLocked(); err != nil {
				s.devices[i].Scope = previous
				return Device{}, err
			}
		}
		return s.devices[i], nil
	}
	return Device{}, ErrUnknownDevice
}

// Authorize matches both the certificate fingerprint and serial. It updates
// last-used only after the complete certificate identity matches.
func (s *DeviceStore) Authorize(certFingerprint, serial string, now time.Time) (Device, error) {
	if s == nil || certFingerprint == "" || serial == "" {
		return Device{}, ErrUnknownDevice
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.devices {
		d := &s.devices[i]
		if !strings.EqualFold(d.CertificateFingerprint, certFingerprint) || d.Serial != serial {
			continue
		}
		if d.Revoked {
			return *d, ErrRevokedDevice
		}
		if !ValidScope(d.Scope) {
			return *d, ErrInvalidScope
		}
		if now.IsZero() {
			now = time.Now()
		}
		// Persist last-used at most once a minute, so polling clients don't
		// rewrite the file on every request. A failed write isn't a reason
		// to refuse a valid device; the time is kept in memory regardless.
		persist := now.Sub(d.LastUsedAt) >= lastUsedPersistInterval
		d.LastUsedAt = now.UTC()
		if persist {
			_ = s.writeLocked()
		}
		return *d, nil
	}
	return Device{}, ErrUnknownDevice
}

func CertificateFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// VerifyServerFingerprint is the client-side pinning check. It is separate
// from normal CA verification so a trusted-but-wrong host certificate fails.
func VerifyServerFingerprint(cert *x509.Certificate, expected string) error {
	if cert == nil || strings.TrimSpace(expected) == "" {
		return errors.New("admin host certificate fingerprint is missing")
	}
	if !strings.EqualFold(CertificateFingerprint(cert.Raw), strings.TrimSpace(expected)) {
		return errors.New("admin host certificate fingerprint mismatch")
	}
	return nil
}

func (s *DeviceStore) writeLocked() error {
	b, err := json.MarshalIndent(s.devices, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".admin-devices-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := atomicReplace(tmpName, s.path); err != nil {
		return err
	}
	return nil
}
