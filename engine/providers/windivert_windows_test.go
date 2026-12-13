//go:build windows

package providers

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const testWinDivertBin = `C:\ProgramData\Unbound\runtime-42-789\core_bin`
const testWinDivertImage = testWinDivertBin + `\WinDivert64.sys`

func TestWinDivertSCMImageReadsNativeDriverConfig(t *testing.T) {
	// Read-only exercise of the real SCM ABI. No WinDivert installation needed.
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseServiceHandle(manager)
	name, _ := windows.UTF16PtrFromString("Tcpip")
	driver, err := windows.OpenService(manager, name, windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseServiceHandle(driver)
	image, err := winDivertHandle(driver).image()
	if err != nil || !strings.EqualFold(filepath.Base(image), "tcpip.sys") {
		t.Fatalf("unexpected TCP/IP driver configuration: %q, %v", image, err)
	}
}

func TestWinDivertRequiresCurrentPrivateRuntime(t *testing.T) {
	if !privateWinDivertBin(testWinDivertBin, `C:\ProgramData`, 42) {
		t.Fatal("rejected the current private runtime")
	}
	for _, bin := range []string{
		`C:\ProgramData\Unbound\runtime-420-789\core_bin`,
		`C:\ProgramData\Unbound\runtime-42-\core_bin`,
		`C:\ProgramData\Unbound\runtime-42-789\..\runtime-42-789\core_bin`,
		`C:\Temp\Unbound\runtime-42-789\core_bin`,
		`C:\ProgramData\Unbound\runtime-42-789\other`,
	} {
		if privateWinDivertBin(bin, `C:\ProgramData`, 42) {
			t.Errorf("claimed foreign runtime %q", bin)
		}
	}
}

type testWinDivertService struct {
	status   uint32
	path     string
	stateErr error
	imageErr error
	stopErr  error
	stops    int
	pending  bool
}

func (s *testWinDivertService) state() (uint32, error) { return s.status, s.stateErr }
func (s *testWinDivertService) image() (string, error) { return s.path, s.imageErr }
func (s *testWinDivertService) stop() error {
	s.stops++
	if s.stopErr == nil {
		s.status = windows.SERVICE_STOPPED
		if s.pending {
			s.status = windows.SERVICE_STOP_PENDING
		}
	}
	return s.stopErr
}

func TestWinDivertPreflightRejectsActiveMismatchedAndUnknown(t *testing.T) {
	for _, state := range []uint32{windows.SERVICE_RUNNING, windows.SERVICE_STOP_PENDING, windows.SERVICE_START_PENDING, windows.SERVICE_PAUSED, 0} {
		s := &testWinDivertService{status: state, path: testWinDivertImage}
		if !errors.Is(checkWinDivertState(s, testWinDivertBin, windows.SERVICE_STOPPED), ErrWinDivertCollision) {
			t.Errorf("would claim a previously active or unknown driver (state %d)", state)
		}
	}
	for _, path := range []string{
		`C:\ProgramData\Unbound\runtime-42-788\core_bin\WinDivert64.sys`,
		`C:\shared\WinDivert64.sys`, `WinDivert64.sys`, ``,
		testWinDivertBin + `\..\core_bin\WinDivert64.sys`,
		testWinDivertImage + ".bak", `"` + testWinDivertImage + `" --arg`,
	} {
		s := &testWinDivertService{status: windows.SERVICE_STOPPED, path: path}
		if !errors.Is(checkWinDivertState(s, testWinDivertBin, windows.SERVICE_STOPPED), ErrWinDivertCollision) {
			t.Errorf("would claim stopped driver %q", path)
		}
		s.status = windows.SERVICE_RUNNING
		err := stopPrivateWinDivert(s, testWinDivertBin, func(string) error {
			t.Fatal("probed a foreign driver")
			return nil
		}, 0)
		if !errors.Is(err, ErrWinDivertCollision) || s.stops != 0 {
			t.Errorf("foreign image %q: stop requests = %d, error = %v", path, s.stops, err)
		}
	}
}

func TestWinDivertStopsOnlyIdlePrivateDriver(t *testing.T) {
	for _, path := range []string{testWinDivertImage, `\??\` + testWinDivertImage, `"\\?\` + testWinDivertImage + `"`, testWinDivertBin + `\windivert64.SYS`} {
		s := &testWinDivertService{status: windows.SERVICE_STOPPED, path: path}
		if err := checkWinDivertState(s, testWinDivertBin, windows.SERVICE_STOPPED); err != nil {
			t.Fatal(err)
		}
		s.status = windows.SERVICE_RUNNING
		probes := 0
		check := func(string) error { probes++; return nil }
		for range 2 {
			if err := stopPrivateWinDivert(s, testWinDivertBin, check, 0); err != nil {
				t.Fatal(err)
			}
		}
		if s.stops != 1 || probes != 1 || s.status != windows.SERVICE_STOPPED {
			t.Errorf("image %q: stops = %d, probes = %d, state = %d", path, s.stops, probes, s.status)
		}
	}
}

func TestWinDivertCleanupFailsClosed(t *testing.T) {
	denied := windows.ERROR_ACCESS_DENIED
	for _, tc := range []struct {
		name   string
		mutate func(*testWinDivertService)
		probe  func(*testWinDivertService) error
		want   error
		stops  int
	}{
		{name: "state unreadable", mutate: func(s *testWinDivertService) { s.stateErr = denied }, want: denied},
		{name: "configuration unreadable", mutate: func(s *testWinDivertService) { s.imageErr = denied }, want: denied},
		{name: "pending", mutate: func(s *testWinDivertService) { s.status = windows.SERVICE_START_PENDING }, want: ErrWinDivertCollision},
		{name: "another consumer", probe: func(*testWinDivertService) error { return ErrWinDivertCollision }, want: ErrWinDivertCollision},
		{name: "unknown consumers", probe: func(*testWinDivertService) error { return denied }, want: denied},
		{name: "reconfigured during probe", probe: func(s *testWinDivertService) error { s.path = `C:\other\WinDivert64.sys`; return nil }, want: ErrWinDivertCollision},
		{name: "stop rejected", mutate: func(s *testWinDivertService) { s.stopErr = denied }, want: denied, stops: 1},
		{name: "stop never confirmed", mutate: func(s *testWinDivertService) { s.pending = true }, stops: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &testWinDivertService{status: windows.SERVICE_RUNNING, path: testWinDivertImage}
			if tc.mutate != nil {
				tc.mutate(s)
			}
			err := stopPrivateWinDivert(s, testWinDivertBin, func(string) error {
				if tc.probe != nil {
					return tc.probe(s)
				}
				return nil
			}, time.Millisecond)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || s.stops != tc.stops {
				t.Fatalf("cleanup = %v, stops = %d; want failure %v, stops = %d", err, s.stops, tc.want, tc.stops)
			}
		})
	}
}
