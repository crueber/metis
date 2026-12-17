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

	newPageItem := fileMenuItem.GetSubmenu().FindByLabel("New Page")
	if newPageItem == nil {
		t.Fatal("missing File -> New Page menu item")
	}
	if newPageItem.GetAccelerator() == "" {
		t.Fatal("File -> New Page missing accelerator")
	}

	newRootItem := fileMenuItem.GetSubmenu().FindByLabel("New Top-Level Page")
	if newRootItem == nil {
		t.Fatal("missing File -> New Top-Level Page menu item")
	}
	if newRootItem.GetAccelerator() == "" {
		t.Fatal("File -> New Top-Level Page missing accelerator")
	}

	shortcutsItem := helpMenuItem.GetSubmenu().FindByLabel("Keyboard Shortcuts")
	if shortcutsItem == nil {
		t.Fatal("missing Help -> Keyboard Shortcuts menu item")
	}
	if shortcutsItem.GetAccelerator() == "" {
		t.Fatal("Help -> Keyboard Shortcuts missing accelerator")
	}

	for _, action := range []string{"new-page", "new-root-page", "shortcuts"} {
		fn, ok := actions[action]
		if !ok || fn == nil {
			t.Fatalf("missing click handler for action %q", action)
		}
		fn(nil)
	}

	want := []emittedEvent{
		{name: "metis:shortcut", payload: map[string]string{"action": "new-page"}},
		{name: "metis:shortcut", payload: map[string]string{"action": "new-root-page"}},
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
	if menu.FindByRole(application.CloseWindow) == nil {
		t.Fatal("expected CloseWindow role in File menu")
	}
}
