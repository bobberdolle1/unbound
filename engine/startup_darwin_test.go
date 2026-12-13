//go:build darwin
// +build darwin

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchAgentTray(t *testing.T) {
	for _, minimized := range []bool{false, true} {
		plist := launchAgent("/Applications/Me & You.app/Unbound", minimized)
		if strings.Contains(plist, "<string>--tray</string>") != minimized || !strings.Contains(plist, "Me &amp; You.app") {
			t.Fatalf("invalid plist: %s", plist)
		}
	}
}

func TestMacAutoStart_PathResolution(t *testing.T) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("failed to get home dir: %v", err)
	}

	plistPath := filepath.Join(homeDir, "Library", "LaunchAgents", MacOSPlistFilename)
	if plistPath == "" {
		t.Errorf("expected non-empty plist path")
	}

	// Test IsAutoStartEnabled doesn't panic
	_, _ = IsAutoStartEnabled()
}
