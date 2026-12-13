package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// CandidateProcessState models the lifecycle phases of an isolated candidate process.
type CandidateProcessState int

const (
	ProcessStateStarting CandidateProcessState = iota
	ProcessStateProcessAlive
	ProcessStateCaptureReady
	ProcessStateDryRunValidated
	ProcessStateRunning
	ProcessStateExitedEarly
	ProcessStateStopping
	ProcessStateExited
	ProcessStateStopFailed
	ProcessStateStopped = ProcessStateExited // backward compatibility alias
)

func (s CandidateProcessState) String() string {
	switch s {
	case ProcessStateStarting:
		return "STARTING"
	case ProcessStateProcessAlive:
		return "PROCESS_ALIVE"
	case ProcessStateCaptureReady:
		return "CAPTURE_READY"
	case ProcessStateDryRunValidated:
		return "DRY_RUN_VALIDATED"
	case ProcessStateRunning:
		return "RUNNING"
	case ProcessStateExitedEarly:
		return "EXITED_EARLY"
	case ProcessStateStopping:
		return "STOPPING"
	case ProcessStateExited:
		return "EXITED"
	case ProcessStateStopFailed:
		return "STOP_FAILED"
	default:
		return fmt.Sprintf("STATE_%d", int(s))
	}
}

// RunnerMode specifies whether the runner requires live driver interception or accepts dry-run verification.
type RunnerMode int

const (
	RunnerModeInterception RunnerMode = iota
	RunnerModeDryRun
)

// CandidateProcess manages the lifecycle of an isolated temporary winws2 execution.
type CandidateProcess interface {
	PID() int
	Argv() []string
	State() CandidateProcessState
	Alive() bool
	WaitErr() error
	Stop() error
}

// CandidateRunner executes an isolated strategy candidate with a strict raw filter.
type CandidateRunner interface {
	StartCandidate(ctx context.Context, cand StrategyCandidate, rawFilter string) (CandidateProcess, error)
}

// safeBuffer is a thread-safe bytes.Buffer wrapper preventing concurrent read/write data races.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (n int, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// OSZapretCandidateProcess wraps an active exec.Cmd process with asynchronous state tracking.
type OSZapretCandidateProcess struct {
	cmd       *exec.Cmd
	pid       int
	argv      []string
	stderrBuf *safeBuffer
	stdoutBuf *safeBuffer
	done      chan struct{}
	cleanup   func() error // single-use result shared with the process waiter
	waitErr   error
	stopErr   error
	exitCode  int
	state     CandidateProcessState
	mu        sync.Mutex
}

func (p *OSZapretCandidateProcess) PID() int {
	return p.pid
}

func (p *OSZapretCandidateProcess) State() CandidateProcessState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

func (p *OSZapretCandidateProcess) Alive() bool {
	// Alive reflects factual process completion (via done chan), NEVER user intent
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *OSZapretCandidateProcess) WaitErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

func (p *OSZapretCandidateProcess) StopErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopErr
}

func (p *OSZapretCandidateProcess) ExitCode() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitCode
}

func (p *OSZapretCandidateProcess) Argv() []string {
	return p.argv
}

var errCandidateCleanup = errors.New("candidate cleanup failed")

func (p *OSZapretCandidateProcess) Stop() error {
	p.mu.Lock()
	if p.state == ProcessStateExited || p.state == ProcessStateStopFailed {
		err := p.stopErr
		p.mu.Unlock()
		return err
	}
	p.state = ProcessStateStopping
	p.mu.Unlock()

	// Terminate only the child handle we own. A PID may have been reused.
	var killErr error
	if p.Alive() && p.cmd != nil && p.cmd.Process != nil {
		killErr = p.cmd.Process.Kill()
	}
	var err error
	select {
	case <-p.done:
		if p.cleanup != nil {
			err = p.cleanup()
		}
	case <-time.After(3 * time.Second):
		err = fmt.Errorf("candidate process (PID=%d) failed to exit: termination err: %v", p.pid, killErr)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.state = ProcessStateStopFailed
		p.stopErr = fmt.Errorf("%w: %w", errCandidateCleanup, err)
	} else {
		p.state = ProcessStateExited
	}
	return p.stopErr
}

// DefaultCandidateRunner is the production runner for Windows and Linux.
type DefaultCandidateRunner struct {
	assets *AssetPaths
	mode   RunnerMode
}

// NewDefaultCandidateRunner initializes the runner with verified extracted assets.
func NewDefaultCandidateRunner() (*DefaultCandidateRunner, error) {
	assets, err := ExtractAssets()
	if err != nil {
		return nil, fmt.Errorf("failed to extract assets for candidate runner: %w", err)
	}
	return &DefaultCandidateRunner{assets: assets, mode: RunnerModeInterception}, nil
}

