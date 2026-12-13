package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unbound/engine"
)

func TestGetBypassLists(t *testing.T) {
	app := NewApp()
	lists := app.GetBypassLists()
	expected := []string{"youtube.txt", "discord.txt", "other.txt", "ipset-exclude.txt"}

	if len(lists) != len(expected) {
		t.Fatalf("expected %d lists, got %d", len(expected), len(lists))
	}

	for i, name := range expected {
		if lists[i] != name {
			t.Errorf("expected list %d to be %s, got %s", i, name, lists[i])
		}
	}
}

func TestReadBypassList_InvalidPath(t *testing.T) {
	app := NewApp()
	_, err := app.ReadBypassList("../etc/passwd")
	if err == nil {
		t.Error("expected error for directory traversal attempt, got nil")
	} else if !strings.Contains(err.Error(), "file access denied") {
		t.Errorf("expected 'file access denied' error, got: %v", err)
	}
}

func TestSaveBypassList_InvalidPath(t *testing.T) {
	app := NewApp()
	err := app.SaveBypassList("../etc/passwd", "malicious content")
	if err == nil {
		t.Error("expected error for directory traversal attempt, got nil")
	} else if !strings.Contains(err.Error(), "file access denied") {
		t.Errorf("expected 'file access denied' error, got: %v", err)
	}
}

func TestReadSaveBypassList_Success(t *testing.T) {
	app := NewApp()

	defer engine.SetConfigDirForTest(t.TempDir())()
	testFileName := "other.txt"
	testContent := "example-domain.com\nanother-example.net"
	err := app.SaveBypassList(testFileName, testContent)
	if err != nil {
		t.Fatalf("failed to save bypass list: %v", err)
	}

	readContent, err := app.ReadBypassList(testFileName)
	if err != nil {
		t.Fatalf("failed to read bypass list: %v", err)
	}

	if readContent != testContent {
		t.Errorf("expected read content %q, got %q", testContent, readContent)
	}

}

