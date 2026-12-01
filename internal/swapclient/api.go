package swapclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client reads the optional llama-swap companion APIs. It never writes the
// proxy configuration or calls its management endpoints with a side effect.
type Client struct {
	Base string
	HTTP *http.Client
}

func NewClient(base string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Client{Base: strings.TrimRight(base, "/"), HTTP: httpClient}
}

// Peer is the status returned by llama-swap's GET /api/peers. The peer proxy
// URL is configuration, not part of this response; callers join this status
// with the configured peers before using it.
type Peer struct {
	ID      string       `json:"id"`
	Models  int          `json:"models"`
	Catalog *PeerCatalog `json:"catalog,omitempty"`
}

type PeerCatalog struct {
	PeerID      string    `json:"peerID"`
	Source      string    `json:"source"`
	FetchedAt   time.Time `json:"fetchedAt"`
	LastAttempt time.Time `json:"lastAttempt"`
	LastError   string    `json:"lastError"`
	Available   bool      `json:"available"`
	Models      int       `json:"models"`
	Truncated   bool      `json:"truncated"`
	Dropped     int       `json:"dropped"`
}

// Model is an OpenAI-compatible /v1/models record from a peer.
type Model struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Aliases []string `json:"aliases"`
}

// Peers reads GET /api/peers. The response contains status only; configured
// peer proxy URLs are read from config.yaml by the caller.
func (c *Client) Peers(ctx context.Context) ([]Peer, error) {
	var raw json.RawMessage
	if err := c.getJSON(ctx, "/api/peers", &raw); err != nil {
		return nil, err
	}
	return ParsePeers(raw)
}

// Models reads an OpenAI-compatible GET /v1/models response.
func (c *Client) Models(ctx context.Context, base string) ([]Model, error) {
	u := strings.TrimRight(base, "/")
	if !strings.HasSuffix(u, "/v1") {
		u += "/v1"
	}
	var response struct {
		Data []Model `json:"data"`
	}
	if err := NewClient(u, c.HTTP).getJSON(ctx, "/models", &response); err != nil {
		return nil, err
	}
	return response.Data, nil
}

// Metrics reads the Prometheus text endpoint. Callers can fall back to their
// own collector when an older release does not serve this endpoint.
func (c *Client) Metrics(ctx context.Context) (string, error) {
	var body string
	if err := c.getText(ctx, "/metrics", &body); err != nil {
		return "", err
	}
	return body, nil
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	endpoint := c.Base + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("llama-swap %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

func (c *Client) getText(ctx context.Context, path string, out *string) error {
	endpoint := c.Base + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("llama-swap %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	*out = string(b)
	return nil
}

// Controller companion methods keep the existing lane client API intact.
func (c *Controller) Peers(ctx context.Context) ([]Peer, error) {
	return NewClient(c.base(), c.client()).Peers(ctx)
}

func (c *Controller) Metrics(ctx context.Context) (string, error) {
	return NewClient(c.base(), c.client()).Metrics(ctx)
}

func NormalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", fmt.Errorf("peer URL is empty")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("peer URL %q is invalid", raw)
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "/v1" {
		p = ""
	}
	u.Path = p
	u.RawQuery, u.Fragment, u.User = "", "", nil
	return strings.TrimRight(u.String(), "/"), nil
}
