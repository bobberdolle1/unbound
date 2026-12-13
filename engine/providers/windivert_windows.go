//go:build windows

package providers

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var ErrWinDivertCollision = errors.New("WinDivert is active or belongs to another runtime")

// The regular provider, AutoTune and managed graphs use the same private
// extraction. Do not let two launches both observe an absent service and
// subsequently mistake the other's driver for their own.
var winDivertOwner sync.Mutex

// StartWinDivert returns a single-use cleanup result for this particular child.
// The caller must wait for cmd.Wait to finish before invoking it.
func StartWinDivert(cmd *exec.Cmd, timeout time.Duration) (func() error, error) {
	if !strings.EqualFold(cmd.Path, filepath.Join(cmd.Dir, "winws2.exe")) {
		return nil, errors.New("WinDivert requires the private runtime winws2 executable")
	}
	if !winDivertOwner.TryLock() {
		return nil, ErrWinDivertCollision
	}
	if err := CheckWinDivert(cmd.Dir); err != nil {
		winDivertOwner.Unlock()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		winDivertOwner.Unlock()
		return nil, err
	}
	binDir := cmd.Dir
	return sync.OnceValue(func() error {
		defer winDivertOwner.Unlock()
		if cmd.ProcessState == nil || !cmd.ProcessState.Exited() {
			return errors.New("cannot establish winws2 exit; leaving WinDivert untouched")
		}
		service, err := openWinDivert(windows.SERVICE_STOP)
		if err != nil || service == 0 {
			return err
		}
		defer windows.CloseServiceHandle(windows.Handle(service))
		return stopPrivateWinDivert(service, binDir, checkWinDivertConsumers, timeout)
	}), nil
}

// CheckWinDivert is also the read-only AutoTune preflight. Repeat this check
// at launch: an earlier successful preflight is not a claim on the service.
func CheckWinDivert(binDir string) error {
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return fmt.Errorf("locate private WinDivert runtime: %w", err)
	}
	if !privateWinDivertBin(binDir, programData, os.Getpid()) {
		return fmt.Errorf("not the current private WinDivert runtime: %q", binDir)
	}
	if err := checkWinDivertFiles(binDir); err != nil {
		return err
	}
	service, err := openWinDivert(0)
	if err != nil || service == 0 {
		return err
	}
	defer windows.CloseServiceHandle(windows.Handle(service))
	return checkWinDivertState(service, binDir, windows.SERVICE_STOPPED)
}

func privateWinDivertBin(binDir, programData string, pid int) bool {
	runtimeDir := filepath.Dir(binDir)
	prefix := "runtime-" + strconv.Itoa(pid) + "-"
	suffix, ok := strings.CutPrefix(filepath.Base(runtimeDir), prefix)
	if !ok || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
		return false
	}
	return filepath.IsAbs(binDir) && strings.EqualFold(binDir, filepath.Join(programData, "Unbound", prefix+suffix, "core_bin"))
}

// Do not follow a junction or symlink out of the protected extraction when
// loading the REFLECT API or claiming an SCM image.
func checkWinDivertFiles(binDir string) error {
	root := filepath.Dir(binDir)
	for _, path := range [...]string{
		filepath.Dir(root), root, binDir,
		filepath.Join(binDir, "WinDivert64.sys"), filepath.Join(binDir, "WinDivert.dll"),
	} {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		attrs, err := windows.GetFileAttributes(name)
		if err != nil {
			return fmt.Errorf("inspect private WinDivert path %q: %w", path, err)
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("refusing WinDivert reparse point %q", path)
		}
	}
	return nil
}

type winDivertService interface {
	state() (uint32, error)
	image() (string, error)
	stop() error
}

// Use the same SCM handle for inspection, stop and confirmation. A service
// lookup by name alone (or parsing localized sc.exe output) is not ownership.
type winDivertHandle windows.Handle

func openWinDivert(extraAccess uint32) (winDivertHandle, error) {
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return 0, fmt.Errorf("connect to Windows service manager: %w", err)
	}
	defer windows.CloseServiceHandle(manager)
	name, _ := windows.UTF16PtrFromString("WinDivert")
	handle, err := windows.OpenService(manager, name, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG|extraAccess)
	if err == windows.ERROR_SERVICE_DOES_NOT_EXIST {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("open WinDivert service: %w", err)
	}
	return winDivertHandle(handle), nil
}

func (h winDivertHandle) state() (uint32, error) {
	var status windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(windows.Handle(h), &status); err != nil {
		return 0, fmt.Errorf("query WinDivert state: %w", err)
	}
	if status.ServiceType != windows.SERVICE_KERNEL_DRIVER {
		return 0, ErrWinDivertCollision
	}
	return status.CurrentState, nil
}

func (h winDivertHandle) image() (string, error) {
	// SCM writes pointers into its 8 KiB output buffer. A byte array on
	// the Go stack need not have the native alignment required by RPC.
	var buffer struct {
		config windows.QUERY_SERVICE_CONFIG
		tail   [8192 - unsafe.Sizeof(windows.QUERY_SERVICE_CONFIG{})]byte
	}
	var needed uint32
	if err := windows.QueryServiceConfig(windows.Handle(h), &buffer.config, uint32(unsafe.Sizeof(buffer)), &needed); err != nil {
		return "", fmt.Errorf("query WinDivert image: %w", err)
	}
	return windows.UTF16PtrToString(buffer.config.BinaryPathName), nil
}

