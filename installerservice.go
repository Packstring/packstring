package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/packstring/packstring/internal/installer"
	"github.com/packstring/packstring/internal/service"
)

// InstallInfo describes the small, non-modal first-run setup card.
type InstallInfo struct {
	Show              bool     `json:"show"`
	PackageManager    string   `json:"packageManager"`
	Installed         bool     `json:"installed"`
	RunningInstalled  bool     `json:"runningInstalled"`
	Update            bool     `json:"update"`
	InstalledPath     string   `json:"installedPath"`
	RunningVersion    string   `json:"runningVersion"`
	InstalledVersion  string   `json:"installedVersion"`
	ServiceInstalled  bool     `json:"serviceInstalled"`
	DesktopShortcut   string   `json:"desktopShortcut"`
	StartMenuShortcut string   `json:"startMenuShortcut"`
	CreatedShortcuts  []string `json:"createdShortcuts"`
}

// UninstallResult says what was removed and what Packstring left alone.
type UninstallResult struct {
	// Quitting is true when the running copy was the installed one: it quits
	// now and a cleanup process deletes it once it has exited.
	Quitting bool     `json:"quitting"`
	Kept     []string `json:"kept"`
}

type InstallOptions struct {
	DesktopShortcut   bool `json:"desktopShortcut"`
	StartMenuShortcut bool `json:"startMenuShortcut"`
	StartWhenDone     bool `json:"startWhenDone"`
}

type InstallResult struct {
	InstalledPath    string   `json:"installedPath"`
	CreatedShortcuts []string `json:"createdShortcuts"`
	Relaunched       bool     `json:"relaunched"`
}

// InstallerService owns the user-facing Packstring copy, not the llama-swap
// service copy. The latter remains under internal/service's existing flow.
type InstallerService struct {
	settings *settingsStore
	quit     func()
}

func NewInstallerService(settings *settingsStore) *InstallerService {
	return &InstallerService{settings: settings}
}

func (s *InstallerService) paths() (installer.Paths, error) {
	// On Windows UserCacheDir is %LOCALAPPDATA%.
	local, err := os.UserCacheDir()
	if err != nil {
		return installer.Paths{}, err
	}
	desktop, programs, err := installer.ShortcutDirs()
	if err != nil {
		return installer.Paths{}, err
	}
	return installer.PathsFor(local, desktop, programs), nil
}

func (s *InstallerService) plan() (installer.Plan, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return installer.Plan{}, "", err
	}
	paths, err := s.paths()
	if err != nil {
		return installer.Plan{}, "", err
	}
	serviceInstalled, _ := service.Installed()
	installedVersion, _ := installer.ReadVersion(paths.InstallExe)
	_, statErr := os.Stat(paths.InstallExe)
	set := s.settings.get()
	manager := packageManager(exe)
	return installer.MakePlan(exe, manager, paths, statErr == nil, installedVersion, packstringVersion, set.InstallDismissed, set.UpdateDismissedVersion, serviceInstalled), installedVersion, nil
}

func (s *InstallerService) Info() (InstallInfo, error) {
	if !installer.Supported() {
		return InstallInfo{}, nil
	}
	plan, installedVersion, err := s.plan()
	if err != nil {
		return InstallInfo{}, err
	}
	paths := plan.Paths
	set := s.settings.get()
	exe, _ := os.Executable()
	return InstallInfo{
		Installed:         fileExists(paths.InstallExe),
		RunningInstalled:  installer.IsInstalledPath(exe, paths.InstallExe),
		Show:              plan.Show,
		PackageManager:    plan.PackageManager,
		Update:            plan.Update,
		InstalledPath:     paths.InstallExe,
		RunningVersion:    packstringVersion,
		InstalledVersion:  installedVersion,
		ServiceInstalled:  plan.ServiceInstalled,
		DesktopShortcut:   paths.DesktopShortcut,
		StartMenuShortcut: paths.StartMenuShortcut,
		CreatedShortcuts:  slices.Clone(set.CreatedShortcuts),
	}, nil
}

// Dismiss records "don't ask again" for the install offer, or silences the
// update offer for this version only. Settings can call Reopen to clear both.
func (s *InstallerService) Dismiss() error {
	plan, _, err := s.plan()
	if err != nil {
		return err
	}
	_, err = s.settings.update(func(set *Settings) {
		if plan.Update {
			set.UpdateDismissedVersion = packstringVersion
		} else {
			set.InstallDismissed = true
		}
	})
	return err
}

func (s *InstallerService) Reopen() error {
	_, err := s.settings.update(func(set *Settings) { set.InstallDismissed, set.UpdateDismissedVersion = false, "" })
	return err
}

