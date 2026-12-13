//go:build !windows

package engine

import (
	"os/exec"
	"syscall"
)

func startLabCommand(cmd *exec.Cmd) (func() error, error) {
	return nil, cmd.Start()
}

func GetHiddenSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}
