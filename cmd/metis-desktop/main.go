package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/config"
)

var (
	version = "0.1.0-dev"
	commit  = "unknown"
)

func resolveDataDir(getenv func(string) string, userConfigDir func() (string, error)) (string, error) {
	if getenv != nil {
		if dir := getenv("METIS_DATA_DIR"); dir != "" {
			return dir, nil
		}
	}
	base, err := userConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(base, "Metis"), nil
}

func newDesktopStandaloneApp(ctx context.Context, dataDir, buildVersion, buildCommit string) (*app.App, error) {
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeStandalone
	cfg.DataDir = dataDir
	cfg.DBURL = filepath.Join(dataDir, "metis.db")
	cfg.Mailer = "noop"
	return app.NewStandaloneApp(ctx, cfg, app.Options{
		Build:  buildVersion,
		Commit: buildCommit,
	})
}

func newWailsOptions(standaloneApp *app.App) application.Options {
	return application.Options{
		Name:        "Metis",
		Description: "Local-first personal knowledge management and workspace app",
		Assets: application.AssetOptions{
			Handler: standaloneApp.Handler(),
		},
		OnShutdown: func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = standaloneApp.Close(ctx)
		},
	}
}

func mainWindowOptions() application.WebviewWindowOptions {
	return application.WebviewWindowOptions{
		Name:      "main",
		Title:     "Metis",
		Width:     1280,
		Height:    800,
		MinWidth:  360,
		MinHeight: 540,
		URL:       "/",
	}
}

func main() {
	dataDir, err := resolveDataDir(os.Getenv, os.UserConfigDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop data dir error: %v\n", err)
		os.Exit(1)
	}

	ctx := context.Background()
	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, version, commit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop startup error: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = standaloneApp.Close(closeCtx)
	}()

	wailsApp := application.New(newWailsOptions(standaloneApp))
	unsubRealtime := standaloneApp.RegisterLocalRealtimeSink(func(ev string, payload any) {
		wailsApp.Event.Emit(ev, payload)
	})
	defer unsubRealtime()

	wailsApp.Window.NewWithOptions(mainWindowOptions())

	if err := wailsApp.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop runtime error: %v\n", err)
		os.Exit(1)
	}
}
