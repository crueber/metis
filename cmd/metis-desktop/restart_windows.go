//go:build windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

const (
	winCreateNewProcessGroup = 0x00000200
	winDetachedProcess       = 0x00000008
)

func launchDetachedRestart(targetPath string, _ bool) error {
	filteredArgs := filterRestartArgs(os.Args[1:])
	cmd := exec.Command(targetPath, filteredArgs...) // #nosec G204 -- targetPath is the detected desktop executable
	cmd.Env = childRestartEnv(os.Getpid())
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: winCreateNewProcessGroup | winDetachedProcess,
	}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Start()
}
