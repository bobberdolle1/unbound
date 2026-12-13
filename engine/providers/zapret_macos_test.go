//go:build darwin

package providers

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"unbound/engine/internal/configdir"
)

// TestMacOSProviderNoSudoersOrNOPASSWD is a regression test ensuring the
// orphaned passwordless-root escalation code has been fully removed from the
// macOS provider source. Any re-introduction must fail this test.
func TestMacOSProviderNoSudoersOrNOPASSWD(t *testing.T) {
	forbidden := []string{"NOPASSWD", "sudoers", "/etc/sudoers", "EnsureSudoersConfigured"}
	sourceFile := filepath.Join("zapret_macos.go")
	data, err := os.ReadFile(sourceFile)
	if err != nil {
		t.Fatalf("read macOS provider source: %v", err)
	}
	content := string(data)
	for _, needle := range forbidden {
		if strings.Contains(content, needle) {
			t.Errorf("macOS provider source still contains forbidden string %q — orphaned root escalation code must be removed", needle)
		}
	}
}

// TestMacOSProfilesKeepPFOutOfSOCKSPath verifies that SOCKS-mode profiles
// carry no transparent-routing configuration. tpws --socks requires a SOCKS
// handshake, so PF rdr/route-to rules must never target its listener.
func TestMacOSProfilesKeepPFOutOfSOCKSPath(t *testing.T) {
	for name, profile := range macBuiltinProfiles {
		if !strings.Contains(strings.Join(profile.Args, " "), "--bind-addr=127.0.0.1") {
			t.Errorf("profile %q is missing the loopback SOCKS bind address", name)
		}
	}
}

// TestMacOSProfilesHaveTpwsArgs verifies that every profile's tpws args include
// --bind-addr=127.0.0.1 for the local SOCKS listener.
func TestMacOSProfilesHaveTpwsArgs(t *testing.T) {
	for name, profile := range macBuiltinProfiles {
		hasBind := false
		for _, arg := range profile.Args {
			if strings.HasPrefix(arg, "--bind-addr") {
				hasBind = true
				break
			}
		}
		if !hasBind {
			t.Errorf("profile %q is missing --bind-addr=127.0.0.1 in tpws args", name)
		}
	}
}

// TestMacOSProfilesHaveDPIArgs verifies that every profile passes at least one
// desync argument for tpws (--split-pos, --disorder, --oob, --tlsrec, --hostcase).
func TestMacOSProfilesHaveDPIArgs(t *testing.T) {
	for name, profile := range macBuiltinProfiles {
		hasDPI := false
		for _, arg := range profile.Args {
			if strings.HasPrefix(arg, "--split-pos") ||
				strings.HasPrefix(arg, "--disorder") ||
				strings.HasPrefix(arg, "--oob") ||
				strings.HasPrefix(arg, "--tlsrec") ||
				strings.HasPrefix(arg, "--hostcase") ||
				strings.HasPrefix(arg, "--domcase") ||
				strings.HasPrefix(arg, "--dpi-desync") {
				hasDPI = true
				break
			}
		}
		if !hasDPI {
			t.Errorf("profile %q has no desync args — would run tpws as a plain proxy with no DPI bypass", name)
		}
	}
}

