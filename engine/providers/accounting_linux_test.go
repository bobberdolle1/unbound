//go:build linux

package providers

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// A shared mapping models the kernel setting the flag directly (no userspace
// write event). An administrator's write goes through the file as usual.
type accountingTestRules struct {
	flag       []byte
	active     bool
	lateEnable bool
	installErr error
	removeErr  error
}

func (r *accountingTestRules) Name() string { return "test" }

func (r *accountingTestRules) install([]packetFilter) error {
	r.active = true
	if !r.lateEnable {
		r.flag[0] = '1'
	}
	return r.installErr
}

func (r *accountingTestRules) remove() error {
	r.active = false
	return r.removeErr
}

// Keep a child alive on a private pipe until Stop signals its process group.
// Stop must wait for the reaper's accounting cleanup and return any error.
func stopAccountingProvider(t *testing.T, firewall *linuxFirewall) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, "cat")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	p := newTestProvider(t)
	p.status = StatusRunning
	p.cmd = cmd
	p.cancel = cancel
	p.stopped = make(chan error, 1)
	go p.reap(cmd, "Standard HTTPS/QUIC", firewall, p.stopped)
	return p.Stop()
}

func TestConntrackAccountingLifecycle(t *testing.T) {
	installErr := errors.New("failed after validating first rule")
	removeErr := errors.New("unconfirmed removal")
	for _, tc := range []struct {
		name       string
		initial    string
		installErr error
		removeErr  error
		inUse      bool
		lateEnable bool
		adminWrite bool
		udpOnly    bool
		want       byte
	}{
		{name: "normal stop", initial: "0\n", want: '0'},
		{name: "failed install", initial: "0\n", installErr: installErr, want: '0'},
		{name: "failed removal", initial: "0\n", removeErr: removeErr, want: '1'},
		{name: "failed rollback", initial: "0\n", installErr: installErr, removeErr: removeErr, want: '1'},
		{name: "preexisting", initial: "1\n", want: '1'},
		{name: "unknown baseline", initial: "?\n", want: '1'},
		{name: "other consumer", initial: "0\n", inUse: true, want: '1'},
		{name: "enabled after install", initial: "0\n", lateEnable: true, want: '1'},
		{name: "concurrent explicit enable", initial: "0\n", adminWrite: true, want: '1'},
		{name: "unrelated transition", initial: "0\n", udpOnly: true, want: '1'},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "acct")
			if err := os.WriteFile(path, []byte(tc.initial), 0600); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			flag, err := unix.Mmap(int(file.Fd()), 0, 2, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Munmap(flag)
			rules := &accountingTestRules{
				flag: flag, lateEnable: tc.lateEnable,
				installErr: tc.installErr, removeErr: tc.removeErr,
			}
			fw := linuxFirewall{
				linuxRules: rules,
				accounting: conntrackAccounting{path: path, unused: func() bool { return !rules.active && !tc.inUse }},
			}
			defer fw.accounting.close()
			filters := builtinProfiles["Standard HTTPS/QUIC"].Filters
			if tc.udpOnly {
				filters = []packetFilter{{Proto: "udp", Ports: "443", HandshakeOnly: true}}
			}
			err = fw.Apply(filters)
			if !errors.Is(err, tc.installErr) {
				t.Fatalf("Apply: %v, want %v", err, tc.installErr)
			}
			if err == nil {
				if tc.lateEnable {
					flag[0] = '1'
				}
				if flag[0] != '1' {
					t.Fatal("accounting disabled before stop")
				}
				if tc.adminWrite {
					if _, err := file.WriteAt([]byte("1\n"), 0); err != nil {
						t.Fatal(err)
					}
				}
				if err := stopAccountingProvider(t, &fw); !errors.Is(err, tc.removeErr) {
					t.Fatalf("Stop: %v, want %v", err, tc.removeErr)
				}
			} else if tc.removeErr != nil && !errors.Is(err, tc.removeErr) {
				t.Fatalf("Apply lost rollback error: %v", err)
			}
			if rules.active || flag[0] != tc.want {
				t.Fatalf("after cleanup: active=%v acct=%c, want inactive and %c", rules.active, flag[0], tc.want)
			}
		})
	}
}

func TestConntrackAccountingManagedTables(t *testing.T) {
	const v4 = "# Warning: table ip filter is managed by iptables-nft, do not touch!\n"
	const v6 = "# Warning: table ip6 nat is managed by iptables-nft, do not touch!\n"
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		name, warnings, save4, save6 string
		want                         bool
	}{
		{"verified dual stack", v4 + v6, "echo '*filter'; echo COMMIT", "echo '*nat'; echo COMMIT", true},
		{"only IPv4", v4, "echo '*filter'; echo COMMIT", "exit 1", true},
		{"other consumer", v4 + v6, "echo '*filter'; echo COMMIT", "echo '*nat'; echo '-m connbytes --connbytes 1:6'; echo COMMIT", false},
		{"missing table", v4, "echo '*nat'; echo COMMIT", "", false},
		{"failed dump", v4, "echo '*filter'; echo COMMIT; exit 1", "", false},
		{"partial dump", v4, "echo '*filter'; echo '*nat'; echo COMMIT", "", false},
		{"save warning", v4, "echo '*filter'; echo COMMIT; echo warning >&2", "", false},
		{"unexpected warning", v4 + "other warning\n", "echo '*filter'; echo COMMIT", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, body := range map[string]string{"iptables-nft-save": tc.save4, "ip6tables-nft-save": tc.save6} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if got := managedTablesUnused([]byte(tc.warnings)); got != tc.want {
				t.Fatalf("managedTablesUnused = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConntrackAccountingConsumers(t *testing.T) {
	for _, rule := range []string{
		"ct original packets 1-6", "ct reply bytes > 1024", "ct avgpkt 50",
		`xt match "connbytes"`, "-m connbytes --connbytes 1:6",
	} {
		if !accountingRule.MatchString(rule) {
			t.Errorf("missed accounting consumer: %s", rule)
		}
	}
	if accountingRule.MatchString("ct state established counter packets 12 bytes 1024 accept") {
		t.Error("ordinary rule counters do not need conntrack accounting")
	}
}
