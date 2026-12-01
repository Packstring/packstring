package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/service"
)

type GamingStatus struct {
	Enabled          bool     `json:"enabled"`
	Changing         bool     `json:"changing"`
	Restoring        bool     `json:"restoring"`
	Models           []string `json:"models"`
	Message          string   `json:"message"`
	ServiceSupported bool     `json:"serviceSupported"`
}

type GamingService struct {
	settings *settingsStore
	sup      *SupervisorService
	lanes    *LanesService
	lan      *LANService
	mu       sync.Mutex
}

func NewGamingService(settings *settingsStore, sup *SupervisorService, lanes *LanesService, lan *LANService) *GamingService {
	// A restore cannot survive a restart: its goroutine is gone. Clear the flag
	// so Gaming mode can be turned off again instead of staying stuck.
	if settings != nil && settings.get().GamingRestoring {
		_, _ = settings.update(func(cur *Settings) {
			cur.GamingRestoring = false
			cur.GamingMessage = "Gaming mode is on. Restoring stopped when Packstring closed; turn it off to try again."
		})
	}
	return &GamingService{settings: settings, sup: sup, lanes: lanes, lan: lan}
}

func (s *GamingService) Status() GamingStatus {
	if client := s.sup.serviceClient(); client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		remote, err := client.GamingStatus(ctx)
		cancel()
		if err == nil {
			return GamingStatus{Enabled: remote.Gaming, Changing: remote.ChangingGaming, Restoring: remote.RestoringGaming, Models: remote.GamingModels, Message: remote.GamingMessage, ServiceSupported: true}
		}
		if strings.Contains(err.Error(), "unknown service action") {
			return GamingStatus{Message: "Update the Windows service to use Gaming mode.", ServiceSupported: false}
		}
		return GamingStatus{Message: "Windows service is unavailable: " + err.Error(), ServiceSupported: true}
	}
	set := s.settings.get()
	message := set.GamingMessage
	if message == "" && set.GamingMode {
		message = "Gaming mode is on. Direct llama-swap clients are not held; use Packstring's LAN gateway."
	}
	return GamingStatus{Enabled: set.GamingMode, Restoring: set.GamingRestoring, Models: append([]string(nil), set.GamingModels...), Message: message, ServiceSupported: true}
}

func (s *GamingService) Set(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if client := s.sup.serviceClient(); client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := client.SetGaming(ctx, enabled)
		cancel()
		if errors.Is(err, service.ErrUnavailable) || strings.Contains(errString(err), "unknown service action") {
			return errors.New("update the Windows service to use Gaming mode")
		}
		return err
	}
	if enabled {
		set := s.settings.get()
		if set.GamingMode {
			return nil
		}
		ids := s.lanes.RunningIDs()
		if _, err := s.settings.update(func(cur *Settings) {
			cur.GamingMode, cur.GamingModels, cur.GamingRestoring = true, append([]string(nil), ids...), false
			cur.GamingMessage = "Freeing GPUs for Gaming mode. Direct llama-swap clients are not held; use Packstring's LAN gateway."
		}); err != nil {
			return err
		}
		s.lan.SetGaming(true)
		var firstErr error
		for _, id := range ids {
			if err := s.lanes.Unload(id); err != nil {
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if firstErr != nil {
			_, _ = s.settings.update(func(cur *Settings) {
				cur.GamingMessage = "Gaming mode is on, but a model did not unload: " + firstErr.Error()
			})
			return firstErr
		}
		_, _ = s.settings.update(func(cur *Settings) {
			cur.GamingMessage = "Gaming mode is on. Direct llama-swap clients are not held; use Packstring's LAN gateway."
		})
		return nil
	}
	set := s.settings.get()
	if !set.GamingMode || set.GamingRestoring {
		return nil
	}
	if _, err := s.settings.update(func(cur *Settings) { cur.GamingRestoring = true; cur.GamingMessage = "Restoring models" }); err != nil {
		return err
	}
	s.lan.SetGaming(true)
	ids := append([]string(nil), set.GamingModels...)
	go s.restoreLocal(ids)
	return nil
}

func (s *GamingService) restoreLocal(ids []string) {
	// Try every model, then end Gaming mode either way: the user asked to stop
	// gaming, so the hold must lift even if a model will not come back.
	var failed []string
	var loading []string
	for _, id := range ids {
		if err := s.lanes.loadForGamingRestore(id); err != nil {
			failed = append(failed, id+": "+err.Error())
		} else {
			loading = append(loading, id)
		}
	}
	deadline := time.NewTimer(30 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for len(loading) > 0 {
		running := s.lanes.RunningIDs()
		var waiting []string
		for _, id := range loading {
			if !containsString(running, id) {
				waiting = append(waiting, id)
			}
		}
		if len(waiting) == 0 {
			break
		}
		select {
		case <-deadline.C:
			for _, id := range waiting {
				failed = append(failed, id+": did not finish loading")
			}
			loading = nil
		case <-tick.C:
		}
	}
	message := "Models restored"
	if len(failed) > 0 {
		message = "Gaming mode is off, but some models did not come back: " + strings.Join(failed, "; ")
	}
	_, _ = s.settings.update(func(cur *Settings) {
		cur.GamingMode, cur.GamingRestoring, cur.GamingModels, cur.GamingMessage = false, false, nil, message
	})
	s.lan.SetGaming(false)
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
