//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"unbound/engine"
	"unbound/engine/providers"
)

func TestTrayIcon_ResourceLoading(t *testing.T) {
	if len(iconData) == 0 {
		t.Fatal("tray iconData is empty")
	}

	// Verify ICO format header (0x0000 0x0001)
	if len(iconData) < 6 {
		t.Fatalf("tray iconData length %d is less than ICO header size 6", len(iconData))
	}

	reserved := binary.LittleEndian.Uint16(iconData[0:2])
	icoType := binary.LittleEndian.Uint16(iconData[2:4])
	numImages := binary.LittleEndian.Uint16(iconData[4:6])

	if reserved != 0 || icoType != 1 {
		t.Fatalf("tray iconData is not a valid ICO file (reserved=%d, type=%d)", reserved, icoType)
	}

	if numImages == 0 {
		t.Fatal("tray ICO file contains 0 icon frames")
	}

	t.Logf("Successfully loaded tray icon (size: %d bytes, ICO frames: %d)", len(iconData), numImages)
}

func TestTrayIcon_Fallback(t *testing.T) {
	fakeIcon := []byte{}
	if len(fakeIcon) != 0 {
		t.Fatal("expected empty fallback check")
	}
	// Verify that iconData fallback is non-nil
	if bytes.Equal(iconData, fakeIcon) {
		t.Fatal("iconData equals empty slice")
	}
}

func TestTrayCachedServiceHealth(t *testing.T) {
	app := NewApp()
	if txt := app.cachedServiceText(); txt != "TLS: нет данных" {
		t.Fatalf("initial tray: %q", txt)
	}
	app.health.last = summarizeServiceHealth([]engine.ProbeResult{
		{Name: "a", Status: engine.StatusPass},
		{Name: "b", Status: engine.StatusFail, Class: engine.FailDNS},
	})
	if txt := app.cachedServiceText(); txt != "TLS: 1/2" {
		t.Fatalf("partial tray: %q", txt)
	}
	app.health.last.checkedAt = time.Now().Add(-serviceHealthTTL)
	if txt := app.cachedServiceText(); txt != "TLS: данные устарели" {
		t.Fatalf("stale tray: %q", txt)
	}
	app.providerStatusChanged(providers.StatusStopped)
	if txt := app.cachedServiceText(); txt != "TLS: нет данных" {
		t.Fatalf("stopped tray retained measurements: %q", txt)
	}
}

func TestTraySnapshotIdenticalComparison(t *testing.T) {
	s1 := trayStateSnapshot{
		status:     "Running",
		profile:    "Recommended",
		pingText:   "TLS: 2/3",
		autoTuning: false,
	}

	s2 := trayStateSnapshot{
		status:     "Running",
		profile:    "Recommended",
		pingText:   "TLS: 2/3",
		autoTuning: false,
	}

	if s1 != s2 {
		t.Error("Identical snapshots should be equal via value comparison")
	}

	s3 := s2
	s3.pingText = "TLS: 3/3"
	if s1 == s3 {
		t.Error("Different ping should not be equal")
	}
}

func TestTriggerTrayUpdateNonBlocking(t *testing.T) {
	app := NewApp()
	// Should never block even if channel buffer is full
	for range 10 {
		app.TriggerTrayUpdate()
	}
}

func TestShutdownQuitsStartedSystrayOnce(t *testing.T) {
	prevQuit := appSystrayQuit
	quitCalls := 0
	appSystrayQuit = func() { quitCalls++ }
	defer func() { appSystrayQuit = prevQuit }()

	// Shutdown without setupTray must not invoke systray.Quit
	app1 := NewApp()
	app1.shutdown(context.Background())
	if quitCalls != 0 {
		t.Fatalf("systray.Quit called without trayStarted: %d", quitCalls)
	}

	// Shutdown with trayStarted invokes systray.Quit exactly once
	app2 := NewApp()
	app2.trayCtx, app2.trayCancel = context.WithCancel(context.Background())
	app2.trayStarted = true
	app2.shutdown(context.Background())
	app2.quitTray()
	if quitCalls != 1 {
		t.Fatalf("expected 1 systray.Quit call, got %d", quitCalls)
	}
}
