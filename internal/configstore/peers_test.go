package configstore

import "testing"

func TestPeersReadsConfiguredProxyURLsInFileOrder(t *testing.T) {
	got, err := Peers(`peers:
  desk:
    proxy: http://desk:8080
    models: [chat]
  lab:
    proxy: https://lab.example/v1
unknown: true
`)
	if err != nil || len(got) != 2 || got[0].ID != "desk" || got[0].Proxy != "http://desk:8080" || got[1].ID != "lab" {
		t.Fatalf("peers = %+v, err = %v", got, err)
	}
}
