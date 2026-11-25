package firewall

import (
	"reflect"
	"testing"
)

func TestAddArgs(t *testing.T) {
	got, err := AddArgs(8081)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"advfirewall", "firewall", "add", "rule", "name=Packstring LAN API", "dir=in", "action=allow", "protocol=TCP", "localport=8081", "profile=private", "remoteip=localsubnet"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args %#v, want %#v", got, want)
	}
}

func TestAddArgsRejectsBadPort(t *testing.T) {
	for _, port := range []int{0, -1, 65536} {
		if _, err := AddArgs(port); err == nil {
			t.Errorf("port %d accepted", port)
		}
	}
}

func TestRemoveAndShowArgs(t *testing.T) {
	if got := RemoveArgs(); !reflect.DeepEqual(got, []string{"advfirewall", "firewall", "delete", "rule", "name=Packstring LAN API"}) {
		t.Fatalf("remove args %#v", got)
	}
	if got := ShowArgs(); !reflect.DeepEqual(got, []string{"advfirewall", "firewall", "show", "rule", "name=Packstring LAN API"}) {
		t.Fatalf("show args %#v", got)
	}
}

func TestSetArgs(t *testing.T) {
	got, err := SetArgs(9000)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"advfirewall", "firewall", "set", "rule", "name=Packstring LAN API", "new", "localport=9000", "profile=private", "remoteip=localsubnet"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args %#v, want %#v", got, want)
	}
	if _, err := SetArgs(0); err == nil {
		t.Fatal("port 0 accepted")
	}
}
