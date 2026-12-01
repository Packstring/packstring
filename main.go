package main

import (
	"embed"
	"log"
	"os"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/packstring/packstring/internal/installer"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/service"
	"github.com/packstring/packstring/internal/supervisor"
)

//go:embed all:frontend/dist
var assets embed.FS

// appIcon is the tray and window icon, drawn per size by build/icon/make_icon.py.
// Release builds also carry build/windows/icon.ico as the exe resource; this
// copy covers the tray (which has no default of ours) and dev builds.
//
//go:embed build/windows/tray.ico
var appIcon []byte

// appName is the display name shown in the title bar and tray.
const appName = "Packstring"

func main() {
	// The installed copy waits here during a first-run handoff. This lets the
	// old Wails instance release its single-instance mutex before we acquire it.
	if err := installer.WaitForParent(os.Args); err != nil {
		log.Print(err)
		return
	}
	if service.HasArg(os.Args, "--print-host-contract") {
		if err := printHostContract(); err != nil {
			log.Print(err)
		}
		return
	}
	service.AppVersion = packstringVersion
	if label, ok := argValue(os.Args, "--admin-enroll"); ok {
		if err := runAdminEnroll(label); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--admin-enroll-ssh" {
		if len(os.Args) != 4 {
			log.Fatal("usage: --admin-enroll-ssh <ssh-host> <label>")
		}
		if err := runAdminEnrollSSH(os.Args[2], os.Args[3]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if service.HasArg(os.Args, "--admin-status") {
		if err := runAdminStatus(argsAfter(os.Args, "--admin-status")); err != nil {
			log.Fatal(err)
		}
		return
	}
	if service.HasArg(os.Args, "--admin-action") {
		if err := runAdminAction(argsAfter(os.Args, "--admin-action")); err != nil {
			log.Fatal(err)
		}
		return
	}
	if service.HasArg(os.Args, "--admin-devices") {
		if err := runAdminDevices(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if id, ok := argValue(os.Args, "--admin-revoke"); ok {
		if err := runAdminRevoke(id); err != nil {
			log.Fatal(err)
		}
		return
	}
	if service.HasArg(os.Args, "--service") {
		if err := service.Run(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if service.HasArg(os.Args, "--install-service") {
		if err := service.InstallFromArgs(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if service.HasArg(os.Args, "--uninstall-service") {
		if err := service.UninstallFromArgs(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	settings, err := loadSettings()
	if err != nil {
		log.Printf("settings: %v (using defaults)", err)
	}
	oplog = logstore.New(logsDir())
	sup := NewSupervisorService(settings)
	lanSvc := NewLANService(settings, sup)
	sup.lan = lanSvc
	logSvc := NewLogService(oplog, sup)
	gpus := &GPUService{}
	lanesSvc := NewLanesService(sup, gpus)
	lanesSvc.settings = settings
	gamingSvc := NewGamingService(settings, sup, lanesSvc, lanSvc)
	perfSvc := NewPerfService(sup)
	historySvc := NewHistoryService(settings, sup)
	historySvc.keyLabel = lanSvc.keyLabelFor
	logSvc.onModelLine = func(model, line string, at time.Time) {
		lanesSvc.acceptLogLine(model, line, at)
		perfSvc.acceptLogLine(model, line, at)
	}
	cfgSvc := NewConfigService(sup)
	cfgSvc.lanes = lanesSvc
	presetsSvc := NewPresetsService(settings)
	modelsSvc := NewModelsService(settings, sup, cfgSvc, lanesSvc, presetsSvc)
	modelsSvc.setHistoryService(historySvc)
	lanesSvc.models = modelsSvc
	profilesSvc := NewProfilesService(settings, sup, lanesSvc, modelsSvc)
	powerSvc := NewPowerService(sup, settings)
	lanesSvc.setPowerService(powerSvc)
	benchSvc := NewBenchService(modelsSvc, lanesSvc)
	benchSvc.setPowerService(powerSvc)
	logSvc.settings = settings
	logSvc.gpus = gpus
	logSvc.models = modelsSvc
	uiSvc := &UIService{st: settings}
	installSvc := NewInstallerService(settings)
	remoteSvc := NewRemoteHostsService()
	catalogSvc := NewCatalogService(lanesSvc, lanSvc, settings, remoteSvc, sup)
	companionSvc := NewCompanionService(sup, lanesSvc, cfgSvc, catalogSvc)

	app := application.New(application.Options{
		Name:        appName,
		Description: "Windows desktop GUI for llama-swap",
		Icon:        appIcon,
		Services: []application.Service{
			application.NewService(installSvc),
			application.NewService(sup),
			application.NewService(lanSvc),
			application.NewService(cfgSvc),
			application.NewService(gpus),
			application.NewService(lanesSvc),
			application.NewService(perfSvc),
			application.NewService(historySvc),
			application.NewService(modelsSvc),
			application.NewService(profilesSvc),
			application.NewService(benchSvc),
			application.NewService(gamingSvc),
			application.NewService(presetsSvc),
			application.NewService(NewExploreService(modelsSvc, settings)),
			application.NewService(uiSvc),
			application.NewService(logSvc),
			application.NewService(remoteSvc),
			application.NewService(catalogSvc),
			application.NewService(companionSvc),
			application.NewService(powerSvc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Windows: application.WindowsOptions{
			// Keep running in the tray when the window is closed.
			DisableQuitOnLastWindowClosed: true,
			// Records which Windows message (if any) ended the app.
			WndProcInterceptor: noteQuitMessage,
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "io.github.packstring",
		},
		// Only used by `go build -tags server` (UI in a browser, for testing).
		// Not 8080: that's llama-swap's port.
		Server: application.ServerOptions{Host: "127.0.0.1", Port: 34115},
	})
	installSvc.quit = app.Quit

	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            appName + " " + packstringVersion,
		Width:            winWidth,
		Height:           winHeight,
		MinWidth:         winMinWidth,
		MinHeight:        winMinHeight,
		BackgroundColour: application.NewRGB(16, 17, 22),
		URL:              "/" + os.Getenv("PACKSTRING_OPEN"), // e.g. "#config" (dev aid)
		Zoom:             uiSvc.Zoom(),                       // saved text size
	})
	uiSvc.window = window
	// Closing the window hides it; Quit lives in the tray menu.
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		window.Hide()
	})
	show := func() { window.Show(); fitToScreen(window); window.Focus() }
	// The screen may be smaller than the window (e.g. RDP at 1280x720, 150 %).
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		fitToScreen(window)
	})

	tray := app.SystemTray.New()
	tray.SetIcon(appIcon)
	tray.SetDarkModeIcon(appIcon)
	menu := app.NewMenu()
	status := menu.Add("llama-swap: stopped").SetEnabled(false)
	menu.AddSeparator()
	menu.Add("Open " + appName).OnClick(func(*application.Context) { show() })
	start := menu.Add("Start llama-swap").OnClick(func(*application.Context) { go sup.Start() })
	stop := menu.Add("Stop llama-swap").OnClick(func(*application.Context) { go sup.Stop() })
	restart := menu.Add("Restart llama-swap").OnClick(func(*application.Context) { go sup.Restart() })
	openUI := menu.Add("Open llama-swap UI").OnClick(func(*application.Context) { _ = sup.OpenLlamaSwapUI() })
	menu.Add("Gaming mode on/off").OnClick(func(*application.Context) {
		// Status may ask the service over the pipe; keep it off the menu thread.
		go func() { _ = gamingSvc.Set(!gamingSvc.Status().Enabled) }()
	})
	menu.AddSeparator()
	menu.Add("Quit").OnClick(func(*application.Context) {
		setQuitReason("Quit in the tray menu")
		app.Quit()
	})
	tray.SetMenu(menu)
	tray.OnClick(show)

	update := func(info SupervisorInfo) {
		st := info.State
		status.SetLabel("llama-swap: " + string(st))
		start.SetEnabled(info.Binary != "" && (st == supervisor.Stopped || st == supervisor.Crashed))
		stop.SetEnabled(st == supervisor.Running || st == supervisor.Starting)
		restart.SetEnabled(st == supervisor.Running)
		openUI.SetEnabled(st == supervisor.Running)
		menu.Update()
		tip := appName + " — llama-swap " + string(st)
		if info.Error != "" && st != supervisor.Running {
			tip += ": " + info.Error
		}
		if len(tip) > 120 { // Windows tray tooltips are short
			tip = tip[:117] + "..."
		}
		tray.SetTooltip(tip)
	}
	sup.onChange = update
	update(sup.Info())

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

func argValue(args []string, name string) (string, bool) {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1], true
		}
	}
	return "", false
}

// argsAfter returns the arguments that follow flag.
func argsAfter(args []string, flag string) []string {
	for i, arg := range args {
		if arg == flag {
			return args[i+1:]
		}
	}
	return nil
}
