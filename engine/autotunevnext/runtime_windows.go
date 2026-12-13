//go:build windows

package autotunevnext

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"unbound/engine"
	"unbound/engine/backendcap"
	"unbound/engine/providers"

	"golang.org/x/sys/windows"
)

const windowsCaptureReadyMarker = "windivert initialized. capture is started."

const windowsStillActive = 259

type WindowsRuntime struct {
	opts          RuntimeOptions
	mu            sync.Mutex
	snapshots     map[string]providerSnapshot
	nextID        atomic.Uint64
	active        *windowsCandidate
	ownedPIDs     map[int]struct{}
	attachProcess func(windows.Handle, int) error
	processAlive  func(int) (bool, error)
	cleanupWait   time.Duration
}

type windowsCandidate struct {
	cmd           *exec.Cmd
	done          chan struct{}
	ready         chan struct{}
	cancel        context.CancelFunc
	job           windows.Handle
	jobClosed     bool
	cleanupMu     sync.Mutex
	cleanupDriver func() error
	pid           int
}

func NewWindowsRuntime(options RuntimeOptions) (*WindowsRuntime, error) {
	if options.Provider == nil || options.Assets == nil {
		return nil, fmt.Errorf("Windows vNext runtime needs product provider and assets")
	}
	return &WindowsRuntime{
		opts:          options,
		snapshots:     make(map[string]providerSnapshot),
		ownedPIDs:     make(map[int]struct{}),
		attachProcess: attachWindowsProcess,
		processAlive:  windowsProcessAlive,
		cleanupWait:   10 * time.Second,
	}, nil
}

func (e *WindowsRuntime) Resolve(ctx context.Context, backend backendcap.Backend, ids []string) ([]ResolvedAsset, error) {
	resolver, err := NewProductAssetResolver(e.opts.Assets)
	if err != nil {
		return nil, err
	}
	return resolver.Resolve(ctx, backend, ids)
}

func (e *WindowsRuntime) Check(_ context.Context, request HostPreflightRequest) HostPreflightResult {
	if request.Backend != backendcap.Zapret2Windows {
		return unsupported("BACKEND_OS_MISMATCH")
	}
	if request.Capture.BackendKind != backendcap.CaptureWinDivert {
		return unsupported("UNSUPPORTED_CAPTURE")
	}
	if request.Capture.Transport != backendcap.CaptureTransportTCP {
		return unsupported("UNSUPPORTED_CAPTURE_TRANSPORT")
	}
	if e.opts.Provider.GetStatus() == providers.StatusStarting || e.opts.Provider.GetStatus() == providers.StatusStopping {
		return unsupported("PROVIDER_STATE_UNCERTAIN")
	}
	privileged, err := e.opts.Provider.CheckPrivileges()
	if err != nil || !privileged {
		return unsupported("PRIVILEGES_REQUIRED")
	}
	if err := engine.VerifyExtractedAssets(e.opts.Assets); err != nil {
		return errored("ASSET_IDENTITY_INVALID", err)
	}
	if _, err := verifyRuntimeBinary(filepath.Join(e.opts.Assets.BinDir, "winws2.exe"), e.opts.Assets.EngineSHA256); err != nil {
		return errored("ENGINE_IDENTITY_INVALID", err)
	}
	if request.Requirements.TCPTimestamps == engine.TimestampsRequired && !runtimeTimestampsActive() {
		return unsupported("TCP_TIMESTAMPS_REQUIRED")
	}
	if err := providers.CheckWinDivert(e.opts.Assets.BinDir); err != nil {
		if errors.Is(err, providers.ErrWinDivertCollision) {
			return unsupported("WINDIVERT_OWNERSHIP_COLLISION")
		}
		return errored("WINDIVERT_STATE_UNAVAILABLE", err)
	}
	e.mu.Lock()
	active := e.active != nil
	e.mu.Unlock()
	if active {
		return unsupported("OWNED_AUTOTUNE_PROCESS_ACTIVE")
	}
	return HostPreflightResult{Status: PreflightSupported}
}

