package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/admincontrol"
)

func TestAdminEnrollSSHUsesArgumentListAndSavesPerHost(t *testing.T) {
	base := t.TempDir()
	originalDir, originalRunner, originalSave := adminSSHAppDataDir, sshCommandRunner, saveSSHAdminKey
	t.Cleanup(func() {
		adminSSHAppDataDir, sshCommandRunner, saveSSHAdminKey = originalDir, originalRunner, originalSave
	})
	adminSSHAppDataDir = func() (string, error) { return base, nil }
	saveSSHAdminKey = func(path, value string) error {
		return writeAdminFile(path, []byte(value))
	}
	var calls [][]string
	var inputs [][]byte
	sshCommandRunner = func(_ context.Context, args []string, stdin []byte) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		inputs = append(inputs, append([]byte(nil), stdin...))
		return json.Marshal(admincontrol.Response{Version: admincontrol.ProtocolVersion, ID: "cli", OK: true,
			AdminCertificate: []byte("cert"), AdminCACertificate: []byte("ca"), AdminFingerprint: "fp", AdminHostID: hostID,
			AdminDevice: &adminapi.Device{ID: "device", Label: "Dad's PC; rm -rf", Scope: adminapi.ScopeView}})
	}
	// The label goes through the remote shell, so it must arrive quoted.
	if err := runAdminEnrollSSH("pc.example", "Dad's PC; rm -rf"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || strings.Join(calls[0], " ") != `pc.example packstring-agent enroll --label 'Dad'\''s PC; rm -rf'` {
		t.Fatalf("ssh calls = %v", calls)
	}
	if !strings.Contains(string(inputs[0]), "BEGIN PUBLIC KEY") {
		t.Fatalf("enrollment stdin is not a public-key PEM: %q", inputs[0])
	}
	if _, err := os.Stat(filepath.Join(base, "hosts", hostID, adminClientPinFile)); err != nil {
		t.Fatal(err)
	}
	if dir, err := findSavedHost(base, "pc.example"); err != nil || dir != filepath.Join(base, "hosts", hostID) {
		t.Fatalf("findSavedHost by SSH host = %q, %v", dir, err)
	}
	if _, err := findSavedHost(base, ".."); err == nil {
		t.Fatal("findSavedHost accepted a path")
	}
}

const hostID = "0123456789abcdef0123456789abcdef"

func TestAdminEnrollSSHRejectsMissingHostID(t *testing.T) {
	originalRunner := sshCommandRunner
	t.Cleanup(func() { sshCommandRunner = originalRunner })
	sshCommandRunner = func(context.Context, []string, []byte) ([]byte, error) {
		return json.Marshal(admincontrol.Response{OK: true, AdminCertificate: []byte("c"), AdminCACertificate: []byte("a"),
			AdminFingerprint: "fp", AdminDevice: &adminapi.Device{ID: "d"}})
	}
	if err := runAdminEnrollSSH("pc.example", "Desk-PC"); err == nil {
		t.Fatal("enrolment without a host ID was saved")
	}
}