func (s *InstallerService) Install(options InstallOptions) (InstallResult, error) {
	if !installer.Supported() {
		return InstallResult{}, installer.ErrUnsupported
	}
	exe, err := os.Executable()
	if err != nil {
		return InstallResult{}, err
	}
	paths, err := s.paths()
	if err != nil {
		return InstallResult{}, err
	}
	if installer.IsInstalledPath(exe, paths.InstallExe) {
		return InstallResult{}, errors.New("Packstring is already running from its installed path")
	}
	if manager := packageManager(exe); manager != "" {
		return InstallResult{}, fmt.Errorf("Packstring was installed with %s; update it there", manager)
	}
	if err := installer.CopyExecutable(exe, paths.InstallExe); err != nil {
		return InstallResult{}, err
	}
	if err := installer.WriteVersion(paths.InstallExe, packstringVersion); err != nil {
		return InstallResult{}, fmt.Errorf("record installed Packstring version: %w", err)
	}

	created := slices.Clone(s.settings.get().CreatedShortcuts)
	create := func(path string) error {
		// A Packstring.lnk we didn't make is the user's: leave it alone and
		// don't adopt it, so Remove shortcuts never deletes it.
		if _, err := os.Stat(path); err == nil && len(installer.ManagedShortcutPaths(created, installer.Paths{DesktopShortcut: path})) == 0 {
			return nil
		}
		if err := installer.CreateShortcut(path, paths.InstallExe); err != nil {
			return err
		}
		created = appendUniquePath(created, path)
		_, err := s.settings.update(func(set *Settings) { set.CreatedShortcuts = slices.Clone(created) })
		return err
	}
	if options.DesktopShortcut {
		if err := create(paths.DesktopShortcut); err != nil {
			return InstallResult{}, err
		}
	}
	if options.StartMenuShortcut {
		if err := create(paths.StartMenuShortcut); err != nil {
			return InstallResult{}, err
		}
	}
	result := InstallResult{InstalledPath: paths.InstallExe, CreatedShortcuts: created}
	if options.StartWhenDone {
		if err := installer.LaunchAfter(paths.InstallExe, exe, os.Getpid()); err != nil {
			return InstallResult{}, fmt.Errorf("start installed Packstring: %w", err)
		}
		result.Relaunched = true
		if s.quit != nil {
			go func() {
				time.Sleep(75 * time.Millisecond)
				setQuitReason("restarting as the installed copy")
				s.quit()
			}()
		}
	}
	return result, nil
}

// Uninstall removes the shortcuts Packstring created and the per-user copy.
// Settings, downloaded builds, models and config.yaml are kept and listed.
// The UI asks for confirmation first. A package manager's copy and an
// installed Windows service are refused: those have their own uninstall.
func (s *InstallerService) Uninstall() (UninstallResult, error) {
	if !installer.Supported() {
		return UninstallResult{}, installer.ErrUnsupported
	}
	exe, err := os.Executable()
	if err != nil {
		return UninstallResult{}, err
	}
	if manager := packageManager(exe); manager != "" {
		return UninstallResult{}, fmt.Errorf("Packstring was installed with %s; uninstall it there", manager)
	}
	if installed, _ := service.Installed(); installed {
		return UninstallResult{}, errors.New("Uninstall the Windows service first (Settings, llama-swap service)")
	}
	paths, err := s.paths()
	if err != nil {
		return UninstallResult{}, err
	}
	if err := s.RemoveShortcuts(); err != nil {
		return UninstallResult{}, fmt.Errorf("remove shortcuts: %w", err)
	}
	quitting, err := installer.RemoveInstalled(paths, exe, os.Getpid())
	if err != nil {
		return UninstallResult{}, err
	}
	// Don't greet the user with the install card straight after uninstalling.
	if _, err := s.settings.update(func(set *Settings) { set.InstallDismissed = true }); err != nil {
		return UninstallResult{}, err
	}
	result := UninstallResult{Quitting: quitting}
	if dir, err := appDataDir(); err == nil && fileExists(dir) {
		result.Kept = append(result.Kept, dir)
	}
	if local, err := os.UserCacheDir(); err == nil {
		if dir := filepath.Join(local, "Packstring"); fileExists(dir) {
			result.Kept = append(result.Kept, dir)
		}
	}
	if quitting && s.quit != nil {
		go func() {
			time.Sleep(300 * time.Millisecond)
			setQuitReason("uninstalled")
			s.quit()
		}()
	}
	return result, nil
}

// RemoveShortcuts only considers the two exact paths Packstring recorded
// after creating. The UI asks for confirmation before calling this method.
func (s *InstallerService) RemoveShortcuts() error {
	if !installer.Supported() {
		return installer.ErrUnsupported
	}
	paths, err := s.paths()
	if err != nil {
		return err
	}
	set := s.settings.get()
	managed := installer.ManagedShortcutPaths(set.CreatedShortcuts, paths)
	for _, path := range managed {
		if err := installer.RemoveShortcut(path); err != nil {
			return err
		}
	}
	_, err = s.settings.update(func(set *Settings) { set.CreatedShortcuts = nil })
	return err
}

// packageManager checks the path Windows reports and, if that is a link (such
// as winget's alias in WinGet\Links), the file it points to.
func packageManager(exe string) string {
	if manager := installer.PackageManager(exe, fileExists); manager != "" {
		return manager
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return installer.PackageManager(resolved, fileExists)
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func appendUniquePath(paths []string, path string) []string {
	for _, existing := range paths {
		if installer.IsInstalledPath(existing, path) {
			return paths
		}
	}
	return append(paths, path)
}
