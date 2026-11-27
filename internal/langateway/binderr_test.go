package langateway

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

// #127: a port another program holds gives a plain-words error naming the
// port, not the raw "bind: Only one usage of each socket address".
func TestStartOnBusyPortExplains(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	addr := busy.Addr().String()
	_, port, _ := net.SplitHostPort(addr)

	g, err := New(Config{ListenAddress: addr, Upstream: "http://127.0.0.1:1", Keys: []string{"ps-k"}})
	if err != nil {
		t.Fatal(err)
	}
	err = g.Start()
	if err == nil {
		t.Fatal("Start succeeded on a port that's in use")
	}
	var be *BindError
	if !errors.As(err, &be) || !be.InUse {
		t.Fatalf("error = %v (%T), want an in-use BindError", err, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "port "+port+" is already in use") || !strings.Contains(msg, "Choose another port") {
		t.Errorf("message = %q", msg)
	}
	if strings.Contains(msg, "Only one usage") || strings.Contains(msg, "address already in use") {
		t.Errorf("raw socket error leaked into the message: %q", msg)
	}
}

func TestExplainBindLeavesOtherErrors(t *testing.T) {
	other := fmt.Errorf("listen tcp: lookup nowhere: no such host")
	if got := explainBind("nowhere:8081", other); got != other {
		t.Errorf("explainBind changed an unrelated error: %v", got)
	}
}
