//go:build windows

package engine

import (
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"unbound/engine/providers"
)

func startLabCommand(cmd *exec.Cmd) (func() error, error) {
	cmd.Dir = filepath.Dir(cmd.Path)
	return providers.StartWinDivert(cmd, 2*time.Second)
}

func GetHiddenSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
}
