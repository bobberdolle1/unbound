//go:build darwin

package providers

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"unbound/engine/internal/configdir"
)

// tpwsPort is the local SOCKS5 listener port.
const tpwsPort = "9888"

// macProfile describes TCP traffic sent to the local SOCKS listener.
type macProfile struct {
	// Args are passed to tpws. Do NOT include --port; Start adds it.
	Args []string
	// Only the HTTP(S) rules use hostname selectors. Non-web protocols
	// on dedicated ports may not carry an HTTP Host or TLS SNI.
	WebLists []string
}

var macWebLists = []string{"youtube.txt", "youtubeGV.txt", "discord.txt", "telegram.txt", "other.txt"}

var macBuiltinProfiles = map[string]macProfile{
	"Ultimate Bypass (Multi-Strategy)": {
		WebLists: macWebLists,
		Args: []string{
			"--bind-addr=127.0.0.1",
			"--filter-tcp=80",
			"--split-pos=method+2",
			"--hostcase",
			"--new",
			"--filter-tcp=443",
			"--split-pos=1,midsld",
			"--tlsrec=1,midsld",
			"--disorder",
		},
	},
	"Discord TCP Bypass (Web / Gateway)": {
		WebLists: []string{"discord.txt"},
		Args: []string{
			"--bind-addr=127.0.0.1",
			"--filter-tcp=443",
			"--split-pos=1,midsld",
			"--tlsrec=1,midsld",
			"--disorder",
			"--new",
			"--filter-tcp=5222,5223,5228",
			"--split-pos=2",
			"--disorder",
		},
	},
	"YouTube QUIC Aggressive": {
		WebLists: []string{"youtube.txt", "youtubeGV.txt"},
		Args: []string{
			"--bind-addr=127.0.0.1",
			"--filter-tcp=80",
			"--split-pos=method+2",
			"--hostcase",
			"--new",
			"--filter-tcp=443",
			"--split-pos=1,midsld",
			"--tlsrec=1,midsld",
			"--disorder",
		},
	},
	"Telegram API Bypass": {
		WebLists: []string{"telegram.txt"},
		Args: []string{
			"--bind-addr=127.0.0.1",
			"--filter-tcp=443",
			"--split-pos=1",
			"--disorder",
			"--new",
			"--filter-tcp=5222,5223,5228",
			"--split-pos=2",
			"--disorder",
		},
	},
	"Standard HTTPS/QUIC": {
		WebLists: macWebLists,
		Args: []string{
			"--bind-addr=127.0.0.1",
			"--filter-tcp=443",
			"--split-pos=1",
			"--disorder",
		},
	},
	"HTTP + HTTPS Split": {
		WebLists: macWebLists,
		Args: []string{
			"--bind-addr=127.0.0.1",
			"--filter-tcp=80",
			"--split-pos=method+2",
			"--hostcase",
			"--new",
			"--filter-tcp=443",
			"--split-pos=2",
			"--disorder",
		},
	},
}

func (p macProfile) socksArgs(port string) ([]string, error) {
	args := []string{"--socks", "--port=" + port}
	if len(p.WebLists) == 0 {
		return append(args, p.Args...), nil
	}
	dir, err := configdir.GetListsDir()
	if err != nil {
		return nil, err
	}
	lists := make([]string, 0, len(p.WebLists))
	for _, name := range p.WebLists {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid tpws hostlist: %s", name)
		}
		if info.Size() > 0 {
			lists = append(lists, "--hostlist="+path)
		}
	}
	if len(lists) == 0 {
		return nil, errors.New("tpws: все списки доменов профиля пусты")
	}
	for _, arg := range p.Args {
		args = append(args, arg)
		if arg == "--filter-tcp=80" || arg == "--filter-tcp=443" {
			args = append(args, lists...)
		}
	}
	return args, nil
}

