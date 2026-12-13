package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"unbound/engine/providers"
)

func TestSanitizeReportText(t *testing.T) {
	input := `Task registered at C:\Users\kiril\AppData\Local\Unbound\unbound.exe, user home is /home/john/projects`
	sanitized := SanitizeReportText(input)

	if strings.Contains(sanitized, `C:\Users\kiril`) {
		t.Errorf("Username not sanitized in Windows path: %s", sanitized)
	}
	if strings.Contains(sanitized, `/home/john`) {
		t.Errorf("Username not sanitized in Linux path: %s", sanitized)
	}
	if !strings.Contains(sanitized, `C:\Users\<user>`) {
		t.Errorf("Expected placeholder in Windows path: %s", sanitized)
	}
	if !strings.Contains(sanitized, `/home/<user>`) {
		t.Errorf("Expected placeholder in Linux path: %s", sanitized)
	}
}

func TestReportRedactsAllFieldsAndPreservesMeasurements(t *testing.T) {
	dr := DoctorResult{ActiveProfile: `C:/Users/Real Name/folder`, ManualItems: []string{`/Users/userMac/Library`, `https://account:secret@service.example/path?key=private`, `127.0.0.1:8080 [2001:db8::1]:443`, `SSID="Private LAN"`, "Authorization: Bearer private", "12:04:23 HTTP 204"}}
	md := dr.FormatMarkdownReport()
	for _, s := range []string{"Real Name", "userMac", "account", "secret", "private", "127.0.0.1", "2001:db8", "Private LAN"} {
		if strings.Contains(md, s) {
			t.Fatalf("private value %q in report", s)
		}
	}
	if !strings.Contains(md, "12:04:23 HTTP 204") || !strings.Contains(md, "https://service.example/path") || SanitizeReportText(md) != md {
		t.Fatalf("measurement lost or filter not stable: %s", md)
	}
}

func TestEvaluateGroupStatus(t *testing.T) {
	// All PASS
	gPass := []ProbeResult{
		{Status: StatusPass},
		{Status: StatusPass},
	}
	if st := evaluateGroupStatus(gPass); st != StatusPass {
		t.Errorf("Expected StatusPass, got %s", st)
	}

	// Contains Warning
	gWarn := []ProbeResult{
		{Status: StatusPass},
		{Status: StatusWarning},
	}
	if st := evaluateGroupStatus(gWarn); st != StatusWarning {
		t.Errorf("Expected StatusWarning, got %s", st)
	}

	// Contains Fail (Fail trumps Warning)
	gFail := []ProbeResult{
		{Status: StatusPass},
		{Status: StatusWarning},
		{Status: StatusFail},
	}
	if st := evaluateGroupStatus(gFail); st != StatusFail {
		t.Errorf("Expected StatusFail, got %s", st)
	}
}

func TestComputeOverallStatus(t *testing.T) {
	// Healthy
	rHealthy := &DoctorResult{PassCount: 10}
	if st := computeOverallStatus(rHealthy); st != OverallHealthy {
		t.Errorf("Expected OverallHealthy, got %s", st)
	}

	// Warning
	rWarn := &DoctorResult{PassCount: 10, WarnCount: 1}
	if st := computeOverallStatus(rWarn); st != OverallWarning {
		t.Errorf("Expected OverallWarning, got %s", st)
	}

	// Degraded
	rDegraded := &DoctorResult{PassCount: 10, FailCount: 2}
	if st := computeOverallStatus(rDegraded); st != OverallDegraded {
		t.Errorf("Expected OverallDegraded, got %s", st)
	}

	// Critical when admin probe fails
	rCritical := &DoctorResult{
		Groups: []DiagnosticGroup{
			{
				ID: "group_system",
				Probes: []ProbeResult{
					{ID: "sys_admin", Status: StatusFail},
				},
			},
		},
		FailCount: 1,
	}
	if st := computeOverallStatus(rCritical); st != OverallCritical {
		t.Errorf("Expected OverallCritical, got %s", st)
	}
}

func TestFormatMarkdownReport(t *testing.T) {
	dr := &DoctorResult{
		OverallStatus: OverallHealthy,
		Mode:          "quick",
		Timestamp:     time.Now(),
		Duration:      1200 * time.Millisecond,
		AppVersion:    "0.5.0",
		EngineVersion: "1.0.5",
		OS:            "windows",
		Arch:          "amd64",
		ActiveProfile: "Recommended (hostfakesplit)",
		PassCount:     5,
		FailCount:     0,
		WarnCount:     0,
		Groups: []DiagnosticGroup{
			{
				Name:    "YouTube",
				Status:  StatusPass,
				Summary: "2 доступно",
				Probes: []ProbeResult{
					{
						Name:    "YouTube Web",
						Target:  "https://www.youtube.com/generate_204",
						Status:  StatusPass,
						Latency: 45 * time.Millisecond,
						Details: "HTTP 204",
					},
				},
			},
		},
		ManualItems: []string{
			"YouTube 1080p playback check",
		},
	}

	md := dr.FormatMarkdownReport()
	if !strings.Contains(md, "# UNBOUND Diagnostic Report") {
		t.Error("Missing title in report")
	}
	if !strings.Contains(md, "UNBOUND Version**: 0.5.0") {
		t.Error("Missing app version in report")
	}
	if !strings.Contains(md, "YouTube Web") {
		t.Error("Missing probe name in report table")
	}
	if !strings.Contains(md, "YouTube 1080p playback check") {
		t.Error("Missing manual checklist in report")
	}
}

