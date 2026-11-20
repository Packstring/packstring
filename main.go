package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed all:frontend/dist
var assets embed.FS

// appName is a placeholder until the project name is chosen (docs/MVP-SPEC.md Q1).
const appName = "llamaswap-gui"

func main() {
	app := application.New(application.Options{
		Name:        appName,
		Description: "Windows desktop GUI for llama-swap",
		Services: []application.Service{
			application.NewService(&GPUService{}),
			application.NewService(&PlacementService{}),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Windows: application.WindowsOptions{
			// Keep running in the tray when the window is closed.
			DisableQuitOnLastWindowClosed: true,
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "io.github.llamaswap-gui",
		},
	})

	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            appName,
		Width:            1200,
		Height:           780,
		MinWidth:         900,
		MinHeight:        600,
		BackgroundColour: application.NewRGB(16, 17, 22),
		URL:              "/",
	})
	// Closing the window hides it; Quit lives in the tray menu.
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		window.Hide()
	})

	tray := app.SystemTray.New()
	tray.SetTooltip(appName + " — llama-swap: not started")
	menu := app.NewMenu()
	menu.Add("Open").OnClick(func(*application.Context) { window.Show(); window.Focus() })
	menu.AddSeparator()
	// TODO(§6.1): Start / Stop / Restart llama-swap once internal/supervisor exists.
	menu.Add("Start llama-swap").SetEnabled(false)
	menu.Add("Open llama-swap UI").SetEnabled(false)
	menu.AddSeparator()
	menu.Add("Quit").OnClick(func(*application.Context) { app.Quit() })
	tray.SetMenu(menu)
	tray.OnClick(func() { window.Show(); window.Focus() })

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
