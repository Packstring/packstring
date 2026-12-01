package swapclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestParsePeersToleratesShapesAndUnknownFields(t *testing.T) {
	fixture := `[
  {"id":"zeta","models":2,"catalog":{"peerID":"zeta","source":"catalog","fetchedAt":"2026-12-01T01:02:03Z","lastAttempt":"2026-12-01T01:02:04Z","lastError":"","available":true,"models":2,"truncated":false,"dropped":0,"newField":true}},
  {"id":"alpha","models":0,"unknown":true}
]`
	got, err := ParsePeers([]byte(fixture))
	if err != nil || len(got) != 2 || got[0].ID != "alpha" || got[1].Catalog == nil || got[1].Catalog.FetchedAt.IsZero() {
		t.Fatalf("peers = %+v, err = %v", got, err)
	}
	if _, err := ParsePeers([]byte(`{"peers":[]}`)); err == nil {
		t.Fatal("wrapped peer data was accepted; v278 returns an array")
	}
}

func TestClientModelsAndMetrics(t *testing.T) {
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := ""
		status := http.StatusOK
		switch r.URL.Path {
		case "/api/peers":
			body = `[{"id":"peer","models":1,"catalog":{"available":true}}]`
		case "/metrics":
			body = "# HELP x ignored\nx 1\n"
		case "/v1/models":
			body = `{"data":[{"id":"model"}]}`
		default:
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d", status), Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	c := NewClient("http://swap", &http.Client{Transport: transport})
	if peers, err := c.Peers(context.Background()); err != nil || len(peers) != 1 || peers[0].ID != "peer" {
		t.Fatalf("peers = %+v, err = %v", peers, err)
	}
	models, err := c.Models(context.Background(), "http://swap")
	if err != nil || len(models) != 1 || models[0].ID != "model" {
		t.Fatalf("models = %+v, err = %v", models, err)
	}
	metrics, err := c.Metrics(context.Background())
	if err != nil || !strings.Contains(metrics, "x 1") {
		t.Fatalf("metrics = %q, err = %v", metrics, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
