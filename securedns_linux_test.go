//go:build linux

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestLinuxDNSRestoresExactProfile(t *testing.T) {
	old := runDNSCommand
	defer func() { runDNSCommand = old }()
	var writes [][]string
	runDNSCommand = func(cmd string, args ...string) (string, error) {
		if cmd == "resolvectl" && len(args) == 2 {
			return "Link 2 (eth0):", nil
		}
		if args[0] == "-g" {
			switch args[1] {
			case "GENERAL.CON-UUID":
				return "active-id", nil
			case "ipv4.dns":
				return "10.0.0.2,10.0.0.3", nil
			case "ipv4.ignore-auto-dns":
				return "no", nil
			}
		}
		writes = append(writes, args)
		return "", nil
	}
	r, err := resolvedAdapter("resolvectl", "eth0", "abc")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.write(r.current); err != nil || !slices.Equal(writes[0], []string{"dns", "eth0", ""}) {
		t.Fatalf("empty DNS was only queried: %v", writes)
	}
	nm, err := nmAdapter("nmcli", "eth0")
	if err != nil {
		t.Fatal(err)
	}
	if err := nm.write(nm.current); err != nil || strings.Join(writes[1], " ") != "connection modify uuid active-id ipv4.dns 10.0.0.2,10.0.0.3 ipv4.ignore-auto-dns no" || strings.Join(writes[2], " ") != "device reapply eth0" {
		t.Fatalf("profile restore: %v %v", err, writes)
	}
}