// macProfileOrder keeps the UI dropdown stable; ranging over the map would
// reshuffle it on every call.
var macProfileOrder = []string{
	"Ultimate Bypass (Multi-Strategy)",
	"Discord TCP Bypass (Web / Gateway)",
	"YouTube QUIC Aggressive",
	"Telegram API Bypass",
	"Standard HTTPS/QUIC",
	"HTTP + HTTPS Split",
}

type ZapretMacOSProvider struct {
	mu sync.Mutex

	status         Status
	logs           []string
	cmd            *exec.Cmd
	cancel         context.CancelFunc
	binPath        string
	currentProfile string
	previousSocks  *socksRestore
	customProfiles map[string][]string
	customOrder    []string

	statusCallback func(Status)
	logCallback    func(string)
}

// Never guess a service when the default route is a tunnel or ambiguous.
func activeSocksService() (string, error) {
	route, err := exec.Command("/sbin/route", "-n", "get", "default").Output()
	if err != nil {
		return "", fmt.Errorf("read default route: %w", err)
	}
	order, err := exec.Command("/usr/sbin/networksetup", "-listnetworkserviceorder").Output()
	if err != nil {
		return "", fmt.Errorf("read network services: %w", err)
	}
	return socksServiceForRoute(string(route), string(order))
}

func socksServiceForRoute(route, order string) (string, error) {
	var device string
	for _, line := range strings.Split(route, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "interface:"); ok {
			device = strings.TrimSpace(value)
			break
		}
	}
	if device == "" {
		return "", errors.New("no interface on the default route")
	}

	var service, match string
	for _, line := range strings.Split(order, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "(Hardware Port:") {
			if service != "" && strings.HasSuffix(line, ", Device: "+device+")") {
				if match != "" {
					return "", fmt.Errorf("multiple network services for %s", device)
				}
				match = service
			}
			service = ""
			continue
		}
		service = ""
		entry, ok := strings.CutPrefix(line, "(")
		if !ok {
			continue
		}
		index, name, ok := strings.Cut(entry, ") ")
		if !ok || strings.HasPrefix(name, "*") || strings.HasPrefix(name, "-") {
			continue
		}
		if _, err := strconv.Atoi(index); err == nil {
			service = name
		}
	}
	if match == "" {
		return "", fmt.Errorf("no active network service for %s", device)
	}
	return match, nil
}

// Only unauthenticated SOCKS settings can be round-tripped by networksetup.
type socksProxyState struct {
	Service string
	Enabled bool
	Host    string
	Port    string
}

func snapshotSystemSocks(service string) (socksProxyState, error) {
	out, err := exec.Command("/usr/sbin/networksetup", "-getsocksfirewallproxy", service).Output()
	if err != nil {
		return socksProxyState{}, err
	}
	return parseSystemSocksOutput(service, string(out))
}

func parseSystemSocksOutput(service, output string) (socksProxyState, error) {
	state := socksProxyState{Service: service}
	sawEnabled := false
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "Enabled":
			sawEnabled = true
			switch strings.TrimSpace(value) {
			case "Yes":
				state.Enabled = true
			case "No":
				state.Enabled = false
			default:
				return socksProxyState{}, fmt.Errorf("unexpected SOCKS enabled state for %s: %q", service, value)
			}
		case "Authenticated Proxy Enabled":
			if strings.TrimSpace(value) != "0" {
				return socksProxyState{}, fmt.Errorf("cannot safely replace authenticated SOCKS proxy on %s", service)
			}
		case "Server":
			state.Host = strings.TrimSpace(value)
		case "Port":
			state.Port = strings.TrimSpace(value)
		}
	}
	if !sawEnabled {
		return socksProxyState{}, fmt.Errorf("missing SOCKS enabled state for %s", service)
	}
	if state.Enabled || state.Host != "" {
		port, err := strconv.ParseUint(state.Port, 10, 16)
		if state.Host == "" || err != nil || port == 0 {
			return socksProxyState{}, fmt.Errorf("incomplete SOCKS state for %s", service)
		}
	}
	return state, nil
}

