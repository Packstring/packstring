package main

import "github.com/wailsapp/wails/v3/pkg/application"

// Preferred and minimum window sizes, in device-independent pixels.
const (
	winWidth, winHeight       = 1200, 820
	winMinWidth, winMinHeight = 900, 600
)

// fitToScreen keeps the whole window, title bar included, on its screen.
//
// Small screens are common here: an RDP session at 1280x720 with 150 %
// scaling leaves about 670 px of height, less than the preferred 820, and
// Windows then places the window with its title bar (and the close,
// minimise and maximise buttons) above the top of the screen.
func fitToScreen(w *application.WebviewWindow) {
	s, err := w.GetScreen()
	if err != nil || s == nil {
		return
	}
	wa := s.WorkArea
	const margin = 8
	maxW, maxH := wa.Width-2*margin, wa.Height-2*margin
	if maxW <= 0 || maxH <= 0 {
		return
	}
	width, height := w.Size()
	if width > maxW || height > maxH {
		w.SetMinSize(min(winMinWidth, maxW), min(winMinHeight, maxH))
		w.SetSize(min(width, maxW), min(height, maxH))
		w.Center()
		return
	}
	// It fits; make sure the title bar is on screen and enough of the
	// window is visible to grab.
	x, y := w.Position()
	if y < wa.Y || y > wa.Y+wa.Height-50 || x+width < wa.X+100 || x > wa.X+wa.Width-100 {
		w.Center()
	}
}
