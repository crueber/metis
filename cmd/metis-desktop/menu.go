package main

import "github.com/wailsapp/wails/v3/pkg/application"

// buildDesktopMenu constructs the macOS native application menu on darwin and
// returns nil on Windows and Linux so JS keydown handles shortcuts directly.
func buildDesktopMenu(goos string, emitEvent func(string, any)) *application.Menu {
	menu, _ := buildDesktopMenuWithActions(goos, emitEvent)
	return menu
}

func buildDesktopMenuWithActions(goos string, emitEvent func(string, any)) (*application.Menu, map[string]func(*application.Context)) {
	if goos != "darwin" {
		return nil, nil
	}
	emitShortcut := func(action string) func(*application.Context) {
		return func(*application.Context) {
			if emitEvent != nil {
				emitEvent("metis:shortcut", map[string]string{"action": action})
			}
		}
	}

	menu := application.NewMenu()
	if application.Get() != nil {
		menu.AddRole(application.AppMenu)
	}

	fileMenu := menu.AddSubmenu("File")
	newTabHandler := emitShortcut("new-tab")
	newPageHandler := emitShortcut("new-page")
	newRootPageHandler := emitShortcut("new-root-page")
	newWindowHandler := emitShortcut("new-window")
	closeTabHandler := emitShortcut("close-tab")
	closeWindowHandler := func(*application.Context) {
		if app := application.Get(); app != nil {
			if win := app.Window.Current(); win != nil {
				win.Close()
			}
		}
	}
	fileMenu.Add("New Tab").SetAccelerator("CmdOrCtrl+T").OnClick(newTabHandler)
	fileMenu.Add("New Page").SetAccelerator("CmdOrCtrl+N").OnClick(newPageHandler)
	fileMenu.Add("New Top-Level Page").SetAccelerator("CmdOrCtrl+Shift+N").OnClick(newRootPageHandler)
	fileMenu.Add("New Window").SetAccelerator("CmdOrCtrl+Alt+N").OnClick(newWindowHandler)
	fileMenu.AddSeparator()
	fileMenu.Add("Close Tab").SetAccelerator("CmdOrCtrl+W").OnClick(closeTabHandler)
	fileMenu.Add("Close Window").SetAccelerator("CmdOrCtrl+Shift+W").OnClick(closeWindowHandler)

	menu.AddRole(application.EditMenu)
	menu.AddRole(application.ViewMenu)
	menu.AddRole(application.WindowMenu)

	helpMenu := menu.AddSubmenu("Help")
	shortcutsHandler := emitShortcut("shortcuts")
	helpMenu.Add("Keyboard Shortcuts").SetAccelerator("CmdOrCtrl+/").OnClick(shortcutsHandler)

	return menu, map[string]func(*application.Context){
		"new-tab":       newTabHandler,
		"new-page":      newPageHandler,
		"new-root-page": newRootPageHandler,
		"new-window":    newWindowHandler,
		"close-tab":     closeTabHandler,
		"close-window":  closeWindowHandler,
		"shortcuts":     shortcutsHandler,
	}
}
