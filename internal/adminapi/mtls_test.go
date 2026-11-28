package adminapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/hostapi"
)

// enrolledClient enrols a fresh key with authority and returns its TLS
// certificate plus the authority's enrolment answer.
func enrolledClient(t *testing.T, authority *Authority) (tls.Certificate, Enrollment) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := authority.Enroll("test client", nil, publicKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(enrollment.Certificate, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatal(err)
	}
	return pair, enrollment
}

func mtlsClient(caPEM []byte, pin string, certs ...tls.Certificate) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: certs, ServerName: "127.0.0.1",
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("no server certificate")
			}
			return VerifyServerFingerprint(state.PeerCertificates[0], pin)
		},
	}}}
}

// TestListenEnforcesMutualTLS runs real handshakes over a loopback socket.
func TestListenEnforcesMutualTLS(t *testing.T) {
	authority, err := NewAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server, err := Listen("127.0.0.1:0", authority, testAgent{})
	if err != nil {
		t.Fatal(err)
	}
	go server.HTTP.Serve(server.Listener)
	t.Cleanup(func() { server.HTTP.Close() })
	url := "https://" + server.Listener.Addr().String() + hostapi.InfoPath

	cert, enrollment := enrolledClient(t, authority)
	get := func(c *http.Client) (int, error) {
		resp, err := c.Get(url)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}

	if code, err := get(mtlsClient(enrollment.CACertificate, enrollment.Fingerprint, cert)); err != nil || code != http.StatusOK {
		t.Fatalf("enrolled client: %d, %v", code, err)
	}
	if _, err := get(mtlsClient(enrollment.CACertificate, enrollment.Fingerprint)); err == nil {
		t.Fatal("a client without a certificate completed a request")
	}
	if _, err := get(mtlsClient(enrollment.CACertificate, "0000", cert)); err == nil {
		t.Fatal("the client accepted a server whose fingerprint doesn't match its pin")
	}

	other, err := NewAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	foreign, _ := enrolledClient(t, other)
	if _, err := get(mtlsClient(enrollment.CACertificate, enrollment.Fingerprint, foreign)); err == nil {
		t.Fatal("a certificate from another host CA was accepted")
	}

	if err := authority.Revoke(enrollment.Device.ID); err != nil {
		t.Fatal(err)
	}
	if code, err := get(mtlsClient(enrollment.CACertificate, enrollment.Fingerprint, cert)); err != nil || code != http.StatusForbidden {
		t.Fatalf("revoked client: %d, %v", code, err)
	}
}

func TestListenRefusesNonLoopback(t *testing.T) {
	authority, err := NewAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"0.0.0.0:0", "localhost:0", "192.168.1.20:8091"} {
		if _, err := Listen(address, authority, testAgent{}); err == nil {
			t.Errorf("Listen(%q) accepted a non-loopback address", address)
		}
	}
}
