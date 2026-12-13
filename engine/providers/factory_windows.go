//go:build windows

package providers

func NewAutoTuneProvider(binDir, luaDir, _, engineSHA256 string) BypassProvider {
	return NewZapret2WindowsProvider(binDir, luaDir, engineSHA256, true)
}