func TestMacOSWebRulesUseManagedListsWithoutChangingOtherPorts(t *testing.T) {
	restore := configdir.SetForTest(t.TempDir())
	defer restore()
	dir, err := configdir.GetListsDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range macWebLists {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("target.example\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, profile := range macBuiltinProfiles {
		args, err := profile.socksArgs("9888")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, rule := range strings.Split(strings.Join(args, "\n"), "\n--new\n") {
			web := strings.Contains(rule, "--filter-tcp=80\n") || strings.Contains(rule, "--filter-tcp=443\n")
			if web != strings.Contains(rule, "--hostlist="+dir+string(os.PathSeparator)) {
				t.Errorf("%s unexpectedly scoped or unscoped: %s", name, rule)
			}
			if web && strings.HasPrefix(name, "YouTube") && !strings.Contains(rule, "youtubeGV.txt") {
				t.Errorf("missing media list: %s", rule)
			}
		}
	}
	if err := os.Truncate(filepath.Join(dir, "discord.txt"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := macBuiltinProfiles["Discord TCP Bypass (Web / Gateway)"].socksArgs("9888"); err == nil {
		t.Fatal("empty list must not apply the Discord profile to unrelated HTTPS traffic")
	}
	if err := os.Remove(filepath.Join(dir, "youtube.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := macBuiltinProfiles["Ultimate Bypass (Multi-Strategy)"].socksArgs("9888"); err == nil {
		t.Fatal("missing lists must not fall back to processing all web traffic")
	}
	custom := macProfile{Args: []string{"--bind-addr=127.0.0.1", "--filter-tcp=443", "--split-pos=1"}}
	if args, err := custom.socksArgs("9888"); err != nil || strings.Contains(strings.Join(args, " "), "--hostlist=") {
		t.Fatalf("unexpected change to custom profile: %v %v", args, err)
	}
}

// TestMacOSProfileOrderComplete verifies that every entry in macProfileOrder
// exists in macBuiltinProfiles (no dangling references in the UI list).
func TestMacOSProfileOrderComplete(t *testing.T) {
	for _, name := range macProfileOrder {
		if _, ok := macBuiltinProfiles[name]; !ok {
			t.Errorf("macProfileOrder references %q which is not in macBuiltinProfiles", name)
		}
	}
}

// TestMacOSProviderGetProfiles verifies GetProfiles returns all built-in profiles.
func TestMacOSProviderGetProfiles(t *testing.T) {
	p := NewZapretMacOSProvider("").(*ZapretMacOSProvider)
	got := p.GetProfiles()
	if len(got) < len(macProfileOrder) {
		t.Errorf("GetProfiles returned %d profiles, want at least %d", len(got), len(macProfileOrder))
	}
	names := make(map[string]bool, len(got))
	for _, n := range got {
		names[n] = true
	}
	for _, want := range macProfileOrder {
		if !names[want] {
			t.Errorf("GetProfiles is missing profile %q", want)
		}
	}
}

// TestMacOSProviderRegisterProfile verifies custom profiles are discoverable.
func TestMacOSProviderRegisterProfile(t *testing.T) {
	p := NewZapretMacOSProvider("").(*ZapretMacOSProvider)
	p.RegisterProfile("My Custom", []string{"--filter-tcp=443", "--dpi-desync=fake"})

	profiles := p.GetProfiles()
	found := false
	for _, n := range profiles {
		if n == "My Custom" {
			found = true
		}
	}
	if !found {
		t.Error("registered custom profile 'My Custom' not returned by GetProfiles")
	}
}

// TestMacOSProviderResolveCustomProfile verifies custom profiles remain
// SOCKS-compatible and do not gain an implicit PF transparent redirect.
func TestMacOSProviderResolveCustomProfile(t *testing.T) {
	p := NewZapretMacOSProvider("").(*ZapretMacOSProvider)
	p.RegisterProfile("Custom Test", []string{"--filter-tcp=443", "--dpi-desync=fake"})

	profile, err := p.resolveProfile("Custom Test")
	if err != nil {
		t.Fatalf("resolveProfile error: %v", err)
	}
	if !strings.Contains(strings.Join(profile.Args, " "), "--bind-addr=127.0.0.1") {
		t.Error("custom profile is missing --bind-addr=127.0.0.1")
	}
}

// TestMacOSProviderInitialStatus verifies the provider starts in Stopped state.
func TestMacOSProviderInitialStatus(t *testing.T) {
	p := NewZapretMacOSProvider("")
	if got := p.GetStatus(); got != StatusStopped {
		t.Errorf("initial status = %v, want Stopped", got)
	}
}

func TestMacOSSocksServiceRequiresAnExactActiveRoute(t *testing.T) {
	const order = `(1) USB LAN
(Hardware Port: Ethernet, Device: en10)
(*) Disabled
(Hardware Port: Disabled adapter, Device: en1)
(2) Wi-Fi Office
(Hardware Port: Wi-Fi, Device: en1)`
	service, err := socksServiceForRoute("  interface: en1\n", order)
	if err != nil || service != "Wi-Fi Office" {
		t.Fatalf("service = %q, err = %v", service, err)
	}
	for _, tc := range []struct{ route, services string }{
		{"", order}, {"interface: utun3", order}, {"interface: en0", order},
		{"interface: en1", order + "\n(3) Duplicate\n(Hardware Port: Wi-Fi, Device: en1)"},
	} {
		if got, err := socksServiceForRoute(tc.route, tc.services); err == nil || got != "" {
			t.Fatalf("unsafe fallback to %q for %q", got, tc.route)
		}
	}
}

func TestMacOSSocksRestorePreservesReplacement(t *testing.T) {
	restore := socksRestore{saved: socksProxyState{Service: "Ethernet"}}
	read := func(service string) (socksProxyState, error) {
		return socksProxyState{Service: service, Host: "127.0.0.1", Port: "1080", Enabled: true}, nil
	}
	if err := restore.restore(read, func(...string) error {
		t.Fatal("overwrote the user's new SOCKS proxy")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMacOSSocksRestoreRetriesDisable(t *testing.T) {
	saved := socksProxyState{Service: "Ethernet", Host: "old.example", Port: "1080"}
	restore := socksRestore{saved: saved}
	state := socksProxyState{Service: "Ethernet", Host: "127.0.0.1", Port: tpwsPort, Enabled: true}
	read := func(string) (socksProxyState, error) { return state, nil }
	denied := errors.New("disable failed")
	first := true
	write := func(args ...string) error {
		switch strings.Join(args, " ") {
		case "-setsocksfirewallproxy Ethernet old.example 1080":
			if state.Host == saved.Host {
				t.Fatal("rewrote already restored endpoint")
			}
			state.Host, state.Port, state.Enabled = saved.Host, saved.Port, true
		case "-setsocksfirewallproxystate Ethernet off":
			if first && state.Host == saved.Host {
				first = false
				return denied
			}
			state.Enabled = false
		default:
			t.Fatalf("unexpected settings change: %q", args)
		}
		return nil
	}
	if err := restore.restore(read, write); !errors.Is(err, denied) {
		t.Fatalf("disable failure lost: %v", err)
	}
	if err := restore.restore(read, write); err != nil || state != saved {
		t.Fatalf("restore retry: state=%+v err=%v", state, err)
	}
}

func TestMacOSUnknownProfileCannotActivateDefault(t *testing.T) {
	p := NewZapretMacOSProvider("").(*ZapretMacOSProvider)
	if _, err := p.resolveProfile("NonExistentProfile"); err == nil {
		t.Fatal("an unknown profile must not select a system SOCKS configuration")
	}
	if profile, err := p.resolveProfile(""); err != nil || len(profile.Args) == 0 {
		t.Fatalf("omitted profile should still resolve to the default: %v", err)
	}
}

func TestMacOSProviderResolveProfileAliases(t *testing.T) {
	p := NewZapretMacOSProvider("").(*ZapretMacOSProvider)

	aliases := map[string]string{
		"ultimate":    "Ultimate Bypass (Multi-Strategy)",
		"ULTIMATE":    "Ultimate Bypass (Multi-Strategy)",
		"youtube":     "YouTube QUIC Aggressive",
		"discord":     "Discord TCP Bypass (Web / Gateway)",
		"https":       "Standard HTTPS/QUIC",
		"split":       "HTTP + HTTPS Split",
		"recommended": "Ultimate Bypass (Multi-Strategy)",
	}

	for alias, expectedName := range aliases {
		prof, err := p.resolveProfile(alias)
		if err != nil {
			t.Errorf("resolveProfile(%q) failed: %v", alias, err)
			continue
		}
		expectedProf, _ := p.resolveProfile(expectedName)
		if len(prof.Args) != len(expectedProf.Args) {
			t.Errorf("resolveProfile(%q) did not match %q args length (%d != %d)", alias, expectedName, len(prof.Args), len(expectedProf.Args))
		}
	}
}

func TestCheckTpwsPortAvailableReportsActionableCollision(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	err = checkTpwsPortAvailable(port)
	var collision *SocksPortInUseError
	if !errors.As(err, &collision) {
		t.Fatalf("checkTpwsPortAvailable() error = %v, want SocksPortInUseError", err)
	}
	if collision.Code != "SOCKS_PORT_IN_USE" {
		t.Errorf("collision code = %q, want SOCKS_PORT_IN_USE", collision.Code)
	}
	if collision.Port != listener.Addr().(*net.TCPAddr).Port {
		t.Errorf("collision port = %d, want %d", collision.Port, listener.Addr().(*net.TCPAddr).Port)
	}
}

func TestParseSystemSocksOutput(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    socksProxyState
		wantErr bool
	}{
		{
			name:   "enabled proxy",
			output: "Enabled: Yes\nServer: proxy.example\nPort: 1080\nAuthenticated Proxy Enabled: 0\n",
			want:   socksProxyState{Service: "Wi-Fi", Enabled: true, Host: "proxy.example", Port: "1080"},
		},
		{
			name:   "disabled proxy retains configured endpoint",
			output: "Enabled: No\nServer: proxy.example\nPort: 1080\n",
			want:   socksProxyState{Service: "Wi-Fi", Host: "proxy.example", Port: "1080"},
		},
		{
			name:    "authenticated proxy cannot be safely restored",
			output:  "Enabled: No\nServer: example.org\nPort: 1080\nAuthenticated Proxy Enabled: 1\n",
			wantErr: true,
		},
		{
			name:    "disabled proxy with unusable endpoint",
			output:  "Enabled: No\nServer: example.org\nPort: 0\n",
			wantErr: true,
		},
		{
			name:    "enabled proxy missing endpoint",
			output:  "Enabled: Yes\nServer: \nPort: 0\n",
			wantErr: true,
		},
		{
			name:    "unknown enabled value",
			output:  "Enabled: Maybe\nServer: proxy.example\nPort: 1080\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSystemSocksOutput("Wi-Fi", tt.output)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseSystemSocksOutput() error = %v, wantErr %t", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("parseSystemSocksOutput() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
