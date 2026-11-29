package adminapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	caCertificateFile     = "admin-ca.pem"
	caPrivateKeyFile      = "admin-ca-key.pem"
	serverCertificateFile = "admin-server.pem"
	serverPrivateKeyFile  = "admin-server-key.pem"
)

// Identity contains the host CA and the server certificate. The private keys
// are kept in memory only by the running service.
type Identity struct {
	CACertificate        *x509.Certificate
	ServerCertificate    *x509.Certificate
	CAKey                *ecdsa.PrivateKey
	ServerKey            *ecdsa.PrivateKey
	CACertificatePEM     []byte
	ServerCertificatePEM []byte
	Fingerprint          string
	dir                  string
}

func LoadOrCreateIdentity(dir string) (*Identity, error) {
	if dir == "" {
		return nil, errors.New("admin identity directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	paths := []string{filepath.Join(dir, caCertificateFile), filepath.Join(dir, caPrivateKeyFile), filepath.Join(dir, serverCertificateFile), filepath.Join(dir, serverPrivateKeyFile)}
	exists := make([]bool, len(paths))
	for i, path := range paths {
		_, err := os.Stat(path)
		exists[i] = err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	all := true
	any := false
	for _, ok := range exists {
		all = all && ok
		any = any || ok
	}
	if any && !all {
		return nil, errors.New("admin identity is incomplete")
	}
	if !all {
		return createIdentity(dir)
	}
	return loadIdentity(dir)
}

func createIdentity(dir string) (*Identity, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	caTemplate, err := certificateTemplate("Packstring host CA", true)
	if err != nil {
		return nil, err
	}
	caTemplate.IsCA = true
	caTemplate.BasicConstraintsValid = true
	caTemplate.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serverTemplate, err := certificateTemplate("Packstring admin server", false)
	if err != nil {
		return nil, err
	}
	serverTemplate.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	serverTemplate.DNSNames = []string{"localhost"}
	serverTemplate.IPAddresses = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	serverCert, err := x509.ParseCertificate(serverDER)
	if err != nil {
		return nil, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	serverPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER})
	if err := writePrivateFile(filepath.Join(dir, caCertificateFile), caPEM); err != nil {
		return nil, err
	}
	if err := savePrivateKey(filepath.Join(dir, caPrivateKeyFile), marshalPrivateKey(caKey)); err != nil {
		return nil, err
	}
	if err := writePrivateFile(filepath.Join(dir, serverCertificateFile), serverPEM); err != nil {
		return nil, err
	}
	if err := savePrivateKey(filepath.Join(dir, serverPrivateKeyFile), marshalPrivateKey(serverKey)); err != nil {
		return nil, err
	}
	return &Identity{CACertificate: caCert, ServerCertificate: serverCert, CAKey: caKey, ServerKey: serverKey,
		CACertificatePEM: caPEM, ServerCertificatePEM: serverPEM, Fingerprint: CertificateFingerprint(serverDER), dir: dir}, nil
}

func loadIdentity(dir string) (*Identity, error) {
	caPEM, err := os.ReadFile(filepath.Join(dir, caCertificateFile))
	if err != nil {
		return nil, err
	}
	serverPEM, err := os.ReadFile(filepath.Join(dir, serverCertificateFile))
	if err != nil {
		return nil, err
	}
	caCert, err := parseCertificatePEM(caPEM)
	if err != nil {
		return nil, fmt.Errorf("parse admin CA: %w", err)
	}
	serverCert, err := parseCertificatePEM(serverPEM)
	if err != nil {
		return nil, fmt.Errorf("parse admin server certificate: %w", err)
	}
	caKeyBytes, err := loadPrivateKey(filepath.Join(dir, caPrivateKeyFile))
	if err != nil {
		return nil, fmt.Errorf("load admin CA key: %w", err)
	}
	caKey, err := parsePrivateKey(caKeyBytes)
	if err != nil {
		return nil, fmt.Errorf("parse admin CA key: %w", err)
	}
	serverKeyBytes, err := loadPrivateKey(filepath.Join(dir, serverPrivateKeyFile))
	if err != nil {
		return nil, fmt.Errorf("load admin server key: %w", err)
	}
	serverKey, err := parsePrivateKey(serverKeyBytes)
	if err != nil {
		return nil, fmt.Errorf("parse admin server key: %w", err)
	}
	if err := serverCert.CheckSignatureFrom(caCert); err != nil {
		return nil, errors.New("admin server certificate is not signed by the host CA")
	}
	return &Identity{CACertificate: caCert, ServerCertificate: serverCert, CAKey: caKey, ServerKey: serverKey,
		CACertificatePEM: caPEM, ServerCertificatePEM: serverPEM, Fingerprint: CertificateFingerprint(serverCert.Raw), dir: dir}, nil
}

func (i *Identity) TLSConfig() (*tls.Config, error) {
	if i == nil || i.CACertificate == nil || i.ServerCertificate == nil || i.CAKey == nil || i.ServerKey == nil {
		return nil, errors.New("admin identity is incomplete")
	}
	cert, err := tls.X509KeyPair(i.ServerCertificatePEM, marshalPrivateKey(i.ServerKey))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(i.CACertificate)
	return &tls.Config{Certificates: []tls.Certificate{cert}, ClientCAs: pool,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13}, nil
}

type Enrollment struct {
	Device        Device
	Certificate   []byte
	CACertificate []byte
	Fingerprint   string
}

func (i *Identity) Enroll(store *DeviceStore, label string, csrDER, publicKeyDER []byte) (Enrollment, error) {
	if i == nil || i.CAKey == nil || i.CACertificate == nil {
		return Enrollment{}, errors.New("admin identity is incomplete")
	}
	label, err := ValidateLabel(label)
	if err != nil {
		return Enrollment{}, err
	}
	var publicKey *ecdsa.PublicKey
	if len(csrDER) > 0 {
		csr, err := x509.ParseCertificateRequest(csrDER)
		if err != nil {
			return Enrollment{}, fmt.Errorf("parse admin CSR: %w", err)
		}
		if err := csr.CheckSignature(); err != nil {
			return Enrollment{}, fmt.Errorf("check admin CSR: %w", err)
		}
		var ok bool
		publicKey, ok = csr.PublicKey.(*ecdsa.PublicKey)
		if !ok {
			return Enrollment{}, errors.New("admin client key must be ECDSA")
		}
	} else {
		key, err := x509.ParsePKIXPublicKey(publicKeyDER)
		if err != nil {
			return Enrollment{}, fmt.Errorf("parse admin public key: %w", err)
		}
		var ok bool
		publicKey, ok = key.(*ecdsa.PublicKey)
		if !ok {
			return Enrollment{}, errors.New("admin client key must be ECDSA")
		}
	}
	id, err := randomHex(16)
	if err != nil {
		return Enrollment{}, err
	}
	serial, err := randomSerial()
	if err != nil {
		return Enrollment{}, err
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Packstring admin device " + id},
		NotBefore: time.Now().Add(-5 * time.Minute), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, i.CACertificate, publicKey, i.CAKey)
	if err != nil {
		return Enrollment{}, err
	}
	device := Device{ID: id, Label: label, CertificateFingerprint: CertificateFingerprint(der), Serial: serial.String(), Scope: ScopeView, CreatedAt: time.Now().UTC()}
	if err := store.Add(device); err != nil {
		return Enrollment{}, err
	}
	return Enrollment{Device: device, Certificate: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		CACertificate: append([]byte(nil), i.CACertificatePEM...), Fingerprint: i.Fingerprint}, nil
}

// ValidateLabel keeps labels safe to use in device lists and audit messages.
// It is shared by local, pipe, and SSH enrollment clients.
func ValidateLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 128 || strings.ContainsAny(label, "\r\n") {
		return "", errors.New("admin device label is invalid")
	}
	return label, nil
}

func certificateTemplate(name string, ca bool) (*x509.Certificate, error) {
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	return &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-5 * time.Minute),
		NotAfter: time.Now().AddDate(10, 0, 0), IsCA: ca, BasicConstraintsValid: ca}, nil
}

func randomSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", b), nil
}

func marshalPrivateKey(key *ecdsa.PrivateKey) []byte {
	b, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b})
}

func parsePrivateKey(b []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("private key is not PEM")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	return key, nil
}

func parseCertificatePEM(b []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("certificate is not PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

func writePrivateFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