func TestSaveSettingsRollsBackSystemFailure(t *testing.T) {
	dir := t.TempDir()
	defer engine.SetConfigDirForTest(dir)()
	defer engine.GetLogger().Close()
	dns, auto, tcp := appSetSecureDNS, appApplyAutoStart, appEnableTimestamps
	defer func() { appSetSecureDNS, appApplyAutoStart, appEnableTimestamps = dns, auto, tcp }()
	calls := 0
	appSetSecureDNS = func(bool) error { calls++; return errors.New("denied") }
	appApplyAutoStart = appSetSecureDNS
	appEnableTimestamps = func() error { return appSetSecureDNS(true) }
	app := NewApp()
	s, err := app.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []*bool{&s.SecureDNS, &s.AutoStart, &s.EnableTCPTimestamps} {
		*flag = true
		if err := app.SaveSettings(s); err == nil {
			t.Fatal("OS error hidden")
		}
		*flag = false
		got, err := app.GetSettings()
		if err != nil || got.SecureDNS || got.AutoStart || got.EnableTCPTimestamps {
			t.Fatalf("persisted failed change: %+v %v", got, err)
		}
	}
	before := calls
	s.SecureDNS = true
	release, err := engine.GetCoordinator().Acquire(engine.OpDoctor, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	err = app.SaveSettings(s)
	release()
	if err == nil || calls != before {
		t.Fatal("DNS mutation overlapped diagnostics")
	}
	s.AutoStart = true
	if app.SaveSettings(s) == nil || calls != before {
		t.Fatal("allowed multiple system writes")
	}
	s.AutoStart = false
	if err := os.WriteFile(filepath.Join(dir, engine.SettingsFileName), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if app.SaveSettings(s) == nil || calls != before {
		t.Fatal("invalid configuration overwritten")
	}
}

func TestSaveSettingsPreservesIndependentProfileChanges(t *testing.T) {
	defer engine.SetConfigDirForTest(t.TempDir())()
	app := NewApp()
	s, err := app.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.SaveLastProfile("Recommended"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ToggleFavoriteProfile("Saved"); err != nil {
		t.Fatal(err)
	}
	s.ShowLogs = !s.ShowLogs
	if err := app.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	got, err := app.GetSettings()
	if err != nil || got.DefaultProfile != "Recommended" || len(got.FavoriteProfiles) != 1 || got.FavoriteProfiles[0] != "Saved" || got.ShowLogs != s.ShowLogs {
		t.Fatalf("stale preferences: %+v %v", got, err)
	}
}

func TestAutoReconnectDoesNotStartDuringAutoTuneOrShutdown(t *testing.T) {
	for _, setup := range []struct {
		name string
		run  func(*App)
	}{
		{name: "AutoTune active", run: func(app *App) { app.autoTuneCancel = func() {} }},
		{name: "shutdown active", run: func(app *App) { app.closing = true }},
	} {
		t.Run(setup.name, func(t *testing.T) {
			app := NewApp()
			app.ctx = context.Background()
			setup.run(app)
			app.startAutoReconnect()
			if app.autoReconnectCancel != nil || app.autoReconnectID != 0 {
				t.Fatal("auto-reconnect monitor started during an exclusive lifecycle")
			}
		})
	}
}

func TestAutoReconnectFollowsSavedSettingDuringSession(t *testing.T) {
	defer engine.SetConfigDirForTest(t.TempDir())()
	defer engine.GetLogger().Close()
	app := NewApp()
	app.ctx = t.Context()
	app.manager, _ = productVNextTestManager(t)
	settings := &engine.Settings{}
	if err := engine.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	settings.AutoReconnect = true
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	app.mu.Lock()
	started := app.autoReconnectCancel != nil
	app.mu.Unlock()
	if !started {
		t.Fatal("enabling recovery did not arm it for the running profile")
	}
	settings.AutoReconnect = false
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	app.autoReconnectWG.Wait()
	if app.autoReconnectCancel != nil || app.manager.ActiveProfileName() != "profile-X" {
		t.Fatal("disabling recovery left a monitor or disturbed the active profile")
	}
}

func TestAutoReconnectDefersToDiagnosticsAndNeverRotates(t *testing.T) {
	defer engine.SetConfigDirForTest(t.TempDir())()
	defer engine.GetLogger().Close()
	app := NewApp()
	app.ctx = t.Context()
	manager, p := productVNextTestManager(t)
	app.manager = manager
	if app.recoverExitedProfile(app.ctx) || p.stops != 0 || len(p.starts) != 1 {
		t.Fatal("healthy process was interrupted")
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	release, err := engine.GetCoordinator().Acquire(engine.OpDoctor, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if app.recoverExitedProfile(app.ctx) || len(p.starts) != 1 {
		t.Fatal("recovery interfered with Doctor")
	}
	release()
	if !app.recoverExitedProfile(app.ctx) || len(p.starts) != 2 || p.starts[1] != "profile-X" {
		t.Fatalf("expected same-profile restart: %v", p.starts)
	}
}

func TestRequiresElevationForMode(t *testing.T) {
	tests := []struct {
		name                                                                                                                                                  string
		showVersion, testMode, observeMode, attributeMode, listProfiles, cliMode, autoTuneMode, installService, uninstallService, controlMode, acceptanceTest bool
		want                                                                                                                                                  bool
	}{
		{name: "GUI", want: true},
		{name: "acceptance test", acceptanceTest: true, want: true},
		{name: "version", showVersion: true},
		{name: "diagnostic probe", testMode: true},
		{name: "read-only observation", observeMode: true},
		{name: "stored evidence attribution", attributeMode: true},
		{name: "profile catalog", listProfiles: true},
		{name: "CLI", cliMode: true},
		{name: "AutoTune CLI", autoTuneMode: true},
		{name: "service install", installService: true},
		{name: "service uninstall", uninstallService: true},
		{name: "control center", controlMode: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := requiresElevationForMode(
				test.showVersion,
				test.testMode,
				test.observeMode,
				test.attributeMode,
				test.listProfiles,
				test.cliMode,
				test.autoTuneMode,
				test.installService,
				test.uninstallService,
				test.controlMode,
				test.acceptanceTest,
			)
			if got != test.want {
				t.Fatalf("requiresElevationForMode() = %v, want %v", got, test.want)
			}
		})
	}
}

type mockAcceptanceProcess struct {
	state   engine.CandidateProcessState
	alive   bool
	stopErr error
}

func (p *mockAcceptanceProcess) PID() int                            { return 77777 }
func (p *mockAcceptanceProcess) Argv() []string                      { return []string{"--acceptance"} }
func (p *mockAcceptanceProcess) State() engine.CandidateProcessState { return p.state }
func (p *mockAcceptanceProcess) Alive() bool                         { return p.alive }
func (p *mockAcceptanceProcess) WaitErr() error                      { return errors.New("simulated exit") }
func (p *mockAcceptanceProcess) Stop() error {
	if p.stopErr == nil {
		p.alive = false
	}
	return p.stopErr
}

type mockAcceptanceRunner struct {
	proc     *mockAcceptanceProcess
	startErr error
}

func (r *mockAcceptanceRunner) StartCandidate(ctx context.Context, cand engine.StrategyCandidate, rawFilter string) (engine.CandidateProcess, error) {
	if r.startErr != nil {
		return nil, r.startErr
	}
	return r.proc, nil
}

func TestExecuteAcceptanceProbeFailures(t *testing.T) {
	cand := engine.StrategyCandidate{
		ID:          "acceptance_cand",
		Name:        "Acceptance HostFakeSplit",
		Protocol:    "TLS1.3",
		Zapret2Args: []string{"--payload=tls_client_hello", "--lua-desync=hostfakesplit:repeats=2"},
	}

	// 1. Capture not ready failure
	t.Run("CaptureNotReady", func(t *testing.T) {
		runner := &mockAcceptanceRunner{
			proc: &mockAcceptanceProcess{
				state: engine.ProcessStateStarting, // not CAPTURE_READY
				alive: true,
			},
		}
		err := executeAcceptanceProbe(context.Background(), runner, cand, "dummy_filter", net.ParseIP("1.1.1.1"))
		if err == nil || !strings.Contains(err.Error(), "CAPTURE_READY: FAIL") {
			t.Fatalf("Expected CAPTURE_READY: FAIL, got %v", err)
		}
	})

	// 2. TLS Probe Failure (pinned to local IP without port 443 listener)
	t.Run("TLSProbeFailure", func(t *testing.T) {
		runner := &mockAcceptanceRunner{
			proc: &mockAcceptanceProcess{
				state: engine.ProcessStateCaptureReady,
				alive: true,
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		err := executeAcceptanceProbe(ctx, runner, cand, "dummy_filter", net.ParseIP("127.0.0.1"))
		if err == nil || !strings.Contains(err.Error(), "TLS handshake: FAIL") {
			t.Fatalf("Expected TLS handshake: FAIL when probe fails, got %v", err)
		}
	})

	// 3. Process death during handshake
	t.Run("ProcessDiedDuringProbe", func(t *testing.T) {
		runner := &mockAcceptanceRunner{
			proc: &mockAcceptanceProcess{
				state: engine.ProcessStateCaptureReady,
				alive: false, // process died
			},
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		err := executeAcceptanceProbe(ctx, runner, cand, "dummy_filter", net.ParseIP("192.0.2.1"))
		// Either TLS failed or Process died reported
		if err == nil {
			t.Fatal("Expected error when process dies or probe fails, got nil")
		}
	})

	// 4. Process stop failure
	t.Run("ProcessStopFailure", func(t *testing.T) {
		runner := &mockAcceptanceRunner{
			proc: &mockAcceptanceProcess{
				state:   engine.ProcessStateCaptureReady,
				alive:   true,
				stopErr: errors.New("cannot release WinDivert handle"),
			},
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := executeAcceptanceProbe(ctx, runner, cand, "dummy_filter", net.ParseIP("127.0.0.1"))
		if !errors.Is(err, runner.proc.stopErr) || !strings.Contains(err.Error(), "TLS handshake: FAIL") {
			t.Fatalf("expected both probe and cleanup errors, got %v", err)
		}
	})
}

func TestServiceHealthPreservesIndividualFailures(t *testing.T) {
	results := []engine.ProbeResult{
		{Name: "YouTube", Status: engine.StatusFail, Class: engine.FailDNS},
		{Name: "Discord", Status: engine.StatusFail, Class: engine.FailTLS},
	}
	allFailed := summarizeServiceHealth(results)
	if allFailed.status != "failed" || len(allFailed.services) != 0 || allFailed.serviceStatus["Discord"] != string(engine.FailTLS) {
		t.Fatalf("expected failures without invented timings: %+v", allFailed)
	}
	results[1] = engine.ProbeResult{Name: "Discord", Status: engine.StatusPass, Latency: 500 * time.Microsecond}
	partial := summarizeServiceHealth(results)
	if latency, ok := partial.services["Discord"]; partial.status != "partial" || !ok || latency != 0 || partial.serviceStatus["YouTube"] != string(engine.FailDNS) {
		t.Fatalf("fast service masked an outage: %+v", partial)
	}
	if empty := summarizeServiceHealth(nil); empty.status != "error" || !empty.checkedAt.IsZero() {
		t.Fatalf("no results reported as a measurement: %+v", empty)
	}
}

func TestServiceHealthLifecycle(t *testing.T) {
	app := NewApp()
	app.ctx = t.Context()
	calls := 0
	probe := func(context.Context) []engine.ProbeResult {
		calls++
		return []engine.ProbeResult{{Name: "Discord", Status: engine.StatusPass, Latency: 15 * time.Millisecond}}
	}
	uncertain := func() bool { return true }
	if got := app.GetLivePing(); got["status"] != "stopped" || got["active"] != false || got["checkedAt"] != int64(0) {
		t.Fatalf("stopped: %+v", got)
	}
	app.manager, _ = productVNextTestManager(t)
	app.profileChange = true
	if got := app.measureServices(probe, uncertain); got.status != "paused" || calls != 0 {
		t.Fatalf("probed during transition: %+v", got)
	}
	app.profileChange = false
	first := app.measureServices(probe, uncertain)
	second := app.measureServices(probe, uncertain)
	if first.status != "ok" || !first.uncertain || first.checkedAt != second.checkedAt || calls != 1 {
		t.Fatalf("unexpected duplicate probe or attribution: %+v %+v calls=%d", first, second, calls)
	}
	app.health.reset()
	late := app.measureServices(func(ctx context.Context) []engine.ProbeResult {
		app.health.reset()
		if ctx.Err() == nil {
			t.Fatal("profile change did not cancel pending probes")
		}
		return probe(ctx)
	}, uncertain)
	if late.status != "paused" || !app.health.last.checkedAt.IsZero() {
		t.Fatal("published a stale response after a profile change")
	}
}

func TestServiceHealthManagedUsesRealProbes(t *testing.T) {
	app := NewApp()
	app.ctx = t.Context()
	app.vNextService = &productVNextService{graphManaged: &graphManagedService{state: GraphManagedActive}}
	got := app.measureServices(func(context.Context) []engine.ProbeResult {
		return []engine.ProbeResult{{Name: "YouTube", Status: engine.StatusFail, Class: engine.FailConnectTimeout}}
	}, func() bool { return false })
	if got.status != "failed" || got.serviceStatus["YouTube"] != string(engine.FailConnectTimeout) {
		t.Fatalf("managed activation must not imply reachability: %+v", got)
	}
}
