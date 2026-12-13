//go:build linux

package engine

import "testing"

func TestDesktopCommandTray(t *testing.T) {
	for _, minimized := range []bool{false, true} {
		cmd, err := desktopCommand("/opt/App 100%/Unbound", minimized)
		want := `"/opt/App 100%%/Unbound"`
		if minimized {
			want += " --tray"
		}
		if err != nil || cmd != want {
			t.Fatalf("exec: %s %v", cmd, err)
		}
	}
	if _, err := desktopCommand("/opt/name\nExec=other", false); err == nil {
		t.Fatal("allowed a second entry")
	}
}
