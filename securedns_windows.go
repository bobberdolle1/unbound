//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sys/windows"
	"unbound/engine"
)

type windowsNetAdapterDNS struct {
	InterfaceIndex       int
	InterfaceGuid        string
	InterfaceAlias       string
	InterfaceDescription string
	ServerAddresses      []string
	Automatic            *bool
}

const windowsQueryAdaptersScript = `$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$adapters = @(Get-NetAdapter -Physical | Where-Object { $_.Status -eq 'Up' } | ForEach-Object {
	$idx = [int]$_.ifIndex
	$id = ([guid]$_.InterfaceGuid).ToString('B')
	$key = Get-Item -LiteralPath ("HKLM:\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\" + $id)
	$manual = [string]$key.GetValue('NameServer')
	$dns = @(Get-DnsClientServerAddress -InterfaceIndex $idx -AddressFamily IPv4 | Select-Object -ExpandProperty ServerAddresses)
	[PSCustomObject]@{
		InterfaceIndex = $idx
		InterfaceGuid = $id
		InterfaceAlias = [string]$_.Name
		InterfaceDescription = [string]$_.InterfaceDescription
		Automatic = [string]::IsNullOrWhiteSpace($manual)
		ServerAddresses = @($dns | Where-Object { $_ })
	}
})
ConvertTo-Json -InputObject $adapters -Compress -Depth 4`

var runSecureDNSPowerShell = func(script string) ([]byte, error) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(sys, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = engine.GetHiddenSysProcAttr()
	return cmd.CombinedOutput()
}

var excludedAdapterSubstrings = []string{
	"wsl",
	"hyper-v",
	"vethernet",
	"tailscale",
	"wireguard",
	"wintun",
	"clash",
	"sing-box",
	"singbox",
	"loopback",
	"openvpn",
	"vmware",
	"virtualbox",
	"npcap",
	"zerotier",
	"docker",
	"radmin",
	"hamachi",
}

// isExcludedSecureDNSAdapter filters out virtual, tunnel, VPN, proxy, and
// loopback interfaces so SecureDNS never mutates VPN or Hyper-V/WSL resolvers.
func isExcludedSecureDNSAdapter(alias, description string) bool {
	combined := strings.ToLower(strings.TrimSpace(alias) + " " + strings.TrimSpace(description))
	if combined == "" {
		return true
	}
	for _, marker := range excludedAdapterSubstrings {
		if strings.Contains(combined, marker) {
			return true
		}
	}
	tokens := strings.FieldsFunc(combined, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, tok := range tokens {
		if tok == "tun" || tok == "tap" || tok == "tunnel" ||
			strings.HasPrefix(tok, "tun") && allDigits(tok[3:]) ||
			strings.HasPrefix(tok, "tap") && allDigits(tok[3:]) {
			return true
		}
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func parseWindowsAdaptersJSON(raw []byte) ([]windowsNetAdapterDNS, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []windowsNetAdapterDNS
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var single windowsNetAdapterDNS
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return nil, err
	}
	return []windowsNetAdapterDNS{single}, nil
}

func queryEligibleWindowsAdapters() ([]windowsNetAdapterDNS, error) {
	out, err := runSecureDNSPowerShell(windowsQueryAdaptersScript)
	if err != nil {
		return nil, fmt.Errorf("query network adapters: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	all, err := parseWindowsAdaptersJSON(out)
	if err != nil {
		return nil, fmt.Errorf("parse network adapters JSON: %w", err)
	}
	eligible := make([]windowsNetAdapterDNS, 0, len(all))
	for _, adapter := range all {
		if adapter.InterfaceIndex <= 0 {
			continue
		}
		if isExcludedSecureDNSAdapter(adapter.InterfaceAlias, adapter.InterfaceDescription) {
			continue
		}
		eligible = append(eligible, adapter)
	}
	return eligible, nil
}

func formatPowerShellIPArray(ips []string) string {
	quoted := make([]string, len(ips))
	for i, ip := range ips {
		quoted[i] = "'" + strings.ReplaceAll(ip, "'", "''") + "'"
	}
	return "@(" + strings.Join(quoted, ",") + ")"
}

func queryDNS() ([]dnsAdapter, error) {
	all, err := queryEligibleWindowsAdapters()
	if err != nil {
		return nil, err
	}
	var adapters []dnsAdapter
	for _, a := range all {
		guid, err := windows.GUIDFromString(a.InterfaceGuid)
		if err != nil || guid == (windows.GUID{}) || a.Automatic == nil {
			return nil, errors.New("не удалось определить GUID или режим DNS адаптера")
		}
		id := guid.String()
		current := dnsConfig{Auto: *a.Automatic}
		if !current.Auto {
			current.Servers = a.ServerAddresses
		}
		adapters = append(adapters, dnsAdapter{id: id, current: current, write: func(next dnsConfig) error {
			arg := "-ResetServerAddresses"
			if !next.Auto {
				for _, s := range next.Servers {
					ip, err := netip.ParseAddr(s)
					if err != nil || !ip.Is4() {
						return errors.New("неверный адрес DNS IPv4")
					}
				}
				arg = "-ServerAddresses " + formatPowerShellIPArray(next.Servers)
			}
			// Bind the write to the IPv4 CIM instance, not to all address
			// families. The adapter index may have been reassigned.
			script := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$nic = Get-NetAdapter -Physical | Where-Object { $_.ifIndex -eq %[1]d }
if ($nic.Status -ne 'Up' -or [guid]$nic.InterfaceGuid -ne [guid]'%[2]s') {throw 'Adapter changed'}
$dns = Get-DnsClientServerAddress -InterfaceIndex %[1]d -AddressFamily IPv4
if (($dns.ServerAddresses -join ',') -ne '%[3]s') {throw 'DNS changed'}
$dns | Set-DnsClientServerAddress %[4]s -ErrorAction Stop`, a.InterfaceIndex, id, strings.ReplaceAll(strings.Join(a.ServerAddresses, ","), "'", "''"), arg)
			if out, err := runSecureDNSPowerShell(script); err != nil {
				return fmt.Errorf("DNS IPv4: %w (%s)", err, strings.TrimSpace(string(out)))
			}
			return nil
		}})
	}
	return adapters, nil
}