func prepareSystemSocks() (socksProxyState, error) {
	service, err := activeSocksService()
	if err != nil {
		return socksProxyState{}, err
	}
	state, err := snapshotSystemSocks(service)
	if err != nil {
		return socksProxyState{}, err
	}
	if state.Enabled {
		return socksProxyState{}, fmt.Errorf("SOCKS proxy already enabled on %s; refusing to replace it", service)
	}
	return state, nil
}

func setSocks(args ...string) error {
	if err := exec.Command("/usr/sbin/networksetup", args...).Run(); err != nil {
		return fmt.Errorf("networksetup %s on %s: %w", args[0], args[1], err)
	}
	return nil
}

func (s socksProxyState) owned() bool {
	return s.Host == "127.0.0.1" && s.Port == tpwsPort
}

type socksRestore struct {
	saved         socksProxyState
	endpointReset bool
}

// Setting a server can turn SOCKS back on. Remember that intermediate state
// so a failed final disable is retried without resetting a newer proxy.
func (r *socksRestore) restore(read func(string) (socksProxyState, error), write func(...string) error) error {
	saved := r.saved
	current, err := read(saved.Service)
	if err != nil {
		return err
	}
	if r.endpointReset {
		if current.Host != saved.Host || current.Port != saved.Port {
			return nil
		}
	} else {
		if !current.owned() {
			return nil
		}
		if current.Enabled {
			if err := write("-setsocksfirewallproxystate", saved.Service, "off"); err != nil {
				return err
			}
		}
		if saved.Host != "" && !saved.owned() {
			if err := write("-setsocksfirewallproxy", saved.Service, saved.Host, saved.Port); err != nil {
				return err
			}
			r.endpointReset = true
		}
	}
	if r.endpointReset {
		return write("-setsocksfirewallproxystate", saved.Service, "off")
	}
	return nil
}

func (e *ZapretMacOSProvider) restoreSocksLocked() error {
	if e.previousSocks == nil {
		return nil
	}
	if err := e.previousSocks.restore(snapshotSystemSocks, setSocks); err != nil {
		return err
	}
	e.previousSocks = nil
	return nil
}

// NewZapretMacOSProvider builds the macOS engine provider.
// binPath is the full path to the tpws executable; pass "" to auto-resolve.
func NewZapretMacOSProvider(binPath string) BypassProvider {
	return &ZapretMacOSProvider{
		status:         StatusStopped,
		binPath:        binPath,
		customProfiles: make(map[string][]string),
		logs:           []string{"Zapret Engine (macOS/tpws) инициализирован."},
	}
}

func (e *ZapretMacOSProvider) Name() string { return "Zapret (tpws)" }

func (e *ZapretMacOSProvider) CheckPrivileges() (bool, error) {
	if os.Geteuid() == 0 {
		return true, nil
	}
	out, err := exec.Command("id", "-Gn").Output()
	if err == nil {
		groups := strings.Fields(string(out))
		for _, g := range groups {
			if g == "admin" || g == "wheel" {
				return true, nil
			}
		}
	}
	return false, nil
}

func (e *ZapretMacOSProvider) GetProfiles() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	names := make([]string, 0, len(macProfileOrder)+len(e.customOrder))
	names = append(names, macProfileOrder...)
	for _, name := range e.customOrder {
		if _, builtin := macBuiltinProfiles[name]; !builtin {
			names = append(names, name)
		}
	}
	return names
}

// RegisterProfile records a runtime-registered strategy (Custom Profile builder).
func (e *ZapretMacOSProvider) RegisterProfile(name string, args []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, exists := e.customProfiles[name]; !exists {
		e.customOrder = append(e.customOrder, name)
	}
	e.customProfiles[name] = args
}

func (e *ZapretMacOSProvider) SetStatusCallback(cb func(Status)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.statusCallback = cb
}