func (e *WindowsRuntime) Snapshot(_ context.Context) (StateSnapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active != nil {
		return StateSnapshot{}, fmt.Errorf("owned AutoTune candidate remains active")
	}
	id := fmt.Sprintf("windows-%d", e.nextID.Add(1))
	e.snapshots[id] = providerSnapshot{status: e.opts.Provider.GetStatus(), profile: e.opts.Provider.CurrentProfile()}
	e.opts.emit(PhysicalLog{ExperimentID: id, Backend: string(backendcap.Zapret2Windows), Phase: "SNAPSHOT"})
	return StateSnapshot{ID: id}, nil
}

func (e *WindowsRuntime) EstablishDirect(_ context.Context, snapshot StateSnapshot) error {
	if _, err := e.snapshot(snapshot); err != nil {
		return err
	}
	if err := e.opts.Provider.Stop(); err != nil {
		return fmt.Errorf("stop original provider for direct observation: %w", err)
	}
	if e.opts.Provider.GetStatus() != providers.StatusStopped || e.opts.Provider.CurrentProfile() != "" {
		return fmt.Errorf("provider is not factually stopped for direct observation")
	}
	e.opts.emit(PhysicalLog{ExperimentID: snapshot.ID, Backend: string(backendcap.Zapret2Windows), Phase: "DIRECT_ESTABLISHED"})
	return nil
}

func (e *WindowsRuntime) Activate(ctx context.Context, candidate ExecutableCandidate) error {
	plan, err := NewWindowsExactPlan(candidate)
	if err != nil {
		return err
	}
	var filter string
	if len(candidate.TargetEdges) > 0 {
		filter, err = RenderWindowsServiceScopeCapture(candidate.Plan.Capture, candidate.TargetEdges)
	} else {
		filter, err = RenderWindowsTargetCapture(candidate.Plan.Capture, candidate.TargetEdge, candidate.TargetFamily)
	}
	if err != nil {
		return fmt.Errorf("exact target-edge capture: %w", err)
	}
	if err := engine.VerifyExtractedAssets(e.opts.Assets); err != nil {
		return fmt.Errorf("verify runtime assets before activation: %w", err)
	}
	binary := filepath.Join(e.opts.Assets.BinDir, "winws2.exe")
	if _, err := verifyRuntimeBinary(binary, e.opts.Assets.EngineSHA256); err != nil {
		return err
	}
	args := trustedLuaInitArgs(e.opts.Assets.LuaDir)
	args = append(args, plan.CaptureArgv...)
	args = append(args, "--wf-raw-filter="+filter)
	args = append(args, plan.EngineArgv...)

	e.mu.Lock()
	if e.active != nil {
		e.mu.Unlock()
		return fmt.Errorf("owned AutoTune candidate is already active")
	}
	candidateCtx, cancel := candidateExecutionContext(ctx)
	cmd := exec.CommandContext(candidateCtx, binary, args...)
	cmd.Dir = e.opts.Assets.BinDir
	cmd.SysProcAttr = windowsHiddenSysProcAttr()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		e.mu.Unlock()
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		e.mu.Unlock()
		return err
	}
	job, err := newKillOnCloseJob()
	if err != nil {
		cancel()
		e.mu.Unlock()
		return err
	}
	cleanupDriver, err := providers.StartWinDivert(cmd, e.cleanupTimeout())
	if err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		_ = windows.CloseHandle(job)
		cancel()
		e.mu.Unlock()
		return fmt.Errorf("start verified winws2: %w", err)
	}
	active := &windowsCandidate{cmd: cmd, done: make(chan struct{}), ready: make(chan struct{}, 1), cancel: cancel, job: job, cleanupDriver: cleanupDriver, pid: cmd.Process.Pid}
	e.active = active
	e.ownedPIDs[active.pid] = struct{}{}
	// Attach before Wait can release the child handle and before Deactivate
	// can close the job. A numeric PID alone is not a lasting identity.
	attachErr := e.attachProcess(job, active.pid)
	e.mu.Unlock()
	go windowsReadReady(stdout, active.ready)
	go windowsReadReady(stderr, active.ready)
	go func() { _ = cmd.Wait(); close(active.done) }()
	if attachErr != nil {
		return e.postStartFailure(active, fmt.Errorf("attach owned winws2 to crash guard job: %w", attachErr))
	}
	e.opts.emit(PhysicalLog{Backend: string(backendcap.Zapret2Windows), StrategyID: candidate.Strategy.ID, Fingerprint: shortFingerprint(candidate.Fingerprint), Edge: candidate.TargetEdge.String(), Phase: "STARTING", PID: active.pid})
	select {
	case <-active.ready:
		e.opts.emit(PhysicalLog{Backend: string(backendcap.Zapret2Windows), StrategyID: candidate.Strategy.ID, Edge: candidate.TargetEdge.String(), Phase: "CAPTURE_READY", PID: active.pid})
		return nil
	case <-active.done:
		return e.postStartFailure(active, fmt.Errorf("winws2 exited before CAPTURE_READY"))
	case <-ctx.Done():
		return e.postStartFailure(active, ctx.Err())
	case <-time.After(10 * time.Second):
		return e.postStartFailure(active, fmt.Errorf("timed out waiting for CAPTURE_READY"))
	}
}

