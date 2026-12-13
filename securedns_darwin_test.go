//go:build darwin

package main

import (
	"slices"
	"testing"
)

func TestMacDNSServiceScope(t *testing.T) {
	old := runDNSCommand
	defer func() { runDNSCommand = old }()
	var written []string
	runDNSCommand = func(cmd string, args ...string) (string, error) {
		if args[1] != "Wi-Fi Office" {
			t.Fatalf("unrelated service: %v", args)
		}
		if args[0] == "-getdnsservers" {
			return "There aren't any DNS Servers set on Wi-Fi Office.", nil
		}
		written = args
		return "", nil
	}
	devices, err := macDNSAdapters(`(1) Wi-Fi Office
(Hardware Port: Wi-Fi, Device: en0)
(2) VPN
(Hardware Port: VPN, Device: utun0)
(*) Ethernet
(Hardware Port: Ethernet, Device: en1)
(3) Offline
(Hardware Port: USB LAN, Device: en2)`, map[string]string{"en0": "abc", "en1": "def", "utun0": "xyz"})
	if err != nil || len(devices) != 1 {
		t.Fatalf("devices: %v %v", devices, err)
	}
	if err := devices[0].write(devices[0].current); err != nil || !slices.Equal(written, []string{"-setdnsservers", "Wi-Fi Office", "Empty"}) {
		t.Fatalf("automatic restore: %v %v", written, err)
	}
}
