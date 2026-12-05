//go:build windows

package tools

import (
	"os/exec"
	"strconv"
	"syscall"
)

func prepareCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
}

func killCmdGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	// Terminate the entire process tree on Windows.
	_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	_ = cmd.Process.Kill()
}