func (e *ZapretMacOSProvider) SetLogCallback(cb func(string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.logCallback = cb
}

func (e *ZapretMacOSProvider) GetStatus() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

func (e *ZapretMacOSProvider) GetLogs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.logs))
	copy(out, e.logs)
	return out
}

func (e *ZapretMacOSProvider) resolveProfile(name string) (macProfile, error) {
	if p, ok := macBuiltinProfiles[name]; ok {
		return p, nil
	}
	if args, ok := e.customProfiles[name]; ok {
		return macProfile{
			Args: append([]string{"--bind-addr=127.0.0.1"}, args...),
		}, nil
	}

	nameTrimmed := strings.TrimSpace(name)
	nameLower := strings.ToLower(nameTrimmed)
	if nameLower != "" {
		// Case-insensitive exact match
		for k, p := range macBuiltinProfiles {
			if strings.ToLower(k) == nameLower {
				return p, nil
			}
		}

		// Common aliases and shortcuts
		aliases := map[string]string{
			"ultimate":    "Ultimate Bypass (Multi-Strategy)",
			"youtube":     "YouTube QUIC Aggressive",
			"discord":     "Discord TCP Bypass (Web / Gateway)",
			"https":       "Standard HTTPS/QUIC",
			"standard":    "Standard HTTPS/QUIC",
			"split":       "HTTP + HTTPS Split",
			"http":        "HTTP + HTTPS Split",
			"recommended": "Ultimate Bypass (Multi-Strategy)",
			"universal":   "Ultimate Bypass (Multi-Strategy)",
			"general":     "Ultimate Bypass (Multi-Strategy)",
			"autotune":    "Ultimate Bypass (Multi-Strategy)",
		}
		if target, ok := aliases[nameLower]; ok {
			if p, ok := macBuiltinProfiles[target]; ok {
				return p, nil
			}
		}

		// Ordered aliases by descending key length to prevent shorter substrings (like "http")
		// from greedily intercepting longer keys (like "https")
		orderedAliases := []struct{ alias, target string }{
			{"recommended", "Ultimate Bypass (Multi-Strategy)"},
			{"universal", "Ultimate Bypass (Multi-Strategy)"},
			{"ultimate", "Ultimate Bypass (Multi-Strategy)"},
			{"autotune", "Ultimate Bypass (Multi-Strategy)"},
			{"standard", "Standard HTTPS/QUIC"},
			{"telegram", "Telegram API Bypass"},
			{"youtube", "YouTube QUIC Aggressive"},
			{"discord", "Discord TCP Bypass (Web / Gateway)"},
			{"https", "Standard HTTPS/QUIC"},
			{"split", "HTTP + HTTPS Split"},
			{"http", "HTTP + HTTPS Split"},
		}
		for _, pair := range orderedAliases {
			if strings.Contains(nameLower, pair.alias) {
				if p, ok := macBuiltinProfiles[pair.target]; ok {
					return p, nil
				}
			}
		}

		// Substring match
		for k, p := range macBuiltinProfiles {
			if strings.Contains(strings.ToLower(k), nameLower) {
				return p, nil
			}
		}
	}

	// Only an omitted profile requests the default. A typo must never
	// start tpws and replace the system proxy with a different strategy.
	if nameTrimmed == "" {
		return macBuiltinProfiles["Ultimate Bypass (Multi-Strategy)"], nil
	}

	return macProfile{}, fmt.Errorf("профиль не найден: %s", name)
}

// ──────────────────────────────────────────────────────────────────────────────

// SocksPortInUseError identifies a listener collision before tpws is started.
// OwnerPID is zero when macOS cannot disclose the owning process.
type SocksPortInUseError struct {
	Code     string
	Port     int
	OwnerPID int
}