func (h winDivertHandle) stop() error {
	var status windows.SERVICE_STATUS
	return windows.ControlService(windows.Handle(h), windows.SERVICE_CONTROL_STOP, &status)
}

func checkWinDivertState(service winDivertService, binDir string, want uint32) error {
	state, err := service.state()
	if err != nil {
		return err
	}
	if state != want {
		return fmt.Errorf("%w (state %d)", ErrWinDivertCollision, state)
	}
	return checkWinDivertImage(service, binDir)
}

func checkWinDivertImage(service winDivertService, binDir string) error {
	image, err := service.image()
	if err != nil {
		return err
	}
	// Accept only a bare, absolute image path, optionally quoted or in the
	// NT/DOS device namespace. Never clean traversal, expand variables, match
	// a basename, or accept a different runtime under the same parent.
	if len(image) >= 2 && image[0] == '"' && image[len(image)-1] == '"' {
		image = image[1 : len(image)-1]
	}
	if strings.HasPrefix(image, `\??\`) || strings.HasPrefix(image, `\\?\`) {
		image = image[4:]
	}
	if !strings.EqualFold(image, filepath.Join(binDir, "WinDivert64.sys")) {
		return fmt.Errorf("%w (image %q)", ErrWinDivertCollision, image)
	}
	return nil
}

func stopPrivateWinDivert(service winDivertService, binDir string, checkConsumers func(string) error, timeout time.Duration) error {
	state, err := service.state()
	if err != nil || state == windows.SERVICE_STOPPED {
		return err
	}
	if state != windows.SERVICE_RUNNING {
		return fmt.Errorf("%w (state %d)", ErrWinDivertCollision, state)
	}
	if err := checkWinDivertImage(service, binDir); err != nil {
		return err
	}
	if err := checkConsumers(binDir); err != nil {
		return fmt.Errorf("cannot establish exclusive WinDivert use: %w", err)
	}
	if err := checkWinDivertState(service, binDir, windows.SERVICE_RUNNING); err != nil {
		return err
	}
	if err := service.stop(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return fmt.Errorf("request WinDivert stop: %w", err)
	}
	deadline := time.Now().Add(timeout)
	for {
		state, err := service.state()
		if err != nil || state == windows.SERVICE_STOPPED {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("WinDivert did not stop within %s (state %d)", timeout, state)
		}
		time.Sleep(min(remaining, 50*time.Millisecond))
	}
}

// REFLECT lists existing WinDivert handles, including consumers with arbitrary
// process names. NO_INSTALL forbids starting a driver during cleanup. Shutdown
// freezes the initial list; only an empty queue (ERROR_NO_DATA) proves idle.
func checkWinDivertConsumers(binDir string) (err error) {
	if err := checkWinDivertFiles(binDir); err != nil {
		return err
	}
	path := filepath.Join(binDir, "WinDivert.dll")
	module, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return fmt.Errorf("load private WinDivert library: %w", err)
	}
	dll := windows.DLL{Name: path, Handle: module}
	defer func() { err = errors.Join(err, dll.Release()) }()
	open, err := dll.FindProc("WinDivertOpen")
	if err != nil {
		return err
	}
	shutdown, err := dll.FindProc("WinDivertShutdown")
	if err != nil {
		return err
	}
	recv, err := dll.FindProc("WinDivertRecv")
	if err != nil {
		return err
	}
	const (
		layerReflect = 4
		sniff        = 0x01
		recvOnly     = 0x04
		noInstall    = 0x10
		shutdownRecv = 0x01
	)
	filter, _ := windows.BytePtrFromString("true")
	handle, _, callErr := open.Call(uintptr(unsafe.Pointer(filter)), layerReflect, 0, sniff|recvOnly|noInstall)
	if windows.Handle(handle) == windows.InvalidHandle {
		return fmt.Errorf("open WinDivert REFLECT snapshot: %w", callErr)
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(windows.Handle(handle))) }()
	if ok, _, callErr := shutdown.Call(handle, shutdownRecv); ok == 0 {
		return fmt.Errorf("freeze WinDivert REFLECT snapshot: %w", callErr)
	}
	var address [10]uint64 // WINDIVERT_ADDRESS (80 bytes)
	var length uint32
	var data byte // Any event, even a truncated one, means another consumer.
	ok, _, callErr := recv.Call(handle, uintptr(unsafe.Pointer(&data)), 1, uintptr(unsafe.Pointer(&length)), uintptr(unsafe.Pointer(&address)))
	if ok != 0 || callErr == windows.ERROR_INSUFFICIENT_BUFFER {
		return ErrWinDivertCollision
	}
	if callErr != windows.ERROR_NO_DATA {
		return fmt.Errorf("read WinDivert REFLECT snapshot: %w", callErr)
	}
	return nil
}
