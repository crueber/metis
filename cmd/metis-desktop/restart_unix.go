//go:build !windows

package main

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
)

func launchDetachedRestart(targetPath string, isBundle bool) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" && isBundle {
		const script = `p=$1; t=$2; i=0; while kill -0 "$p" 2>/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done; exec /usr/bin/open -n "$t"`
		cmd = exec.Command("/bin/sh", "-c", script, "_", strconv.Itoa(os.Getpid()), targetPath) // #nosec G204 -- fixed shell script with positional parameters for detached macOS bundle relaunch
	} else {
		filteredArgs := filterRestartArgs(os.Args[1:])
		cmd = exec.Command(targetPath, filteredArgs...) // #nosec G204 -- targetPath is the detected desktop executable
	}
	cmd.Env = childRestartEnv(os.Getpid())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Start()
}