// SetMode configures the operational mode (interception vs dry-run).
func (r *DefaultCandidateRunner) SetMode(m RunnerMode) {
	r.mode = m
}

// Mode returns the current operational mode.
func (r *DefaultCandidateRunner) Mode() RunnerMode {
	return r.mode
}

// SanitizeCandidateArgs validates that candidate arguments cannot break isolation or inject dangerous parameters.
func SanitizeCandidateArgs(args []string) ([]string, error) {
	sanitized := make([]string, 0, len(args))
	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		lower := strings.ToLower(trimmed)

		// Disallow options that could override the raw filter or interface
		if strings.HasPrefix(lower, "--wf-") {
			return nil, fmt.Errorf("forbidden option %q: candidate cannot alter WinDivert filter scope", arg)
		}
		if strings.HasPrefix(lower, "--daemon") || strings.HasPrefix(lower, "--pidfile") || strings.HasPrefix(lower, "--chdir") {
			return nil, fmt.Errorf("forbidden option %q: process control flags not permitted in candidate", arg)
		}
		if strings.HasPrefix(lower, "--lua-init") {
			return nil, fmt.Errorf("forbidden option %q: custom script initialization not permitted in candidate", arg)
		}
		if strings.HasPrefix(lower, "--intercept") || strings.HasPrefix(lower, "--writable") {
			return nil, fmt.Errorf("forbidden option %q: engine operational mode cannot be overridden", arg)
		}

		sanitized = append(sanitized, trimmed)
	}
	return sanitized, nil
}

