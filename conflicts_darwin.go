//go:build darwin

package main

import (
	"os/exec"
	"strings"
)

var networkTools = []string{"spoofdpi", "goodbyedpi", "nfqws", "v2ray", "xray", "sing-box", "clash", "shadowsocks", "hiddify"}

func isDarwinProcessRunning(proc string) bool {
	out, err := exec.Command("pgrep", "-x", proc).Output()
	return err == nil && len(strings.TrimSpace(string(out))) > 0
}

func isDarwinExternalProxyEnabled() bool {
	out, err := exec.Command("networksetup", "-listallglobalproxy").Output()
	return err == nil && strings.Contains(string(out), "Enabled: Yes")
}

func checkConflictsImpl() []string {
	var tools []string
	for _, name := range networkTools {
		if isDarwinProcessRunning(name) {
			tools = append(tools, name)
		}
	}
	if isDarwinExternalProxyEnabled() {
		tools = append(tools, "Системный прокси")
	}
	return tools
}
