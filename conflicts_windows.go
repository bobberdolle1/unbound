//go:build windows

package main

import "unbound/engine"

func checkConflictsImpl() []string {
	tools, err := engine.WindowsNetworkTools()
	if err != nil {
		return []string{"Не удалось проверить список процессов"}
	}
	return tools
}