func TestNetworkToolsFromTasklistMatchesExactImagesOnce(t *testing.T) {
	tools := networkToolsFromTasklist("\"NotXray.exe\",\"1\"\r\n\"xray.EXE\",\"2\"\r\n\"Xray.exe\",\"3\"\r\n\"Happ.exe\",\"4\"\r\n\"winws2.exe\",\"5\"\r\n\"other.exe\",\"winws.exe\"")
	if len(tools) != 2 || tools[0] != "xray.exe" || tools[1] != "happ.exe" {
		t.Fatalf("unexpected network tools: %v", tools)
	}
}

func TestRunDoctorQuickExecution(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live Doctor network/system probes in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	res, err := RunDoctor(ctx, "quick", "Recommended (hostfakesplit)", providers.StatusRunning)
	if err != nil {
		t.Fatalf("RunDoctor failed: %v", err)
	}

	if res.OverallStatus == "" {
		t.Error("OverallStatus is empty")
	}
	if len(res.Groups) == 0 {
		t.Error("No groups returned by RunDoctor")
	}
	t.Logf("Doctor completed in %v, overall status: %s (PASS=%d FAIL=%d WARN=%d INFO=%d)",
		res.Duration, res.OverallStatus, res.PassCount, res.FailCount, res.WarnCount, res.InfoCount)
}

func TestRunDoctorWithProgressMonotonic(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live Doctor network/system probes in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var progressEvents []DoctorProgress
	onProgress := func(p DoctorProgress) {
		progressEvents = append(progressEvents, p)
	}

	res, err := RunDoctorWithProgress(ctx, "quick", "Recommended (hostfakesplit)", providers.StatusRunning, onProgress)
	if err != nil {
		t.Fatalf("RunDoctorWithProgress failed: %v", err)
	}
	if len(progressEvents) == 0 {
		t.Fatal("Expected progress events, got none")
	}

	lastCompleted := -1
	for i, ev := range progressEvents {
		if ev.Completed < lastCompleted {
			t.Errorf("Progress not monotonic at event %d: completed %d < last %d", i, ev.Completed, lastCompleted)
		}
		lastCompleted = ev.Completed
		if ev.Percent < 0 || ev.Percent > 100 {
			t.Errorf("Percent out of bounds at event %d: %d", i, ev.Percent)
		}
	}

	lastEv := progressEvents[len(progressEvents)-1]
	if lastEv.Completed != lastEv.Total {
		t.Errorf("Final completed %d != total %d", lastEv.Completed, lastEv.Total)
	}
	if lastEv.Percent != 100 {
		t.Errorf("Final percent %d != 100", lastEv.Percent)
	}
	t.Logf("Progress test passed: %d events received, final completed=%d/%d in %v",
		len(progressEvents), lastEv.Completed, lastEv.Total, res.Duration)
}

func TestRunDoctorWithProgressSerializesCallbacks(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live Doctor network/system probes in short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	onProgress := func(DoctorProgress) {
		current := inFlight.Add(1)
		for observed := maxInFlight.Load(); current > observed; observed = maxInFlight.Load() {
			if maxInFlight.CompareAndSwap(observed, current) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		inFlight.Add(-1)
	}

	if _, err := RunDoctorWithProgress(ctx, "quick", "Recommended (hostfakesplit)", providers.StatusRunning, onProgress); err != nil {
		t.Fatalf("RunDoctorWithProgress failed: %v", err)
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("concurrent DoctorProgressFn calls: max in flight = %d, want 1", got)
	}
}

func TestRunDoctorCancellation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live Doctor OS process probes in short mode")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	_, _ = RunDoctor(ctx, "quick", "", providers.StatusStopped)
	// Must return quickly without deadlock
}

func TestComputeDoctorTotalChecks(t *testing.T) {
	quickTotal := ComputeDoctorTotalChecks("quick")
	if quickTotal != 16 {
		t.Errorf("quickTotal = %d; want 16", quickTotal)
	}

	extendedTotal := ComputeDoctorTotalChecks("extended")
	if extendedTotal <= quickTotal {
		t.Errorf("extendedTotal %d <= quickTotal %d", extendedTotal, quickTotal)
	}
	t.Logf("Total checks: quick=%d, extended=%d", quickTotal, extendedTotal)
}
