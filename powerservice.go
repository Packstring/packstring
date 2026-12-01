package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/power"
	"github.com/packstring/packstring/internal/service"
)

type PowerView struct {
	Snapshot  power.Snapshot            `json:"snapshot"`
	Profiles  map[string]power.Profiles `json:"profiles"`
	Available bool                      `json:"available"`
	Note      string                    `json:"note,omitempty"`
}

type PowerService struct {
	sup      *SupervisorService
	settings *settingsStore
}

func NewPowerService(sup *SupervisorService, settings *settingsStore) *PowerService {
	return &PowerService{sup: sup, settings: settings}
}

func (s *PowerService) client() (*service.Client, error) {
	if s == nil || s.sup == nil {
		return nil, errors.New("power profiles need the Windows service")
	}
	client := s.sup.serviceClient()
	if client == nil {
		return nil, errors.New("power profiles need the Windows service; install it in Settings first")
	}
	return client, nil
}

func (s *PowerService) View() (PowerView, error) {
	set := Settings{}
	if s.settings != nil {
		set = s.settings.get()
	}
	view := PowerView{Profiles: set.PowerProfiles, Snapshot: power.Snapshot{ApplyAutomatically: set.PowerApplyAutomatically}}
	client, err := s.client()
	if err != nil {
		view.Note = err.Error()
		return view, nil
	}
	snapshot, err := client.PowerStatus(context.Background())
	if err != nil {
		view.Note = err.Error()
		return view, nil
	}
	view.Snapshot, view.Available = snapshot, true
	return view, nil
}

func (s *PowerService) SetAutomatic(enabled bool) error {
	if s.settings == nil {
		return errors.New("settings are unavailable")
	}
	if client, err := s.client(); err == nil {
		if err := client.SetPowerAutomatic(context.Background(), enabled); err != nil {
			return err
		}
	}
	_, err := s.settings.update(func(set *Settings) { set.PowerApplyAutomatically = enabled })
	return err
}

func (s *PowerService) SaveProfile(id gpu.Identity, profile power.Profiles) error {
	if strings.TrimSpace(id.Name) == "" {
		return errors.New("GPU identity is required")
	}
	if s.settings == nil {
		return errors.New("settings are unavailable")
	}
	_, err := s.settings.update(func(set *Settings) {
		if set.PowerProfiles == nil {
			set.PowerProfiles = map[string]power.Profiles{}
		}
		set.PowerProfiles[gpu.IdentityKey(id)] = profile
	})
	return err
}

func (s *PowerService) Apply(req power.SetRequest) (power.Device, error) {
	client, err := s.client()
	if err != nil {
		return power.Device{}, err
	}
	return client.SetPower(context.Background(), req)
}

func (s *PowerService) ApplyProfile(id gpu.Identity, profile power.ProfileName) (power.Device, error) {
	client, err := s.client()
	if err != nil {
		return power.Device{}, err
	}
	snapshot, err := client.PowerStatus(context.Background())
	if err != nil {
		return power.Device{}, err
	}
	var device power.Device
	for _, candidate := range snapshot.Devices {
		if gpu.SameIdentity(candidate.Identity, id) {
			device = candidate
			break
		}
	}
	if device.Identity.Name == "" {
		return power.Device{}, errors.New("GPU is not present")
	}
	set := Settings{}
	if s.settings != nil {
		set = s.settings.get()
	}
	values := set.PowerProfiles[gpu.IdentityKey(id)]
	watts := device.DefaultW
	switch profile {
	case power.ProfileEfficient:
		if values.EfficientW > 0 {
			watts = values.EfficientW
		}
	case power.ProfileCustom:
		if values.CustomW > 0 {
			watts = values.CustomW
		}
	case power.ProfileMax:
	default:
		return power.Device{}, errors.New("unknown power profile")
	}
	return client.SetPower(context.Background(), power.SetRequest{Identity: device.Identity, Watts: power.ClampWatts(watts, device.MinW, device.MaxW), Profile: profile})
}

func (s *PowerService) Restore(id gpu.Identity) error {
	client, err := s.client()
	if err != nil {
		return err
	}
	return client.RestorePower(context.Background(), id)
}

func (s *PowerService) Energy(id gpu.Identity) (uint64, error) {
	client, err := s.client()
	if err != nil {
		return 0, err
	}
	return client.PowerEnergy(context.Background(), id)
}

// ServiceShutdown puts back the stock limit on every GPU Packstring capped,
// so quitting the app never leaves a card limited. GPUs it never touched
// are left alone, including limits set by other tools.
func (s *PowerService) ServiceShutdown() error {
	client, err := s.client()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snapshot, err := client.PowerStatus(ctx)
	if err != nil {
		return nil
	}
	for _, row := range snapshot.Applied {
		_ = client.RestorePower(ctx, row.Identity)
	}
	return nil
}