func (e *SocksPortInUseError) Error() string {
	if e.OwnerPID != 0 {
		return fmt.Sprintf("%s: port %d is already in use (owner PID %d)", e.Code, e.Port, e.OwnerPID)
	}
	return fmt.Sprintf("%s: port %d is already in use", e.Code, e.Port)
}

func checkTpwsPortAvailable(port string) error {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err == nil {
		return listener.Close()
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		return err
	}
	portNumber, parseErr := strconv.Atoi(port)
	if parseErr != nil {
		return err
	}
	return &SocksPortInUseError{
		Code:     "SOCKS_PORT_IN_USE",
		Port:     portNumber,
		OwnerPID: listeningProcessPID(port),
	}
}

func listeningProcessPID(port string) int {
	out, err := exec.Command("lsof", "-nP", "-t", "-iTCP:"+port, "-sTCP:LISTEN").Output()
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0]))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// Lifecycle
// ──────────────────────────────────────────────────────────────────────────────

func (e *ZapretMacOSProvider) Start(ctx context.Context, profileName string) error {
	// Stop outside the lock: Stop acquires the same mutex.
	if e.GetStatus() == StatusRunning {
		if e.currentProfileName() == profileName {
			return nil
		}
		if err := e.Stop(); err != nil {
			return err
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	profile, err := e.resolveProfile(profileName)
	if err != nil {
		e.setStatusLocked(StatusError)
		return err
	}

	if e.binPath == "" {
		if resolved, resolveErr := ResolveEngineBinary(MacOSEngineBinary, ""); resolveErr == nil {
			e.binPath = resolved
		} else {
			e.addLogLocked("Ошибка: tpws не найден. Установите zapret (brew install zapret или собери вручную)")
			e.setStatusLocked(StatusError)
			return fmt.Errorf("tpws не найден. Установите zapret (brew install zapret или собрать вручную из https://github.com/bol-van/zapret)")
		}
	}

	e.setStatusLocked(StatusStarting)

	args, err := profile.socksArgs(tpwsPort)
	if err != nil {
		e.setStatusLocked(StatusError)
		return fmt.Errorf("prepare tpws hostlists: %w", err)
	}

	e.addLogLocked(fmt.Sprintf("[%s] Запускаем tpws (SOCKS5), профиль: %s", e.Name(), profileName))
	e.addLogLocked(fmt.Sprintf("  Команда: tpws %s", strings.Join(args, " ")))

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cmd := exec.CommandContext(runCtx, e.binPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		e.setStatusLocked(StatusError)
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		e.setStatusLocked(StatusError)
		return err
	}

	if err := checkTpwsPortAvailable(tpwsPort); err != nil {
		cancel()
		e.addLogLocked("Ошибка запуска tpws: " + err.Error())
		e.setStatusLocked(StatusError)
		return err
	}

	if err := e.restoreSocksLocked(); err != nil {
		cancel()
		e.setStatusLocked(StatusError)
		return fmt.Errorf("restore previous SOCKS settings: %w", err)
	}
	saved, err := prepareSystemSocks()
	if err != nil {
		cancel()
		e.setStatusLocked(StatusError)
		return fmt.Errorf("prepare system SOCKS: %w", err)
	}

	if err := cmd.Start(); err != nil {
		cancel()
		e.addLogLocked("Ошибка запуска tpws: " + err.Error())
		e.setStatusLocked(StatusError)
		return fmt.Errorf("не удалось запустить %s: %w", e.binPath, err)
	}

	e.previousSocks = &socksRestore{saved: saved}
	err = setSocks("-setsocksfirewallproxy", saved.Service, "127.0.0.1", tpwsPort)
	if err == nil {
		err = setSocks("-setsocksfirewallproxystate", saved.Service, "on")
	}
	if err == nil {
		var applied socksProxyState
		applied, err = snapshotSystemSocks(saved.Service)
		if err == nil && (!applied.Enabled || !applied.owned()) {
			err = errors.New("system SOCKS proxy was not applied")
		}
	}
	if err != nil {
		cancel()
		_ = cmd.Wait()
		e.setStatusLocked(StatusError)
		return errors.Join(err, e.restoreSocksLocked())
	}

	e.cmd = cmd
	e.cancel = cancel
	e.currentProfile = profileName
	e.setStatusLocked(StatusRunning)
	e.addLogLocked(fmt.Sprintf("Системный SOCKS5 прокси включен для: %s (127.0.0.1:%s)", saved.Service, tpwsPort))

	go e.pipeToLogs(stdout, "")
	go e.pipeToLogs(stderr, "[stderr] ")
	go e.reap(cmd, profileName)

	return nil
}

func (e *ZapretMacOSProvider) pipeToLogs(r io.ReadCloser, prefix string) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		e.addLog(prefix + scanner.Text())
	}
}