func (e *WindowsRuntime) postStartFailure(active *windowsCandidate, cause error) error {
	if err := e.deactivate(active); err != nil {
		return fmt.Errorf("%w; retain owned startup PID after rollback failure: %w", cause, err)
	}
	return cause
}

func (e *WindowsRuntime) VerifyActive(_ context.Context, _ ExecutableCandidate) error {
	e.mu.Lock()
	active := e.active
	e.mu.Unlock()
	if active == nil {
		return fmt.Errorf("no owned candidate to verify")
	}
	select {
	case <-active.done:
		return fmt.Errorf("owned winws2 exited after CAPTURE_READY")
	default:
		return nil
	}
}

// Both graph and single-candidate teardown retain the original process and
// job handles. Never issue taskkill against a possibly recycled numeric PID.
func (active *windowsCandidate) stop(timeout time.Duration, processAlive func(int) (bool, error)) error {
	active.cleanupMu.Lock()
	defer active.cleanupMu.Unlock()
	active.cancel()
	if !active.jobClosed {
		if err := windows.CloseHandle(active.job); err != nil {
			return fmt.Errorf("close owned winws2 crash-guard job: %w", err)
		}
		active.jobClosed = true
	}
	select {
	case <-active.done:
	case <-time.After(timeout):
		return fmt.Errorf("owned winws2 PID %d did not exit after crash-guard teardown", active.pid)
	}
	alive, err := processAlive(active.pid)
	if err != nil {
		return fmt.Errorf("audit owned winws2 PID %d after teardown: %w", active.pid, err)
	}
	if alive {
		return fmt.Errorf("owned winws2 PID %d remains alive after teardown", active.pid)
	}
	if active.cleanupDriver != nil {
		if err := active.cleanupDriver(); err != nil {
			return fmt.Errorf("WinDivert cleanup after owned PID %d exit: %w", active.pid, err)
		}
	}
	return nil
}

func (e *WindowsRuntime) Deactivate(_ context.Context) error {
	e.mu.Lock()
	active := e.active
	e.mu.Unlock()
	return e.deactivate(active)
}

func (e *WindowsRuntime) deactivate(active *windowsCandidate) error {
	if active == nil {
		return nil
	}
	if err := active.stop(e.cleanupTimeout(), e.processAlive); err != nil {
		return err
	}
	e.mu.Lock()
	if e.active == active {
		e.active = nil
	}
	e.mu.Unlock()
	e.opts.emit(PhysicalLog{Backend: string(backendcap.Zapret2Windows), Phase: "EXITED", PID: active.pid})
	return nil
}

