//go:build darwin
// +build darwin

package engine

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
)

const (
	macOSLaunchAgentsPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.bobberdolle1.unbound</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>%s
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <false/>
    <key>StandardOutPath</key>
    <string>/dev/null</string>
    <key>StandardErrorPath</key>
    <string>/dev/null</string>
</dict>
</plist>
`
)

func launchAgent(path string, minimized bool) string {
	args := ""
	if minimized {
		args = "\n        <string>--tray</string>"
	}
	return fmt.Sprintf(macOSLaunchAgentsPlist, html.EscapeString(path), args)
}

// EnableAutoStart creates a launchd plist file in ~/Library/LaunchAgents/
func EnableAutoStart() error {
	logger := GetLogger()
	logger.Info("Startup", "Enabling auto-start via launchd")

	exePath, err := os.Executable()
	if err != nil {
		logger.Errorf("Startup", "Failed to get executable path: %v", err)
		return fmt.Errorf("failed to get executable path: %w", err)
	}

	exePath, err = filepath.Abs(exePath)
	if err != nil {
		logger.Errorf("Startup", "Failed to resolve absolute path: %v", err)
		return fmt.Errorf("failed to resolve absolute path: %w", err)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	launchAgentsDir := filepath.Join(homeDir, "Library", "LaunchAgents")
	if err := os.MkdirAll(launchAgentsDir, 0755); err != nil {
		return fmt.Errorf("failed to create LaunchAgents directory: %w", err)
	}

	plistPath := filepath.Join(launchAgentsDir, MacOSPlistFilename)
	s, err := GetSettings()
	if err != nil {
		return err
	}
	plistContent := launchAgent(exePath, s.StartMinimized)

	if err := WritePrivateFile(plistPath, []byte(plistContent)); err != nil {
		logger.Errorf("Startup", "Failed to write plist: %v", err)
		return fmt.Errorf("failed to write plist: %w", err)
	}

	// RunAtLoad would start another instance immediately. Registration is
	// for the next login, not a request to start or stop the running app.
	logger.Info("Startup", "Auto-start registered for next login")
	return nil
}

// DisableAutoStart removes the launch agent for the next login.
func DisableAutoStart() error {
	logger := GetLogger()
	logger.Info("Startup", "Disabling auto-start via launchd")

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}

	plistPath := filepath.Join(homeDir, "Library", "LaunchAgents", MacOSPlistFilename)

	if err := os.Remove(plistPath); err != nil {
		if os.IsNotExist(err) {
			logger.Debug("Startup", "Plist file does not exist (already disabled)")
			return nil
		}
		logger.Errorf("Startup", "Failed to remove plist: %v", err)
		return fmt.Errorf("failed to remove plist: %w", err)
	}

	logger.Info("Startup", "Auto-start disabled successfully")
	return nil
}

func IsAutoStartEnabled() (bool, error) {
	info, err := QueryAutoStartTaskRegistration()
	if err != nil {
		return false, err
	}
	return info.Exists, nil
}

func QueryAutoStartTaskRegistration() (*TaskRegistrationInfo, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	plistPath := filepath.Join(homeDir, "Library", "LaunchAgents", MacOSPlistFilename)
	if _, err := os.Stat(plistPath); os.IsNotExist(err) {
		return &TaskRegistrationInfo{Exists: false}, nil
	}
	data, err := os.ReadFile(plistPath)
	if err != nil {
		return nil, err
	}
	return &TaskRegistrationInfo{
		Exists:     true,
		RawCommand: string(data),
		TaskState:  "Registered",
	}, nil
}

func SelfHealAutoStart() (bool, error) {
	settings, err := GetSettings()
	if err != nil || !settings.AutoStart {
		return false, nil
	}
	info, err := QueryAutoStartTaskRegistration()
	if err != nil {
		return false, err
	}
	exe, err := os.Executable()
	if err != nil {
		return false, err
	}
	absExe, err := filepath.Abs(exe)
	if err != nil {
		return false, err
	}
	if !info.Exists || info.RawCommand != launchAgent(absExe, settings.StartMinimized) {
		if err := EnableAutoStart(); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}
