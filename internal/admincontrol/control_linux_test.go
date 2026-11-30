//go:build linux

package admincontrol

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/packstring/packstring/internal/adminapi"
)

func TestControlSocketRoundTripAndPeerRejection(t *testing.T) {
	authority, err := adminapi.NewAuthority(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "run", "control.sock")
	server, err := NewServer(socket, authority, os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Listen(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(socket)
	if err != nil || info.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode = %v, %v", info.Mode().Perm(), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = server.Serve(ctx) }()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	server.SetHost("host123", func() (json.RawMessage, error) { return json.RawMessage(`{"info":{}}`), nil })
	client := Client{Socket: socket}
	response, err := client.Call(context.Background(), Request{Version: ProtocolVersion, ID: "one", Action: "admin-enroll", AdminLabel: "same uid", AdminPublicKey: publicKey})
	if err != nil || response.AdminDevice == nil || response.AdminHostID != "host123" {
		t.Fatalf("enroll = %+v, %v", response, err)
	}
	contract, err := client.Call(context.Background(), Request{Version: ProtocolVersion, ID: "c", Action: "host-contract"})
	if err != nil || string(contract.HostContract) != `{"info":{}}` {
		t.Fatalf("contract = %+v, %v", contract, err)
	}
	devices, err := client.Call(context.Background(), Request{Version: ProtocolVersion, ID: "two", Action: "admin-devices"})
	if err != nil || len(devices.AdminDevices) != 1 || devices.AdminDevices[0].Scope != adminapi.ScopeView {
		t.Fatalf("devices = %+v, %v", devices, err)
	}
	id := response.AdminDevice.ID
	granted, err := client.Call(context.Background(), Request{Version: ProtocolVersion, ID: "g", Action: "admin-scope", AdminDeviceID: id, AdminScope: adminapi.ScopeControl})
	if err != nil || granted.AdminDevice == nil || granted.AdminDevice.Scope != adminapi.ScopeControl {
		t.Fatalf("grant = %+v, %v", granted, err)
	}
	if _, err := client.Call(context.Background(), Request{Version: ProtocolVersion, ID: "g2", Action: "admin-scope", AdminDeviceID: id, AdminScope: "root"}); err == nil {
		t.Fatal("an unknown scope was granted")
	}
	if _, err := client.Call(context.Background(), Request{Version: ProtocolVersion, ID: "g3", Action: "admin-scope", AdminDeviceID: "nope", AdminScope: adminapi.ScopeControl}); err == nil {
		t.Fatal("an unknown device was granted")
	}

	server.check = func(*net.UnixConn) error { return os.ErrPermission }
	if _, err := client.Call(context.Background(), Request{Version: ProtocolVersion, ID: "three", Action: "admin-devices"}); err == nil {
		t.Fatal("peer rejection accepted")
	}
	server.check = checkPeer
	cancel()
	_ = server.Close()
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("socket still exists after Close: %v", err)
	}
}
