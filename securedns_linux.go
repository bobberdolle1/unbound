//go:build linux

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func queryDNS() ([]dnsAdapter, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	nm, errNM := exec.LookPath("nmcli")
	resolved, errResolved := exec.LookPath("resolvectl")
	var adapters []dnsAdapter
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || len(iface.HardwareAddr) == 0 || strings.HasPrefix(iface.Name, "-") {
			continue
		}
		if _, err := os.Stat(filepath.Join("/sys/class/net", iface.Name, "device")); err != nil {
			continue
		}
		if errNM == nil {
			a, err := nmAdapter(nm, iface.Name)
			if err != nil {
				return nil, err
			}
			if a.id != "" {
				adapters = append(adapters, a)
				continue
			}
		}
		if errResolved == nil {
			a, err := resolvedAdapter(resolved, iface.Name, iface.HardwareAddr.String())
			if err != nil {
				return nil, err
			}
			adapters = append(adapters, a)
		}
	}
	return adapters, nil
}

func nmAdapter(cmd, name string) (dnsAdapter, error) {
	uuid, err := runDNSCommand(cmd, "-g", "GENERAL.CON-UUID", "device", "show", name)
	if err != nil {
		return dnsAdapter{}, err
	}
	if uuid == "" || uuid == "--" {
		return dnsAdapter{}, nil
	}
	dns, err := runDNSCommand(cmd, "-g", "ipv4.dns", "connection", "show", "uuid", uuid)
	if err != nil {
		return dnsAdapter{}, err
	}
	ignore, err := runDNSCommand(cmd, "-g", "ipv4.ignore-auto-dns", "connection", "show", "uuid", uuid)
	if err != nil {
		return dnsAdapter{}, err
	}
	if ignore != "yes" && ignore != "no" {
		return dnsAdapter{}, errors.New("NetworkManager: не удалось определить режим DNS")
	}
	current := dnsConfig{Servers: strings.Fields(strings.ReplaceAll(dns, ",", " ")), Auto: ignore == "no"}
	return dnsAdapter{id: "nm:" + uuid, current: current, write: func(next dnsConfig) error {
		mode := "yes"
		if next.Auto {
			mode = "no"
		}
		if _, err := runDNSCommand(cmd, "connection", "modify", "uuid", uuid, "ipv4.dns", strings.Join(next.Servers, ","), "ipv4.ignore-auto-dns", mode); err != nil {
			return err
		}
		_, err := runDNSCommand(cmd, "device", "reapply", name)
		return err
	}}, nil
}

func resolvedAdapter(cmd, name, mac string) (dnsAdapter, error) {
	line, err := runDNSCommand(cmd, "dns", name)
	if err != nil {
		return dnsAdapter{}, err
	}
	_, value, ok := strings.Cut(line, ":")
	if !ok {
		return dnsAdapter{}, fmt.Errorf("resolvectl: неизвестный формат для %s", name)
	}
	servers := strings.Fields(value)
	return dnsAdapter{id: "resolved:" + name + ":" + mac, current: dnsConfig{Servers: servers, Auto: len(servers) == 0}, write: func(next dnsConfig) error {
		args := []string{"dns", name}
		if next.Auto {
			args = append(args, "")
		} else {
			args = append(args, next.Servers...)
		}
		_, err := runDNSCommand(cmd, args...)
		return err
	}}, nil
}