// StartCandidate launches an isolated temporary winws2 process with the candidate args and raw filter.
func (r *DefaultCandidateRunner) StartCandidate(ctx context.Context, cand StrategyCandidate, rawFilter string) (CandidateProcess, error) {
	// SAFETY INVARIANT: Raw filter cannot be empty!
	cleanFilter := strings.TrimSpace(rawFilter)
	if cleanFilter == "" {
		return nil, errors.New("safety invariant violated: rawFilter cannot be empty (refusing broad interception)")
	}

	cleanArgs, err := SanitizeCandidateArgs(cand.Zapret2Args)
	if err != nil {
		return nil, fmt.Errorf("candidate %q has invalid arguments: %w", cand.Name, err)
	}

	logger := GetLogger()

	var binPath string
	var baseArgs []string

	if runtime.GOOS == "windows" {
		binPath = filepath.Join(r.assets.BinDir, "winws2.exe")
		if _, err := os.Stat(binPath); err != nil {
			return nil, fmt.Errorf("winws2.exe not found at %s: %w", binPath, err)
		}

		// Canonical upstream bootstrap sequence:
		// 1. Self-termination guard timer (25s) in case parent crashes
		baseArgs = append(baseArgs, "--lua-init=timer_set('exit_guard',function(name,data) os.exit(3000); end,25000,true)")

		// 2. Core library (functions, dissectors, primitives)
		luaLib := filepath.ToSlash(filepath.Join(r.assets.LuaDir, "zapret-lib.lua"))
		baseArgs = append(baseArgs, "--lua-init=@"+luaLib)

		// 3. Anti-DPI desync engine
		luaAntidpi := filepath.ToSlash(filepath.Join(r.assets.LuaDir, "zapret-antidpi.lua"))
		baseArgs = append(baseArgs, "--lua-init=@"+luaAntidpi)

		// 4. Variables initialization
		luaInit := filepath.ToSlash(filepath.Join(r.assets.LuaDir, "init_vars.lua"))
		baseArgs = append(baseArgs, "--lua-init=@"+luaInit)

		// 5. Custom helper functions
		luaCustom := filepath.ToSlash(filepath.Join(r.assets.LuaDir, "custom_funcs.lua"))
		baseArgs = append(baseArgs, "--lua-init=@"+luaCustom)

		// Intercept empty packets on Windows for accurate counting and handshake desync
		baseArgs = append(baseArgs, "--wf-tcp-empty=1")
	} else if runtime.GOOS == "linux" {
		binPath = filepath.Join(r.assets.BinDir, "nfqws2")
		if _, err := os.Stat(binPath); err != nil {
			return nil, fmt.Errorf("nfqws2 not found at %s: %w", binPath, err)
		}

		luaLib := filepath.ToSlash(filepath.Join(r.assets.LuaDir, "zapret-lib.lua"))
		luaAntidpi := filepath.ToSlash(filepath.Join(r.assets.LuaDir, "zapret-antidpi.lua"))
		baseArgs = append(baseArgs,
			"--qnum=200",
			"--lua-init=@"+luaLib,
			"--lua-init=@"+luaAntidpi,
		)
	} else {
		return nil, fmt.Errorf("isolated candidate runner not supported on %s", runtime.GOOS)
	}

	// Assemble argv: base scripts + candidate desync actions + full raw filter
	fullArgv := append([]string(nil), baseArgs...)
	fullArgv = append(fullArgv, cleanArgs...)

	if runtime.GOOS == "windows" {
		fullArgv = append(fullArgv, "--wf-raw="+cleanFilter)
	}

	logger.Infof("Lab", "[LAB] launching candidate %q with raw filter: %s", cand.Name, cleanFilter)

	stderrBuf := &safeBuffer{}
	stdoutBuf := &safeBuffer{}
	cmd := exec.Command(binPath, fullArgv...)
	cmd.SysProcAttr = GetHiddenSysProcAttr()
	cmd.Stderr = stderrBuf
	cmd.Stdout = stdoutBuf

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanup, err := startLabCommand(cmd)
	if err != nil {
		logger.Errorf("Lab", "[LAB] failed to start candidate %q: %v", cand.Name, err)
		return nil, fmt.Errorf("failed to start candidate process: %w", err)
	}

	pid := cmd.Process.Pid
	done := make(chan struct{})
	proc := &OSZapretCandidateProcess{
		cmd:       cmd,
		pid:       pid,
		argv:      fullArgv,
		stderrBuf: stderrBuf,
		stdoutBuf: stdoutBuf,
		done:      done,
		cleanup:   cleanup,
		state:     ProcessStateStarting,
	}

	go func() {
		err := cmd.Wait()
		proc.mu.Lock()
		proc.waitErr = err
		if cmd.ProcessState != nil {
			proc.exitCode = cmd.ProcessState.ExitCode()
		}
		proc.mu.Unlock()
		close(done)
		// Natural exits must release ownership even before the next Stop.
		// Stop waits on the same cached result and propagates any failure.
		if cleanup != nil {
			cleanup()
		}
	}()
	// Detect if candidate is explicitly invoked in dry-run mode
	isDryRun := false
	for _, a := range fullArgv {
		if a == "--dry-run" {
			isDryRun = true
			break
		}
	}

	readyTimeout := 1500 * time.Millisecond
	if isDryRun || r.mode == RunnerModeDryRun {
		readyTimeout = 600 * time.Millisecond
	}

	readyTimer := time.NewTimer(readyTimeout)
	defer readyTimer.Stop()

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), proc.Stop())
		case <-done:
			if err := proc.Stop(); err != nil {
				return nil, err
			}
			proc.mu.Lock()
			exitCode := -1
			if cmd.ProcessState != nil {
				exitCode = cmd.ProcessState.ExitCode()
			}
			err := proc.waitErr
			errMsg := strings.TrimSpace(stderrBuf.String())
			if errMsg == "" {
				errMsg = strings.TrimSpace(stdoutBuf.String())
			}

			if (isDryRun || r.mode == RunnerModeDryRun) && exitCode == 0 {
				proc.state = ProcessStateDryRunValidated
				proc.mu.Unlock()
				logger.Infof("Lab", "[LAB] candidate %q argv dry-run validated successfully", cand.Name)
				return proc, nil
			}

			proc.state = ProcessStateExitedEarly
			proc.mu.Unlock()
			logger.Errorf("Lab", "[LAB] candidate %q exited prematurely (code %d, err: %v): %s",
				cand.Name, exitCode, err, errMsg)
			return nil, fmt.Errorf("candidate process exited immediately (code %d): %s", exitCode, errMsg)

		case <-ticker.C:
			combinedOut := strings.ToLower(stdoutBuf.String() + "\n" + stderrBuf.String())
			// Exact upstream marker from nfq2/nfqws.c:912: DLOG_CONDUP("windivert initialized. capture is started.\n")
			if strings.Contains(combinedOut, "windivert initialized. capture is started.") {
				proc.mu.Lock()
				proc.state = ProcessStateCaptureReady
				proc.mu.Unlock()
				logger.Infof("Lab", "[LAB] candidate %q signaled CAPTURE_READY (PID=%d)", cand.Name, pid)
				return proc, nil
			}

		case <-readyTimer.C:
			combinedOut := strings.ToLower(stdoutBuf.String() + "\n" + stderrBuf.String())
			if strings.Contains(combinedOut, "windivert initialized. capture is started.") {
				proc.mu.Lock()
				proc.state = ProcessStateCaptureReady
				proc.mu.Unlock()
				return proc, nil
			}

			if isDryRun || r.mode == RunnerModeDryRun {
				proc.mu.Lock()
				proc.state = ProcessStateDryRunValidated
				proc.mu.Unlock()
				return proc, nil
			}

			proc.mu.Lock()
			proc.state = ProcessStateRunning
			proc.mu.Unlock()

			// Strict interception invariant: probe MUST NOT begin without verified CAPTURE_READY!
			return nil, errors.Join(fmt.Errorf("candidate %q failed to reach CAPTURE_READY within %v (no WinDivert initialization detected, out: %s)",
				cand.Name, readyTimeout, strings.TrimSpace(combinedOut)), proc.Stop())
		}
	}
}
