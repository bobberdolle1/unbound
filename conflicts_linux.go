//go:build linux

package main

import (
	"os/exec"
	"strings"
)

var networkTools = []string{"nfqws", "tpws", "goodbyedpi", "ciadpi", "byedpi", "sing-box", "xray", "v2ray", "clash", "openvpn", "wg-quick", "warp-svc"}

func isProcessRunning(name string) bool {
	out, err := exec.Command("pgrep", "-x", name).Output()
	if err != nil {
		return false
	}
	return len(strings.TrimSpace(string(out))) > 0
}

func checkConflictsImpl() []string {
	var tools []string
	for _, name := range networkTools {
		if isProcessRunning(name) {
			tools = append(tools, name)
		}
	}
	if out, err := exec.Command("iptables", "-t", "mangle", "-S").Output(); err == nil && strings.Contains(string(out), "NFQUEUE") {
		tools = append(tools, "Правила NFQUEUE")
	}
	return tools
}