func (e *WindowsRuntime) Restore(ctx context.Context, snapshot StateSnapshot) error {
	state, err := e.snapshot(snapshot)
	if err != nil {
		return err
	}
	if err := e.Deactivate(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	if state.status != providers.StatusRunning {
		if err := e.opts.Provider.Stop(); err != nil {
			return fmt.Errorf("restore stopped provider state: %w", err)
		}
		return nil
	}
	if state.profile == "" {
		return fmt.Errorf("running provider snapshot lacks profile identity")
	}
	if err := e.opts.Provider.Start(context.WithoutCancel(ctx), state.profile); err != nil {
		return fmt.Errorf("restore provider profile %q: %w", state.profile, err)
	}
	return nil
}

func (e *WindowsRuntime) VerifyRestored(_ context.Context, snapshot StateSnapshot) error {
	state, err := e.snapshot(snapshot)
	if err != nil {
		return err
	}
	e.mu.Lock()
	active := e.active
	pids := make([]int, 0, len(e.ownedPIDs))
	for pid := range e.ownedPIDs {
		pids = append(pids, pid)
	}
	e.mu.Unlock()
	if active != nil {
		alive, auditErr := e.processAlive(active.pid)
		if auditErr != nil {
			return fmt.Errorf("audit retained owned winws2 PID %d: %w", active.pid, auditErr)
		}
		if alive {
			return fmt.Errorf("owned winws2 PID %d remains active", active.pid)
		}
		return fmt.Errorf("owned winws2 cleanup remains incomplete")
	}
	for _, pid := range pids {
		alive, auditErr := e.processAlive(pid)
		if auditErr != nil {
			return fmt.Errorf("audit retired owned winws2 PID %d: %w", pid, auditErr)
		}
		if alive {
			return fmt.Errorf("retired owned winws2 PID %d remains active", pid)
		}
	}
	if e.opts.Provider.GetStatus() != state.status || e.opts.Provider.CurrentProfile() != state.profile {
		return fmt.Errorf("provider does not match original snapshot")
	}
	e.mu.Lock()
	clear(e.ownedPIDs)
	e.mu.Unlock()
	e.opts.emit(PhysicalLog{ExperimentID: snapshot.ID, Backend: string(backendcap.Zapret2Windows), Phase: "RESTORE_VERIFIED"})
	return nil
}

func (e *WindowsRuntime) snapshot(snapshot StateSnapshot) (providerSnapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state, ok := e.snapshots[snapshot.ID]
	if !ok {
		return providerSnapshot{}, fmt.Errorf("unknown state snapshot")
	}
	return state, nil
}

func (e *WindowsRuntime) cleanupTimeout() time.Duration {
	if e.cleanupWait > 0 {
		return e.cleanupWait
	}
	return 10 * time.Second
}

func windowsReadReady(reader interface{ Read([]byte) (int, error) }, ready chan<- struct{}) {
	scanner := bufio.NewScanner(reader)
	signaled := false
	for scanner.Scan() {
		if !signaled && strings.Contains(strings.ToLower(scanner.Text()), windowsCaptureReadyMarker) {
			select {
			case ready <- struct{}{}:
			default:
			}
			signaled = true
		}
	}
}

func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func attachWindowsProcess(job windows.Handle, pid int) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	return windows.AssignProcessToJobObject(job, process)
}

func windowsProcessAlive(pid int) (bool, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if err == windows.ERROR_INVALID_PARAMETER {
			return false, nil
		}
		return false, err
	}
	defer windows.CloseHandle(process)
	var exitCode uint32
	if err := windows.GetExitCodeProcess(process, &exitCode); err != nil {
		return false, err
	}
	return exitCode == windowsStillActive, nil
}

const windowsCreateNoWindow = 0x08000000

func windowsHiddenSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsCreateNoWindow,
	}
}
