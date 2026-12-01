package adminapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/hostapi"
)

type testAgent struct{}

func (testAgent) Info() (hostapi.Info, error)     { return hostapi.Info{}, nil }
func (testAgent) Health() (hostapi.Health, error) { return hostapi.Health{}, nil }
func (testAgent) GPUs() (hostapi.GPUs, error)     { return hostapi.GPUs{}, nil }
func (testAgent) Lanes() (hostapi.Lanes, error)   { return hostapi.Lanes{}, nil }
func (testAgent) Models() (hostapi.Models, error) { return hostapi.Models{}, nil }
func (testAgent) Logs() (hostapi.Logs, error)     { return hostapi.Logs{}, nil }

func TestDeviceStoreRoundTripAndAtomicUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "devices.json")
	store, err := OpenDeviceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	device := Device{ID: "one", Label: "test", CertificateFingerprint: "abc", Serial: "12", Scope: ScopeView}
	if err := store.Add(device); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := OpenDeviceStore(path)
	if err != nil || len(loaded.List()) != 1 || loaded.List()[0].ID != "one" {
		t.Fatalf("loaded = %+v, err = %v", loaded.List(), err)
	}
	if _, err := loaded.Authorize("abc", "12", time.Unix(42, 0)); err != nil {
		t.Fatal(err)
	}
	if got := loaded.List()[0].LastUsedAt; !got.Equal(time.Unix(42, 0).UTC()) {
		t.Fatalf("last used = %v", got)
	}
	if err := loaded.Revoke("one"); err != nil {
		t.Fatal(err)
	}
	if _, err := loaded.Authorize("abc", "12", time.Now()); err != ErrRevokedDevice {
		t.Fatalf("authorize revoked = %v", err)
	}
}

func TestHandlerRoutingAndAuthorization(t *testing.T) {
	authority, err := NewAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := authority.Enroll("cli", nil, publicKey)
	if err != nil {
		t.Fatal(err)
	}
	certBlock, _ := pemDecode(enrollment.Certificate)
	cert, err := x509.ParseCertificate(certBlock)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, hostapi.InfoPath, nil)
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
	recorder := httptest.NewRecorder()
	authority.Handler(testAgent{}).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("authorized response = %d, headers = %v", recorder.Code, recorder.Header())
	}
	var info hostapi.Info
	if err := json.Unmarshal(recorder.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}

	noCert := httptest.NewRecorder()
	authority.Handler(testAgent{}).ServeHTTP(noCert, httptest.NewRequest(http.MethodGet, hostapi.InfoPath, nil))
	if noCert.Code != http.StatusUnauthorized {
		t.Fatalf("no cert status = %d", noCert.Code)
	}
	if err := authority.Revoke(enrollment.Device.ID); err != nil {
		t.Fatal(err)
	}
	revoked := httptest.NewRecorder()
	authority.Handler(testAgent{}).ServeHTTP(revoked, request)
	if revoked.Code != http.StatusForbidden {
		t.Fatalf("revoked status = %d", revoked.Code)
	}

	route := NewHandler(testAgent{})
	method := httptest.NewRecorder()
	route.ServeHTTP(method, httptest.NewRequest(http.MethodPost, hostapi.InfoPath, nil))
	if method.Code != http.StatusMethodNotAllowed {
		t.Fatalf("method status = %d", method.Code)
	}
	unknown := httptest.NewRecorder()
	route.ServeHTTP(unknown, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown status = %d", unknown.Code)
	}
}

func TestIdentityPersistsAndRequiresTLS13(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateIdentity(dir)
	if err != nil || first.Fingerprint != second.Fingerprint {
		t.Fatalf("identity = %q, %q, err = %v", first.Fingerprint, second.Fingerprint, err)
	}
	tlsConfig, err := second.TLSConfig()
	if err != nil || tlsConfig.MinVersion != tls.VersionTLS13 || tlsConfig.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("TLS config = %#v, err = %v", tlsConfig, err)
	}
	if err := VerifyServerFingerprint(second.ServerCertificate, "wrong"); err == nil {
		t.Fatal("wrong host fingerprint was accepted")
	}
	if err := VerifyServerFingerprint(second.ServerCertificate, second.Fingerprint); err != nil {
		t.Fatal(err)
	}
}

func TestValidateLoopbackAddress(t *testing.T) {
	for _, tc := range []struct {
		address string
		valid   bool
	}{
		{"127.0.0.1:8091", true}, {"[::1]:8091", true}, {"127.0.0.1:0", true},
		{"localhost:8091", false}, {"0.0.0.0:8091", false}, {"192.168.1.2:8091", false},
		{"127.0.0.1", false}, {"127.0.0.1:65536", false}, {"127.0.0.1:not-a-port", false},
	} {
		t.Run(tc.address, func(t *testing.T) {
			err := ValidateLoopbackAddress(tc.address)
			if (err == nil) != tc.valid {
				t.Fatalf("ValidateLoopbackAddress(%q) = %v, valid=%v", tc.address, err, tc.valid)
			}
		})
	}
}

func pemDecode(b []byte) ([]byte, []byte) {
	block, rest := pem.Decode(b)
	if block == nil {
		return nil, rest
	}
	return block.Bytes, rest
}
