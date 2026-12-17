//go:build windows

package main

import (
	"os"

	"github.com/wailsapp/wails/v3/pkg/application"

	"git.packden.us/crueber/metis/internal/updater"
)

func desktopWindowsOptions(dataDir string) application.WindowsOptions {
	if updater.ManagedByForProcess() == "" {
		return application.WindowsOptions{}
	}
	return application.WindowsOptions{
		WebviewUserDataPath: resolveMSIXWebviewDataPath(os.UserCacheDir, dataDir),
	}
}
