//go:build linux

package providers

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"

	"golang.org/x/sys/unix"
)

// Both nft ct packet counters and xt_connbytes can turn accounting on during
// rule validation. The kernel doesn't undo that on rollback or rule removal.
// Track only an observed 0 -> 1 transition across our install, never a desired
// global default. Missing access or an inconclusive audit means leave it alone.
type conntrackAccounting struct {
	path   string
	unused func() bool
	file   *os.File
	watch  int
}

func newConntrackAccounting() conntrackAccounting {
	return conntrackAccounting{
		path:   "/proc/sys/net/netfilter/nf_conntrack_acct",
		unused: conntrackAccountingUnused,
	}
}

func (a *conntrackAccounting) begin() error {
	file, err := os.OpenFile(a.path, os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	// Coordinate installs with the final audit/write in other Unbound processes
	// in the same network namespace, without creating a host-wide lock file.
	if err := unix.Flock(int(file.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("nf_conntrack_acct: %w", err)
		}
		return nil
	}
	a.file = file
	// Kernel rule validation changes the flag directly. A userspace write,
	// even a second write of 1, means we no longer own the change.
	a.watch, err = unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err == nil {
		_, err = unix.InotifyAddWatch(a.watch, a.path, unix.IN_MODIFY|unix.IN_ATTRIB|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF)
	}
	if err != nil || !a.is('0') {
		if a.watch >= 0 {
			unix.Close(a.watch)
		}
		a.watch = -1
	}
	return nil
}

func (a *conntrackAccounting) is(value byte) bool {
	var buf [2]byte
	_, err := a.file.ReadAt(buf[:], 0)
	return err == nil && buf == [2]byte{value, '\n'}
}

func (a *conntrackAccounting) installed() {
	if a.file == nil {
		return
	}
	if a.watch < 0 || !a.is('1') {
		a.close()
	}
}

func (a *conntrackAccounting) close() {
	if a.file != nil {
		if a.watch >= 0 {
			unix.Close(a.watch)
		}
		a.file.Close()
		a.file = nil
	}
}

func (a *conntrackAccounting) restore() error {
	if a.file == nil {
		return nil
	}
	defer a.close()
	if unix.Flock(int(a.file.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil || !a.unused() || !a.is('1') {
		return nil
	}
	// Any event (including watch loss or overflow) or unexpected read error
	// vetoes the write. Check last: unrelated tools don't take our flock.
	var event [unix.SizeofInotifyEvent]byte
	if _, err := unix.Read(a.watch, event[:]); err != unix.EAGAIN {
		return nil
	}
	_, err := a.file.WriteAt([]byte("0\n"), 0)
	return err
}

// Include directionless and reply counters, average packet size, and
// connbytes through both the nft compatibility layer and legacy xtables.
var accountingRule = regexp.MustCompile(`\bct\s+((original|reply)\s+)?(packets|bytes|avgpkt)\b|connbytes`)
var nftManagedTable = regexp.MustCompile(`^# Warning: table (ip6?) (filter|mangle|nat|raw|security) is managed by iptables-nft, do not touch!$`)

func conntrackAccountingUnused() bool {
	// nft cannot see legacy tables, and iptables-save may be an nft shim.
	for _, family := range []string{"ip", "ip6"} {
		tables, err := os.ReadFile("/proc/net/" + family + "_tables_names")
		if os.IsNotExist(err) || (err == nil && len(tables) == 0) {
			continue
		}
		if err != nil {
			return false
		}
		if _, ok := accountingSave(family + "tables-legacy-save"); !ok {
			return false
		}
	}
	_, warnings, ok := accountingDump("nft", "-n", "list", "ruleset")
	return ok && managedTablesUnused(warnings)
}

// nft warns about ownership even for a read-only listing. Confirm every
// reported table via its native frontend before trusting the absence of
// connbytes. Other warnings or incomplete dumps still veto restoration.
func managedTablesUnused(warnings []byte) bool {
	var ipv4, ipv6 []byte
	for line := range bytes.Lines(warnings) {
		match := nftManagedTable.FindSubmatch(bytes.TrimSuffix(line, []byte{'\n'}))
		if match == nil {
			return false
		}
		dump := &ipv4
		if string(match[1]) == "ip6" {
			dump = &ipv6
		}
		if *dump == nil {
			out, ok := accountingSave(string(match[1]) + "tables-nft-save")
			if !ok {
				return false
			}
			*dump = out
		}
		if !hasSavedTable(*dump, match[2]) {
			return false
		}
	}
	return true
}

func hasSavedTable(dump, table []byte) bool {
	found := false
	for line := range bytes.Lines(dump) {
		line = bytes.TrimSuffix(line, []byte{'\n'})
		if len(line) > 0 && line[0] == '*' {
			found = bytes.Equal(line[1:], table)
		} else if found && string(line) == "COMMIT" {
			return true
		}
	}
	return false
}

func accountingSave(command string) ([]byte, bool) {
	out, warnings, ok := accountingDump(command)
	return out, ok && len(warnings) == 0
}

func accountingDump(command string, args ...string) ([]byte, []byte, bool) {
	var warnings bytes.Buffer
	cmd := exec.Command(command, args...)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	cmd.Stderr = &warnings
	out, err := cmd.Output()
	return out, warnings.Bytes(), err == nil && !accountingRule.Match(out)
}
