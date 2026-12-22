package main

import (
	"io"
	"log/slog"
	"reflect"
	"runtime"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestBuildDesktopMenuNonDarwinReturnsNil(t *testing.T) {
	for _, goos := range []string{"linux", "windows", "freebsd", ""} {
		menu, actions := buildDesktopMenuWithActions(goos, func(string, any) {})
		if menu != nil {
			t.Fatalf("buildDesktopMenu(%q) = %v, want nil", goos, menu)
		}
		if actions != nil {
			t.Fatalf("buildDesktopMenuWithActions(%q) returned non-nil actions: %v", goos, actions)
		}
		if got := buildDesktopMenu(goos, nil); got != nil {
			t.Fatalf("buildDesktopMenu(%q, nil) = %v, want nil", goos, got)
		}
	}
}

func TestBuildDesktopMenuDarwinItemsAndActions(t *testing.T) {
	type emittedEvent struct {
		name    string
		payload any
	}
	var events []emittedEvent
	emitEvent := func(name string, payload any) {
		events = append(events, emittedEvent{name: name, payload: payload})
	}

	menu, actions := buildDesktopMenuWithActions("darwin", emitEvent)
	if menu == nil {
		t.Fatal("buildDesktopMenu(darwin) returned nil")
	}
	defer menu.Destroy()

	fileMenuItem := menu.FindByLabel("File")
	if fileMenuItem == nil || !fileMenuItem.IsSubmenu() || fileMenuItem.GetSubmenu() == nil {
		t.Fatalf("missing File submenu: %+v", fileMenuItem)
	}
	helpMenuItem := menu.FindByLabel("Help")
	if helpMenuItem == nil || !helpMenuItem.IsSubmenu() || helpMenuItem.GetSubmenu() == nil {
		t.Fatalf("missing Help submenu: %+v", helpMenuItem)
	}

	accelFor := func(darwin, other string) string {
		if runtime.GOOS == "darwin" {
			return darwin
		}
		return other
	}
	wantItems := map[string]string{
		"New Tab":            accelFor("Cmd+T", "Ctrl+T"),
		"New Page":           accelFor("Cmd+N", "Ctrl+N"),
		"New Top-Level Page": accelFor("Cmd+Shift+N", "Ctrl+Shift+N"),
		"New Window":         accelFor("Cmd+Option+N", "Alt+Ctrl+N"),
		"Close Tab":          accelFor("Cmd+W", "Ctrl+W"),
		"Close Window":       accelFor("Cmd+Shift+W", "Ctrl+Shift+W"),
	}
	for label, wantAccel := range wantItems {
		item := fileMenuItem.GetSubmenu().FindByLabel(label)
		if item == nil {
			t.Fatalf("missing File -> %s menu item", label)
		}
		if gotAccel := item.GetAccelerator(); gotAccel != wantAccel {
			t.Fatalf("File -> %s accelerator = %q, want %q", label, gotAccel, wantAccel)
		}
	}

	shortcutsItem := helpMenuItem.GetSubmenu().FindByLabel("Keyboard Shortcuts")
	if shortcutsItem == nil {
		t.Fatal("missing Help -> Keyboard Shortcuts menu item")
	}
	wantHelpAccel := accelFor("Cmd+/", "Ctrl+/")
	if shortcutsItem.GetAccelerator() != wantHelpAccel {
		t.Fatalf("Help -> Keyboard Shortcuts accelerator = %q, want %q", shortcutsItem.GetAccelerator(), wantHelpAccel)
	}

	for _, action := range []string{"new-tab", "new-page", "new-root-page", "new-window", "close-tab", "shortcuts"} {
		fn, ok := actions[action]
		if !ok || fn == nil {
			t.Fatalf("missing click handler for action %q", action)
		}
		fn(nil)
	}
	if fn, ok := actions["close-window"]; !ok || fn == nil {
		t.Fatal("missing click handler for action close-window")
	} else {
		fn(nil)
	}

	want := []emittedEvent{
		{name: "metis:shortcut", payload: map[string]string{"action": "new-tab"}},
		{name: "metis:shortcut", payload: map[string]string{"action": "new-page"}},
		{name: "metis:shortcut", payload: map[string]string{"action": "new-root-page"}},
		{name: "metis:shortcut", payload: map[string]string{"action": "new-window"}},
		{name: "metis:shortcut", payload: map[string]string{"action": "close-tab"}},
		{name: "metis:shortcut", payload: map[string]string{"action": "shortcuts"}},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("emitted events = %#v, want %#v", events, want)
	}
}

func TestBuildDesktopMenuDarwinNilEmitEventSafe(t *testing.T) {
	menu, actions := buildDesktopMenuWithActions("darwin", nil)
	if menu == nil {
		t.Fatal("buildDesktopMenu(darwin, nil) returned nil")
	}
	defer menu.Destroy()

	for action, fn := range actions {
		if fn == nil {
			t.Fatalf("nil handler for action %q", action)
		}
		fn(nil)
	}
}

func TestBuildDesktopMenuDarwinWithApplicationIncludesAppMenu(t *testing.T) {
	wailsApp := application.New(application.Options{
		Name:   "Metis",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Assets: application.AssetOptions{DisableLogging: true},
	})

	menu := buildDesktopMenu("darwin", func(string, any) {})
	if menu == nil {
		t.Fatal("buildDesktopMenu(darwin) returned nil")
	}
	defer menu.Destroy()

	wailsApp.Menu.Set(menu)
	if got := wailsApp.Menu.GetApplicationMenu(); got != menu {
		t.Fatalf("GetApplicationMenu() = %v, want %v", got, menu)
	}
	if runtime.GOOS == "darwin" {
		if menu.FindByRole(application.AppMenu) == nil {
			t.Fatal("expected AppMenu role on darwin when application is initialized")
		}
	}
	if menu.FindByRole(application.EditMenu) == nil {
		t.Fatal("expected EditMenu role")
	}
	if menu.FindByRole(application.ViewMenu) == nil {
		t.Fatal("expected ViewMenu role")
	}
	if menu.FindByRole(application.WindowMenu) == nil {
		t.Fatal("expected WindowMenu role")
	}
	fileMenu := menu.FindByLabel("File")
	if fileMenu == nil || fileMenu.GetSubmenu() == nil {
		t.Fatal("expected File submenu")
	}
	wantCloseTab := "Ctrl+W"
	wantCloseWin := "Ctrl+Shift+W"
	if runtime.GOOS == "darwin" {
		wantCloseTab = "Cmd+W"
		wantCloseWin = "Cmd+Shift+W"
	}
	if ct := fileMenu.GetSubmenu().FindByLabel("Close Tab"); ct == nil || ct.GetAccelerator() != wantCloseTab {
		t.Fatalf("expected File -> Close Tab with %s, got %+v", wantCloseTab, ct)
	}
	if cw := fileMenu.GetSubmenu().FindByLabel("Close Window"); cw == nil || cw.GetAccelerator() != wantCloseWin {
		t.Fatalf("expected File -> Close Window with %s, got %+v", wantCloseWin, cw)
	}
}