func (e *ZapretMacOSProvider) reap(cmd *exec.Cmd, profileName string) {
	err := cmd.Wait()

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.cmd != cmd {
		return // a newer Start() already replaced this process
	}

	restoreErr := e.restoreSocksLocked()
	e.cmd = nil
	e.cancel = nil
	e.currentProfile = ""

	switch {
	case restoreErr != nil:
		e.addLogLocked("Ошибка восстановления SOCKS: " + restoreErr.Error())
		e.setStatusLocked(StatusError)
	case err == nil:
		e.addLogLocked("tpws остановлен.")
		e.setStatusLocked(StatusStopped)
	case e.status == StatusStopped:
		e.addLogLocked("tpws остановлен.")
	default:
		e.addLogLocked(fmt.Sprintf("tpws аварийно завершился (профиль %s): %v", profileName, err))
		e.setStatusLocked(StatusError)
	}
}

func (e *ZapretMacOSProvider) Stop() error {
	e.mu.Lock()

	restoreErr := e.restoreSocksLocked()
	if e.cmd == nil || e.cmd.Process == nil {
		if restoreErr != nil {
			e.setStatusLocked(StatusError)
		} else {
			e.setStatusLocked(StatusStopped)
		}
		e.mu.Unlock()
		return restoreErr
	}

	cmd := e.cmd
	cancel := e.cancel
	pid := cmd.Process.Pid
	e.addLogLocked("Останавливаем tpws...")
	e.setStatusLocked(StatusStopped)
	e.mu.Unlock()

	// Signal the process group to exit.
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}

	// Wait up to 5 seconds for graceful shutdown.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if e.processReplaced(cmd) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Force-kill if still running.
	if !e.processReplaced(cmd) {
		e.addLog("tpws не завершился за 5 секунд, принудительное завершение...")
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
			_ = cmd.Process.Kill()
		}
	}
	if cancel != nil {
		cancel()
	}
	return restoreErr
}

// ──────────────────────────────────────────────────────────────────────────────
// Internal helpers
// ──────────────────────────────────────────────────────────────────────────────

func (e *ZapretMacOSProvider) processReplaced(cmd *exec.Cmd) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cmd != cmd
}

func (e *ZapretMacOSProvider) currentProfileName() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.currentProfile
}

func (e *ZapretMacOSProvider) CurrentProfile() string {
	return e.currentProfileName()
}

func (e *ZapretMacOSProvider) setStatusLocked(status Status) {
	if e.status == status {
		return
	}
	e.status = status
	if e.statusCallback != nil {
		cb := e.statusCallback
		go cb(status)
	}
}

func (e *ZapretMacOSProvider) addLog(msg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.addLogLocked(msg)
}

func (e *ZapretMacOSProvider) addLogLocked(msg string) {
	line := strings.TrimRight(msg, "\r\n")
	e.logs = append(e.logs, line)
	if len(e.logs) > maxLogLines {
		e.logs = e.logs[len(e.logs)-maxLogLines:]
	}
	if e.logCallback != nil {
		cb := e.logCallback
		go cb(line)
	}
}
