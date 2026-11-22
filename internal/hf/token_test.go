package hf

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const fakeToken = "hf_fakeTokenForTestsOnly"

// hubAndCDN starts a fake Hugging Face (on 127.0.0.1) whose file URLs
// redirect to a fake CDN on a different host name (localhost), like the
// real one does. It records every Authorization header the CDN sees.
func hubAndCDN(t *testing.T, body []byte) (hub *httptest.Server, cdnAuth func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Write(body)
	}))
	t.Cleanup(cdn.Close)
	cdnURL := strings.Replace(cdn.URL, "127.0.0.1", "localhost", 1)

	hub = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/whoami-v2":
			if r.Header.Get("Authorization") != "Bearer "+fakeToken {
				http.Error(w, "bad token", http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"name":"tester","type":"user"}`)
		case strings.Contains(r.URL.Path, "/resolve/main/"):
			if r.Header.Get("Authorization") != "Bearer "+fakeToken {
				http.Error(w, "gated", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, cdnURL+"/signed/blob?sig=abc", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(hub.Close)
	return hub, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

func TestWhoAmI(t *testing.T) {
	hub, _ := hubAndCDN(t, nil)
	c := &Client{HTTP: hub.Client(), Base: hub.URL}
	if name, err := c.WhoAmI(context.Background(), fakeToken); err != nil || name != "tester" {
		t.Errorf("good token: %q, %v", name, err)
	}
	if _, err := c.WhoAmI(context.Background(), "hf_wrong"); !errors.Is(err, ErrBadToken) {
		t.Errorf("bad token: err = %v", err)
	}
}

func TestTokenGoesOnlyToHub(t *testing.T) {
	body := []byte("gated model bytes")
	hub, cdnAuth := hubAndCDN(t, body)
	c := &Client{HTTP: &http.Client{}, Base: hub.URL}
	f := File{Path: "model-Q4_K_M.gguf", Size: int64(len(body)), SHA256: shaOf(body)}
	dest := filepath.Join(t.TempDir(), "m.gguf")

	// Without a token, a gated file is refused with a clear message.
	err := Fetch(context.Background(), c.HTTP, c.FileURL("org/gated", f), dest, f.Size, f.SHA256, c.AuthHeader(c.FileURL("org/gated", f)), func(int64) {})
	if err == nil || !strings.Contains(err.Error(), "gated") {
		t.Fatalf("anonymous gated download: err = %v", err)
	}

	c.SetToken(fakeToken)
	if !c.HasToken() {
		t.Fatal("HasToken false after SetToken")
	}
	u := c.FileURL("org/gated", f)
	if err := Fetch(context.Background(), c.HTTP, u, dest, f.Size, f.SHA256, c.AuthHeader(u), func(int64) {}); err != nil {
		t.Fatal(err)
	}
	for _, a := range cdnAuth() {
		if a != "" {
			t.Fatalf("the CDN received an Authorization header: %q", a)
		}
	}

	// ResolveURL returns the signed link without following it.
	before := len(cdnAuth())
	loc, err := c.ResolveURL(context.Background(), "org/gated", f)
	if err != nil || !strings.Contains(loc, "localhost") || !strings.Contains(loc, "sig=abc") {
		t.Errorf("ResolveURL = %q, %v", loc, err)
	}
	if len(cdnAuth()) != before {
		t.Error("ResolveURL followed the redirect")
	}

	// The token is never offered to other hosts.
	if a := c.AuthHeader("https://evil.example/x"); a != "" {
		t.Error("AuthHeader for another host")
	}
	if a := c.AuthHeader(strings.Replace(hub.URL, "127.0.0.1", "localhost", 1) + "/x"); a != "" {
		t.Error("AuthHeader for a different host name")
	}
	c.SetToken("")
	if c.AuthHeader(u) != "" || c.HasToken() {
		t.Error("token still used after clearing")
	}
}
