//go:build windows

package engine

import (
	"golang.org/x/sys/windows/registry"
)

const (
	RegistryRunKey  = `Software\Microsoft\Windows\CurrentVersion\Run`
	RegistryAppName = "Unbound"
)

func applyAutoStartSetting(enable bool) error {
	var err error
	if enable {
		err = EnableAutoStart()
	} else {
		err = DisableAutoStart()
	}
	if err != nil {
		return err
	}
	// Clean up any legacy registry autorun entry to prevent un-elevated launch conflicts
	if k, err := registry.OpenKey(registry.CURRENT_USER, RegistryRunKey, registry.SET_VALUE); err == nil {
		_ = k.DeleteValue(RegistryAppName)
		_ = k.Close()
	}

	return nil
}
