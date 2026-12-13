//go:build darwin

package main

import (
	"net"
	"regexp"
	"strings"
)

const networkSetup = "/usr/sbin/networksetup"

var serviceOrder = regexp.MustCompile(`(?m)^\([0-9]+\) ([^\n]+)\n\(Hardware Port: [^\n]+, Device: (en[0-9]+)\)$`)

func queryDNS() ([]dnsAdapter, error) {
	order, err := runDNSCommand(networkSetup, "-listnetworkserviceorder")
	if err != nil {
		return nil, err
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	active := map[string]string{}
	for _, i := range interfaces {
		if i.Flags&net.FlagUp != 0 && i.Flags&net.FlagRunning != 0 && len(i.HardwareAddr) != 0 {
			active[i.Name] = i.HardwareAddr.String()
		}
	}
	return macDNSAdapters(order, active)
}

func macDNSAdapters(order string, active map[string]string) ([]dnsAdapter, error) {
	var adapters []dnsAdapter
	for _, m := range serviceOrder.FindAllStringSubmatch(order, -1) {
		name, device := m[1], m[2]
		if active[device] == "" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "*") {
			continue
		}
		out, err := runDNSCommand(networkSetup, "-getdnsservers", name)
		if err != nil {
			return nil, err
		}
		current := dnsConfig{Servers: strings.Fields(out)}
		if strings.HasPrefix(out, "There aren't any DNS Servers set on ") {
			current = dnsConfig{Auto: true}
		}
		adapters = append(adapters, dnsAdapter{id: "mac:" + active[device] + ":" + device + ":" + name, current: current, write: func(next dnsConfig) error {
			args := []string{"-setdnsservers", name}
			if next.Auto {
				args = append(args, "Empty")
			} else {
				args = append(args, next.Servers...)
			}
			_, err := runDNSCommand(networkSetup, args...)
			return err
		}})
	}
	return adapters, nil
}
