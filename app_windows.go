//go:build windows

package main

import (
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
	"unbound/engine"
	"unbound/engine/providers"
)

func checkAdminPrivileges() (bool, error) {
	var sid *windows.SID
	err := windows.AllocateAndInitializeSid(
		&windows.SECURITY_NT_AUTHORITY,
		2,
		windows.SECURITY_BUILTIN_DOMAIN_RID,
		windows.DOMAIN_ALIAS_RID_ADMINS,
		0, 0, 0, 0, 0, 0,
		&sid)
	if err != nil {
		return false, err
	}
	defer windows.FreeSid(sid)

	token := windows.Token(0)
	member, err := token.IsMember(sid)
	if err != nil {
		return false, err
	}
	return member, nil
}

func registerOSProviders(a *App, assets *engine.AssetPaths) {
	zapretProvider := providers.NewZapret2WindowsProvider(assets.BinDir, assets.LuaDir, assets.EngineSHA256, a.debugMode)

	// Register status callback for Wails events
	zapretProvider.SetStatusCallback(a.providerStatusChanged)

	// Register log callback for real-time logs and adaptive circular events
	zapretProvider.SetLogCallback(func(log string) {
		runtime.EventsEmit(a.ctx, "engine_log", log)
		engine.ParseAdaptiveLogEvent(log)
	})

	engine.RegisterWindowsProfileCatalog(zapretProvider, assets.LuaDir)

	a.manager.Register(zapretProvider)
}
