package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/admincontrol"
	"github.com/packstring/packstring/internal/secret"
)

var sshCommandRunner = func(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd.Output()
}

var saveSSHAdminKey = func(path, value string) error {
	return (secret.File{Path: path, Purpose: "Packstring admin client key v1"}).Save(value)
}

var adminSSHAppDataDir = appDataDir

// shellQuote quotes one argument for the remote shell: ssh joins the remote
// command's arguments with spaces and hands them to the user's login shell.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// runAdminEnrollSSH pairs the desktop with a Linux agent over the existing
// local SSH trust. The SSH user must be in the packstring-agent group
// (install.sh adds the user who ran it with sudo), so no sudo prompt is needed.
func runAdminEnrollSSH(sshHost, label string) error {
	if strings.TrimSpace(sshHost) == "" || strings.HasPrefix(strings.TrimSpace(sshHost), "-") || strings.ContainsAny(sshHost, "\r\n\t ") {
		return errors.New("SSH host is invalid")
	}
	label, err := adminapi.ValidateLabel(label)
	if err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	publicKey, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	keyText := pemEncode("EC PRIVATE KEY", keyDER)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	enrollOutput, err := sshCommandRunner(ctx, []string{sshHost, "packstring-agent", "enroll", "--label", shellQuote(label)}, []byte(pemEncode("PUBLIC KEY", publicKey)))
	if err != nil {
		return fmt.Errorf("SSH enrollment: %w", err)
	}
	var response admincontrol.Response
	if err := json.Unmarshal(enrollOutput, &response); err != nil {
		return fmt.Errorf("decode SSH enrollment: %w", err)
	}
	if !response.OK || response.AdminDevice == nil || len(response.AdminCertificate) == 0 || len(response.AdminCACertificate) == 0 || response.AdminFingerprint == "" {
		if response.Error == "" {
			response.Error = "agent enrollment returned an incomplete response"
		}
		return errors.New(response.Error)
	}
	if !validSavedHostID(response.AdminHostID) {
		return errors.New("the agent didn't return a valid host ID")
	}
	base, err := adminSSHAppDataDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(base, "hosts", response.AdminHostID)
	if err := saveSSHAdminKey(filepath.Join(dir, adminClientKeyFile), keyText); err != nil {
		return fmt.Errorf("save SSH admin key: %w", err)
	}
	for name, data := range map[string][]byte{
		adminClientCertFile:    response.AdminCertificate,
		adminClientCAFile:      response.AdminCACertificate,
		adminClientPinFile:     []byte(response.AdminFingerprint + "\n"),
		adminClientAddressFile: []byte(adminapi.DefaultListen + "\n"),
		"device-label":         []byte(label + "\n"),
		"ssh-host":             []byte(sshHost + "\n"),
	} {
		if err := writeAdminFile(filepath.Join(dir, name), data); err != nil {
			return fmt.Errorf("save %s: %w", name, err)
		}
	}
	return json.NewEncoder(stdoutWriter{}).Encode(response.AdminDevice)
}

// validSavedHostID accepts the agent's 32-hex-digit host ID, which also
// makes it safe as a directory name.
func validSavedHostID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// stdoutWriter keeps the public helper's output behaviour compatible with the
// existing admin flags while allowing the command runner to stay injectable.
type stdoutWriter struct{}

func (stdoutWriter) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
