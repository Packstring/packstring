package main

import (
	"math"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Zoom limits: 50 % to 200 %, in 10 % steps.
const (
	minZoom  = 0.5
	maxZoom  = 2.0
	zoomStep = 0.1
)

// UIService holds window-level preferences, including the text size and README images.
// It uses WebView2's own zoom (like browser zoom), so everything scales
// together, the Monaco editor included.
type UIService struct {
	st     *settingsStore
	window *application.WebviewWindow // set by main once the window exists
}

// Version returns the Packstring version embedded in this build.
func (u *UIService) Version() string { return packstringVersion }

func clampZoom(z float64) float64 {
	if z <= 0 || math.IsNaN(z) {
		return 1
	}
	z = math.Round(z/zoomStep) * zoomStep
	return math.Max(minZoom, math.Min(maxZoom, z))
}

// Zoom returns the saved text size (1 = 100 %).
func (u *UIService) Zoom() float64 { return clampZoom(u.st.get().Zoom) }

// setZoom applies and saves a text size; it returns the value used.
func (u *UIService) setZoom(z float64) (float64, error) {
	z = clampZoom(z)
	if u.window != nil {
		u.window.SetZoom(z)
	}
	if u.st.get().Zoom == z {
		return z, nil
	}
	_, err := u.st.update(func(set *Settings) { set.Zoom = z })
	return z, err
}

// ZoomBy changes the text size by steps (+1 bigger, -1 smaller, 0 reset).
func (u *UIService) ZoomBy(steps int) (float64, error) {
	if steps == 0 {
		return u.setZoom(1)
	}
	return u.setZoom(u.Zoom() + float64(steps)*zoomStep)
}

// ReadmeImages reports whether README images should be loaded.
func (u *UIService) ReadmeImages() bool { return !u.st.get().HideReadmeImages }

// SetReadmeImages saves whether README images should be loaded; it returns the value used.
func (u *UIService) SetReadmeImages(load bool) (bool, error) {
	if u.ReadmeImages() == load {
		return load, nil
	}
	_, err := u.st.update(func(set *Settings) { set.HideReadmeImages = !load })
	return load, err
}
