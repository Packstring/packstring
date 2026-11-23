package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSlotsBusy(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   int
	}{
		{"two of four busy", 200, `[{"id":0,"is_processing":true},{"id":1,"is_processing":false},{"id":2,"is_processing":true},{"id":3}]`, 2},
		{"idle", 200, `[{"id":0,"is_processing":false}]`, 0},
		{"slots disabled", 501, `{"error":"This server does not support slots endpoint."}`, 0},
		{"not json", 200, `<html>`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/slots" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			if got := slotsBusy(context.Background(), srv.URL+"/"); got != c.want {
				t.Errorf("slotsBusy = %d, want %d", got, c.want)
			}
		})
	}
	if got := slotsBusy(context.Background(), "http://127.0.0.1:1"); got != 0 {
		t.Errorf("unreachable server: got %d, want 0", got)
	}
}
