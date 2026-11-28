package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/secret"
	"github.com/packstring/packstring/internal/service"
)

const (
	adminClientKeyFile     = "admin-client-key.bin"
	adminClientCertFile    = "admin-client-cert.pem"
	adminClientCAFile      = "admin-client-ca.pem"
	adminClientPinFile     = "admin-host-fingerprint"
	adminClientAddressFile = "admin-address"
)

func runAdminEnroll(label string) error {
	if strings.TrimSpace(label) == "" {
		return errors.New("--admin-enroll needs a label")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	publicKey, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	dir, err := appDataDir()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := service.NewWindowsClient()
	result, err := client.AdminEnroll(ctx, service.AdminEnrollmentRequest{Label: label, PublicKey: publicKey})
	if err != nil {
		return err
	}
	keyPEM, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	keyText := pemEncode("EC PRIVATE KEY", keyPEM)
	if err := (secret.File{Path: filepath.Join(dir, adminClientKeyFile), Purpose: "Packstring admin client key v1"}).Save(keyText); err != nil {
		return fmt.Errorf("save admin client key: %w", err)
	}
	for name, data := range map[string][]byte{
		adminClientCertFile:    result.Certificate,
		adminClientCAFile:      result.CACertificate,
		adminClientPinFile:     []byte(result.Fingerprint + "\n"),
		adminClientAddressFile: []byte(result.Listen + "\n"),
	} {
		if err := writeAdminFile(filepath.Join(dir, name), data); err != nil {
			return fmt.Errorf("save %s: %w", name, err)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(result.Device)
}

func runAdminDevices() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	devices, err := service.NewWindowsClient().AdminDevices(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(devices)
}

func runAdminRevoke(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("--admin-revoke needs a device ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return service.NewWindowsClient().AdminRevoke(ctx, id)
}

func runAdminStatus() error {
	dir, err := appDataDir()
	if err != nil {
		return err
	}
	keyText, err := (secret.File{Path: filepath.Join(dir, adminClientKeyFile), Purpose: "Packstring admin client key v1"}).Load()
	if err != nil {
		return fmt.Errorf("load admin client key: %w", err)
	}
	certPEM, err := os.ReadFile(filepath.Join(dir, adminClientCertFile))
	if err != nil {
		return err
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, adminClientCAFile))
	if err != nil {
		return err
	}
	pinned, err := os.ReadFile(filepath.Join(dir, adminClientPinFile))
	if err != nil {
		return err
	}
	pinnedFingerprint := strings.TrimSpace(string(pinned))
	if pinnedFingerprint == "" {
		return errors.New("admin host fingerprint is empty")
	}
	address := adminapi.DefaultListen
	if b, readErr := os.ReadFile(filepath.Join(dir, adminClientAddressFile)); readErr == nil && strings.TrimSpace(string(b)) != "" {
		address = strings.TrimSpace(string(b))
	}
	keyPair, err := tls.X509KeyPair(certPEM, []byte(keyText))
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return errors.New("admin host CA is invalid")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool,
		Certificates: []tls.Certificate{keyPair}, ServerName: "127.0.0.1",
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("admin server sent no certificate")
			}
			return adminapi.VerifyServerFingerprint(state.PeerCertificates[0], pinnedFingerprint)
		},
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	// Read every endpoint even if one fails, so a single broken snapshot
	// doesn't hide the state of the others.
	result := map[string]json.RawMessage{}
	var failures []string
	for _, path := range []string{hostapi.InfoPath, hostapi.HealthPath, hostapi.GPUsPath, hostapi.LanesPath, hostapi.ModelsPath, hostapi.LogsPath} {
		body, err := adminGet(client, "https://"+address+path)
		if err != nil {
			failures = append(failures, path+": "+err.Error())
			continue
		}
		result[path] = body
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		return err
	}
	if len(failures) > 0 {
		return errors.New("admin endpoints failed: " + strings.Join(failures, "; "))
	}
	return nil
}

func adminGet(client *http.Client, url string) (json.RawMessage, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The API's errors are {"error": "..."}; anything else (an HTML page
		// from something else on the port) still reports the status.
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.NewDecoder(resp.Body).Decode(&apiErr) == nil && apiErr.Error != "" {
			return nil, fmt.Errorf("%s: %s", resp.Status, apiErr.Error)
		}
		return nil, errors.New(resp.Status)
	}
	var body json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("%s: %w", resp.Status, err)
	}
	return body, nil
}

func pemEncode(kind string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
}

func writeAdminFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
