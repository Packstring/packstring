//go:build windows

package service

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
)

func (r *runtime) startAdmin() {
	r.mu.Lock()
	if r.admin == nil || r.adminAgent == nil || r.closed || r.adminServer != nil {
		r.mu.Unlock()
		return
	}
	address := r.cfg.AdminListen
	r.mu.Unlock()
	server, err := adminapi.Listen(address, r.admin, r.adminAgent)
	if err != nil {
		r.adminError = err
		r.logs.add("packstring", "error", fmt.Sprintf("admin API unavailable on %s; service continues: %v", address, err), time.Now())
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = server.HTTP.Close()
		return
	}
	r.adminServer = server
	r.mu.Unlock()
	go func() {
		if err := server.HTTP.Serve(server.Listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.logs.add("packstring", "error", "admin API stopped: "+err.Error(), time.Now())
		}
	}()
}
