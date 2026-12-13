package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"unbound/engine/customlua"
	"unbound/engine/internal/configdir"
)

var settingsMu sync.Mutex

const (
	ConfigDirName    = "Unbound"
	SettingsFileName = "settings.json"
)

// SetConfigDirForTest overrides the config directory during tests.
func SetConfigDirForTest(dir string) func() {
	return configdir.SetForTest(dir)
}

func GetConfigDir() (string, error) {
	return configdir.GetConfigDir()
}

func SaveCustomScript(content string) error {
	data := []byte(content)
	if err := customlua.Validate(data); err != nil {
		return err
	}
	path, err := customlua.Path()
	if err != nil {
		return err
	}
	staged, err := customlua.Stage(filepath.Dir(path), data)
	if err != nil {
		return err
	}
	if err := os.Rename(staged, path); err != nil {
		_ = os.Remove(staged)
		return err
	}
	return nil
}

func LoadCustomScript() (string, error) {
	// Keep malformed Lua editable. Only saving and starting require valid syntax.
	data, err := customlua.Read()
	if os.IsNotExist(err) {
		return "", nil
	}
	return string(data), err
}

func GetSettingsPath() (string, error) {
	configDir, err := GetConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, SettingsFileName), nil
}

func GetSettings() (*Settings, error) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	return loadSettings()
}

func loadSettings() (*Settings, error) {
	settingsPath, err := GetSettingsPath()
	if err != nil {
		return getDefaultSettings(), err
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return getDefaultSettings(), nil
		}
		return getDefaultSettings(), err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return getDefaultSettings(), err
	}
	if raw == nil {
		return getDefaultSettings(), errors.New("settings must be an object")
	}
	var settings Settings
	if err := json.Unmarshal(data, &settings); err != nil {
		return getDefaultSettings(), err
	}
	// Legacy migration: settings written before autoStartProfile existed tied
	// the "Автозапуск" checkbox to both OS registration and profile startup.
	// Users who relied on that keep it; fresh installs start inert.
	if _, present := raw["autoStartProfile"]; !present && settings.AutoStart {
		settings.AutoStartProfile = true
	}
	if len(settings.AutoTuneTargets) == 0 {
		settings.AutoTuneTargets = []string{"youtube", "discord", "steam", "general"}
	}
	if settings.DiagnosticsMode == "" {
		settings.DiagnosticsMode = "quick"
	}
	if settings.AutoUpdatePolicy == "" {
		settings.AutoUpdatePolicy = "check_only"
	}
	return &settings, nil
}

func SaveSettings(settings *Settings) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	return writeSettings(settings)
}

// SavePreferences never overwrites a newer profile selection or favorite
// change with a stale copy from a settings window.
func SavePreferences(next Settings) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	current, err := loadSettings()
	if err != nil {
		return err
	}
	next.DefaultProfile = current.DefaultProfile
	next.FavoriteProfiles = current.FavoriteProfiles
	return writeSettings(&next)
}

func ToggleFavorite(profile string) ([]string, error) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	s, err := loadSettings()
	if err != nil {
		return nil, err
	}
	for i, name := range s.FavoriteProfiles {
		if name == profile {
			s.FavoriteProfiles = append(s.FavoriteProfiles[:i], s.FavoriteProfiles[i+1:]...)
			return s.FavoriteProfiles, writeSettings(s)
		}
	}
	s.FavoriteProfiles = append(s.FavoriteProfiles, profile)
	return s.FavoriteProfiles, writeSettings(s)
}

// ApplyAutoStartSetting registers or removes the OS-level autostart entry
// (scheduled task on Windows, launchd/xdg equivalents elsewhere). It is the
// exported seam used by the app layer; engine.SaveSettings deliberately
// stays pure persistence so that saving unrelated fields never rewrites the
// OS autostart registration — which on Windows means deleting and recreating
// a scheduled task and therefore requires elevation.
func ApplyAutoStartSetting(enable bool) error {
	return applyAutoStartSetting(enable)
}

func SaveLastProfile(profileName string) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	settings, err := loadSettings()
	if err != nil {
		return err
	}
	settings.DefaultProfile = profileName
	return writeSettings(settings)
}

func writeSettings(settings *Settings) error {
	settingsPath, err := GetSettingsPath()
	if err != nil {
		return err
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return WritePrivateFile(settingsPath, data)
}

// WritePrivateFile replaces a user file only after flushing a complete sibling.
func WritePrivateFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".unbound-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func getDefaultSettings() *Settings {
	return &Settings{
		AutoStart:          false,
		StartMinimized:     false,
		AutoStartProfile:   false,
		DefaultProfile:     "",
		StartupProfileMode: "Последний использованный",
		GameFilter:         true,
		AutoUpdateEnabled:  true,
		ShowLogs:           true,
		AutoTuneTargets:    []string{"youtube", "discord", "steam", "general"},
		DiagnosticsMode:    "quick",
		AutoUpdatePolicy:   "check_only",
	}
}
